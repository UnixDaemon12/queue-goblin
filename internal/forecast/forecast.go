// Package forecast estimates when each volume fills up. Queue Goblin keeps one
// free-space sample per volume per hour for two weeks
// (storage-samples.json in the data directory) and fits a straight line to
// the last seven days. A forecast needs a day of samples first.
package forecast

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/regfile"
)

// Sample is one reading: Unix seconds and free bytes.
type Sample struct {
	T    int64 `json:"t"`
	Free int64 `json:"f"`
}

const (
	file      = "storage-samples.json"
	keep      = 14 * 24 * time.Hour
	window    = 7 * 24 * time.Hour
	minGap    = 55 * time.Minute
	minSpan   = 24 * time.Hour
	minPoints = 6
	maxSeries = 64
	maxPoints = 2 * 14 * 24 // per volume: two weeks of hourly samples, twice over
	maxFile   = 4 << 20
	// Below this use per day the volume counts as steady, not filling.
	steady = 1e9
	// maxFree is far beyond any volume: a larger reading is not real.
	maxFree = 1 << 60
)

// Warning levels, in days left. A warning starts below WarnDays and ends at
// WarnDays+2 or more; a failure starts below FailDays and eases at
// FailDays+1, so a volume near a line does not flap.
const (
	WarnDays = 14
	FailDays = 3
)

// Store holds the samples. Safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	dir    string
	series map[string][]Sample
	levels map[string]string // each volume's last Level
	logf   func(string, string, ...any)
}

// Open loads the samples from dir ("" keeps them in memory only).
func Open(dir string, logf func(string, string, ...any)) *Store {
	if logf == nil {
		logf = func(string, string, ...any) {}
	}
	s := &Store{dir: dir, series: map[string][]Sample{}, levels: map[string]string{}, logf: logf}
	if dir == "" {
		return s
	}
	why := "is not valid"
	f, err := regfile.Open(filepath.Join(dir, file), maxFile)
	switch {
	case errors.Is(err, regfile.ErrNotRegular):
		why = "is not a regular file"
	case errors.Is(err, regfile.ErrTooLarge): // set aside below, as not valid
	case err != nil:
		if !errors.Is(err, os.ErrNotExist) {
			logf("warn", "forecast: cannot read %s; starting fresh", file)
		}
		return s
	default:
		raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
		f.Close()
		// "null" decodes without an error into no map at all.
		if err == nil && len(raw) <= maxFile && json.Unmarshal(raw, &s.series) == nil && s.series != nil {
			why = ""
		}
	}
	if why != "" {
		// Moved aside, so the next save does not overwrite it.
		s.series = map[string][]Sample{}
		if to, err := journal.SetAside(dir, file, time.Now()); err == nil {
			logf("warn", "forecast: %s %s; moved it to %s and starting fresh", file, why, filepath.Base(to))
		} else if to != "" {
			logf("warn", "forecast: %s %s; moved it to %s, but %v; starting fresh", file, why, filepath.Base(to), err)
		} else {
			logf("warn", "forecast: %s %s, and it could not be moved aside (%v); starting fresh", file, why, err)
		}
	}
	for k, v := range s.series {
		sane := v[:0]
		for _, p := range v {
			if p.Free >= 0 && p.Free <= maxFree {
				sane = append(sane, p)
			}
		}
		sort.Slice(sane, func(i, j int) bool { return sane[i].T < sane[j].T })
		s.series[k] = sane
	}
	return s
}

// Add records a reading, at most one per volume per hour, and drops readings
// older than two weeks. It reports whether a sample was kept.
func (s *Store) Add(key string, free int64, now time.Time) bool {
	if free < 0 || free > maxFree || key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	v := s.series[key]
	if v == nil && len(s.series) >= maxSeries {
		return false
	}
	// Samples dated after now (the clock went back, or a bad file) are kept
	// for when the clock is right again, and ignored until then.
	t := now.Unix()
	at := sort.Search(len(v), func(i int) bool { return v[i].T > t })
	if at > 0 && t-v[at-1].T < int64(minGap/time.Second) {
		return false
	}
	v = append(v, Sample{})
	copy(v[at+1:], v[at:])
	v[at] = Sample{T: t, Free: free}
	if len(v) > maxPoints {
		v = append([]Sample(nil), v[len(v)-maxPoints:]...)
	}
	s.series[key] = v
	return true
}

// prune drops samples older than two weeks, and volumes left with none, so
// a volume that stopped appearing neither keeps its data nor holds a slot.
// Samples dated in the future are kept: after a boot with a clock behind,
// they are the real ones.
func (s *Store) prune(now time.Time) {
	cut := now.Add(-keep).Unix()
	for k, v := range s.series {
		kept := make([]Sample, 0, len(v))
		for _, p := range v {
			if p.T >= cut {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(s.series, k)
		} else {
			s.series[k] = kept
		}
	}
}

// Save writes the samples to disk.
func (s *Store) Save() {
	if s.dir == "" {
		return
	}
	s.mu.Lock()
	raw, err := json.Marshal(s.series)
	s.mu.Unlock()
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(s.dir, TempPattern)
	if err != nil {
		s.logf("warn", "forecast: cannot save samples: %v", err)
		return
	}
	defer os.Remove(tmp.Name())
	err = tmp.Chmod(0o600)
	if err == nil {
		_, err = tmp.Write(raw)
	}
	if err == nil {
		err = tmp.Sync() // on disk before the rename replaces the old file
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(s.dir, file))
	}
	if err != nil {
		s.logf("warn", "forecast: cannot save samples: %v", err)
	}
}

// Result is one volume's forecast.
type Result struct {
	// Known is false until there is a day of samples.
	Known bool `json:"known"`
	// Filling is true when the volume loses at least 1 GB a day.
	Filling bool `json:"filling"`
	// PerDay is the bytes used per day (negative when space is freed).
	PerDay int64 `json:"perDay"`
	// DaysLeft is set when Filling: days until no space is left.
	DaysLeft float64 `json:"daysLeft,omitempty"`
	Samples  int     `json:"samples"`
	SpanDays float64 `json:"spanDays"`
	// Level is "fail" or "warn" when the volume fills within FailDays or
	// WarnDays, with a margin before a level ends (see WarnDays), and empty
	// otherwise.
	Level string `json:"level,omitempty"`
}

// Forecast fits the last week of samples for a volume, and remembers its
// level for the next call.
func (s *Store) Forecast(key string, free int64, now time.Time) Result {
	s.mu.Lock()
	v := append([]Sample(nil), s.series[key]...)
	s.mu.Unlock()
	r := fit(v, free, now)
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Level = level(s.levels[key], r)
	if r.Level == "" {
		delete(s.levels, key)
	} else if _, ok := s.levels[key]; ok || len(s.levels) < maxSeries {
		s.levels[key] = r.Level
	}
	return r
}

// level is the warning level for a forecast, given the last one.
func level(last string, r Result) string {
	switch d := r.DaysLeft; {
	case !r.Known || !r.Filling:
		return ""
	case d < FailDays || (last == "fail" && d < FailDays+1):
		return "fail"
	case d < WarnDays || (last != "" && d < WarnDays+2):
		return "warn"
	}
	return ""
}

func fit(v []Sample, free int64, now time.Time) Result {
	from := now.Add(-window).Unix()
	var pts []Sample
	for _, p := range v {
		if p.T >= from && p.T <= now.Unix()+3600 && p.Free >= 0 && p.Free <= maxFree {
			pts = append(pts, p)
		}
	}
	r := Result{Samples: len(pts)}
	if len(pts) == 0 {
		return r
	}
	span := float64(pts[len(pts)-1].T-pts[0].T) / 86400
	r.SpanDays = span
	if len(pts) < minPoints || span < minSpan.Hours()/24 {
		return r
	}
	// Least squares: free = a + b*days.
	var sx, sy, sxx, sxy float64
	t0 := pts[0].T
	for _, p := range pts {
		x := float64(p.T-t0) / 86400
		y := float64(p.Free)
		sx, sy, sxx, sxy = sx+x, sy+y, sxx+x*x, sxy+x*y
	}
	n := float64(len(pts))
	den := n*sxx - sx*sx
	if den == 0 {
		return r
	}
	b := (n*sxy - sx*sy) / den
	if math.IsNaN(b) || math.IsInf(b, 0) {
		return r
	}
	// Clamped before the conversion: a float beyond int64 has no defined
	// int64 value.
	b = max(min(b, maxFree), -maxFree)
	r.Known, r.PerDay = true, int64(math.Round(-b))
	if -b >= steady {
		r.Filling = true
		if free > 0 {
			r.DaysLeft = float64(free) / -b
		} // else already full: zero days left
	}
	return r
}

// TempPattern names Save's temporary file (an os.CreateTemp pattern),
// beside the file it replaces in the data directory. One left by a stop
// mid-write is removed at the next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".samples-*"
