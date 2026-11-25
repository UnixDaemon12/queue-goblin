package server

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Trace page (roadmap 2.10): each title found is a section, its
// header the title, its app and where it is now; then a vertical timeline,
// always Searched, Grabbed, Downloading, Imported and In the library, each
// step a cell with its chip and time, the failed attempts in it by their
// time, and the evidence folded; then one cell for the app's own health
// checks, which may affect any title, linking to Links.

func init() {
	registerView("trace", func(s *Server) template.FuncMap {
		return template.FuncMap{"traceItem": func(r trace.Report) traceItem { return traceItemOf(r, s.deps.Now()) }}
	})
}

// The timeline's steps, in order.
const (
	stepSearched = iota
	stepGrabbed
	stepDownloading
	stepImported
	stepLibrary
)

var stepNames = [...]string{"Searched", "Grabbed", "Downloading", "Imported", "In the library"}

// traceSubWords is how many words a step's facts line shows; the whole
// text is in the step's fold.
const traceSubWords = 14

// phoneFactWords is how many words a facts line holds in the two lines a
// phone shows of it at 320 px with a 20 px font (component C5 clamps it);
// a longer one is said whole in the cell's fold too.
const phoneFactWords = 6

// traceStep is one cell of the timeline.
type traceStep struct {
	Name string
	// Status is the step's status class ("" when nothing is known); State
	// an item-state word for its chip, or Chip a status when no state word
	// fits ("" for no chip: a step done and fine says only its time).
	Status, State, Chip string
	When, Sub           string
	Reached, Now        bool
	Attempt             bool     // a download that failed or was ignored
	Details             []string // folded: what the facts line leaves out
	found               []trace.Verdict
	at                  time.Time
	// state is where the title is when this step is the current one, for
	// the header's chip: State, or a word the step's name already says.
	state string
}

// Class is the step's class in the stepper: done or now, and its status.
func (s traceStep) Class() string {
	c := s.Status
	switch {
	case s.Now:
		c = "now " + c
	case s.Reached:
		c = "done " + c
	}
	return strings.TrimSpace(c)
}

// traceItem is one traced title: its header and its timeline.
type traceItem struct {
	Title, App, Files string
	State, Chip       string // where it is now, for the header's chip
	Steps             []traceStep
	// Service is "3 Sonarr problems may affect this", its worst status
	// ServiceStatus; "" when the app reports none.
	Service, ServiceStatus string
	Notes                  []string // what could not be read
}

// traceItemOf lays one report out as a timeline.
func traceItemOf(r trace.Report, now time.Time) traceItem {
	app := words.App(r.Service)
	if app == "" {
		app = title(r.Service)
	}
	it := traceItem{Title: trace.Clean(trace.DisplayTitle(r.Item)), App: app}
	if r.Item.Total > 0 || r.Item.Have > 0 {
		it.Files = fmt.Sprintf("%d of %d %s", r.Item.Have, r.Item.Total, map[bool]string{true: "file", false: "files"}[r.Item.Total == 1])
	}
	var steps [len(stepNames)]traceStep
	for i := range steps {
		steps[i].Name = stepNames[i]
	}
	var service []trace.Verdict
	var lastFailed *trace.Verdict // the verdict on the newest event, when it is a failure
	for _, v := range r.Verdicts {
		switch {
		case v.Code == "service_health":
			service = append(service, v)
		case v.Code == "download_failed_history" || v.Code == "download_ignored":
			lastFailed = &v // shown as the attempt it is about
		case v.Stage == trace.StageSearch:
			steps[stepSearched].add(v)
		case v.Stage == trace.StageDownload:
			steps[stepDownloading].add(v)
		case v.Stage == trace.StageImport:
			steps[stepImported].add(v)
		case v.Stage == trace.StageLibrary:
			steps[stepLibrary].add(v)
		default: // what could not be read, and anything new
			it.Notes = append(it.Notes, trace.Clean(v.Summary))
		}
	}

	// The history: the newest grab and import, and the failed attempts.
	var grab, imported *arr.HistoryEvent
	var attempts []traceStep
	for i := range r.History {
		e := &r.History[i]
		switch t := strings.ToLower(e.Type); {
		case t == "grabbed" && grab == nil:
			grab = e
		case strings.Contains(t, "imported") && imported == nil:
			imported = e
		case t == "downloadfailed" || t == "downloadignored":
			a := traceStep{Name: trace.EventWords(e.Type), Attempt: true, Reached: true, When: words.When(e.Date, now), Sub: from(e.Client, e.Indexer), at: e.Date}
			if a.Name == "Ignored" {
				a.Name = "Download ignored"
			}
			if rel := releaseName(e.SourceTitle); rel != "" {
				a.Details = []string{"Release: " + rel}
			}
			switch {
			case i == 0 && lastFailed != nil: // the newest event: as bad as the verdict on it says
				a.Status, a.Chip = pillClass(lastFailed.Severity), pillClass(lastFailed.Severity)
				if lastFailed.Severity == trace.SevFail {
					a.State, a.Chip = "failed", ""
				}
				a.state = a.State
				a.Details = append([]string{trace.Clean(lastFailed.Summary)}, a.Details...)
			case i == 0:
				a.Status, a.State, a.state = "fail", "failed", "failed"
			default: // something happened since: the timeline goes on
				a.Status = "ok"
			}
			attempts = append(attempts, a)
		}
	}
	if grab != nil {
		g := &steps[stepGrabbed]
		g.Reached, g.When, g.Sub, g.at = true, words.When(grab.Date, now), from(grab.Client, grab.Indexer), grab.Date
		if rel := releaseName(grab.SourceTitle); rel != "" {
			g.Details = append(g.Details, "Release: "+rel)
		}
	}
	if imported != nil {
		s := &steps[stepImported]
		s.Reached, s.When = true, words.When(imported.Date, now)
	}
	if it.Files != "" {
		s := &steps[stepLibrary]
		s.Sub = it.Files
		s.Reached = s.Reached || r.Item.Have > 0
	}
	// A step reached means every step before it was too: a file in the
	// library was once searched for, grabbed, downloaded and imported.
	for i := len(steps) - 1; i > 0; i-- {
		if steps[i].Reached {
			steps[i-1].Reached = true
		}
	}
	for i := range steps {
		steps[i].settle(i, r.Item)
	}

	// The failed attempts go into the timeline by their time: before the
	// newest grab when older than it (that grab replaced them), else after.
	for _, s := range steps {
		if s.Name == stepNames[stepGrabbed] {
			for k := len(attempts) - 1; k >= 0; k-- { // oldest first
				if grab != nil && attempts[k].at.Before(grab.Date) {
					it.Steps = append(it.Steps, attempts[k])
				}
			}
			it.Steps = append(it.Steps, s)
			for k := len(attempts) - 1; k >= 0; k-- {
				if grab == nil || !attempts[k].at.Before(grab.Date) {
					it.Steps = append(it.Steps, attempts[k])
				}
			}
			continue
		}
		it.Steps = append(it.Steps, s)
	}

	// The current step: the worst one with a problem (the latest of equals;
	// a failed or ignored newest download counts, since nothing came after
	// it), or else the furthest step reached; with nothing reached, Searched.
	cur := 0
	for i, s := range it.Steps {
		if s.Reached && !s.Attempt {
			cur = i
		}
	}
	worst := journal.Rank(journal.Info)
	for i, s := range it.Steps {
		if r := journal.Rank(s.Status); s.Reached && r > journal.Rank(journal.Info) && r >= worst {
			cur, worst = i, r
		}
	}
	c := &it.Steps[cur]
	c.Now = true
	it.State, it.Chip = c.state, c.Chip
	if it.State == "" && it.Chip == "" && c.Name != stepNames[stepLibrary] {
		it.State = "waiting"
	}

	if n := len(service); n > 0 {
		it.Service = fmt.Sprintf("%d %s %s may affect this", n, app, map[bool]string{true: "problem", false: "problems"}[n == 1])
		w := service[0]
		for _, v := range service[1:] {
			if journal.Rank(string(v.Severity)) > journal.Rank(string(w.Severity)) {
				w = v
			}
		}
		it.ServiceStatus = pillClass(w.Severity)
	}
	return it
}

// add puts a finding on the step.
func (s *traceStep) add(v trace.Verdict) {
	s.Reached = true
	s.found = append(s.found, v)
}

// settle sets a step's status, chip, facts line and fold from its
// findings: the worst one (the first of equals) says the facts line, and
// the fold holds the rest, every finding's evidence, and the worst one in
// full when the facts line cuts it.
func (s *traceStep) settle(i int, item arr.Item) {
	if !s.Reached {
		return
	}
	if len(s.found) == 0 {
		s.Status = "ok"
		if i == stepLibrary && item.Total > 0 && item.Have < item.Total {
			s.Status = "" // part of it: neither done nor a problem
		}
		return
	}
	w := 0
	for k, v := range s.found {
		if journal.Rank(string(v.Severity)) > journal.Rank(string(s.found[w].Severity)) {
			w = k
		}
	}
	v := s.found[w]
	s.Status = pillClass(v.Severity)
	sub, cut := firstWords(trace.Clean(v.Summary), traceSubWords)
	// The library's facts line is its files; a fine import's "Last
	// imported …" only says the step's time again.
	shown := (i != stepLibrary || s.Sub == "") && v.Code != "imported"
	if shown {
		s.Sub = sub
	}
	var details []string
	long := cut || len(strings.Fields(sub)) > phoneFactWords
	for k, f := range s.found {
		if (k != w || long || !shown) && f.Code != "imported" {
			details = append(details, trace.Clean(f.Summary))
		}
		for _, e := range f.Evidence {
			details = append(details, trace.Clean(e))
		}
	}
	s.Details = append(details, s.Details...)
	s.State, s.Chip = stepState(i, v)
	s.state = s.State
	if s.State == "imported" { // the step's name says it
		s.State = ""
	}
}

// stepState is a step's chip: an item state where one fits (Downloading,
// Stalled, Stuck, Available, ...), else its status when it needs a person,
// else none.
func stepState(i int, v trace.Verdict) (state, chip string) {
	switch v.Code {
	case "download_stalled":
		return "stalled", ""
	case "download_paused":
		return "paused", ""
	case "download_failed":
		return "failed", ""
	case "downloading", "in_queue":
		return "downloading", ""
	case "import_pending":
		return "importing", ""
	case "imported":
		return "imported", ""
	case "in_library":
		return "available", ""
	case "not_available_yet", "nothing_expected":
		return "waiting", ""
	}
	switch {
	case v.Severity == trace.SevFail && i == stepImported:
		return "stuck", ""
	case v.Severity == trace.SevFail || v.Severity == trace.SevWarn:
		return "", string(v.Severity)
	}
	return "", "" // a note: its facts line says it
}

// firstWords is s cut to n words, with "…", and whether it was cut.
func firstWords(s string, n int) (string, bool) {
	ws := strings.Fields(s)
	if len(ws) <= n {
		return s, false
	}
	return strings.Join(ws[:n], " ") + "…", true
}

// from is where a download came from and went: "Example Hub · qBittorrent".
func from(client, indexer string) string {
	var parts []string
	for _, p := range []string{trace.Clean(indexer), trace.Clean(client)} {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " · ")
}

// releaseName is a release's name, or "" while it is known only by a hash.
func releaseName(name string) string {
	if words.Hash(name) {
		return ""
	}
	return trace.Clean(strings.TrimSpace(name))
}
