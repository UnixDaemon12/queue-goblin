package server

import (
	"bytes"
	"crypto/rand"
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

// LabelKeyFile is the per-install key's file in the data directory.
const LabelKeyFile = "metrics-labels.key"

// maxLabelKeyFile is the largest key file read (4 KiB).
const maxLabelKeyFile = 4 << 10

// linkFile puts the new key file in place; a variable so tests can play a
// file system without hard links.
var linkFile = os.Link

// LoadLabelKey reads the key for minimal metric labels from
// <dataDir>/metrics-labels.key, creating it the first time.
//
// A new key is 32 random bytes, written as standard base64 and a newline to
// a temporary file with mode 0600, synced, then hard-linked into place, so
// the file appears whole or not at all and an existing one is never
// replaced. Where hard links do not work it is created in place with
// O_CREATE|O_EXCL instead. created says whether this call made it.
//
// An existing file must be a regular file (not a link) of at most 4 KiB that
// only its owner can read or write (no group or other bits), holding 32
// bytes as base64 (44 characters) or hex (64), with optional surrounding
// white space; an all-zero key is refused. Errors name the path but never
// hold key material.
func LoadLabelKey(dataDir string) (key LabelKey, created bool, err error) {
	path := filepath.Join(dataDir, LabelKeyFile)
	key, err = readLabelKey(path)
	switch {
	case err == nil:
		return key, false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return LabelKey{}, false, err
	}
	key, err = createLabelKey(path)
	if errors.Is(err, fs.ErrExist) {
		// Another Queue Goblin made it first: use that one.
		key, err = readLabelKey(path)
		return key, false, err
	}
	if err != nil {
		return LabelKey{}, false, err
	}
	return key, true, nil
}

// readLabelKey reads and checks an existing key file. A missing file gives
// an error that matches fs.ErrNotExist.
func readLabelKey(path string) (LabelKey, error) {
	raw, err := readKeyFile(path, labelKeyFile)
	if err != nil {
		return LabelKey{}, err
	}
	defer clear(raw)
	return newLabelKey(raw), nil
}

// keyFileText names a per-install key file in its messages: what it is,
// and what changes when a new one is made.
type keyFileText struct{ what, change, tmp string }

var (
	labelKeyFile = keyFileText{what: "the metric label key", change: "metric IDs then change", tmp: LabelKeyTempPattern}
	viewsKeyFile = keyFileText{what: "the suite views key", change: "paired tools then see new entity IDs", tmp: ViewsKeyTempPattern}
)

// readKeyFile reads and checks an existing per-install key file and
// returns its 32 bytes, which the caller clears. A missing file gives an
// error that matches fs.ErrNotExist.
func readKeyFile(path string, kf keyFileText) ([]byte, error) {
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s %s", kf.what, path)
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s %s is not a regular file; remove it and Queue Goblin makes a new one (%s)", kf.what, path, kf.change)
	}
	if err := ownerOnlyKey(path, before.Mode(), kf); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s %s", kf.what, path)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, fmt.Errorf("%s %s changed while Queue Goblin read it", kf.what, path)
	}
	if err := ownerOnlyKey(path, info.Mode(), kf); err != nil {
		return nil, err
	}
	if info.Size() > maxLabelKeyFile {
		return nil, fmt.Errorf("%s %s is larger than 4 KiB", kf.what, path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLabelKeyFile+1))
	defer clear(b)
	if err != nil || len(b) > maxLabelKeyFile {
		return nil, fmt.Errorf("cannot read %s %s", kf.what, path)
	}
	raw, ok := parseLabelKey(b)
	if !ok {
		return nil, fmt.Errorf("%s %s must hold 32 bytes as base64 (44 characters) or hex (64); remove it and Queue Goblin makes a new one (%s)", kf.what, path, kf.change)
	}
	if bytes.Count(raw, []byte{0}) == len(raw) {
		clear(raw)
		return nil, fmt.Errorf("%s in %s is all zeros; remove it and Queue Goblin makes a new one", kf.what, path)
	}
	return raw, nil
}

// ownerOnlyKey refuses a key file that group or other may read or write.
func ownerOnlyKey(path string, mode fs.FileMode, kf keyFileText) error {
	if mode.Perm()&0o077 != 0 {
		return fmt.Errorf("%s %s is open to other users (mode %04o); run chmod 600 on it", kf.what, path, mode.Perm())
	}
	return nil
}

// parseLabelKey accepts exactly a 44-character standard base64 or a
// 64-character hex encoding of 32 bytes, after surrounding ASCII white
// space is trimmed.
func parseLabelKey(b []byte) ([]byte, bool) {
	b = bytes.Trim(b, " \t\r\n\v\f")
	raw := make([]byte, 32)
	switch len(b) {
	case 44:
		out := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
		n, err := base64.StdEncoding.Strict().Decode(out, b)
		ok := err == nil && n == 32
		copy(raw, out[:min(n, 32)])
		clear(out)
		if ok {
			return raw, true
		}
	case 64:
		if _, err := hex.Decode(raw, b); err == nil {
			return raw, true
		}
	}
	clear(raw)
	return nil, false
}

// createLabelKey writes a new random key to path, which must not exist. It
// gives an error matching fs.ErrExist when path appeared meanwhile.
func createLabelKey(path string) (LabelKey, error) {
	raw, err := createKeyFile(path, labelKeyFile)
	if err != nil {
		return LabelKey{}, err
	}
	defer clear(raw)
	return newLabelKey(raw), nil
}

// createKeyFile writes a new random 32-byte key to path, which must not
// exist, and returns it (the caller clears it). It gives an error
// matching fs.ErrExist when path appeared meanwhile.
func createKeyFile(path string, kf keyFileText) ([]byte, error) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails: crypto/rand crashes the program instead
	text := make([]byte, base64.StdEncoding.EncodedLen(len(raw))+1)
	defer clear(text)
	base64.StdEncoding.Encode(text, raw)
	text[len(text)-1] = '\n'
	failed := fmt.Errorf("cannot write %s %s", kf.what, path)

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, kf.tmp)
	if err != nil {
		return nil, failed
	}
	name := tmp.Name()
	defer os.Remove(name) // the link keeps the file; the temporary name goes
	if err := writeKeyFile(tmp, text); err != nil {
		return nil, failed
	}
	switch err := linkFile(name, path); {
	case errors.Is(err, fs.ErrExist):
		return nil, err
	case err != nil:
		// No hard links here (some network file systems): create the
		// file in place, still never replacing one.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if err != nil {
			return nil, failed
		}
		if err := writeKeyFile(f, text); err != nil {
			_ = os.Remove(path) // created above with O_EXCL, so it is ours
			return nil, failed
		}
	}
	syncDir(dir)
	return raw, nil
}

// writeKeyFile makes f mode 0600 whatever the umask, writes text, syncs and
// closes it.
func writeKeyFile(f *os.File, text []byte) error {
	err := f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(text)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDir flushes a directory entry change. It is best effort: some file
// systems cannot sync a directory, and the change itself has happened.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// SuiteViewsKeyFile is the homelab/1 views' per-install secret's file in
// the data directory: the entity IDs paired tools key on, and the
// snapshot and cursor MACs, are derived from it (internal/suite/views).
const SuiteViewsKeyFile = "suite-views.key"

// LoadSuiteViewsKey reads <dataDir>/suite-views.key, creating it the first
// time, with the same rules as the metric label key (LoadLabelKey): a
// regular owner-only file of 32 bytes, made whole or not at all. The
// caller clears the bytes. A key file that does not load stops the views,
// never pairing: they are then not offered.
func LoadSuiteViewsKey(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, SuiteViewsKeyFile)
	raw, err := readKeyFile(path, viewsKeyFile)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return raw, err
	}
	raw, err = createKeyFile(path, viewsKeyFile)
	if errors.Is(err, fs.ErrExist) {
		return readKeyFile(path, viewsKeyFile)
	}
	return raw, err
}

// The key files' temporary files (os.CreateTemp patterns), beside the key
// in the data directory. One left by a stop mid-write is removed at the
// next start (cmd/queue-goblin staletemp.go).
const (
	LabelKeyTempPattern = ".metrics-labels-*.tmp"
	ViewsKeyTempPattern = ".suite-views-*.tmp"
)
