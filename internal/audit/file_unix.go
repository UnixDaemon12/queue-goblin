//go:build unix

package audit

import (
	"io/fs"
	"os"
	"syscall"
)

// noFollow makes an open refuse a link in the last part of the path.
const noFollow = syscall.O_NOFOLLOW

// othersMayWrite reports whether group or other may write a file of this
// mode: its records could have been changed by someone else.
func othersMayWrite(m fs.FileMode) bool { return m.Perm()&0o022 != 0 }

// narrow makes an open log file 0600 when others may read it.
func narrow(f *os.File, info fs.FileInfo) error {
	if info.Mode().Perm() == 0o600 {
		return nil
	}
	if err := f.Chmod(0o600); err != nil {
		return errNarrow
	}
	return nil
}
