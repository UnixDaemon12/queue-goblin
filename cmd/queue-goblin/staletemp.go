package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
	"github.com/UnixDaemon12/queue-goblin/internal/datafmt"
	"github.com/UnixDaemon12/queue-goblin/internal/digest"
	"github.com/UnixDaemon12/queue-goblin/internal/forecast"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/store"
	"github.com/UnixDaemon12/queue-goblin/internal/vault"
)

// staleTempPatterns are the temporary files Queue Goblin writes straight
// into the data directory and renames into place (findings F4, H15/H22):
// the format marker, the journal, the sealed settings, the admin password
// hash, the pairing records, the snoozes, the digest state, the forecast
// samples and the two key files. A stop in between (SIGKILL, power loss)
// leaves one behind; nothing ever reads it. Each package exports its
// pattern; a new writer adds its own here.
var staleTempPatterns = []string{
	datafmt.TempPattern, journal.TempPattern, vault.TempPattern, auth.TempPattern, store.TempPattern,
	snooze.TempPattern, digest.TempPattern, forecast.TempPattern, server.LabelKeyTempPattern, server.ViewsKeyTempPattern,
}

// staleTempMinAge: a temporary file changed more recently than this is
// left alone. Nothing locks the data directory, so a second start on it
// (an overlapping restart) must never remove a running Queue Goblin's
// write in flight; a write takes milliseconds, so a file this old is
// left over. A file a crash left younger than this goes at a later start.
const staleTempMinAge = time.Minute

// staleTemp reports whether name is one of staleTempPatterns as
// os.CreateTemp makes it: the part before the *, then the random part,
// which is digits only, then the part after the * (".tmp" or nothing).
func staleTemp(name string) bool {
	for _, p := range staleTempPatterns {
		prefix, suffix, _ := strings.Cut(p, "*")
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if rest, ok = strings.CutSuffix(rest, suffix); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// removeStaleTemps removes, from dir only (never a folder below it), the
// regular files staleTemp names that are at least staleTempMinAge old:
// never a newer one, a symlink (nor what it points to),
// a folder or any other file. It logs one line with the count when it
// removed any, and one when it could not read dir or remove a file; a
// failure never stops the start, since a stale file is only clutter.
func removeStaleTemps(dir string, logf func(level, format string, args ...any)) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		logf("warn", "could not look for unfinished temporary files in the data directory: %v", err)
		return 0
	}
	removed, failed := 0, 0
	cutoff := time.Now().Add(-staleTempMinAge)
	for _, e := range entries {
		// e.Type() is the entry's own type (lstat), so a symlink is a
		// symlink here, never what it points to.
		if !e.Type().IsRegular() || !staleTemp(e.Name()) {
			continue
		}
		if info, err := e.Info(); err != nil || info.ModTime().After(cutoff) {
			continue // gone already, or maybe another start's write in flight
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			failed++
			continue
		}
		removed++
	}
	if removed > 0 {
		logf("info", "removed %d unfinished temporary file(s) an earlier stop left in the data directory", removed)
	}
	if failed > 0 {
		logf("warn", "could not remove %d unfinished temporary file(s) in the data directory; they are only clutter", failed)
	}
	return removed
}
