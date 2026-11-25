//go:build !unix

package main

import "io/fs"

// fileGroup is unknown off Unix.
func fileGroup(fs.FileInfo) (int, bool) { return 0, false }
