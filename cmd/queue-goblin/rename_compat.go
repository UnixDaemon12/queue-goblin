package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Compatibility with the names from before the rename to Queue Goblin
// (1.0). Every GLUARR_X setting still works as QUEUE_GOBLIN_X until 1.2,
// and a host that only has the old default data directory keeps using it.
// Planned for removal in 1.2.

const (
	envPrefix    = "QUEUE_GOBLIN_"
	oldEnvPrefix = "GLUARR_"
)

// environ gives the process environment's NAME=value pairs (only the
// names are used, with getenv for the values).
var environ = os.Environ

// renameEnv is getenv where QUEUE_GOBLIN_X, unset or empty, falls back to
// GLUARR_X. Every other name is asked as it is.
func renameEnv(getenv func(string) string) func(string) string {
	return func(name string) string {
		v := getenv(name)
		rest, ok := strings.CutPrefix(name, envPrefix)
		if v != "" || !ok {
			return v
		}
		return getenv(oldEnvPrefix + rest)
	}
}

// securityOptIns are the settings that widen access or turn a guard off.
// One set empty under its QUEUE_GOBLIN_ name, to turn it off, is never
// turned back on by a stale GLUARR_ name: renameCheck refuses the pair.
var securityOptIns = map[string]bool{
	"ALLOW_HTTP": true, "TRUSTED_PROXIES": true, "UI_LOCKDOWN": true,
	"ACTIONS": true, "ACTIONS_PRERELEASE": true, "READ_TOKEN_SCOPE": true, "METRICS_LABELS": true,
}

// renameCheck looks at the GLUARR_* names the environment sets (non-empty,
// by getenv). One whose QUEUE_GOBLIN_* name holds another value stops the
// start, naming both and neither value: which one counts would be a
// guess. So does a security opt-in whose QUEUE_GOBLIN_* name is present in
// names but empty. It returns the old names a start relies on: set, with
// the new name unset or empty.
func renameCheck(getenv func(string) string, names []string) ([]string, error) {
	var relied, conflicts []string
	seen := map[string]bool{}
	present := map[string]bool{}
	for _, kv := range names {
		name, _, _ := strings.Cut(kv, "=")
		present[name] = true
	}
	for _, kv := range names {
		name, _, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(name, oldEnvPrefix)
		if !ok || rest == "" || seen[name] {
			continue
		}
		seen[name] = true
		old := getenv(name)
		if old == "" {
			continue
		}
		switch v := getenv(envPrefix + rest); {
		case v == "" && securityOptIns[rest] && present[envPrefix+rest]:
			conflicts = append(conflicts, envPrefix+rest+" (empty) and "+name)
		case v == "":
			relied = append(relied, name)
		case v != old:
			conflicts = append(conflicts, envPrefix+rest+" and "+name)
		}
	}
	slices.Sort(relied)
	slices.Sort(conflicts)
	if len(conflicts) > 0 {
		return nil, fmt.Errorf("%s are both set, to different values. Keep only the QUEUE_GOBLIN_ name (remove the other): GLUARR_ is the name from before the rename to Queue Goblin", strings.Join(conflicts, ", "))
	}
	return relied, nil
}

// startEnv is the getenv every command runs with, from the process's
// getenv and its environment's names: renameCheck first, then GLUARR_X
// for an unset QUEUE_GOBLIN_X (renameEnv), then the container image's
// defaults (image_defaults.go), so a setting under either name wins over
// them. It also gives the old names the start relies on.
func startEnv(getenv func(string) string, names []string) (func(string) string, []string, error) {
	relied, err := renameCheck(getenv, names)
	if err != nil {
		return nil, nil, err
	}
	g, err := imageEnv(renameEnv(getenv))
	if err != nil {
		return nil, nil, err
	}
	return g, relied, nil
}

// renameNotice is the one line a start that relies on old names logs, or
// "" for none.
func renameNotice(relied []string) string {
	if len(relied) == 0 {
		return ""
	}
	pairs := make([]string, len(relied))
	for i, name := range relied {
		pairs[i] = name + " to " + envPrefix + strings.TrimPrefix(name, oldEnvPrefix)
	}
	return "settings named GLUARR_* work until 1.2; rename " + strings.Join(pairs, ", ")
}

// renameNames gives environment names (NAME or NAME=value) with each
// GLUARR_X as QUEUE_GOBLIN_X, values dropped, for code that lists the
// names the environment sets.
func renameNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, kv := range names {
		name, _, _ := strings.Cut(kv, "=")
		if rest, ok := strings.CutPrefix(name, oldEnvPrefix); ok && rest != "" {
			name = envPrefix + rest
		}
		out = append(out, name)
	}
	return out
}

// dataDirFor is the data directory: QUEUE_GOBLIN_DATA_DIR, or
// <user config>/queue-goblin. When neither that nor the variable is there
// but the old default <user config>/gluarr is a folder, it is the old one,
// with a notice to move it.
func dataDirFor(getenv func(string) string) (dir, notice string, err error) {
	if d := getenv("QUEUE_GOBLIN_DATA_DIR"); d != "" {
		return filepath.Clean(d), "", nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", "", errors.New("set QUEUE_GOBLIN_DATA_DIR: no user config directory")
	}
	dir = filepath.Join(base, "queue-goblin")
	old := filepath.Join(base, "gluarr")
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if fi, err := os.Lstat(old); err == nil && fi.IsDir() {
			return old, fmt.Sprintf("using the data directory from before the rename, %s; move it to %s (or set QUEUE_GOBLIN_DATA_DIR) before 1.2", old, dir), nil
		}
	}
	return dir, "", nil
}
