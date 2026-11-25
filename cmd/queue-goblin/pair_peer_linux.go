//go:build linux

package main

import (
	"net"
	"syscall"
)

// platformPeer is the admin socket's peer check on Linux: SO_PEERCRED,
// the user of the process that connected, as the kernel saw it.
var platformPeer peerFunc = peerUID

func peerUID(c *net.UnixConn) (int, bool) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, false
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil || cred == nil {
		return -1, false
	}
	return int(cred.Uid), true
}
