//go:build !linux

package main

// platformPeer is nil off Linux: the standard library has no
// peer-credential call there, so the admin socket stays off rather than
// take a connection it cannot judge (pairing spec 7).
var platformPeer peerFunc
