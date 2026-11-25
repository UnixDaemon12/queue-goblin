//go:build unix

package main

import (
	"os"
	"syscall"
)

// ownPrivateDir reports a directory, not a link, that Queue Goblin's user owns
// and nobody else may enter: mode 0700 exactly.
func ownPrivateDir(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
