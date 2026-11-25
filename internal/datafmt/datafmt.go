// Package datafmt keeps the data format marker, <data>/FORMAT: one line
// with the number of the newest data format the data directory holds. A
// release reads its own format and every older one. Data a newer release
// wrote may not read back correctly, so Queue Goblin refuses to start on it
// instead of guessing, and says how to go back.
//
// Format 1 is the first. Data from before the marker existed is format 1,
// so a missing marker is written as the current format. A release that
// changes the format raises Current and, before the marker is rewritten,
// moves older data forward; until then there is nothing to move.
package datafmt

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/UnixDaemon12/queue-goblin/internal/regfile"
)

// Current is the data format this release writes.
const Current = 1

// FileName is the marker's name in the data directory.
const FileName = "FORMAT"

// ErrNewer is data written by a newer release.
var ErrNewer = errors.New("data from a newer release")

// maxLen bounds the marker: "123456789\n" is the longest one read.
const maxLen = 10

// Check reads dir's marker. It returns nil for the current format,
// writing the marker when it is missing; an error wrapping ErrNewer for a
// newer format; and an error for a marker it cannot read or does not
// understand, which it never rewrites (fail closed).
func Check(dir string) error {
	path := filepath.Join(dir, FileName)
	b, err := regfile.Read(path, maxLen+1)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return write(dir)
	case err != nil:
		return fmt.Errorf("cannot read the data format marker %s (%v); it must be a file holding one number", path, err)
	}
	n, ok := parse(b)
	if !ok {
		return fmt.Errorf("the data format marker %s does not hold one number; Queue Goblin does not start on data it cannot place. Put back the data from before the change, or restore a snapshot (docs/install.md)", path)
	}
	if n > Current {
		return fmt.Errorf("%w: the data in %s was written by a newer Queue Goblin (data format %d; this release reads format %d or older). Run that newer release again, or put back the data from before the upgrade (Linux service: sudo ./install.sh --restore <time>; docs/install.md)", ErrNewer, dir, n, Current)
	}
	if n < Current {
		return write(dir)
	}
	return nil
}

// Refuse is Check for a command that adds to the data directory without
// serving it (passwd): it refuses a newer marker, or one it cannot read,
// as Check does, but never writes one, and a directory without a marker
// (or not there yet) passes.
func Refuse(dir string) error {
	path := filepath.Join(dir, FileName)
	b, err := regfile.Read(path, maxLen+1)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("cannot read the data format marker %s (%v); it must be a file holding one number", path, err)
	}
	n, ok := parse(b)
	if !ok {
		return fmt.Errorf("the data format marker %s does not hold one number; Queue Goblin does not change data it cannot place. Put back the data from before the change, or restore a snapshot (docs/install.md)", path)
	}
	if n > Current {
		return fmt.Errorf("%w: the data in %s was written by a newer Queue Goblin (data format %d; this release reads format %d or older). Use that newer release's queue-goblin, or put back the data from before the upgrade (Linux service: sudo ./install.sh --restore <time>; docs/install.md)", ErrNewer, dir, n, Current)
	}
	return nil
}

// parse reads "N\n" or "N", N from 1 to 999999999 without a leading 0.
func parse(b []byte) (int, bool) {
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	if len(b) == 0 || len(b) > 9 || b[0] == '0' {
		return 0, false
	}
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(string(b))
	return n, err == nil
}

// TempPattern names write's temporary file in the data directory (an
// os.CreateTemp pattern). One left by a stop mid-write is removed at the
// next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".FORMAT-*"

// write puts the current format in place atomically: a new file, 0600,
// synced, then renamed over the old name, then the directory synced.
func write(dir string) error {
	f, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return fmt.Errorf("cannot write the data format marker in %s: %v", dir, err)
	}
	tmp := f.Name()
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write the data format marker in %s: %v", dir, err)
	}
	if err := f.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprintf(f, "%d\n", Current); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write the data format marker in %s: %v", dir, err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, FileName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write the data format marker in %s: %v", dir, err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
