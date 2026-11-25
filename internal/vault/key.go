package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// hidden is what a Key prints as, whatever the format.
const hidden = "[hidden]"

// maxKeyFile is the largest master key file read (4 KiB).
const maxKeyFile = 4 << 10

// Labels keep the key ID, the settings key and the match digest apart from
// any other use of the master key.
const (
	idLabel       = "gluarr vault key id v1\x00"
	settingsLabel = "gluarr vault settings key v1"
	matchLabel    = "gluarr vault key match v1\x00"
)

// Key is the 32-byte master key. It never prints: String, GoString, Format,
// MarshalJSON and MarshalText give "[hidden]", and the key sits behind a
// pointer, so even a struct holding a Key in an unexported field prints an
// address. Only the key ID and the AES-256-GCM cipher derived from the key
// are kept; the buffers that held the key are cleared, as far as Go allows.
// The zero Key is not a key: Open and Apply refuse it.
type Key struct{ m *material }

// material is what a Key holds.
type material struct {
	id   string
	aead cipher.AEAD
}

// Mark tells the master key apart from another setting's secret, also a
// master key the vault refuses to use (one in a file open to other users
// is still the key settings were sealed with): the key file as it was
// opened, and a digest of the key. It holds no key and opens nothing. The
// zero Mark matches nothing.
type Mark struct {
	file  fs.FileInfo
	sum   [32]byte
	keyed bool // sum is set
}

// File is the master key's file as it was opened (its FileInfo from the
// open file, never from a second look at the path), for os.SameFile, or
// nil.
func (m Mark) File() fs.FileInfo { return m.file }

// Matches reports whether text is this key written as a key: as a key file
// holds it (base64 or hex, with optional surrounding white space and a
// UTF-8 BOM), or as unpadded or URL-safe base64. So another setting that
// holds the master key, in any of those forms, is found. The comparison
// takes the same time whatever the key.
func (m Mark) Matches(text string) bool {
	if !m.keyed {
		return false
	}
	raw, ok := keyBytes([]byte(text))
	if !ok {
		return false
	}
	defer clear(raw)
	sum := matchSum(raw)
	return subtle.ConstantTimeCompare(sum[:], m.sum[:]) == 1
}

// TextMark is the Mark of a key written out as a key file holds it
// (IsKeyText): a key pasted where its file's path belongs. It has no File.
// For any other text it is the zero Mark.
func TextMark(text string) Mark {
	raw, ok := parseKey([]byte(text))
	if !ok {
		return Mark{}
	}
	defer clear(raw)
	return Mark{sum: matchSum(raw), keyed: true}
}

// matchSum is SHA-256 over a fixed label plus raw: what Matches compares,
// so the key itself need not be kept.
func matchSum(raw []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(matchLabel))
	h.Write(raw)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// keyBytes is parseKey, also taking the 32 bytes as unpadded or URL-safe
// base64.
func keyBytes(b []byte) ([]byte, bool) {
	if raw, ok := parseKey(b); ok {
		return raw, true
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	b = bytes.Trim(b, " \t\r\n\v\f")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if enc.EncodedLen(32) != len(b) {
			continue
		}
		raw := make([]byte, enc.DecodedLen(len(b)))
		if n, err := enc.Strict().Decode(raw, b); err == nil && n == 32 {
			return raw[:32], true
		}
		clear(raw)
	}
	return nil, false
}

// ID returns the first 16 hex characters of SHA-256 over a fixed label plus
// the key. It identifies which key sealed a file without revealing the key.
// The zero Key has the ID "".
func (k Key) ID() string {
	if k.m == nil {
		return ""
	}
	return k.m.id
}

// String gives "[hidden]".
func (Key) String() string { return hidden }

// GoString gives "[hidden]".
func (Key) GoString() string { return hidden }

// Format gives "[hidden]" for every verb and flag.
func (Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hidden) }

// MarshalJSON gives the JSON string "[hidden]".
func (Key) MarshalJSON() ([]byte, error) { return []byte(`"` + hidden + `"`), nil }

// MarshalText gives "[hidden]".
func (Key) MarshalText() ([]byte, error) { return []byte(hidden), nil }

// newKey derives the key ID and the settings cipher from raw.
func newKey(raw []byte) (Key, error) {
	if len(raw) != 32 {
		return Key{}, errors.New("the master key must be 32 bytes")
	}
	h := sha256.New()
	h.Write([]byte(idLabel))
	h.Write(raw)
	sum := h.Sum(nil)
	sub, err := hkdf.Key(sha256.New, raw, nil, settingsLabel, 32)
	if err != nil {
		return Key{}, errors.New("cannot derive the settings key")
	}
	defer clear(sub)
	block, err := aes.NewCipher(sub)
	if err != nil {
		return Key{}, errors.New("cannot derive the settings key")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Key{}, errors.New("cannot derive the settings key")
	}
	return Key{&material{id: hex.EncodeToString(sum)[:16], aead: aead}}, nil
}

// LoadKey reads the master key from path. The file holds 32 bytes as
// standard base64 (44 characters) or hex (64), with optional surrounding
// white space and a UTF-8 BOM; nothing else. It must be a regular file
// (symlinks followed, for Kubernetes secrets and systemd credentials) of at
// most 4 KiB. The file is opened without blocking, so a FIFO or device at
// path is refused rather than waited on.
//
// When create is true and the file does not exist, a new random key is
// written there with O_CREATE|O_EXCL and mode 0400 (base64 plus newline), its
// directory fsynced, and returned with created=true. An existing file is
// never overwritten, not even an invalid one, and no directory is created.
//
// A key file readable or writable by other users (mode & 0o006) is refused:
// for a Kubernetes secret set defaultMode to 0400 (or 0440 with fsGroup). An
// all-zero key is refused. Errors name the path but never hold key material.
func LoadKey(path string, create bool) (key Key, created bool, err error) {
	key, _, created, err = LoadKeyFile(path, create)
	return key, created, err
}

// LoadKeyFile is LoadKey that also returns the key's Mark, so a caller can
// tell another setting that names the key file, or holds the key. The Mark
// is set whenever the file was opened and read, even when the key is then
// refused (open to other users, not a key, all zeros): its File then, and
// its digest when the file holds a key.
func LoadKeyFile(path string, create bool) (key Key, mark Mark, created bool, err error) {
	if path == "" {
		return Key{}, Mark{}, false, errors.New("no master key file is set")
	}
	key, mark, err = readKey(path)
	switch {
	case err == nil:
		return key, mark, false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Key{}, mark, false, err
	case !create:
		return Key{}, Mark{}, false, fmt.Errorf("the master key file %s does not exist", path)
	}
	key, mark, err = createKey(path)
	if errors.Is(err, fs.ErrExist) {
		// Another process created it first, or path is a broken symlink
		// (O_EXCL never follows one): read whatever is there.
		key, mark, err = readKey(path)
		if errors.Is(err, fs.ErrNotExist) {
			return Key{}, Mark{}, false, fmt.Errorf("the master key file %s is a broken link", path)
		}
		return key, mark, false, err
	}
	if err != nil {
		return Key{}, Mark{}, false, err
	}
	return key, mark, true, nil
}

// readKey reads and parses an existing key file. A missing file gives an
// error that matches fs.ErrNotExist. The Mark is set once the file is open
// (see LoadKeyFile), also with an error.
func readKey(path string) (Key, Mark, error) {
	b, info, err := readFile(path, maxKeyFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Key{}, Mark{}, err
	case errors.Is(err, errNotRegular):
		return Key{}, Mark{}, fmt.Errorf("the master key file %s is not a regular file", path)
	case errors.Is(err, errTooLarge):
		return Key{}, Mark{file: info}, fmt.Errorf("the master key file %s is larger than 4 KiB", path)
	case err != nil:
		return Key{}, Mark{}, fmt.Errorf("cannot read the master key file %s", path)
	}
	defer clear(b)
	mark := Mark{file: info}
	raw, ok := parseKey(b)
	if ok {
		defer clear(raw)
		mark.sum, mark.keyed = matchSum(raw), true
	}
	if mode := info.Mode(); mode.Perm()&0o006 != 0 {
		return Key{}, mark, fmt.Errorf("the master key file %s is open to other users (mode %04o); run chmod o-rwx on it", path, mode.Perm())
	}
	if !ok {
		return Key{}, mark, fmt.Errorf("the master key file %s must hold 32 bytes as base64 (44 characters) or hex (64 characters)", path)
	}
	if bytes.Count(raw, []byte{0}) == len(raw) {
		return Key{}, mark, fmt.Errorf("the master key file %s holds a key of all zeros", path)
	}
	key, err := newKey(raw)
	if err != nil {
		return Key{}, mark, err
	}
	return key, mark, nil
}

// IsKeyText reports whether text is itself a master key as a key file
// holds it (parseKey): a key pasted where its file's path belongs. No path
// a key file is likely to have is one: a 44-character one would have to
// end in = and decode to 32 bytes, and a 64-character one be all hex.
func IsKeyText(text string) bool {
	raw, ok := parseKey([]byte(text))
	clear(raw)
	return ok
}

// parseKey accepts exactly a 44-character standard base64 or 64-character
// hex encoding of 32 bytes, after an optional UTF-8 BOM and surrounding
// ASCII white space.
func parseKey(b []byte) ([]byte, bool) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	b = bytes.Trim(b, " \t\r\n\v\f")
	switch len(b) {
	case 44:
		for i, c := range b {
			isPad := c == '=' && i == 43
			if !isPad && !isBase64(c) {
				return nil, false
			}
		}
		raw := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
		n, err := base64.StdEncoding.Strict().Decode(raw, b)
		if err != nil || n != 32 {
			clear(raw)
			return nil, false
		}
		return raw[:32], true
	case 64:
		raw := make([]byte, 32)
		if _, err := hex.Decode(raw, b); err != nil {
			clear(raw)
			return nil, false
		}
		return raw, true
	}
	return nil, false
}

func isBase64(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/'
}

// createKey writes a new random key to path, which must not exist. The
// Mark's File is the new file's, taken while it is open.
func createKey(path string) (Key, Mark, error) {
	raw := make([]byte, 32)
	defer clear(raw)
	_, _ = rand.Read(raw) // never fails: crypto/rand crashes the program instead
	text := make([]byte, base64.StdEncoding.EncodedLen(len(raw))+1)
	defer clear(text)
	base64.StdEncoding.Encode(text, raw)
	text[len(text)-1] = '\n'
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if errors.Is(err, fs.ErrExist) {
		return Key{}, Mark{}, err
	}
	if err != nil {
		return Key{}, Mark{}, fmt.Errorf("cannot create the master key file %s", path)
	}
	fail := func() (Key, Mark, error) {
		_ = f.Close()
		_ = os.Remove(path) // created above with O_EXCL, so it is ours
		return Key{}, Mark{}, fmt.Errorf("cannot write the master key file %s", path)
	}
	// Exactly 0400 whatever the umask.
	if err := f.Chmod(0o400); err != nil {
		return fail()
	}
	if _, err := f.Write(text); err != nil {
		return fail()
	}
	if err := f.Sync(); err != nil {
		return fail()
	}
	info, err := f.Stat()
	if err != nil {
		return fail()
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return Key{}, Mark{}, fmt.Errorf("cannot write the master key file %s", path)
	}
	syncDir(filepath.Dir(path))
	key, err := newKey(raw)
	if err != nil {
		return Key{}, Mark{}, err
	}
	return key, Mark{file: info, sum: matchSum(raw), keyed: true}, nil
}

var (
	errNotRegular = errors.New("not a regular file")
	errTooLarge   = errors.New("file too large")
)

// readFile reads a regular file of at most limit bytes. It checks the path
// before opening (so a FIFO or device is never opened) and the open file
// after (in case one was swapped in between). The FileInfo is the open
// file's.
func readFile(path string, limit int64) ([]byte, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errNotRegular
	}
	return readOpen(path, limit)
}

// readOpen opens path without blocking and reads it only if the open file
// is a regular file of at most limit bytes. A file too large still gives
// its FileInfo.
func readOpen(path string, limit int64) ([]byte, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errNotRegular
	}
	if info.Size() > limit {
		return nil, info, errTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		clear(b)
		return nil, info, errTooLarge
	}
	return b, info, nil
}

// syncDir flushes a directory entry change. It is best effort: some file
// systems cannot sync a directory, and the change itself has happened.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
