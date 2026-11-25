//go:build !unix

package main

// ownPrivateDir is false where Queue Goblin cannot tell a directory's owner: the
// admin socket stays off.
func ownPrivateDir(string) bool { return false }
