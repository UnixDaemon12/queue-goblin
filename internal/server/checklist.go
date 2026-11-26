package server

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
)

// ChecklistStep is one step of the setup checklist: done, or open with
// what is left.
type ChecklistStep struct {
	ID    string // stable: "reachable", "prowlarr-sync", ...
	Title string // the step as a person says it: "Apps reachable"
	Done  bool
	// Line says what is left on an open step, in 12 words or fewer, naming
	// apps and clients but never a folder: "Radarr is not reachable".
	Line string
	Href string // the page with the detail
}

// Checklist is the setup checklist (feature F16): "is my stack set up?",
// ticked from what the snapshot already holds, with no call of its own.
// The steps are the newcomer's list (ideas N12), in its order.
//
// A step is left out when it does not apply to this stack (no media
// server, say), when this look could not judge it (a read failed: the
// Links or Apps page says so already), or when Queue Goblin has no check for it
// yet: recent backups and HTTPS with the apps' own locks come with the
// checks that answer them. So the checklist never claims a step it cannot
// see, and never nags about one.
type Checklist struct {
	Open []ChecklistStep // in the list's order: Open[0] is the next step
	Done []ChecklistStep
	// Prowlarr is "Add Prowlarr: it unlocks N checks" while Sonarr or
	// Radarr is set up and Prowlarr is not; "" otherwise.
	Prowlarr string
}

// Total is how many steps apply to this stack.
func (c Checklist) Total() int { return len(c.Open) + len(c.Done) }

// Complete reports whether every step that applies is done; then the
// overview shows the checklist as one quiet line.
func (c Checklist) Complete() bool { return c.Total() > 0 && len(c.Open) == 0 }

// Progress is "9 of 12 done".
func (c Checklist) Progress() string { return fmt.Sprintf("%d of %d done", len(c.Done), c.Total()) }

// ChecklistFacts are what the checklist needs that the snapshot does not
// hold.
type ChecklistFacts struct {
	// Alerts says whether an alert destination is set; nil leaves the
	// step out.
	Alerts *bool
}

// prowlarrUnlocks are the checks Queue Goblin runs only with Prowlarr. The
// checklist's "Add Prowlarr" line counts them, so the number cannot drift
// from the list.
var prowlarrUnlocks = []string{
	"Prowlarr reachable",          // the link from Queue Goblin to Prowlarr
	"Prowlarr's sync to each app", // the links from Prowlarr to Sonarr and Radarr
	"Sync categories per app",     // setup: the right categories for each app
	"Sync level per app",          // setup: full sync, add only or off
	"Each indexer's own failures", // the links from Prowlarr to each indexer
	"The indexer scoreboard",      // the Indexers page
	"FlareSolverr proxy tags",     // setup: a proxy no indexer shares a tag with
}

// checklistJudged is one step as it is judged: ok says it applies and
// could be judged; line is what is left ("" when done).
type checklistJudged struct {
	id, title, line, href string
	ok                    bool
}

// Checklist builds the setup checklist from the snapshot and f. A nil
// snapshot gives an empty checklist.
func (s *Snapshot) Checklist(f ChecklistFacts) Checklist {
	var c Checklist
	if s == nil {
		return c
	}
	for _, st := range []checklistJudged{
		s.stepReachable(),
		s.stepProwlarrSync(),
		s.stepDownloadClient(),
		s.stepCategories(),
		s.stepFolders(),
		s.stepHardlinks(),
		s.stepCompletedHandling(),
		s.stepMediaConnect(),
		s.stepRootsInLibrary(),
		stepAlerts(f),
	} {
		if !st.ok {
			continue
		}
		cs := ChecklistStep{ID: st.id, Title: st.title, Done: st.line == "", Line: st.line, Href: st.href}
		if cs.Done {
			cs.Href = ""
			c.Done = append(c.Done, cs)
		} else {
			c.Open = append(c.Open, cs)
		}
	}
	if s.wantsProwlarr() {
		c.Prowlarr = fmt.Sprintf("Add Prowlarr: it unlocks %d checks", len(prowlarrUnlocks))
	}
	return c
}

// checklistArrs lists Sonarr and Radarr by service name, and whether each
// is up.
func (s *Snapshot) checklistArrs() (names []string, up map[string]bool) {
	up = map[string]bool{}
	for _, x := range s.Services {
		n := strings.ToLower(x.Name)
		if n == "sonarr" || n == "radarr" {
			names = append(names, n)
			up[n] = x.Up
		}
	}
	return names, up
}

// wantsProwlarr: Sonarr or Radarr is set up, and the setup hints list
// Prowlarr as not set up.
func (s *Snapshot) wantsProwlarr() bool {
	if names, _ := s.checklistArrs(); len(names) == 0 {
		return false
	}
	for _, h := range s.NotSetUp() {
		if h.ID == "prowlarr" {
			return true
		}
	}
	return false
}

// unreachableApp is something Queue Goblin is set up to read and cannot reach.
type unreachableApp struct{ name, href string }

// 1. Every app Queue Goblin reads is reachable. A standby download client (no
// app sends it anything) does not count.
func (s *Snapshot) stepReachable() checklistJudged {
	st := checklistJudged{id: "reachable", title: "Apps reachable"}
	var down []unreachableApp
	watched := len(s.Services) > 0
	for _, x := range s.Services {
		if !x.Up {
			down = append(down, unreachableApp{kindName(x.Name), "/links"})
		}
	}
	if s.Downloads != nil {
		for _, c := range s.Downloads.Clients {
			watched = true
			if !c.Up && !c.Standby {
				down = append(down, unreachableApp{kindName(c.Kind), "/downloads"})
			}
		}
	}
	if s.Requests != nil {
		if s.Requests.Seerr {
			watched = true
			if !s.Requests.Up {
				down = append(down, unreachableApp{"Seerr", "/requests"})
			}
		}
		if srv := s.Requests.Server; srv != nil {
			watched = true
			if !srv.Up {
				down = append(down, unreachableApp{kindName(srv.Name), "/requests"})
			}
		}
	}
	for _, a := range s.Apps {
		watched = true
		if !a.Up {
			down = append(down, unreachableApp{a.Kind.Title(), "/apps"})
		}
	}
	if !watched {
		return st
	}
	st.ok = true
	if len(down) == 0 {
		return st
	}
	names := make([]string, len(down))
	for i, d := range down {
		names[i] = d.name
	}
	verb := "are"
	if len(down) == 1 {
		verb = "is"
	}
	st.line, st.href = namesAndMore(names, 2)+" "+verb+" not reachable", down[0].href
	return st
}

// namesAndMore joins up to n names with "and", and counts the rest:
// "Radarr", "Radarr and Deluge", "Radarr, Deluge and 2 more".
func namesAndMore(names []string, n int) string {
	switch {
	case len(names) <= 1:
		return strings.Join(names, "")
	case len(names) <= n:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	return strings.Join(names[:n], ", ") + fmt.Sprintf(" and %d more", len(names)-n)
}

// 2. Prowlarr syncs its indexers to Sonarr and Radarr: it has an app for
// each, and reaches it. Old errors on the sync are the Links page's; a
// sync switched off on purpose is a choice, not a missing step.
func (s *Snapshot) stepProwlarrSync() checklistJudged {
	names, _ := s.checklistArrs()
	prowlarrUp := false
	for _, x := range s.Services {
		if strings.EqualFold(x.Name, "prowlarr") {
			prowlarrUp = x.Up
		}
	}
	titles := make([]string, len(names))
	for i, n := range names {
		titles[i] = kindName(n)
	}
	st := checklistJudged{id: "prowlarr-sync", title: "Prowlarr synced to " + strings.Join(titles, " and "), href: "/links"}
	if !prowlarrUp || len(names) == 0 {
		return st
	}
	to := map[string]links.Status{}
	for _, l := range s.Links {
		if !strings.EqualFold(l.From, "prowlarr") {
			continue
		}
		if strings.EqualFold(l.To, "apps") && l.Status == links.Unknown {
			return st // Prowlarr's apps could not be read
		}
		to[strings.ToLower(l.To)] = l.Status
	}
	st.ok = true
	for _, n := range names {
		status, there := to[n]
		switch {
		case !there:
			st.line = "Prowlarr does not sync to " + kindName(n)
		case status == links.Fail:
			st.line = "Prowlarr cannot reach " + kindName(n)
		default:
			continue
		}
		return st
	}
	return st
}

// downloadRows are the downloads report's rows, or nil.
func (s *Snapshot) downloadRows() []paths.Row {
	if s.Downloads == nil {
		return nil
	}
	return s.Downloads.Rows
}

// 3. Each reachable Sonarr and Radarr has a download client turned on.
// When a read failed, an app without rows may only be unread: left out.
func (s *Snapshot) stepDownloadClient() checklistJudged {
	st := checklistJudged{id: "download-client", title: "A download client in each app", href: "/downloads"}
	names, up := s.checklistArrs()
	if s.Downloads == nil {
		return st
	}
	has := map[string]bool{}
	for _, r := range s.Downloads.Rows {
		has[strings.ToLower(r.Service)] = true
	}
	var missing []string
	reachable := 0
	for _, n := range names {
		if !up[n] {
			continue
		}
		reachable++
		if !has[n] {
			missing = append(missing, n)
		}
	}
	if reachable == 0 || (len(missing) > 0 && len(s.Downloads.Errors) > 0) {
		return st
	}
	st.ok = true
	if len(missing) > 0 {
		st.line = kindName(missing[0]) + " has no download client turned on"
	}
	return st
}

// 4. Every app sends its downloads with a category (or a folder of its
// own, for clients that take one), so Sonarr's and Radarr's do not mix.
// Blackhole clients have neither.
func (s *Snapshot) stepCategories() checklistJudged {
	st := checklistJudged{id: "categories", title: "Categories set", href: "/downloads"}
	var open []paths.Row
	for _, r := range s.downloadRows() {
		if strings.Contains(strings.ToLower(r.Kind), "blackhole") {
			continue
		}
		st.ok = true
		if strings.TrimSpace(r.Category) == "" && r.Source != "app" {
			open = append(open, r)
		}
	}
	if len(open) > 0 {
		st.line = checklistRowLine(open, " has no category")
	}
	return st
}

// checklistRowLine names the first row ("Sonarr → qBittorrent") and
// counts the rest.
func checklistRowLine(rows []paths.Row, what string) string {
	line := kindName(rows[0].Service) + " → " + checklistName(rows[0].Client) + what
	if len(rows) > 1 {
		line += fmt.Sprintf(" (and %d more)", len(rows)-1)
	}
	return line
}

// checklistName is a name the user chose (a download client's), made fit
// for a step's line: control and format characters gone, at most three
// words of at most 20 characters each, with an ellipsis when cut. So a
// line keeps to 12 words whatever the name.
func checklistName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	words := strings.Fields(name)
	if len(words) == 0 {
		return "a download client"
	}
	more := len(words) > 3
	if more {
		words = words[:3]
	}
	for i, w := range words {
		if r := []rune(w); len(r) > 20 {
			words[i] = string(r[:19]) + "…"
		}
	}
	out := strings.Join(words, " ")
	if more && !strings.HasSuffix(out, "…") {
		out += "…"
	}
	return out
}

// 5. Each app can see where its download clients put finished downloads.
// A folder the client has not made yet (no download in that category so
// far) is fine. Rows Queue Goblin could not judge at all leave the step out.
func (s *Snapshot) stepFolders() checklistJudged {
	st := checklistJudged{id: "folders", title: "Download folders visible", href: "/downloads"}
	var open []paths.Row
	for _, r := range s.downloadRows() {
		if r.Visible == paths.Unknown && r.Status == paths.Unknown {
			continue
		}
		st.ok = true
		if r.Visible != paths.Yes && (r.Status == paths.Warn || r.Status == paths.Fail) {
			open = append(open, r)
		}
	}
	if len(open) > 0 {
		st.line = kindName(open[0].Service) + " cannot see " + checklistName(open[0].Client) + "'s downloads"
	}
	return st
}

// 6. Finished torrents can be hardlinked into the library: downloads and
// library on one mount. Usenet downloads are moved, so only torrent rows
// whose mounts are known count.
func (s *Snapshot) stepHardlinks() checklistJudged {
	st := checklistJudged{id: "hardlinks", title: "Hardlinks possible", href: "/downloads"}
	for _, r := range s.downloadRows() {
		if r.Protocol != "torrent" || (r.SameDisk != paths.Yes && r.SameDisk != paths.No) {
			continue
		}
		st.ok = true
		if r.SameDisk == paths.No && st.line == "" {
			st.line = kindName(r.Service) + ": downloads and library are on different mounts"
		}
	}
	return st
}

// 7. Completed Download Handling is on in Sonarr and Radarr: setup's check
// of it, found by its key ("setup:<app>:completed-download-handling", the
// stable name the journal and snoozes use), never by its wording.
// A test runs internal/setup itself, so a renamed or rekeyed check fails
// there instead of the step quietly vanishing.
func (s *Snapshot) stepCompletedHandling() checklistJudged {
	st := checklistJudged{id: "cdh", title: "Completed Download Handling on", href: "/config"}
	if s.Setup == nil {
		return st
	}
	for _, c := range s.Setup.Checks {
		if c.Key != "setup:"+c.App+":completed-download-handling" {
			continue
		}
		st.ok = true
		if c.Status != "ok" && st.line == "" {
			st.line = kindName(c.App) + " has it off"
		}
	}
	return st
}

// 8. Sonarr and Radarr tell the media server when they import, so new
// files show at once. Tags or missing upgrade events are notes on the
// Requests page, not a missing step; an app whose connections could not
// be read is not judged.
func (s *Snapshot) stepMediaConnect() checklistJudged {
	srv := s.checklistServer()
	if srv == nil {
		return checklistJudged{id: "media-connect"}
	}
	name := kindName(srv.Name)
	st := checklistJudged{id: "media-connect", title: name + " told about imports", href: "/requests"}
	var silent []string // H25: every app that does not tell, not only the first
	for _, c := range srv.Connects {
		if c.Status == "unknown" || c.Status == "" {
			continue
		}
		st.ok = true
		if c.Status == "warn" || c.Status == "fail" {
			silent = append(silent, kindName(c.App))
		}
	}
	switch len(silent) {
	case 0:
	case 1:
		st.line = silent[0] + " does not tell " + name
	default:
		st.line = strings.Join(silent, " and ") + " do not tell " + name
	}
	return st
}

// checklistServer is the media server when it was read, or nil.
func (s *Snapshot) checklistServer() *journey.Server {
	if s.Requests == nil || s.Requests.Server == nil || !s.Requests.Server.Up {
		return nil
	}
	return s.Requests.Server
}

// 9. Every Sonarr and Radarr root folder is inside one of the media
// server's libraries, by the Requests page's own rule (rootInLibrary).
// Without a library list there is nothing to judge.
func (s *Snapshot) stepRootsInLibrary() checklistJudged {
	srv := s.checklistServer()
	if srv == nil || s.Library == nil {
		return checklistJudged{id: "roots-in-library"}
	}
	name := kindName(srv.Name)
	st := checklistJudged{id: "roots-in-library", title: "Root folders in a " + name + " library", href: "/requests"}
	var locations []string
	for _, l := range srv.Libraries {
		locations = append(locations, l.Locations...)
	}
	if len(locations) == 0 {
		return st
	}
	outside := map[string]int{}
	var apps []string
	for _, v := range s.Library.Storage {
		for _, f := range v.Folders {
			svc := strings.ToLower(f.Service)
			if svc != "sonarr" && svc != "radarr" {
				continue
			}
			st.ok = true
			if !rootInLibrary(f.Path, locations) {
				if outside[svc] == 0 {
					apps = append(apps, svc)
				}
				outside[svc]++
			}
		}
	}
	if len(apps) > 0 {
		n := outside[apps[0]]
		st.line = fmt.Sprintf("%d %s %s not in a %s library", n, kindName(apps[0]), checklistPlural(n, "root folder is", "root folders are"), name)
	}
	return st
}

// checklistPlural picks the singular or plural phrase.
func checklistPlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// rootInLibrary is the Requests page's rule for a root folder and the
// media server's library locations (journey's covered, which is not
// exported; a test keeps the two the same):
// the same folder, one inside the other, or the same last folder name in
// any case, since the server often mounts the share at another path.
func rootInLibrary(root string, locations []string) bool {
	r := strings.TrimRight(root, `/\`)
	base := strings.ToLower(lastPathElem(r))
	for _, l := range locations {
		l = strings.TrimRight(l, `/\`)
		if r == l || strings.HasPrefix(r, l+"/") || strings.HasPrefix(l, r+"/") {
			return true
		}
		if base != "" && strings.ToLower(lastPathElem(l)) == base {
			return true
		}
	}
	return false
}

// lastPathElem is the last element of a POSIX or Windows path.
func lastPathElem(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// 11. Alerts go somewhere: an alert destination is set.
func stepAlerts(f ChecklistFacts) checklistJudged {
	st := checklistJudged{id: "alerts", title: "Alerts go somewhere", href: "/settings"}
	if f.Alerts == nil {
		return st
	}
	st.ok = true
	if !*f.Alerts {
		st.line = "No alert destination is set"
	}
	return st
}
