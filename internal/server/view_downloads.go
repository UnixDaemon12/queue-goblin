package server

import (
	"cmp"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Downloads page (roadmap 2.2, F01): the stuck downloads as one link
// to their home, the Stuck page; every other download one cell, worst
// first; then the download clients one cell each; then the folder
// hand-off with only its problems shown. The template asks for one view,
// built here from the snapshot, so the words and numbers are tested in Go.

func init() {
	registerView("downloads", func(s *Server) template.FuncMap {
		return template.FuncMap{"downloadsView": func(p page) downloadsView { return buildDownloadsView(p, s.deps.Now()) }}
	})
}

// downloadsShown is how many downloads the page shows before "Show all".
const downloadsShown = 25

// downloadsQuery is what a request for the Downloads page asks: All for
// every download (?all=1), which is every one the look kept, at most
// inflight.MaxDownloads (500, about 760 bytes each: an opt-in page past
// the 40 KB page budget). The page handler passes it as page.Data
// (downloadsQueryOf); without it the
// page shows the first downloadsShown and says how many it left out, with
// no link.
type downloadsQuery struct{ All bool }

// downloadsQueryOf reads the Downloads page's query.
func downloadsQueryOf(r *http.Request) downloadsQuery {
	return downloadsQuery{All: r.URL.Query().Get("all") == "1"}
}

// downloadsView is everything the Downloads page shows.
type downloadsView struct {
	Ready bool // a look has finished
	Set   bool // the look asked Sonarr's or Radarr's queue
	Chips []dlChip
	Facts string
	// Stuck is the downloads the Stuck page lists as stuck or failed, as
	// one link cell; until ux/merge-stuck that page is their home.
	Stuck *dlStuck
	Cells []dlCell
	// Done are the imported downloads the clients still hold: they need
	// no one, so they fold under "Imported · n", without a chip.
	Done  []dlCell
	Total int
	// More is how many downloads are not shown; Linked when the page can
	// link to all of them, All while it shows them all.
	More        int
	Linked, All bool
	Unread      []string // "Radarr"
	// Downloads is set when the download hand-off was read.
	Downloads                        bool
	Clients                          []dlClient
	Problems, Notes, Fine, Unchecked []dlFolder
	NoRows                           bool
	Checked                          int // folder cells that work, as the Fine fold counts them: "Every hand-off works · 3 checked"
	// ClientIssues and FolderIssues are the clients and folder cells that
	// need a person: the Downloads tab's badge (C9).
	ClientIssues, FolderIssues int
	Errors                     []string
}

// dlChip is one count in the summary: "2 stuck".
type dlChip struct{ Class, Text string }

// dlStuck is the link to the Stuck page: "4 stuck · 1 failed", and the
// main causes.
type dlStuck struct{ Class, Title, Causes string }

// dlCell is one download.
type dlCell struct {
	Class, Title, Facts, App string
	State                    itemState
	Meter                    int // percent done for the bar; -1 for none
	Release, Detail, Trace   string
	Hint                     string // what to check, when the Stuck page does not list it
	Fix                      bool   // the Stuck page explains it
}

// dlClient is one download client.
type dlClient struct {
	Name, Class, Facts, Version, Summary string
	Chip, Standby                        bool
}

// dlFolder is one app and one of its clients' download folders.
type dlFolder struct {
	Class, Title, Facts, Summary, Fix string
	N                                 int // rows that read the same
}

func buildDownloadsView(p page, now time.Time) downloadsView {
	var v downloadsView
	s := p.Snapshot
	if s == nil {
		return v
	}
	v.Ready = true
	q, linked := p.Data.(downloadsQuery)
	v.Linked, v.All = linked, linked && q.All
	if r := s.InFlight; r != nil {
		v.Set, v.Total = true, r.Total
		for _, svc := range r.Unread {
			v.Unread = append(v.Unread, title(svc))
		}
		var stuckDL, show, done []inflight.Download
		for _, d := range r.Downloads {
			switch {
			case d.Flagged && (d.State == inflight.Stuck || d.State == inflight.Failed):
				stuckDL = append(stuckDL, d)
			case d.State == inflight.Done:
				done = append(done, d)
			default:
				show = append(show, d)
			}
		}
		v.Stuck = dlStuckOf(stuckDL)
		stuckCls := map[inflight.State]string{}
		for _, d := range r.Downloads {
			stuckCls[d.State] = worse(stuckCls[d.State], dlVerdictClass(d))
		}
		if !v.All && len(show) > downloadsShown {
			show = show[:downloadsShown]
		}
		v.More = r.Total - len(stuckDL) - len(show) - len(done)
		for _, d := range show {
			v.Cells = append(v.Cells, dlCellOf(d, now, s.Taken))
		}
		for _, d := range done {
			v.Done = append(v.Done, dlCellOf(d, now, s.Taken))
		}
		for _, c := range []struct {
			st   inflight.State
			cls  string
			word string
		}{{inflight.Failed, stuckCls[inflight.Failed], "failed"}, {inflight.Stuck, stuckCls[inflight.Stuck], "stuck"}, {inflight.Stalled, "warn", "stalled"}} {
			if n := r.Counts[c.st]; n > 0 {
				v.Chips = append(v.Chips, dlChip{cmp.Or(c.cls, "fail"), fmt.Sprintf("%d %s", n, c.word)})
			}
		}
		var facts []string
		if n := r.Counts[inflight.Downloading]; n > 0 {
			facts = append(facts, fmt.Sprintf("%d downloading", n))
			var speed int64
			if s.Downloads != nil {
				for _, c := range s.Downloads.Clients {
					if c.Up && c.Speed > 0 {
						speed += c.Speed
					}
				}
			}
			if speed > 0 {
				facts = append(facts, library.Size(speed)+"/s")
			}
		} else if r.Total > 0 {
			facts = append(facts, "Nothing moving")
		}
		v.Facts = strings.Join(facts, " · ")
	}
	if d := s.Downloads; d != nil {
		v.Downloads = true
		v.Clients = dlClients(d.Clients)
		v.Problems, v.Notes, v.Fine, v.Unchecked = dlFolders(d.Rows)
		v.NoRows = len(d.Rows) == 0
		v.Checked = len(v.Fine)
		for _, e := range d.Errors {
			v.Errors = append(v.Errors, trace.Clean(e))
		}
	}
	v.summarize()
	return v
}

// summarize adds the clients and the folders that need a person to the
// summary, after the downloads' own chips and before what is moving (rule
// 1.1.2, worst first), and keeps it to ten words (C2): what is moving
// gives way first, its speed before its count.
func (v *downloadsView) summarize() {
	add := func(n int, class, one, many string) {
		if n > 0 {
			v.Chips = append(v.Chips, dlChip{class, library.Plural(n, one, many)})
		}
	}
	cls := ""
	for _, c := range v.Clients {
		if c.Class == "fail" || c.Class == "warn" || c.Class == "unknown" { // the badge's: not info
			v.ClientIssues++
			cls = worse(cls, c.Class)
		}
	}
	add(v.ClientIssues, cls, "client", "clients")
	cls = ""
	for _, f := range v.Problems {
		v.FolderIssues++
		cls = worse(cls, f.Class)
	}
	add(v.FolderIssues, cls, "folder", "folders")
	sort.SliceStable(v.Chips, func(i, j int) bool { return statusRank(v.Chips[i].Class) > statusRank(v.Chips[j].Class) })
	words := func(s string) int { return len(strings.Fields(strings.ReplaceAll(s, "·", ""))) }
	n := 0
	for _, c := range v.Chips {
		n += words(c.Text)
	}
	facts := strings.Split(v.Facts, " · ")
	for len(facts) > 0 && v.Facts != "" && n+words(strings.Join(facts, " · ")) > 10 {
		facts = facts[:len(facts)-1]
	}
	v.Facts = strings.Join(facts, " · ")
	if len(v.Chips) == 0 && v.Facts == "" && v.Set && len(v.Unread) == 0 { // read, and nothing needs anyone (rule 7)
		v.Facts = "All good"
	}
}

// dlStuckOf is the link cell for the downloads the Stuck page lists as
// stuck or failed; nil for none. Its line names the two main causes, with
// their counts when there is more than one cause.
func dlStuckOf(ds []inflight.Download) *dlStuck {
	if len(ds) == 0 {
		return nil
	}
	var stuckN, failedN int
	count := map[string]int{}
	var causes []string
	for _, d := range ds {
		cause := d.Cause
		if d.State == inflight.Failed {
			failedN++
			cause = "Download failed"
		} else {
			stuckN++
		}
		if cause == "" {
			cause = "Needs a look"
		}
		if count[cause] == 0 {
			causes = append(causes, cause)
		}
		count[cause]++
	}
	sort.SliceStable(causes, func(i, j int) bool { return count[causes[i]] > count[causes[j]] })
	var title []string
	if stuckN > 0 {
		title = append(title, fmt.Sprintf("%d stuck", stuckN))
	}
	if failedN > 0 {
		title = append(title, fmt.Sprintf("%d failed", failedN))
	}
	st := &dlStuck{Title: strings.Join(title, " · ")}
	for _, d := range ds {
		st.Class = worse(st.Class, dlVerdictClass(d))
	}
	if len(causes) == 1 {
		st.Causes = causes[0]
		return st
	}
	var parts []string
	for _, c := range causes[:min(2, len(causes))] {
		parts = append(parts, fmt.Sprintf("%s (%d)", c, count[c]))
	}
	st.Causes = strings.Join(parts, " · ")
	return st
}

// dlVerdictClass is a stuck or failed download's status as the Stuck page
// and its badge count it (placeCounts): fail when its verdict fails, else
// warn; a failed download the Stuck page does not list is fail.
func dlVerdictClass(d inflight.Download) string {
	if d.Failing || !d.Flagged {
		return "fail"
	}
	return "warn"
}

// dlStateOf is a download state's chip: the design system's closed list
// (ui.go) where it has the word, plus Queued and Done. Anything else is
// Unknown.
func dlStateOf(s inflight.State) itemState {
	switch s {
	case inflight.Queued:
		return itemState{"queued", "unknown", "Queued"}
	case inflight.Done:
		return itemState{"done", "ok", "Done"}
	}
	return stateOf(string(s))
}

func dlCellOf(d inflight.Download, now, taken time.Time) dlCell {
	st := dlStateOf(d.State)
	c := dlCell{Class: st.Class, State: st, Title: dlTitle(d), Facts: dlFacts(d, now, taken), App: title(d.Service), Meter: -1,
		Release: d.Release, Fix: d.Flagged}
	if d.Matched {
		c.Trace = d.Title
	}
	switch d.State {
	case inflight.Downloading, inflight.Stalled, inflight.Paused:
		c.Meter = d.Percent()
	}
	if d.State == inflight.Stalled && !d.Flagged { // Queue Goblin's tracker: the Stuck page does not list it
		switch d.Protocol {
		case "torrent":
			c.Hint = "Check the client’s peers and tracker."
		case "usenet":
			c.Hint = "Check the client and its news server."
		default:
			c.Hint = "Check the client."
		}
	}
	var detail []string
	if d.Indexer != "" {
		detail = append(detail, d.Indexer)
	}
	if w := words.When(d.Added, now); w != "" {
		detail = append(detail, "added "+w)
	}
	if d.Upgrade {
		detail = append(detail, "replaces a file")
	}
	c.Detail = strings.Join(detail, " · ")
	return c
}

// dlTitle is a download's name: "Example Show · S01E03", "Sample Film
// (2004)". A no-break space after each " ·" and inside "8 episodes" lets
// a long title break before a dot, never after it, so no line ends in "·"
// and "S02 · 8 episodes" wraps as one unit.
func dlTitle(d inflight.Download) string {
	t := d.Title
	if d.Year > 0 {
		t = trace.DisplayTitle(arr.Item{Title: d.Title, Year: d.Year})
	}
	if d.Episodes != "" {
		eps := strings.ReplaceAll(d.Episodes, " · ", " ·\u00a0")
		eps = strings.ReplaceAll(eps, " episodes", "\u00a0episodes")
		t += " ·\u00a0" + eps
	}
	return t
}

// dlFacts is a download's one line of facts, at most 12 words: how far,
// how long, where, or why not.
func dlFacts(d inflight.Download, now, taken time.Time) string {
	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	size := ""
	if d.Size > 0 {
		size = library.Size(d.Size)
	}
	progress := ""
	if pct := d.Percent(); pct >= 0 {
		progress = fmt.Sprintf("%d%%", pct)
	}
	switch d.State {
	case inflight.Downloading, inflight.Stalled, inflight.Paused:
		add(progress)
		if d.State == inflight.Stalled && !d.Since.IsZero() && taken.Sub(d.Since) >= time.Minute {
			add("no progress for " + ago(taken.Sub(d.Since)))
		} else if progress != "" {
			add(doneOf(d.Size-d.Left, d.Size))
		}
		if d.State == inflight.Downloading && d.ETA.After(now) {
			add(leftText(d.ETA.Sub(now)))
		}
		add(d.Client)
	case inflight.Waiting:
		if d.Cause != "" {
			add(d.Cause)
		} else {
			add("In the queue")
		}
		add(size)
		if d.Cause != "Delay profile" { // not sent to a client yet
			add(d.Client)
		}
	case inflight.Done:
		add("Imported")
		add(d.Client)
	case inflight.Stuck:
		add(d.Cause)
		add(d.Client)
	case inflight.Failed:
		add("Download failed")
		add(size)
		add(d.Client)
	default: // queued, importing
		add(size)
		add(d.Client)
	}
	if len(parts) == 0 {
		return "Size not known"
	}
	return factsJoin(parts)
}

// factsJoin is a facts line: the parts joined by " · " with a no-break
// space before the dot, so a line ends with the dot and never starts with
// one, and each number kept with its unit ("4.4 GB", "12 min") and an
// hour or a day with the number after it ("1 h 40 min"). One allocation:
// it runs for every cell of a page.
func factsJoin(parts []string) string {
	n := 0
	for _, p := range parts {
		n += len(p) + len("\u00a0· ") + 8
	}
	var b strings.Builder
	b.Grow(n)
	for i, p := range parts {
		if i > 0 {
			b.WriteString("\u00a0· ")
		}
		for j := 0; j < len(p); j++ {
			if p[j] == ' ' && keepTogether(p, j) {
				b.WriteString("\u00a0")
				continue
			}
			b.WriteByte(p[j])
		}
	}
	return b.String()
}

// factUnits are the units factsJoin keeps with their number.
var factUnits = map[string]bool{"B": true, "kB": true, "KB": true, "MB": true, "GB": true, "TB": true, "PB": true,
	"h": true, "min": true, "s": true, "day": true, "days": true}

// keepTogether reports whether the space at p[i] joins a number and its
// unit, or an hour or a day and the number after it.
func keepTogether(p string, i int) bool {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	next := p[i+1:]
	if j := strings.IndexByte(next, ' '); j >= 0 {
		next = next[:j]
	}
	prev := p[:i]
	if j := strings.LastIndexByte(prev, ' '); j >= 0 {
		prev = prev[j+1:]
	}
	switch {
	case i > 0 && digit(p[i-1]) && factUnits[next]:
		return true
	case next != "" && digit(next[0]) && (prev == "h" || prev == "day" || prev == "days"):
		return i-len(prev)-2 >= 0 && digit(p[i-len(prev)-2])
	}
	return false
}

// doneOf is "1.9 of 4.4 GB", or "980 MB of 4.4 GB" when the units differ.
func doneOf(done, total int64) string {
	t := library.Size(total)
	if done < 1e6 {
		done = 0
	}
	d := library.Size(done)
	if done == 0 {
		d = "0 " + unitOf(t)
	}
	if unitOf(d) == unitOf(t) {
		return strings.TrimSuffix(d, " "+unitOf(d)) + " of " + t
	}
	return d + " of " + t
}

func unitOf(size string) string {
	if i := strings.LastIndexByte(size, ' '); i >= 0 {
		return size[i+1:]
	}
	return ""
}

// leftText is a time left: "12 min", "2 h 5 min", "1 day 4 h", "3 days".
func leftText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under 1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		h, m := int(d.Hours()), int(d.Minutes())%60
		if m == 0 {
			return fmt.Sprintf("%d h", h)
		}
		return fmt.Sprintf("%d h %d min", h, m)
	case d < 48*time.Hour:
		return fmt.Sprintf("1 day %d h", int(d.Hours())-24)
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// dlClients are the download clients, worst first: what each is doing in
// a few words (B9: downloads that do not move say so, never "2 in the
// queue" over "Idle").
func dlClients(cs []paths.Client) []dlClient {
	out := make([]dlClient, 0, len(cs))
	for _, c := range cs {
		cls := pillClass(c.Status)
		dc := dlClient{Name: trace.Clean(c.Name), Class: cls, Facts: clientFacts(c), Version: trace.Clean(c.Version), Standby: c.Standby, Chip: cls != "ok"}
		if cls != "ok" || !c.Up {
			dc.Summary = trace.Clean(c.Summary)
		}
		out = append(out, dc)
	}
	sort.SliceStable(out, func(i, j int) bool { return statusRank(out[i].Class) > statusRank(out[j].Class) })
	return out
}

func clientFacts(c paths.Client) string {
	if !c.Up {
		return "Not reachable"
	}
	var parts []string
	switch {
	case c.Paused:
		parts = append(parts, "Paused")
		if c.Queued > 0 {
			parts = append(parts, fmt.Sprintf("%d waiting", c.Queued))
		}
	case c.Queued == 0:
		parts = append(parts, "Idle")
	case c.Speed > 0:
		parts = append(parts, fmt.Sprintf("%d in queue", c.Queued), library.Size(c.Speed)+"/s")
	default:
		parts = append(parts, fmt.Sprintf("%d waiting", c.Queued), "not moving")
	}
	if c.Errored > 0 {
		parts = append(parts, fmt.Sprintf("%d with errors", c.Errored))
	}
	switch {
	case c.Free == 0:
		parts = append(parts, "disk full")
	case c.Free > 0:
		parts = append(parts, library.Size(c.Free)+" free")
	}
	return strings.Join(parts, " · ")
}

// dlFolders splits the folder rows: the problems that need a person
// (warn and fail), worst first; the notes (info); the fine ones; and the
// ones Queue Goblin could not check. Rows that read the same (client, app,
// category, effect and status) are one cell that counts them (rule
// 1.8.8), as the Overview and the badge count them once.
func dlFolders(rows []paths.Row) (problems, notes, fine, unchecked []dlFolder) {
	at := map[string]int{} // a cell's place in its list, by what it reads
	merge := func(list *[]dlFolder, f dlFolder) {
		k := f.Class + "\x00" + f.Title + "\x00" + f.Facts // the class tells the lists apart
		if i, ok := at[k]; ok {
			(*list)[i].N++
			return
		}
		at[k] = len(*list)
		f.N = 1
		*list = append(*list, f)
	}
	for _, r := range rows {
		f := dlFolder{Class: pillClass(r.Status), Title: trace.Clean(r.Client) + " → " + title(r.Service), Summary: trace.Clean(r.Summary), Fix: trace.Clean(r.Fix)}
		effect := folderEffect(r)
		if r.Category != "" {
			f.Facts = trace.Clean(r.Category) + " · " + effect
		} else {
			f.Facts = effect
		}
		switch {
		case r.Status == paths.Unknown:
			merge(&unchecked, f)
		case f.Class == "ok":
			f.Summary, f.Fix = "", ""
			merge(&fine, f)
		case f.Class == "info":
			merge(&notes, f)
		default:
			merge(&problems, f)
		}
	}
	sort.SliceStable(problems, func(i, j int) bool { return statusRank(problems[i].Class) > statusRank(problems[j].Class) })
	return problems, notes, fine, unchecked
}

// folderEffect is what a folder row means, in a few words, from its
// checked fields (never from its sentence).
func folderEffect(r paths.Row) string {
	switch {
	case r.Status == paths.Unknown:
		return "not checked"
	case r.Visible == paths.No && r.Status == "info":
		return "folder not created yet"
	case r.Visible == paths.No:
		return "cannot see finished downloads"
	case r.DockerMounts == "same" && r.Status == paths.Info:
		return "Docker source matches · copying enabled"
	case r.DockerMounts == "same":
		return "Docker source matches"
	case r.DockerMounts == "split":
		return "Docker sources split"
	case r.Protocol == "torrent" && r.SameDisk == paths.No:
		return "reported mount split"
	case r.Protocol == "torrent" && r.SameDisk == paths.Yes && r.Status == "info":
		return "copies, not hardlinks"
	case r.Status == paths.OK && r.Protocol == "torrent" && r.SameDisk == paths.Yes:
		return "mounts match"
	case r.Status == paths.OK && r.Visible == paths.Yes && r.Protocol == "torrent" && r.SameDisk == paths.Unknown:
		return "mounts unknown"
	case r.Status == paths.OK:
		return "fine"
	case r.Remote == "":
		return "the app reports a problem"
	}
	return "needs a look"
}
