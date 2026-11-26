package server

import (
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/datafmt"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/supportreport"
)

// The support bundle download (routes_support.go): the admin's one-file
// summary for an issue report. It reads the latest look, the journal's
// last day, the runtime and which settings are set, never an app, and
// hands supportreport only kinds, counts, booleans and version strings.

// supportBundleName is the file the browser saves.
const supportBundleName = "queue-goblin-support.json"

// processStart is when this process started, for the bundle's uptime.
var processStart = time.Now()

// The bundle's reads of the process, in variables for tests: the
// environment (names only are kept), whether it runs in a container, and
// the commit the Go toolchain stamped (vcs.revision; none in a build
// without .git, such as the image's, which passes Config.Commit instead).
var (
	supportEnviron   = os.Environ
	supportContainer = func() bool {
		for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
			if _, err := os.Stat(p); err == nil {
				return true
			}
		}
		return false
	}
	supportCommit = func() string {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			return ""
		}
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
		return ""
	}
)

// snapshotFresh reports whether snap is a look the support pages may
// report checks from: taken, not in the future, within maxAge, not stale.
func snapshotFresh(snap *Snapshot, now time.Time, maxAge time.Duration) bool {
	return snap != nil && !snap.Taken.IsZero() && !snap.Taken.After(now) &&
		maxAge > 0 && now.Sub(snap.Taken) <= maxAge && !snap.Stale(now)
}

// supportBundleInput projects the latest look and the process into the
// bundle's input.
func (s *Server) supportBundleInput(now time.Time) supportreport.BundleInput {
	st := readRuntimeStats()
	commit := s.cfg.Commit
	if commit == "" || commit == "unknown" {
		commit = supportCommit()
	}
	in := supportreport.BundleInput{
		Version: s.cfg.Version, Commit: commit, GoVersion: runtime.Version(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, Container: supportContainer(),
		Uptime: time.Since(processStart), DataFormat: datafmt.Current,
		Runtime:    supportreport.Runtime{HeapInuseBytes: st.heapInuse, MemoryLimitBytes: st.memLimit, Goroutines: st.goroutines},
		SettingSet: supportreport.EnvSet(renameEnviron(supportEnviron())),
		ErrorCodes: map[string]int{},
	}
	if s.cfg.Demo {
		// The demo reads no setting (internal/demo), so none is reported
		// as set from the shell it runs in, and the bundle says demo so a
		// reader never takes it for a real install's.
		in.Demo, in.SettingSet = true, nil
	}
	if j := s.deps.Journal; j != nil {
		for _, e := range j.Recent(journal.MaxEvents) {
			if !e.Time.After(now) && now.Sub(e.Time) <= 24*time.Hour {
				in.Changes24h.Add(e.Status)
			}
		}
	}
	ref := s.deps.Refresher
	if ref == nil {
		return in
	}
	snap := ref.Latest()
	if snap == nil {
		return in
	}
	if len(snap.Services) > supportPreviewMaxServices {
		in.AppsWithheld = true
		return in
	}
	fresh := snapshotFresh(snap, now, ref.FreshFor())
	in.Scan = supportreport.Scan{Done: !snap.Taken.IsZero(), Fresh: fresh, DurationMs: snap.Duration.Milliseconds()}
	if in.Scan.Done && !snap.Taken.After(now) {
		in.Scan.AgeSeconds = int64(now.Sub(snap.Taken) / time.Second)
	}
	add := func(word string, up bool, version string) {
		kind, ok := supportreport.KindOf(word)
		if !ok {
			return
		}
		check := supportreport.Unknown
		switch {
		case !fresh:
		case up:
			check = supportreport.Passed
		default:
			check = supportreport.Failed
		}
		in.Apps = append(in.Apps, supportreport.App{Kind: kind, Check: check, Version: version})
	}
	for _, svc := range snap.Services {
		add(svc.Name, svc.Up, svc.Version)
	}
	f := &in.Findings
	for _, l := range snap.Links {
		f.Links.Add(string(l.Status))
		if (l.Status == links.Warn || l.Status == links.Fail) && supportreport.ErrorCode(l.Kind) {
			in.ErrorCodes[l.Kind]++
		}
	}
	for _, g := range snap.Stuck.Groups {
		for range g.Items {
			f.Stuck.Add(string(g.Severity))
		}
	}
	if d := snap.Downloads; d != nil {
		for _, c := range d.Clients {
			add(c.Kind, c.Up, c.Version)
			f.Downloads.Add(c.Status)
		}
		for _, r := range d.Rows {
			f.Downloads.Add(r.Status)
		}
		for _, x := range d.Findings {
			f.Downloads.Add(x.Status)
		}
	}
	if u := snap.Setup; u != nil {
		f.Setup = supportreport.Statuses{OK: u.Counts.OK, Info: u.Counts.Info, Warn: u.Counts.Warn, Fail: u.Counts.Fail, Unknown: u.Counts.Unknown}
	}
	if l := snap.Library; l != nil {
		for _, x := range l.Findings {
			f.Library.Add(x.Status)
		}
	}
	if q := snap.Requests; q != nil {
		if q.Seerr {
			add("seerr", q.Up, q.Version)
		}
		if srv := q.Server; srv != nil {
			add(strings.ToLower(srv.Name), srv.Up, srv.Version)
		}
		for _, x := range q.Findings {
			f.Requests.Add(x.Status)
		}
	}
	if ix := snap.Indexers; ix != nil {
		for _, r := range ix.Rows {
			f.Indexers.Add(string(r.Status))
		}
	}
	for _, a := range snap.Apps {
		add(string(a.Kind), a.Up, a.Version)
		f.Apps.Add(a.Status)
	}
	return in
}

// supportBundle is GET /settings/support-bundle: the bundle as a download,
// never cached.
func (s *Server) supportBundle(w http.ResponseWriter, _ *http.Request, _ viewer) {
	body, err := supportreport.RenderBundle(s.supportBundleInput(s.deps.Now()))
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if err != nil {
		http.Error(w, "Support bundle unavailable. Try again after the next check.", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="`+supportBundleName+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
