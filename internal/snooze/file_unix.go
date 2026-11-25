//go:build unix

package snooze

import (
	"io/fs"
	"syscall"
)

// noFollow makes an open refuse a link in the last part of the path.
const noFollow = syscall.O_NOFOLLOW

// othersMayWrite reports whether group or other may write a file of this
// mode: such a file could hide problems, so it is not trusted.
func othersMayWrite(m fs.FileMode) bool { return m.Perm()&0o022 != 0 }
