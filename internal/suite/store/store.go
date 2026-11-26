// Package store keeps the provider's pairing state at rest (pairing spec
// 6.7): one file in the data directory, sealed with AES-256-GCM under a key
// derived from Queue Goblin's master key with its own label, and the identity
// keys inside it sealed again with the kit's Sealer (slots identity and
// old-identity).
//
// The file is written atomically (a temporary file with mode 0600, flushed,
// then renamed, then the directory flushed) before the provider sends any
// answer that reflects it. It is read only when it is a regular file that
// is not a link, of at most MaxFile bytes; anything that does not open
// fails closed with a fixed error, and nothing here ever makes a new key in
// place of one it cannot open.
//
// A tool whose master key file sits inside its data directory refuses to
// keep pairing keys at all (CheckPlace): a backup of the data directory
// would then hold the key and everything it seals.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
)

// FileName is the records file's name in the data directory.
const FileName = "suite-pairs.sealed"

// MaxFile caps the records file: a read stops after it and a larger file
// is refused, as is a save that would make one.
const MaxFile = 4 << 20

// The sealed file's layout: a version byte, a fresh random 96-bit nonce,
// then the AES-256-GCM ciphertext with its tag. The key is
// HKDF-SHA-256(master key, no salt, recordsInfo), and the additional data
// names the file's purpose, so no other blob sealed under the master key
// opens here.
const (
	fileVersion = 1
	nonceLen    = 12
	recordsInfo = "gluarr suite pairs v1"
	overhead    = 1 + nonceLen + 16
)

// Place is where the master key file and the data directory are.
type Place struct {
	KeyFile string
	DataDir string
}

// Errors, each a fixed text that names no path and holds no byte of the
// file.
var (
	ErrKeyInsideData = errors.New("the master key file is inside the data directory, so a backup of the data directory would hold the key too. Move the key file out of the data directory (docs/install.md) to pair tools")
	ErrNoPlace       = errors.New("pairing needs the master key file (QUEUE_GOBLIN_MASTER_KEY_FILE) and the data directory, and both must exist")
	ErrMasterKey     = errors.New("the master key is not 32 bytes, or is all zeros")
	ErrDamaged       = errors.New("the pairing records file does not open: it is damaged or was sealed with another master key. Pairing stays off until the original key is back or the file is moved aside")
	ErrLink          = errors.New("the pairing records file is a link; it must be a regular file")
	ErrNotRegular    = errors.New("the pairing records file is not a regular file")
	ErrTooLarge      = errors.New("the pairing records file is larger than 4 MiB")
	ErrUnreadable    = errors.New("the pairing records file cannot be read")
	ErrWrite         = errors.New("the pairing records file cannot be written")
)

// CheckPlace refuses a master key file inside the data directory (6.7):
// any folder above the key file, as written or with its links resolved, is
// the data directory (compared as files, so another spelling, a link or a
// bind mount of the same folder counts). Both must exist. A hard link to
// the key inside the data directory is not found (SECURITY.md).
func CheckPlace(p Place) error {
	if p.KeyFile == "" || p.DataDir == "" {
		return ErrNoPlace
	}
	data, err := os.Stat(p.DataDir)
	if err != nil || !data.IsDir() {
		return ErrNoPlace
	}
	if _, err := os.Stat(p.KeyFile); err != nil {
		return ErrNoPlace
	}
	keyAbs, err := filepath.Abs(p.KeyFile)
	if err != nil {
		return ErrNoPlace
	}
	resolved, err := filepath.EvalSymlinks(keyAbs)
	if err != nil {
		return ErrNoPlace
	}
	dataAbs, err := filepath.Abs(p.DataDir)
	if err != nil {
		return ErrNoPlace
	}
	dataResolved, err := filepath.EvalSymlinks(dataAbs)
	if err != nil {
		return ErrNoPlace
	}
	for _, k := range []string{keyAbs, resolved} {
		for _, d := range []string{dataAbs, dataResolved} {
			if within(k, d) {
				return ErrKeyInsideData
			}
		}
		for dir := filepath.Dir(k); ; dir = filepath.Dir(dir) {
			if fi, err := os.Stat(dir); err == nil && os.SameFile(fi, data) {
				return ErrKeyInsideData
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return nil
}

// within reports whether the cleaned path p lies below the cleaned folder
// dir.
func within(p, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// Store is the sealed records file. It prints as "store.Store" for every
// fmt verb and in log/slog, and keeps its ciphers two pointers deep.
type Store struct{ key **storeState }

// storeState is what a Store holds.
type storeState struct {
	path   string
	place  Place
	aead   cipher.AEAD
	sealer kit.Sealer
}

// String gives "store.Store".
func (Store) String() string { return "store.Store" }

// GoString gives "store.Store".
func (s Store) GoString() string { return s.String() }

// Format gives "store.Store" for every verb and flag.
func (s Store) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives "store.Store" in log/slog.
func (s Store) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (s *Store) state() *storeState { return *s.key }

// Open makes the Store for the records file at path, after CheckPlace. It
// derives the records key and the identity Sealer from the 32-byte master
// key; the caller clears its copy of the master key. It reads nothing yet.
func Open(path string, master []byte, place Place) (*Store, error) {
	if err := CheckPlace(place); err != nil {
		return nil, err
	}
	if len(master) != 32 || allZero(master) {
		return nil, ErrMasterKey
	}
	k, err := hkdf.Key(sha256.New, master, nil, recordsInfo, 32)
	if err != nil {
		return nil, ErrMasterKey
	}
	defer clear(k)
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, ErrMasterKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrMasterKey
	}
	sealer, err := kit.NewSealer(master)
	if err != nil {
		return nil, ErrMasterKey
	}
	st := &storeState{path: path, place: place, aead: aead, sealer: sealer}
	return &Store{&st}, nil
}

func allZero(b []byte) bool {
	var or byte
	for _, c := range b {
		or |= c
	}
	return or == 0
}

// additional is the records file's additional data.
var additional = []byte(recordsInfo)

// Load reads and opens the records file. A missing file gives nil and no
// error: nothing was paired yet. A link, anything but a regular file, a
// file over MaxFile, and a file that does not open are refused with their
// fixed errors.
func (s *Store) Load() ([]byte, error) {
	st := s.state()
	look, err := os.Lstat(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, ErrUnreadable
	case look.Mode()&fs.ModeSymlink != 0:
		return nil, ErrLink
	case !look.Mode().IsRegular():
		return nil, ErrNotRegular
	case look.Size() > MaxFile:
		return nil, ErrTooLarge
	}
	f, err := os.OpenFile(st.path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrUnreadable
	}
	defer f.Close()
	opened, err := f.Stat()
	switch {
	case err != nil:
		return nil, ErrUnreadable
	case !opened.Mode().IsRegular():
		return nil, ErrNotRegular
	case !os.SameFile(look, opened):
		return nil, ErrLink // swapped after the look
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil {
		return nil, ErrUnreadable
	}
	if len(raw) > MaxFile {
		return nil, ErrTooLarge
	}
	return st.open(raw)
}

// open opens a sealed file's bytes.
func (st *storeState) open(raw []byte) ([]byte, error) {
	if len(raw) < overhead || raw[0] != fileVersion {
		return nil, ErrDamaged
	}
	plain, err := st.aead.Open(nil, raw[1:1+nonceLen], raw[1+nonceLen:], additional)
	if err != nil {
		return nil, ErrDamaged
	}
	return plain, nil
}

// Save seals plain with a fresh nonce and replaces the records file
// atomically: a new file with mode 0600 in the same folder, written and
// flushed, renamed over the old one, then the folder flushed. A link or
// anything but a regular file at the path is refused and left alone.
func (s *Store) Save(plain []byte) error {
	st := s.state()
	if len(plain)+overhead > MaxFile {
		return ErrTooLarge
	}
	if look, err := os.Lstat(st.path); err == nil {
		if look.Mode()&fs.ModeSymlink != 0 {
			return ErrLink
		}
		if !look.Mode().IsRegular() {
			return ErrNotRegular
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ErrWrite
	}
	var nonce [nonceLen]byte
	_, _ = rand.Read(nonce[:]) // never fails: crypto/rand crashes the program instead
	out := make([]byte, 0, len(plain)+overhead)
	out = append(out, fileVersion)
	out = append(out, nonce[:]...)
	out = st.aead.Seal(out, nonce[:], plain, additional)
	return writeAtomic(st.path, out)
}

// writeAtomic replaces path with data through a temporary file in the
// same folder.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return ErrWrite
	}
	tmp := f.Name()
	fail := func() error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return ErrWrite
	}
	if err := f.Chmod(0o600); err != nil {
		return fail()
	}
	if _, err := f.Write(data); err != nil {
		return fail()
	}
	if err := f.Sync(); err != nil {
		return fail()
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return ErrWrite
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return ErrWrite
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // best effort: some file systems cannot flush a folder
		_ = d.Close()
	}
	return nil
}

// SealIdentity seals an identity key for slot (kit.SlotIdentity or
// kit.SlotOldIdentity) with a fresh nonce (6.7).
func (s *Store) SealIdentity(slot string, id kit.Identity) ([]byte, error) {
	return s.state().sealer.Seal(slot, id)
}

// OpenIdentity opens a blob sealed for slot that must hold the key whose
// ID is want. It never makes a key in place of one it cannot open.
func (s *Store) OpenIdentity(slot string, want kit.KeyID, blob []byte) (kit.Identity, error) {
	return s.state().sealer.Open(slot, want, blob)
}

// TempPattern names writeAtomic's temporary file (an os.CreateTemp pattern),
// beside the file it replaces in the data directory. One left by a stop
// mid-write is removed at the next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".suite-pairs-*"
