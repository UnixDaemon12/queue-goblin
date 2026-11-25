// Package library summarises the health of the media library behind
// Sonarr and Radarr: the storage under each root folder, folders on disk
// the apps do not know about, how much is missing or below the profile's
// cutoff, and what airs or releases soon.
package library

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Statuses use the words the rest of Queue Goblin uses.
const (
	OK   = "ok"
	Info = "info"
	Warn = "warn"
	Fail = "fail"
)

// Storage thresholds. A large array can sit at a few percent free with
// terabytes left, so both a share and an absolute floor must be crossed.
const (
	gib           = int64(1) << 30
	warnShare     = 0.05
	failShare     = 0.02
	warnFreeBytes = 200 * gib
	failFreeBytes = 50 * gib
)

// Input is what one application reported. Err* fields hold read errors.
type Input struct {
	Service     string
	Roots       []arr.RootFolder
	RootsErr    error
	Disks       []arr.Disk
	Missing     int
	Cutoff      int
	WantedErr   error
	Upcoming    []arr.Upcoming
	UpcomingErr error
	// Facts is what the app reported for the Coming up rules; nil when it
	// was not read (queue-goblin library), and then Assess is never called.
	Facts *Facts
}

// Folder is one root folder on a storage volume.
type Folder struct {
	Service    string   `json:"service"`
	Path       string   `json:"path"`
	Accessible bool     `json:"accessible"`
	Unmapped   int      `json:"unmapped"`
	Examples   []string `json:"examples,omitempty"`
}

// Storage is one volume holding root folders, possibly shared by both apps.
type Storage struct {
	Key     string   `json:"key"` // stable name for the journal and the forecast
	Mount   string   `json:"mount"`
	Free    int64    `json:"free"`
	Total   int64    `json:"total"` // 0 when unknown
	Used    float64  `json:"used"`  // 0 to 1; 0 when the total is unknown
	Folders []Folder `json:"folders"`
	Status  string   `json:"status"`
	Note    string   `json:"note"`
}

// Counts are one application's wanted lists.
type Counts struct {
	Service     string `json:"service"`
	Missing     int    `json:"missing"`
	CutoffUnmet int    `json:"cutoffUnmet"`
	Known       bool   `json:"known"`
}

// Soon is one upcoming item, with the application it belongs to.
type Soon struct {
	Service string `json:"service"`
	arr.Upcoming
}

// Finding is one thing worth knowing about the library.
type Finding struct {
	Service string `json:"service,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
	// Key names the thing the finding is about, the same way the journal
	// does, so pages can say since when; empty for notes.
	Key string `json:"key,omitempty"`
}

// WantedApp contains the bounded, page-only search candidates for one app.
// Failed reads are distinguished from an empty list; no error details or
// titles escape through JSON. The coordinator only fills this with search on.
type WantedApp struct {
	Service      string         `json:"-"`
	Missing      arr.WantedList `json:"-"`
	Cutoff       arr.WantedList `json:"-"`
	MissingKnown bool           `json:"-"`
	CutoffKnown  bool           `json:"-"`
}

// Report is the whole library picture.
type Report struct {
	Wanted   []WantedApp `json:"-"`
	Days     int         `json:"days"`
	Storage  []Storage   `json:"storage"`
	Counts   []Counts    `json:"counts"`
	Upcoming []Soon      `json:"upcoming"`
	Findings []Finding   `json:"findings"`
	Errors   []string    `json:"errors,omitempty"`
	// ComingUp is the Library's Coming up panel (see Assess). It is a view
	// of problems tracked elsewhere, in memory only: never in the API, the
	// journal, alerts or metrics.
	ComingUp *ComingUp `json:"-"`

	until       time.Time        // the end of the calendar window
	facts       map[string]Facts // by service, for Assess
	calendarErr map[string]bool  // services whose calendar could not be read
}

// mountFor returns the longest disk path that contains the folder path.
func mountFor(disks []arr.Disk, path string) (arr.Disk, bool) {
	best, found := arr.Disk{}, false
	for _, d := range disks {
		if Under(path, d.Path) {
			if !found || len(d.Path) > len(best.Path) {
				best, found = d, true
			}
		}
	}
	return best, found
}

// Under reports whether folder p is the mount point m or inside it. It
// understands POSIX paths and Windows drive paths, with either slash and
// in any case, the two kinds the apps report.
func Under(p, m string) bool {
	if m == "" {
		return false
	}
	if drive(p) || drive(m) {
		p = strings.ToLower(strings.ReplaceAll(p, "/", `\`))
		m = strings.TrimRight(strings.ToLower(strings.ReplaceAll(m, "/", `\`)), `\`)
		return m != "" && (p == m || strings.HasPrefix(p, m+`\`))
	}
	m = strings.TrimRight(m, "/")
	return m == "" || p == m || strings.HasPrefix(p, m+"/")
}

// drive reports a Windows drive path, like D:\Movies.
func drive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && (p[0]|0x20) >= 'a' && (p[0]|0x20) <= 'z'
}

// shared reports whether a disk label names network storage, which two
// applications on different machines can both mount.
func shared(label string) bool {
	return strings.Contains(label, ":/") || strings.HasPrefix(label, "//")
}

// Size formats bytes the way people read disk sizes (1000-based, like the
// apps and most disk tools).
func Size(b int64) string {
	switch {
	case b >= 1e12:
		return fmt.Sprintf("%.1f TB", float64(b)/1e12)
	case b >= 1e10:
		return fmt.Sprintf("%.0f GB", float64(b)/1e9)
	case b >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(b)/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.0f MB", float64(b)/1e6)
	}
	return fmt.Sprintf("%d bytes", b)
}

func storageStatus(free, total int64) (string, string) { return storageAfter("", free, total) }

// margin is how far past a line a volume must get before its warning or
// failure ends: 10%, so a volume hovering at a line does not flap.
const margin = 1.1

// storageAfter is a volume's status given its status at the last look.
func storageAfter(last string, free, total int64) (string, string) {
	if total <= 0 {
		return Info, Size(free) + " free (total size not reported)"
	}
	share := float64(free) / float64(total)
	note := fmt.Sprintf("%s free of %s (%.0f%%)", Size(free), Size(total), share*100)
	fm, wm := 1.0, 1.0
	if last == Fail {
		fm = margin
	}
	if last == Fail || last == Warn {
		wm = margin
	}
	switch {
	case share < failShare*fm && float64(free) < float64(failFreeBytes)*fm:
		return Fail, note
	case share < warnShare*wm && float64(free) < float64(warnFreeBytes)*wm:
		return Warn, note
	case share < warnShare:
		return Info, note + "; the share is low, but there is still plenty of room"
	}
	return OK, note
}

// Settle applies the last look's statuses to the storage: a volume that
// was low on space stays so until it is 10% past the line, so one that
// hovers at a line does not warn, clear and warn again. prev may be nil.
func (r *Report) Settle(prev *Report) {
	if prev == nil {
		return
	}
	last := map[string]string{}
	for _, st := range prev.Storage {
		last[st.Key] = st.Status
	}
	for i := range r.Storage {
		st := &r.Storage[i]
		status, note := storageAfter(last[st.Key], st.Free, st.Total)
		if status == st.Status || st.Key == "" {
			continue
		}
		st.Status, st.Note = status, note
		kept := r.Findings[:0]
		for _, f := range r.Findings {
			if f.Key != st.Key {
				kept = append(kept, f)
			}
		}
		r.Findings = append(kept, storageFindings(*st)...)
	}
	sort.SliceStable(r.Findings, func(i, j int) bool { return rank[r.Findings[i].Status] > rank[r.Findings[j].Status] })
}

// storageFindings is the finding for a volume low on space, if it is.
func storageFindings(st Storage) []Finding {
	if st.Status != Warn && st.Status != Fail {
		return nil
	}
	return []Finding{{Status: st.Status, Key: st.Key,
		Summary: fmt.Sprintf("%s is nearly full: %s. Imports fail when it runs out.", st.Mount, st.Note)}}
}

// Build combines what each application reported.
func Build(in []Input, days int, now time.Time) Report {
	r := Report{Days: days, Storage: []Storage{}, Counts: []Counts{}, Upcoming: []Soon{}, Findings: []Finding{},
		until: now.Add(time.Duration(days) * 24 * time.Hour), facts: map[string]Facts{}, calendarErr: map[string]bool{}}
	index := map[string]int{}
	for _, s := range in {
		name := appName(s.Service)
		if s.Facts != nil {
			r.facts[s.Service] = *s.Facts
			if s.UpcomingErr != nil {
				r.calendarErr[s.Service] = true
			}
		}
		if s.RootsErr != nil {
			r.Errors = append(r.Errors, fmt.Sprintf("%s: could not read the root folders: %s", s.Service, redact.Error(s.RootsErr)))
		}
		for _, rf := range s.Roots {
			mount, total, free := rf.Path, rf.TotalSpace, rf.FreeSpace
			key := s.Service + "\x00" + rf.Path
			skey := "storage:" + s.Service + ":" + rf.Path
			if d, ok := mountFor(s.Disks, rf.Path); ok {
				mount, free = d.Path, d.FreeSpace
				if d.TotalSpace > 0 {
					total = d.TotalSpace
				}
				key = s.Service + "\x00" + d.Path
				skey = "storage:" + s.Service + ":" + d.Path
				if shared(d.Label) {
					key = d.Label + "\x00" + fmt.Sprint(d.TotalSpace)
					skey = "storage:" + d.Label
				}
			}
			i, ok := index[key]
			if !ok {
				i = len(r.Storage)
				index[key] = i
				r.Storage = append(r.Storage, Storage{Key: skey, Mount: mount, Free: free, Total: total})
			}
			r.Storage[i].Folders = append(r.Storage[i].Folders, Folder{Service: s.Service, Path: rf.Path,
				Accessible: rf.Accessible, Unmapped: rf.Unmapped, Examples: rf.UnmappedNames})
			if !rf.Accessible {
				r.Findings = append(r.Findings, Finding{Service: s.Service, Status: Fail, Key: "rootfolder:" + s.Service + ":" + rf.Path,
					Summary: fmt.Sprintf("%s cannot reach its root folder %s, so nothing can be imported there.", name, rf.Path)})
			}
			if rf.Unmapped > 0 {
				ex := ""
				if len(rf.UnmappedNames) > 0 {
					ex = " For example: " + strings.Join(rf.UnmappedNames, ", ") + "."
				}
				r.Findings = append(r.Findings, Finding{Service: s.Service, Status: Info,
					Summary: fmt.Sprintf("%s in %s %s not in %s's library, so it does not manage or upgrade %s.%s",
						Plural(rf.Unmapped, "folder", "folders"), rf.Path, map[bool]string{true: "is", false: "are"}[rf.Unmapped == 1], name,
						map[bool]string{true: "it", false: "them"}[rf.Unmapped == 1], ex)})
			}
		}
		c := Counts{Service: s.Service, Missing: s.Missing, CutoffUnmet: s.Cutoff, Known: s.WantedErr == nil}
		r.Counts = append(r.Counts, c)
		if s.WantedErr != nil {
			r.Errors = append(r.Errors, fmt.Sprintf("%s: could not read the wanted lists: %s", s.Service, redact.Error(s.WantedErr)))
		}
		if s.UpcomingErr != nil {
			r.Errors = append(r.Errors, fmt.Sprintf("%s: could not read the calendar: %s", s.Service, redact.Error(s.UpcomingErr)))
		}
		unmonitored := 0
		for _, u := range s.Upcoming {
			r.Upcoming = append(r.Upcoming, Soon{Service: s.Service, Upcoming: u})
			if !u.Monitored && !u.HasFile {
				unmonitored++
			}
		}
		if unmonitored > 0 {
			what := Plural(unmonitored, "episode airing", "episodes airing")
			if s.Service == "radarr" {
				what = Plural(unmonitored, "release date", "release dates")
			}
			verb, them := "are", "them"
			if unmonitored == 1 {
				verb, them = "is", "it"
			}
			r.Findings = append(r.Findings, Finding{Service: s.Service, Status: Info,
				Summary: fmt.Sprintf("%s in the next %d days %s not monitored, so %s will not grab %s on its own.", what, days, verb, name, them)})
		}
	}
	for i := range r.Storage {
		st := &r.Storage[i]
		if st.Total > 0 {
			st.Used = 1 - float64(st.Free)/float64(st.Total)
		}
		st.Status, st.Note = storageStatus(st.Free, st.Total)
		r.Findings = append(r.Findings, storageFindings(*st)...)
	}
	sort.SliceStable(r.Upcoming, func(i, j int) bool { return r.Upcoming[i].When.Before(r.Upcoming[j].When) })
	sort.SliceStable(r.Findings, func(i, j int) bool { return rank[r.Findings[i].Status] > rank[r.Findings[j].Status] })
	r.ComingUp = r.view(nil, nil)
	return r
}

var rank = map[string]int{OK: 0, Info: 1, Warn: 3, Fail: 4}

// Worst returns the most severe status among storage and findings.
func (r Report) Worst() string {
	w := OK
	for _, f := range r.Findings {
		if rank[f.Status] > rank[w] {
			w = f.Status
		}
	}
	return w
}

// FreeLabel summarises free space for one-line displays: the tightest
// volume's free space.
func (r Report) FreeLabel() string {
	if len(r.Storage) == 0 {
		return ""
	}
	tight := r.Storage[0]
	for _, s := range r.Storage[1:] {
		if s.Free < tight.Free {
			tight = s
		}
	}
	return Size(tight.Free) + " free"
}

// MissingTotal adds up the missing counts that could be read.
func (r Report) MissingTotal() int {
	n := 0
	for _, c := range r.Counts {
		if c.Known {
			n += c.Missing
		}
	}
	return n
}

// Plural writes a count with the right noun: "1 folder", "7 folders".
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func appName(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
