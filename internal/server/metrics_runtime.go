package server

import (
	"fmt"
	"io"
	"os"
	"runtime/metrics"
	"strconv"
)

// The Go runtime's gauges on /metrics: heap in use, the soft memory limit
// in force, the goroutine count and the open file descriptors, so a leak
// or a limit set wrong shows
// in Prometheus without a profiling build. They are served by GET /metrics
// alone, behind the read token like every other series there
// (routes_core.go: Token, ScopeMetrics), carry no labels, and name no
// path, host or secret. They are new with Queue Goblin's name, so they
// have no twin under the old prefix (rename_compat.go).

// runtimeStats is one reading of the runtime.
type runtimeStats struct {
	heapInuse  uint64 // bytes in in-use heap spans: objects plus their spans' free space
	memLimit   int64  // the soft limit in force; math.MaxInt64 for none
	goroutines uint64
	openFDs    int  // open file descriptors; read only when fdsKnown
	fdsKnown   bool // the count could be read (Linux's /proc/self/fd)
}

// fdDir lists the process's open descriptors, one entry each. It exists
// on Linux; elsewhere (macOS, a container without /proc) the count is
// unknown and queue_goblin_go_open_fds is left out, never written as a
// guess.
const fdDir = "/proc/self/fd"

// countOpenFDs counts the entries of dir, a /proc/self/fd, leaving out the
// descriptor this count holds open to read it. ok is false when dir cannot
// be read.
func countOpenFDs(dir string) (n int, ok bool) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	self := strconv.FormatUint(uint64(f.Fd()), 10)
	names, err := f.Readdirnames(-1)
	if err != nil {
		return 0, false
	}
	for _, name := range names {
		if name != self {
			n++
		}
	}
	return n, true
}

// runtimeSamples are the runtime/metrics names readRuntimeStats reads. They
// are read without stopping the world, unlike runtime.ReadMemStats.
var runtimeSamples = []string{
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/unused:bytes",
	"/gc/gomemlimit:bytes",
	"/sched/goroutines:goroutines",
}

// readRuntimeStats reads the runtime now. A sample the runtime does not
// support reads as 0.
func readRuntimeStats() runtimeStats {
	st := readMemoryStats()
	st.openFDs, st.fdsKnown = countOpenFDs(fdDir)
	return st
}

// readMemoryStats is readRuntimeStats without the descriptor count, for a
// page that shows only memory (the Apps page).
func readMemoryStats() runtimeStats {
	s := make([]metrics.Sample, len(runtimeSamples))
	for i, name := range runtimeSamples {
		s[i].Name = name
	}
	metrics.Read(s)
	return runtimeStatsFrom(func(i int) uint64 {
		if s[i].Value.Kind() != metrics.KindUint64 {
			return 0
		}
		return s[i].Value.Uint64()
	})
}

// runtimeStatsFrom builds the gauges from u, sample i of runtimeSamples.
func runtimeStatsFrom(u func(i int) uint64) runtimeStats {
	lim := u(2)
	if lim > 1<<63-1 {
		lim = 1<<63 - 1
	}
	return runtimeStats{heapInuse: u(0) + u(1), memLimit: int64(lim), goroutines: u(3)}
}

// writeRuntimeMetrics writes st in Prometheus text format.
func writeRuntimeMetrics(w io.Writer, st runtimeStats) {
	g := func(name, help string, v any) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %d\n", name, help, name, name, v)
	}
	g("queue_goblin_go_heap_inuse_bytes", "Bytes in heap spans the Go runtime has in use.", st.heapInuse)
	g("queue_goblin_go_memory_limit_bytes", "The Go runtime's soft memory limit in force (GOMEMLIMIT, or set from the cgroup); 9223372036854775807 when none is set.", st.memLimit)
	g("queue_goblin_go_goroutines", "Goroutines that currently exist.", st.goroutines)
	if st.fdsKnown {
		g("queue_goblin_go_open_fds", "File descriptors the process has open (Linux only; left out where it cannot be read).", st.openFDs)
	}
}
