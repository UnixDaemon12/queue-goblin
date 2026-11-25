package server

import (
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Overview (roadmap 2.1): the verdict and its counts, the line, then
// "Needs you" with one section per place (Downloads, Library, Stack and
// Queue Goblin itself), worst first, three cells each; then what is downloading
// now, the disks, and the setup checklist while a step is left; notes and
// recovered links fold at the end. Every number is the one its place's
// badge and page show (placeCounts): a stuck cause counts its downloads,
// a recovered link counts nowhere. With nothing to do the verdict is "All
// good" and nothing else asks for attention; while something needs you,
// the line's OK stops say only their names and the setup steps fold, so
// nothing repeats Needs you. Each thing is said once: a disk's reason is
// under Needs you, Storage gives its free space. The view is worked out
// here, so the template only lays it out and the words are tested in Go.

func init() {
	registerView("overview", func(s *Server) template.FuncMap {
		return template.FuncMap{"overviewView": func(p page) ovView { return s.overviewOf(p) }}
	})
}

// ovPerPlace is how many cells a "Needs you" section shows; its title bar
// says how many more its pages have. Queue Goblin itself shows all of its own:
// at most the three access warnings, a fix-it warning and a stale look,
// and the access warnings stay visible while they are on (decision D7).
const ovPerPlace = 3

// ovShownMax is how many downloads and disks the Overview shows; their
// title bars lead to the rest.
const ovShownMax = 3

// ovView is the whole Overview.
type ovView struct {
	FirstRun  bool // no app is set up: "Connect your first app"
	Ready     bool // a look has finished
	Snoozed   int
	CanSnooze bool
	Verdict   string
	Chips     []dlChip // "2 failing", "5 need attention", "1 unknown"
	Line      []Station
	Places    []ovPlace
	Moving    *ovMoving
	Storage   *ovStorage
	Setup     *ovSetup
	Notes     []ovCell
	// ComingUp is Coming up's warning (decision D15), counted nowhere: a
	// quiet warn row (a.empty.warn) at the end of the Library's "Needs
	// you" section, else of Storage, else in a box of its own (here, set
	// only then); nil while nothing is at risk.
	ComingUp *ovRisk
	// Recovered are the links whose errors stopped, the Links page's
	// folded list, newest error first.
	Recovered []ovCell
}

// ovPlace is one "Needs you" section.
type ovPlace struct {
	Name, ID string
	N        int    // what its badge counts (for Queue Goblin itself: the gear's and the Overview's own)
	Class    string // its worst
	Cells    []ovCell
	More     int    // cells its pages have past these
	MoreHref string // the page of the first one left out
	Risk     *ovRisk
}

// ovRisk is Coming up's warning: "3 upcoming items at risk", to the
// Library's Coming up.
type ovRisk struct{ Text, Href string }

// ovCell is one thing in a cell: a title, one line of facts, since when.
// Its status shows as the lead's shape and colour; under "Needs you" it
// also has a chip with its word (roadmap 1.5 and 2.1), set when Word is.
type ovCell struct {
	Class, Title, Facts, Since, Href string
	Word                             string
	SnoozeHref                       string
	problem                          string
}

// ovMoving is "Now downloading": the downloads that move, the first few.
type ovMoving struct {
	N     int
	Cells []dlCell
}

// ovStorage is "Storage": a cell per disk, worst first, the first few.
// Leads: a disk is not fine, so each cell shows its shape (a check where
// fine); an all-fine list shows none (calm when fine, roadmap 1.5).
type ovStorage struct {
	N     int
	Leads bool
	Cells []ovDisk
	Risk  *ovRisk
}

// ovDisk is one disk: its lead and meter take its status colour; its facts
// are its free space alone, as why a disk needs someone is said once,
// under Needs you; Word is its status word, a chip, when it is not fine.
type ovDisk struct {
	Title, Class, Facts, Word string
	Meter                     bool
	Used                      float64
}

// ovSetup is the setup checklist while a step is left (F16).
type ovSetup struct {
	Progress string // "6 of 10 done"
	// Fold: something needs you, so the steps, which would repeat it,
	// fold under "Steps · n", the next step first.
	Fold     bool
	Steps    int
	Next     []ChecklistStep
	Rest     []ChecklistStep // the other open steps, folded
	Done     []ChecklistStep // folded
	Others   int             // the steps folded: Rest and Done
	Prowlarr *ovCell         // "Add Prowlarr" while Sonarr or Radarr has no Prowlarr
}

// ovPlaces are the places "Needs you" groups by, in the order of the
// line: the badge-carrying places of the shell and the gear, which is
// Queue Goblin itself here, as are the Overview's own items.
var ovPlaces = []struct{ name, id string }{{"Downloads", "downloads"}, {"Library", "library"}, {"Stack", "stack"}, {"Queue Goblin", "goblin"}}

// ovPlaceOf is the place of one of Groups' areas: the shell's place of its
// page (areaPage); the gear's, the Overview's own and an area no page
// holds are Queue Goblin itself, so no item is ever dropped.
func ovPlaceOf(area string) string {
	page := areaPage[area]
	for _, p := range shellPlaces() {
		if slices.Contains(p.pages, page) && p.badge && p.Name != "Settings" {
			return p.Name
		}
	}
	return "Queue Goblin"
}

// ovPages are each place's pages, for its count. Queue Goblin itself is the
// gear's pages (Settings, Account, Paired tools) and the Overview's own.
func ovPages(place string) []string {
	name := place
	if place == "Queue Goblin" {
		name = "Settings"
	}
	for _, p := range shellPlaces() {
		if p.Name == name {
			if place == "Queue Goblin" {
				return append(slices.Clone(p.pages), "overview")
			}
			return p.pages
		}
	}
	return nil
}

func (s *Server) overviewOf(p page) ovView {
	now := s.deps.Now()
	access := append(s.accessAttention(), s.fixitAttention(p)...)
	hidden := p.snoozed
	v := ovView{Snoozed: len(hidden), CanSnooze: s.deps.Snoozes != nil}
	// The settings, read once: whether an app is set up, and whether
	// alerts go somewhere (the checklist's step).
	var facts ChecklistFacts
	if s.deps.Settings != nil {
		st := s.deps.Settings.State()
		if !st.anyApp() {
			// First run: only Queue Goblin's own warnings, as the gear counts them.
			v.FirstRun = true
			var needs []Attention
			for _, a := range access {
				if a.Status != "info" {
					needs = append(needs, a)
				}
			}
			all, counts := overviewCounts(needs, nil)
			v.Places = ovPlacesOf(all, counts, nil, now)
			return v
		}
		set := st.Apps["notify"].SecretSet["QUEUE_GOBLIN_NOTIFY_URL"]
		facts.Alerts = &set
	}
	sn := p.Snapshot
	if sn == nil {
		all, counts := overviewCounts(s.snoozeAttention(), nil)
		v.Places = ovPlacesOf(all, counts, nil, now)
		return v
	}
	v.Ready = true
	var since map[string]time.Time
	if s.deps.Journal != nil {
		since = s.deps.Journal.Since()
	}
	o := sn.overview(now, since, hidden, access...)
	v.Verdict = o.Verdict(sn)
	for _, c := range []struct {
		n         int
		class     string
		one, many string
	}{{o.Fail, "fail", "failing", "failing"}, {o.Warn, "warn", "needs attention", "need attention"}, {o.Unknown, "unknown", "unknown", "unknown"}} {
		if c.n > 0 {
			v.Chips = append(v.Chips, dlChip{c.class, library.Plural(c.n, c.one, c.many)})
		}
	}
	v.Line = sn.Line()
	v.Places = ovPlacesOf(o.All, o.Counts, sn, now)
	if v.CanSnooze && s.deps.Snoozes.Err() == nil {
		for i := range v.Places {
			for j := range v.Places[i].Cells {
				cell := &v.Places[i].Cells[j]
				if _, ok := sn.snoozeProblems[cell.problem]; ok {
					cell.SnoozeHref = "/snoozes?problem=" + url.QueryEscape(cell.problem) + "#s-add"
				}
			}
		}
	}
	if len(v.Places) > 0 {
		// Something needs you: an OK stop says only its name, so the eye
		// goes to the stops that are not fine (a phone already hides
		// them), and so does a stop whose place has a section under Needs
		// you, which says why (roadmap 1.8 rule 6: say it once). The
		// Import stop's "4 stuck" stays: it is the Stuck tab's number.
		shown := map[string]bool{}
		for _, p := range v.Places {
			shown[p.Name] = true
		}
		for i, st := range v.Line {
			if pillClass(st.Status) == "ok" || shown[ovPlaceOf(areaOf(st.Href))] && st.Href != "/stuck" {
				v.Line[i].Detail = ""
			}
		}
	}
	for _, a := range o.Notes {
		c := ovCellOf(a, now)
		c.Class = "info"
		v.Notes = append(v.Notes, c)
	}
	var rec []links.Link
	for _, l := range sn.Links {
		if l.Recovered(now) {
			rec = append(rec, l)
		}
	}
	slices.SortStableFunc(rec, func(a, b links.Link) int { return b.LastError.Compare(a.LastError) })
	for _, l := range rec {
		v.Recovered = append(v.Recovered, ovCell{Class: "ok", Href: "/links", Title: trace.Clean(links.Display(l.From) + " → " + links.Display(l.To)), Facts: linkFacts(l, now)})
	}
	v.Moving = ovMovingOf(sn, now)
	v.Storage = ovStorageOf(sn)
	if a := o.ComingUp; a != nil {
		// D15: a warning counted nowhere, at the end of the box it
		// belongs with.
		r := &ovRisk{Text: a.Short, Href: a.Href}
		if r.Text == "" {
			r.Text = a.Brief()
		}
		switch i := slices.IndexFunc(v.Places, func(p ovPlace) bool { return p.Name == "Library" }); {
		case i >= 0:
			v.Places[i].Risk = r
		case v.Storage != nil:
			v.Storage.Risk = r
		default:
			v.ComingUp = r
		}
	}
	if v.Setup = ovSetupOf(sn, facts, s.deps.Settings != nil); v.Setup != nil {
		v.Setup.Fold = len(v.Places) > 0
	}
	return v
}

// ovPlacesOf lays the items out by place, worst place first: each place's
// count from counts (overviewCounts: what its badge shows), its items as
// Groups keeps them in all (a repeat said once), worst first and, within a
// status, the heaviest first (ovWeight), the first ovPerPlace as cells.
func ovPlacesOf(all []AreaGroup, counts map[string]placeCount, sn *Snapshot, now time.Time) []ovPlace {
	items := map[string][]Attention{}
	for _, g := range all {
		place := ovPlaceOf(g.Name)
		items[place] = append(items[place], g.Items...)
	}
	var out []ovPlace
	for _, pl := range ovPlaces {
		list := items[pl.name]
		if len(list) == 0 {
			continue
		}
		var c placeCount
		for _, pg := range ovPages(pl.name) {
			c = c.plus(counts[pg])
		}
		slices.SortStableFunc(list, func(a, b Attention) int {
			if d := statusRank(b.Status) - statusRank(a.Status); d != 0 {
				return d
			}
			return ovWeight(sn, b) - ovWeight(sn, a)
		})
		p := ovPlace{Name: pl.name, ID: pl.id, N: c.Total(), Class: c.Status()}
		shown := ovPerPlace
		if pl.name == "Queue Goblin" {
			shown = len(list)
		}
		for _, a := range list[:min(shown, len(list))] {
			cell := ovCellOf(a, now)
			cell.Word = statusLabel(cell.Class)
			p.Cells = append(p.Cells, cell)
		}
		if p.More = len(list) - len(p.Cells); p.More > 0 {
			p.MoreHref = list[len(p.Cells)].Href
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b ovPlace) int { return statusRank(b.Class) - statusRank(a.Class) })
	return out
}

// ovWeight is how much an item holds: a stuck cause its downloads, as
// placeCounts counts it; any other item 1.
func ovWeight(sn *Snapshot, a Attention) int {
	if sn != nil && strings.HasPrefix(a.Key, "stuck:") {
		for _, g := range sn.Stuck.Groups {
			if "stuck:"+g.Code == a.Key && len(g.Items) > 0 {
				return len(g.Items)
			}
		}
	}
	return 1
}

// ovCellOf is one item's cell: its subject as the title and the effect in
// the words of its page when it has them (Short); else the finding's first
// clause, without its subject when it starts with it ("qBittorrent has 1
// torrent in an error state": qBittorrent, "1 torrent in an error state"),
// so a title is a name, and a cell never says its subject twice. A finding
// that says since when gets no second "since".
func ovCellOf(a Attention, now time.Time) ovCell {
	c := ovCell{Class: chipOf(a.Status).Class, Href: a.Href, problem: a.Key}
	who, brief := trace.Clean(a.Who), trace.Clean(a.Brief())
	switch {
	case a.Short != "":
		c.Title, c.Facts = who, trace.Clean(a.Short)
	case a.Label() != "":
		c.Title, c.Facts = who, brief
	case who != "" && len(brief) >= len(who) && strings.EqualFold(brief[:len(who)], who):
		rest, owns := strings.CutPrefix(brief[len(who):], "'s ")
		if !owns {
			rest = strings.TrimSpace(rest)
			for _, verb := range []string{"has ", "is ", "are "} {
				if r, ok := strings.CutPrefix(rest, verb); ok {
					rest = r
					break
				}
			}
		}
		c.Title, c.Facts = who, title(rest) // its name in its own case: never "QBittorrent"
	default:
		c.Title = brief
	}
	if !a.Since.IsZero() && !slices.ContainsFunc(strings.Fields(c.Facts), func(w string) bool { return strings.EqualFold(w, "since") }) {
		c.Since = words.When(a.Since, now)
	}
	return c
}

// ovMovingOf is "Now downloading": the downloads in the state Downloading,
// in the Downloads page's order, with its titles and bars; nil when none
// moves. Their facts are the glance's: how far, how long and where (the
// bar shows the sizes; the Downloads page says them).
func ovMovingOf(sn *Snapshot, now time.Time) *ovMoving {
	r := sn.InFlight
	if r == nil || r.Counts[inflight.Downloading] == 0 {
		return nil
	}
	m := &ovMoving{N: r.Counts[inflight.Downloading]}
	for _, d := range r.Downloads {
		if d.State != inflight.Downloading {
			continue
		}
		c := dlCellOf(d, now, sn.Taken)
		c.Facts = ovMovingFacts(d, now)
		m.Cells = append(m.Cells, c)
		if len(m.Cells) == ovShownMax {
			break
		}
	}
	return m
}

// ovMovingFacts is a moving download's line on the Overview: "42% · 12
// min", each part only when known (the Downloads page names the client).
func ovMovingFacts(d inflight.Download, now time.Time) string {
	var parts []string
	if p := d.Percent(); p >= 0 {
		parts = append(parts, fmt.Sprintf("%d%%", p))
	}
	if d.ETA.After(now) {
		parts = append(parts, leftText(d.ETA.Sub(now)))
	}
	if len(parts) == 0 {
		return "Size not known"
	}
	return factsJoin(parts)
}

// ovStorageOf is "Storage": the Library page's disks (volumeCards, two
// apps' views of one disk as one), worst first, each with its own free
// space (the card's, which is its first volume's: never another disk's at
// the same mount); two disks at one mount are told apart by their app.
// nil without disks.
func ovStorageOf(sn *Snapshot) *ovStorage {
	if sn.Library == nil || len(sn.Library.Storage) == 0 {
		return nil
	}
	cards := volumeCards(sn.Library.Storage, sn.ForecastFor)
	st := &ovStorage{N: len(cards)}
	titles := map[string]int{}
	for _, c := range cards {
		titles[c.Title]++
	}
	for _, c := range cards[:min(ovShownMax, len(cards))] {
		d := ovDisk{Title: trace.Clean(c.Title), Class: c.Class, Meter: c.Meter, Used: c.Used, Facts: ovFree(c.Facts)}
		if titles[c.Title] > 1 && len(c.Folders) > 0 {
			d.Title += " · " + kindName(c.Folders[0].Service)
		}
		if c.Class != "ok" {
			d.Word = statusLabel(c.Class)
			st.Leads = true
		}
		st.Cells = append(st.Cells, d)
	}
	return st
}

// ovFree is a disk's free space from its Library card's facts: "109 GB
// free" of "109 GB free of 4.0 TB · 3% free" or "109 GB free · size not
// reported" (its meter shows how full it is; the Library page has the
// rest).
func ovFree(facts string) string {
	free, _, _ := strings.Cut(facts, " · ")
	free, _, _ = strings.Cut(free, " of ")
	return free
}

// ovSetupOf is the setup checklist while a step is left (F16): the next
// step first, the other open steps and the done ones folded; nil when
// every step that applies is done and Prowlarr is not missing.
func ovSetupOf(sn *Snapshot, f ChecklistFacts, settings bool) *ovSetup {
	c := sn.Checklist(f)
	if len(c.Open) == 0 && c.Prowlarr == "" {
		return nil
	}
	st := &ovSetup{Progress: c.Progress(), Done: c.Done, Steps: c.Total()}
	if len(c.Open) > 0 {
		st.Next, st.Rest = c.Open[:1], c.Open[1:]
	}
	st.Others = len(st.Rest) + len(st.Done)
	if c.Prowlarr != "" {
		href := "/apps#add"
		if _, ok := specByID("prowlarr"); ok && settings {
			href = "/settings/app?id=" + url.QueryEscape("prowlarr")
		}
		head, facts, _ := strings.Cut(c.Prowlarr, ": ")
		st.Prowlarr = &ovCell{Title: head, Facts: title(facts), Href: href}
	}
	return st
}
