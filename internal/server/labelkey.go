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
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return LabelKey{}, err
	}
	if err != nil {
		return LabelKey{}, fmt.Errorf("cannot read the metric label key %s", path)
	}
	if !before.Mode().IsRegular() {
		return LabelKey{}, fmt.Errorf("the metric label key %s is not a regular file; remove it and Queue Goblin makes a new one (metric IDs then change)", path)
	}
	if err := ownerOnly(path, before.Mode()); err != nil {
		return LabelKey{}, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return LabelKey{}, fmt.Errorf("cannot read the metric label key %s", path)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return LabelKey{}, fmt.Errorf("the metric label key %s changed while Queue Goblin read it", path)
	}
	if err := ownerOnly(path, info.Mode()); err != nil {
		return LabelKey{}, err
	}
	if info.Size() > maxLabelKeyFile {
		return LabelKey{}, fmt.Errorf("the metric label key %s is larger than 4 KiB", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLabelKeyFile+1))
	defer clear(b)
	if err != nil || len(b) > maxLabelKeyFile {
		return LabelKey{}, fmt.Errorf("cannot read the metric label key %s", path)
	}
	raw, ok := parseLabelKey(b)
	if !ok {
		return LabelKey{}, fmt.Errorf("the metric label key %s must hold 32 bytes as base64 (44 characters) or hex (64); remove it and Queue Goblin makes a new one (metric IDs then change)", path)
	}
	defer clear(raw)
	if bytes.Count(raw, []byte{0}) == len(raw) {
		return LabelKey{}, fmt.Errorf("the metric label key in %s is all zeros; remove it and Queue Goblin makes a new one", path)
	}
	return newLabelKey(raw), nil
}

// ownerOnly refuses a key file that group or other may read or write.
func ownerOnly(path string, mode fs.FileMode) error {
	if mode.Perm()&0o077 != 0 {
		return fmt.Errorf("the metric label key %s is open to other users (mode %04o); run chmod 600 on it", path, mode.Perm())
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
	raw := make([]byte, 32)
	defer clear(raw)
	_, _ = rand.Read(raw) // never fails: crypto/rand crashes the program instead
	text := make([]byte, base64.StdEncoding.EncodedLen(len(raw))+1)
	defer clear(text)
	base64.StdEncoding.Encode(text, raw)
	text[len(text)-1] = '\n'
	failed := fmt.Errorf("cannot write the metric label key %s", path)

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".metrics-labels-*.tmp")
	if err != nil {
		return LabelKey{}, failed
	}
	name := tmp.Name()
	defer os.Remove(name) // the link keeps the file; the temporary name goes
	if err := writeKeyFile(tmp, text); err != nil {
		return LabelKey{}, failed
	}
	switch err := linkFile(name, path); {
	case errors.Is(err, fs.ErrExist):
		return LabelKey{}, err
	case err != nil:
		// No hard links here (some network file systems): create the
		// file in place, still never replacing one.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return LabelKey{}, err
		}
		if err != nil {
			return LabelKey{}, failed
		}
		if err := writeKeyFile(f, text); err != nil {
			_ = os.Remove(path) // created above with O_EXCL, so it is ours
			return LabelKey{}, failed
		}
	}
	syncDir(dir)
	return newLabelKey(raw), nil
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
