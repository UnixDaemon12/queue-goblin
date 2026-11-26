// Package auth holds Queue Goblin's sign-in pieces: the admin password hash, the
// one-time setup token, browser sessions with CSRF tokens, and sign-in
// throttling. Standard library only.
//
// Choices (documented defaults):
//   - PBKDF2-HMAC-SHA256, 600,000 iterations, 16-byte salt, 32-byte key
//     (OWASP's figure for PBKDF2-SHA256);
//   - session and CSRF tokens are 32 random bytes; only a SHA-256 of the
//     session token is kept in memory, so a memory dump of the store cannot
//     be replayed as a cookie;
//   - sessions live in memory: a restart signs everyone out.
package auth

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Iterations is the PBKDF2 work factor for new hashes.
const Iterations = 600_000

// MinPasswordLen is the shortest accepted admin password (in characters).
const MinPasswordLen = 12

// MaxPasswordLen bounds hashing work for a single attempt (in bytes).
const MaxPasswordLen = 1024

// Hash is a stored password hash. It prints as "auth.Hash", for every fmt
// verb and in log/slog (String, GoString, Format, LogValue); the derived
// key sits behind a pointer to text, which fmt prints as an address even
// where it prints the fields instead of calling Format. encoding/json, and
// so log/slog's JSON handler, gives "auth.Hash" too; only admin.json holds
// the parts (hashJSON).
type Hash struct {
	Alg        string
	Iterations int
	Salt       string
	Key        *string
}

// hashJSON is admin.json's form of a Hash, made only to write the file
// and to read it back.
type hashJSON struct {
	Alg        string `json:"alg"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Key        string `json:"key"`
}

// Equal reports whether h and o are the same stored hash (== would compare
// the key's pointers).
func (h Hash) Equal(o Hash) bool {
	return h.Alg == o.Alg && h.Iterations == o.Iterations && h.Salt == o.Salt &&
		(h.Key == nil) == (o.Key == nil) && (h.Key == nil || *h.Key == *o.Key)
}

// MarshalJSON gives the JSON string "auth.Hash".
func (h Hash) MarshalJSON() ([]byte, error) { return []byte(`"` + h.String() + `"`), nil }

// file gives admin.json's bytes for h.
func (h Hash) file() ([]byte, error) {
	f := hashJSON{Alg: h.Alg, Iterations: h.Iterations, Salt: h.Salt}
	if h.Key != nil {
		f.Key = *h.Key
	}
	return json.MarshalIndent(f, "", "  ")
}

// String gives "auth.Hash".
func (Hash) String() string { return "auth.Hash" }

// GoString gives the same as String.
func (h Hash) GoString() string { return h.String() }

// Format gives the same as String for every verb and flag.
func (h Hash) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, h.String()) }

// LogValue gives the same as String in log/slog.
func (h Hash) LogValue() slog.Value { return slog.StringValue(h.String()) }

// ErrWeak is returned for passwords that are too short or too long.
var ErrWeak = fmt.Errorf("the password must be %d to %d characters", MinPasswordLen, MaxPasswordLen)

// CheckStrength enforces only length: long passphrases beat composition rules.
func CheckStrength(pw string) error {
	if utf8.RuneCountInString(pw) < MinPasswordLen || len(pw) > MaxPasswordLen {
		return ErrWeak
	}
	return nil
}

// NewHash hashes pw with a fresh salt.
func NewHash(pw string) (Hash, error) {
	if err := CheckStrength(pw); err != nil {
		return Hash{}, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return Hash{}, err
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, Iterations, 32)
	if err != nil {
		return Hash{}, err
	}
	k := base64.RawStdEncoding.EncodeToString(key)
	return Hash{Alg: "pbkdf2-sha256", Iterations: Iterations,
		Salt: base64.RawStdEncoding.EncodeToString(salt), Key: &k}, nil
}

// parts checks a stored hash and decodes it: an algorithm this version
// knows, 100,000 to 10,000,000 iterations (no downgrade, bounded work), a
// salt of at least 16 bytes and a 32-byte key.
func (h Hash) parts() (salt, key []byte, ok bool) {
	if h.Alg != "pbkdf2-sha256" || h.Iterations < 100_000 || h.Iterations > 10_000_000 || h.Key == nil {
		return nil, nil, false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(h.Salt)
	key, err2 := base64.RawStdEncoding.DecodeString(*h.Key)
	if err1 != nil || err2 != nil || len(salt) < 16 || len(key) != 32 {
		return nil, nil, false
	}
	return salt, key, true
}

// Verify reports whether pw matches, in constant time for the comparison.
func (h Hash) Verify(pw string) bool {
	salt, want, ok := h.parts()
	if !ok || len(pw) > MaxPasswordLen {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, h.Iterations, 32)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

const hashFile = "admin.json"

// afterStat, set by tests only, runs in LoadHash between its look at the
// file and the open, where a `queue-goblin passwd` rename can land.
var afterStat func()

// HashPath is the admin hash file in dir.
func HashPath(dir string) string { return filepath.Join(dir, hashFile) }

// LoadHash reads the admin hash from dir. ok is false only when nothing at
// all is at that path: a password file that exists in any form but does not
// load (damaged, unreadable, not a regular file, a link to nowhere) is an
// error, never "no password yet". The file is strict JSON: one object of
// known fields, nothing after it, holding a hash this version can check.
// Errors hold no file contents.
//
// `queue-goblin passwd` replaces the file with a rename. One that lands between
// the look at the file and its open is read again, once; a file that
// changes during that read too is still an error.
func LoadHash(dir string) (h Hash, ok bool, err error) {
	h, ok, err = loadHashOnce(dir)
	if errors.Is(err, errHashChanged) {
		h, ok, err = loadHashOnce(dir)
	}
	return h, ok, err
}

var errHashChanged = errors.New("the admin password file changed while it was read")

func loadHashOnce(dir string) (h Hash, ok bool, err error) {
	path := HashPath(dir)
	unreadable := errors.New("cannot read the admin password file")
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return Hash{}, false, nil
	} else if err != nil {
		return Hash{}, false, unreadable
	}
	before, err := os.Stat(path)
	if err != nil {
		return Hash{}, false, unreadable
	}
	if !before.Mode().IsRegular() {
		return Hash{}, false, errors.New("the admin password file is not a regular file")
	}
	if afterStat != nil {
		afterStat()
	}
	// O_NONBLOCK: a named pipe put there after the check must not make the
	// open wait for a writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Hash{}, false, unreadable
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return Hash{}, false, errHashChanged
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return Hash{}, false, errors.New("cannot read the admin password file")
	}
	if len(b) > 4096 {
		return Hash{}, false, errors.New("the admin password file is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var hj hashJSON
	if err := dec.Decode(&hj); err != nil || hj.Alg == "" {
		return Hash{}, false, errors.New("the admin password file is not valid")
	}
	h = Hash{Alg: hj.Alg, Iterations: hj.Iterations, Salt: hj.Salt, Key: &hj.Key}
	if _, err := dec.Token(); err != io.EOF {
		return Hash{}, false, errors.New("the admin password file is not valid")
	}
	if _, _, usable := h.parts(); !usable {
		return Hash{}, false, errors.New("the admin password file holds a hash this version cannot check")
	}
	return h, true, nil
}

// SaveHash writes the hash to dir atomically with mode 0600: a temporary file
// in the same directory, fsync, rename, then fsync of the directory. It
// replaces whatever file is there, damaged or not (`queue-goblin passwd` repairs
// with it); a directory in the way is refused with what to do.
func SaveHash(dir string, h Hash) error {
	p, err := PrepareHash(dir, h)
	if err != nil {
		return err
	}
	defer p.Discard()
	return p.Replace()
}

// PreparedHash is a new password file, written and flushed under a
// temporary name next to the real one, waiting to replace it.
type PreparedHash struct {
	dir, tmp string
}

// PrepareHash does the slow part of SaveHash ahead of time (write and
// fsync), so a caller can check the file on disk and replace it straight
// after the check. Discard it when done, used or not.
func PrepareHash(dir string, h Hash) (*PreparedHash, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.New("cannot create the data directory")
	}
	b, err := h.file()
	if err != nil {
		return nil, err
	}
	path := HashPath(dir)
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory, not a file; remove it, then set the password again", path)
	}
	tmp, err := writeTemp(dir, b)
	if err != nil {
		return nil, err
	}
	return &PreparedHash{dir: dir, tmp: tmp}, nil
}

// Replace renames the prepared file over the password file, then flushes
// the directory. It works once.
func (p *PreparedHash) Replace() error {
	if p.tmp == "" {
		return errors.New("the new password file is already used or discarded")
	}
	if err := os.Rename(p.tmp, HashPath(p.dir)); err != nil {
		return errors.New("cannot replace the file")
	}
	p.tmp = ""
	syncDir(p.dir)
	return nil
}

// Discard removes the prepared file unless Replace used it.
func (p *PreparedHash) Discard() {
	if p.tmp != "" {
		_ = os.Remove(p.tmp)
		p.tmp = ""
	}
}

// ErrHashExists is CreateHash finding something already at the password
// file's path.
var ErrHashExists = errors.New("an admin password file already exists")

// linkFile puts a new password file in place; tests replace it to take the
// path for file systems without hard links.
var linkFile = os.Link

// CreateHash writes the hash to dir only if nothing is at the password
// file's path yet: first-run setup uses it, so a password set meanwhile with
// `queue-goblin passwd` (or any file there, even a damaged one) is never replaced.
// The file is written and flushed under a temporary name and then
// hard-linked into place, which fails instead of replacing anything that
// appeared in between. Where the file system has no hard links, it is
// created in place with O_EXCL, which never replaces anything either.
func CreateHash(dir string, h Hash) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New("cannot create the data directory")
	}
	b, err := h.file()
	if err != nil {
		return err
	}
	path := HashPath(dir)
	tmp, err := writeTemp(dir, b)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }() // the link keeps the file
	switch err := linkFile(tmp, path); {
	case errors.Is(err, fs.ErrExist):
		return ErrHashExists
	case err != nil:
		if err := createExclusive(path, b); err != nil {
			return err
		}
	}
	syncDir(dir)
	return nil
}

// createExclusive creates path with data and mode 0600, and gives
// ErrHashExists when anything is already there.
func createExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return ErrHashExists
	}
	if err != nil {
		return errors.New("cannot create the admin password file")
	}
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path) // created above with O_EXCL, so it is ours
		return errors.New("cannot write the admin password file")
	}
	return nil
}

// WriteFileAtomic replaces path with data, readable only by the owner.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := writeTemp(dir, data)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return errors.New("cannot replace the file")
	}
	syncDir(dir)
	return nil
}

// writeTemp writes data to a new temporary file in dir with mode 0600,
// flushed and closed, and returns its name.
func writeTemp(dir string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return "", errors.New("cannot create a temporary file in the data directory")
	}
	tmp := f.Name()
	cleanup := func() { _ = os.Remove(tmp) }
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		cleanup()
		return "", errors.New("cannot restrict the temporary file's permissions")
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		cleanup()
		return "", errors.New("cannot write the temporary file")
	}
	if err := f.Sync(); err != nil {
		f.Close()
		cleanup()
		return "", errors.New("cannot flush the temporary file")
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", errors.New("cannot close the temporary file")
	}
	return tmp, nil
}

// syncDir flushes a directory entry change, best effort: some file systems
// cannot sync a directory, and the change itself has happened.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// Token returns n random bytes, URL-safe base64 encoded.
func Token(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + redact.Error(err)) // no safe way to continue
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Equal compares two secrets in constant time.
func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return base64.RawStdEncoding.EncodeToString(sum[:])
}

// TempPattern names writeTemp's temporary file (an os.CreateTemp pattern),
// beside the file it replaces in the data directory. One left by a stop
// mid-write is removed at the next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".tmp-*"
