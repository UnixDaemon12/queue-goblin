//go:build !unix

package audit

import (
	"io/fs"
	"os"
)

// noFollow is not available off Unix; the look at the path (Lstat) and
// the open file's own check still refuse a link.
const noFollow = 0

// othersMayWrite is false off Unix, where the mode bits do not say who
// may write a file.
func othersMayWrite(fs.FileMode) bool { return false }

// narrow does nothing off Unix, where the mode bits do not say who may
// read a file.
func narrow(*os.File, fs.FileInfo) error { return nil }
