//go:build !unix

package main

import "io/fs"

// fileOwner is unknown off Unix, so queue-goblin setup-code refuses there.
func fileOwner(fs.FileInfo) (int, bool) { return 0, false }
