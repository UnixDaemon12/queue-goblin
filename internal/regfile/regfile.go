// Package regfile opens the files Queue Goblin reads by path (a CA file, the
// journal, the storage samples) without ever waiting on them. An open of a
// named pipe for reading waits for a writer, so a pipe where Queue Goblin expects
// a file would hang it; a pipe opened for appending takes writes until its
// buffer is full and then holds the writer for good. A look at the path
// comes first, so a pipe, device, socket or directory is refused without
// being opened. The open itself never waits (O_NONBLOCK), and the open file
// is judged again, so one swapped in after the look is refused too: only a
// regular file within its size limit is returned. Links are followed.
package regfile

import (
	"errors"
	"io"
	"os"
	"syscall"
)

var (
	// ErrNotRegular is a pipe, device, directory or socket.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooLarge is a file over its size limit.
	ErrTooLarge = errors.New("too large")
)

// Open opens path for reading. It returns the file only when it is a
// regular file of at most limit bytes when opened, and ErrNotRegular or
// ErrTooLarge otherwise. A missing file gives an error that matches
// fs.ErrNotExist. A caller that reads the file must still stop after limit
// bytes, since a file can grow after the check; Read does.
func Open(path string, limit int64) (*os.File, error) {
	return open(path, os.O_RDONLY, 0, limit)
}

// OpenAppend opens path for appending (and reading), creating it with perm
// when missing. It returns the file only when it is a regular file, and
// ErrNotRegular otherwise.
func OpenAppend(path string, perm os.FileMode) (*os.File, error) {
	return open(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, perm, -1)
}

// afterLook, when set by a test, runs between the look at the path and the
// open.
var afterLook func(path string)

// open opens path with flag, never waiting on it, and returns it only when
// it is a regular file of at most limit bytes (no limit when negative).
func open(path string, flag int, perm os.FileMode, limit int64) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return nil, ErrNotRegular // never opened: opening a device can do things
	}
	if afterLook != nil {
		afterLook(path)
	}
	f, err := os.OpenFile(path, flag|syscall.O_NONBLOCK|syscall.O_CLOEXEC, perm)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case !info.Mode().IsRegular():
		err = ErrNotRegular
	case limit >= 0 && info.Size() > limit:
		err = ErrTooLarge
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// afterOpen, when set by a test, runs between the checks and the read.
var afterOpen func(path string)

// Read reads a regular file of at most limit bytes, as Open judges it. A
// file that grew past limit after the check is refused with ErrTooLarge.
func Read(path string, limit int64) ([]byte, error) {
	f, err := Open(path, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if afterOpen != nil {
		afterOpen(path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		clear(b)
		return nil, ErrTooLarge
	}
	return b, nil
}
