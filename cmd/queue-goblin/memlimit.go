package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
)

// A soft memory limit from the container's or service's cgroup.
//
// Go 1.27's runtime reads GOMEMLIMIT and nothing else for its memory limit:
// with GOMEMLIMIT unset the limit is math.MaxInt64, none at all, even in a
// cgroup with a hard memory limit (the runtime reads cgroups only for the
// CPU quota behind GOMAXPROCS). So in a container started without
// GOMEMLIMIT the garbage collector does not see the wall coming, and the
// kernel's OOM killer ends the process instead. When GOMEMLIMIT is unset,
// serve sets the limit to memLimitPercent of the tightest cgroup memory
// limit above it. An explicit GOMEMLIMIT always wins, "off" included.
//
// memLimitPercent: the soft limit covers only memory the Go runtime manages,
// and the cgroup also counts the mapped binary, thread stacks outside Go,
// kernel memory for sockets and files, and page cache. Queue Goblin is pure
// Go with no cgo, so that outside share is small; the Go GC guide suggests
// leaving 5-10% of headroom. 90% with at least memLimitMinHeadroom keeps the
// GC working before the hard limit, without a smaller cap making it run far
// more often than needed. The shipped service unit and compose files set
// GOMEMLIMIT themselves, so this default is for containers and units that
// do not.
const (
	memLimitPercent     = 90
	memLimitMinHeadroom = 16 << 20 // bytes left below the cgroup limit, at least
	memLimitMinimum     = 16 << 20 // a smaller soft limit would keep the GC running
	// memLimitCeiling: a cgroup value above it is never a real limit
	// (cgroup v1 writes LONG_MAX rounded down to a page for "none").
	memLimitCeiling = int64(1) << 62
	// memLimitMaxDepth bounds the walk up the cgroup tree.
	memLimitMaxDepth = 64
	// cgroupFileMax bounds what is read from one cgroup or proc file.
	cgroupFileMax = 64 << 10
)

// cgroupValue is what a cgroup memory limit file says.
type cgroupValue int

const (
	cgroupBad     cgroupValue = iota // not a usable limit: garbage, zero, negative
	cgroupNoLimit                    // "max", or v1's sentinel: no limit at this level
	cgroupLimit                      // a limit, in bytes
)

func (v cgroupValue) String() string {
	return [...]string{"bad", "no limit", "limit"}[v]
}

// parseCgroupMemoryLimit reads memory.max (v2) or memory.limit_in_bytes
// (v1): a decimal number of bytes or "max", with surrounding white space.
func parseCgroupMemoryLimit(b []byte) (int64, cgroupValue) {
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return 0, cgroupNoLimit
	}
	// Deliberate defence in depth: ParseUint already refuses a sign, hex
	// and underscores, but this states the format and keeps it if the
	// parse below ever changes.
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, cgroupBad
	}
	n, err := strconv.ParseUint(s, 10, 64)
	switch {
	case err != nil || n == 0:
		return 0, cgroupBad
	case n > uint64(memLimitCeiling):
		return 0, cgroupNoLimit
	}
	return int64(n), cgroupLimit
}

// memoryLimitDecision is what serve does about the memory limit: limit is
// the soft limit to set, 0 to leave the runtime's; msg says why, naming no
// path beyond a cgroup file's name.
type memoryLimitDecision struct {
	limit int64
	msg   string
}

// readSmall reads at most cgroupFileMax bytes of name.
func readSmall(fsys fs.FS, name string) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, cgroupFileMax))
}

// cgroupLevels is one cgroup hierarchy to look in: the directories, under
// fsys's root, whose limit file bounds this process, tightest first, and
// that file's name (memory.max for v2, memory.limit_in_bytes for v1).
type cgroupLevels struct {
	dirs []string
	file string
}

// cgroupHierarchies are the hierarchies to look in, in order: v2's unified
// one, then v1's memory controller (a hybrid host has both, with the memory
// controller on v1). Each lists the process's own cgroup and every ancestor
// up to the mount. Inside a container the path in /proc/self/cgroup may be
// the host's, which does not exist under the container's mount; the walk
// then reaches the mount's root, which is the container's own cgroup.
// Without /proc/self/cgroup only the unified mount's root is tried.
func cgroupHierarchies(fsys fs.FS) []cgroupLevels {
	v2, v1 := "", ""
	haveV2, haveV1 := false, false
	if b, err := readSmall(fsys, "proc/self/cgroup"); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			parts := strings.SplitN(sc.Text(), ":", 3)
			if len(parts) != 3 {
				continue
			}
			if parts[0] == "0" && parts[1] == "" {
				v2, haveV2 = parts[2], true
				continue
			}
			for _, c := range strings.Split(parts[1], ",") {
				if c == "memory" && !haveV1 {
					v1, haveV1 = parts[2], true
				}
			}
		}
	}
	walk := func(mount, rel string) []string {
		rel = strings.TrimPrefix(path.Clean("/"+rel), "/") // never climbs above the mount
		var out []string
		for i := 0; i < memLimitMaxDepth && rel != "" && rel != "."; i++ {
			out = append(out, mount+"/"+rel)
			rel = path.Dir(rel)
		}
		return append(out, mount)
	}
	var hs []cgroupLevels
	if haveV2 || !haveV1 {
		hs = append(hs, cgroupLevels{walk("sys/fs/cgroup", v2), "memory.max"})
	}
	if haveV1 {
		hs = append(hs, cgroupLevels{walk("sys/fs/cgroup/memory", v1), "memory.limit_in_bytes"})
	}
	return hs
}

// limit reads one hierarchy: the tightest limit in it (0 for none),
// whether any limit file could be read, and whether one held something that
// is not a usable limit.
func (h cgroupLevels) limit(fsys fs.FS) (limit int64, read, bad bool) {
	for _, dir := range h.dirs {
		b, err := readSmall(fsys, dir+"/"+h.file)
		if err != nil {
			continue // absent at this level, or unreadable
		}
		read = true
		n, kind := parseCgroupMemoryLimit(b)
		switch kind {
		case cgroupBad:
			return 0, true, true
		case cgroupLimit:
			if limit == 0 || n < limit {
				limit = n
			}
		}
	}
	return limit, read, false
}

// physicalMemory is MemTotal from /proc/meminfo in bytes, or 0 when it
// cannot be read.
func physicalMemory(fsys fs.FS) int64 {
	b, err := readSmall(fsys, "proc/meminfo")
	if err != nil {
		return 0
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 3 && f[0] == "MemTotal:" && f[2] == "kB" {
			n, err := strconv.ParseInt(f[1], 10, 64)
			// n <= 0 is deliberate, though decideMemoryLimit ignores 0:
			// a MemTotal that is not positive is never a size.
			if err != nil || n <= 0 || n > memLimitCeiling>>10 {
				return 0
			}
			return n << 10
		}
	}
	return 0
}

// mibText is n bytes in MiB, for the log.
func mibText(n int64) string { return fmt.Sprintf("%d MiB", n>>20) }

// decideMemoryLimit says what serve does about the memory limit, from
// GOMEMLIMIT (getenv) and the cgroup and proc files under fsys (the root
// directory when serving).
func decideMemoryLimit(getenv func(string) string, fsys fs.FS) memoryLimitDecision {
	// The runtime treats an empty GOMEMLIMIT as unset, and so does this.
	if getenv("GOMEMLIMIT") != "" {
		return memoryLimitDecision{msg: "GOMEMLIMIT is set, so Queue Goblin leaves the limit the runtime read from it"}
	}
	var limit int64
	var read bool
	file := "memory.max"
	for _, h := range cgroupHierarchies(fsys) {
		n, ok, bad := h.limit(fsys)
		if !ok {
			continue
		}
		file, read = h.file, true
		if bad {
			return memoryLimitDecision{msg: fmt.Sprintf("none set: %s holds something that is not a usable limit", file)}
		}
		limit = n
		break
	}
	switch {
	case !read:
		return memoryLimitDecision{msg: "none set: no cgroup memory limit found"}
	case limit == 0:
		return memoryLimitDecision{msg: fmt.Sprintf("none set: %s says there is no limit", file)}
	}
	if phys := physicalMemory(fsys); phys > 0 && limit > phys {
		return memoryLimitDecision{msg: fmt.Sprintf("none set: the cgroup limit in %s (%s) is more than this machine's memory", file, mibText(limit))}
	}
	soft := limit / 100 * memLimitPercent
	soft += limit % 100 * memLimitPercent / 100
	if limit-soft < memLimitMinHeadroom {
		soft = limit - memLimitMinHeadroom
	}
	if soft < memLimitMinimum {
		return memoryLimitDecision{msg: fmt.Sprintf("none set: the cgroup limit in %s (%s) is too small to leave headroom under", file, mibText(limit))}
	}
	return memoryLimitDecision{limit: soft,
		msg: fmt.Sprintf("%s, %d%% of the cgroup limit of %s (%s); set GOMEMLIMIT to choose another", mibText(soft), memLimitPercent, mibText(limit), file)}
}

// applyMemoryLimit sets the soft memory limit decideMemoryLimit chooses,
// through set (debug.SetMemoryLimit when serving), and logs the decision
// once, with the limit now in force.
func applyMemoryLimit(getenv func(string) string, logf func(level, format string, args ...any), fsys fs.FS, set func(int64) int64) {
	d := decideMemoryLimit(getenv, fsys)
	if d.limit > 0 {
		set(d.limit)
		logf("info", "memory limit: %s", d.msg)
		return
	}
	now := "none"
	if n := set(-1); n > 0 && n < math.MaxInt64 {
		now = mibText(n)
	}
	logf("info", "memory limit: %s (in force: %s)", d.msg, now)
}

// memLimitEnv is what serve's hook reads and sets: GOMEMLIMIT, the
// files under the root directory, and the runtime's limit.
type memLimitEnv struct {
	getenv func(string) string
	fsys   fs.FS
	set    func(int64) int64
}

// memLimitHooks are the process's own. GOMEMLIMIT comes from the process
// environment, which is what the runtime read, never through serve's
// settings wrappers (old names, image defaults). The test binary swaps
// these for stand-ins, so no test changes its own limit.
var memLimitHooks = memLimitEnv{getenv: os.Getenv, fsys: os.DirFS("/"), set: debug.SetMemoryLimit}

// setCgroupMemoryLimit is serve's hook: applyMemoryLimit over memLimitHooks.
func setCgroupMemoryLimit(logf func(level, format string, args ...any)) {
	h := memLimitHooks
	applyMemoryLimit(h.getenv, logf, h.fsys, h.set)
}
