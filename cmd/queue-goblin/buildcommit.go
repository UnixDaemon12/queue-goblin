package main

import "runtime/debug"

// commit is the source commit, set at build time with
// -ldflags "-X main.commit=..." by the image's and the installer's builds,
// which have no .git for the Go toolchain to stamp. "" or "unknown" when
// none was given.
var commit = ""

// readBuildInfo is debug.ReadBuildInfo, in a variable for tests.
var readBuildInfo = debug.ReadBuildInfo

// buildCommit is the commit this program was built from: the one given at
// build time when it is a lowercase hex id of 7 to 64 characters, else the
// toolchain's vcs.revision stamp, else "".
func buildCommit() string {
	if hexCommit(commit) {
		return commit
	}
	if info, ok := readBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && hexCommit(s.Value) {
				return s.Value
			}
		}
	}
	return ""
}

// hexCommit reports whether c is a lowercase hex commit id of 7 to 64
// characters.
func hexCommit(c string) bool {
	if len(c) < 7 || len(c) > 64 {
		return false
	}
	for _, r := range c {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
