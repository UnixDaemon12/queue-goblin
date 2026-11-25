//go:build unix

package server

import "syscall"

// noFollow makes an open refuse a link in the last part of the path.
const noFollow = syscall.O_NOFOLLOW
