package server

import (
	"html/template"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// The shell (roadmap 2.0, components C1 and C3): five places and the gear
// in the top bar, a tab bar at the bottom of a phone, and the tabs of the
// place a page is in. A place only groups pages: every URL stays.
//
// The badges count what the Overview lists under "Needs you", grouped the
// Overview's way (Groups), so a badge and the Overview never disagree
// (B5); a stuck cause counts its downloads, as the line and the Stuck page
// do. placeCounts is that one count: when the Overview lists "Needs you"
// by place (roadmap 2.1), it counts with placeCounts and areaPage too.

// shellPlace is one place in the top bar, or the gear.
type shellPlace struct {
	Name, Icon string
	pages      []string    // its pages' Nav; the first is where it leads
	tabs       [][2]string // nav, name; nil for a place of one page
	badge      bool        // whether it shows a badge
}

// Href is where the place leads: its first page.
func (p shellPlace) Href() string { return navHref(p.pages[0]) }

// navHref is the URL of the page a Nav names.
func navHref(nav string) string {
	if nav == "overview" {
		return "/"
	}
	return "/" + nav
}

// gearTabs are the gear's pages: Settings, and Account and Paired tools
// inside it (s1-wiring: Paired tools).
var gearTabs = [][2]string{{"settings", "Settings"}, {"account", "Account"}, {"paired", "Paired tools"}}

// shellPlaces are the five places, then the gear. The tabs of the four
// places with more than one page are the design system's (subnavPlaces),
// so the two never disagree.
func shellPlaces() []shellPlace {
	out := []shellPlace{{Name: "Overview", Icon: "home", pages: []string{"overview"}}}
	icons := map[string]string{"Downloads": "download", "Library": "library", "Stack": "stack", "Tools": "tools"}
	for _, p := range subnavPlaces {
		sp := shellPlace{Name: p.label, Icon: icons[p.label], tabs: p.tabs, badge: p.label != "Tools"}
		for _, t := range p.tabs {
			sp.pages = append(sp.pages, t[0])
		}
		out = append(out, sp)
	}
	return append(out, shellPlace{Name: "Settings", Icon: "gear", pages: []string{"settings", "account", "paired"}, tabs: gearTabs, badge: true})
}

// areaPage is the page each of the Overview's "Needs you" groups (areas in
// line.go, and "Queue Goblin" for a stale look) belongs to; its count goes on
// that page's tab and its place. A certificate is an app's, so it counts
// on Apps; the stale look is the Overview's own, which has no badge.
var areaPage = map[string]string{
	"Links": "links", "Certificates": "apps", "Indexers": "indexers", "Config": "config", "Apps": "apps", "Hosts": "apps",
	"Downloads": "downloads", "Stuck": "stuck", "Library": "library", "Requests": "requests",
	"Access": "account", "Queue Goblin": "overview", "Pairing": "paired", // s1-wiring: pairing's alerts
}

// placeCount is how many of a page's or place's items need a person, by
// status.
type placeCount struct{ Fail, Warn, Unknown int }

func (c *placeCount) add(status string, n int) {
	switch status {
	case "fail":
		c.Fail += n
	case "warn":
		c.Warn += n
	default: // as Snapshot.Overview counts them
		c.Unknown += n
	}
}

func (c placeCount) plus(d placeCount) placeCount {
	return placeCount{c.Fail + d.Fail, c.Warn + d.Warn, c.Unknown + d.Unknown}
}

// Total is every item.
func (c placeCount) Total() int { return c.Fail + c.Warn + c.Unknown }

// Status is the worst: fail, warn, unknown, or "" for none.
func (c placeCount) Status() string {
	switch {
	case c.Fail > 0:
		return "fail"
	case c.Warn > 0:
		return "warn"
	case c.Unknown > 0:
		return "unknown"
	}
	return ""
}

// Words say the count for a screen reader: "2 failing, 1 needs attention".
func (c placeCount) Words() string {
	var parts []string
	if c.Fail > 0 {
		parts = append(parts, strconv.Itoa(c.Fail)+" failing")
	}
	if c.Warn == 1 {
		parts = append(parts, "1 needs attention")
	} else if c.Warn > 1 {
		parts = append(parts, strconv.Itoa(c.Warn)+" need attention")
	}
	if c.Unknown > 0 {
		parts = append(parts, strconv.Itoa(c.Unknown)+" unknown")
	}
	return strings.Join(parts, ", ")
}

// placeCounts counts needs, the Overview's "Needs you" items, by page,
// after the Overview's own grouping (Groups drops an item that reads the
// same as another), so a badge says the number the Overview shows, apart
// from Coming up's warning, which the Overview adds and no badge counts. A stuck
// cause (its key "stuck:" and the cause's code, from Snapshot.Attention)
// counts each of its downloads in sn by the download's own verdict: the
// line says "4 stuck" and the Stuck page lists 4, where the cause is one
// item that says "4 downloads".
func placeCounts(needs []Attention, sn *Snapshot) map[string]placeCount {
	stuck := map[string]placeCount{}
	if sn != nil {
		for _, g := range sn.Stuck.Groups {
			var c placeCount
			for _, it := range g.Items {
				if it.Verdict.Severity == trace.SevFail {
					c.Fail++
				} else {
					c.Warn++ // stuck.Build keeps only warn and fail
				}
			}
			stuck["stuck:"+g.Code] = c
		}
	}
	out := map[string]placeCount{}
	for _, g := range Groups(needs, math.MaxInt) {
		page, ok := areaPage[g.Name]
		if !ok {
			continue
		}
		c := out[page]
		for _, a := range g.Items {
			if d, ok := stuck[a.Key]; ok && d.Total() > 0 {
				c = c.plus(d)
			} else {
				c.add(a.Status, 1)
			}
		}
		out[page] = c
	}
	return out
}

// shellNeeds are the items the Overview lists under "Needs you", as the
// overview page picks them: with no app set up, only Queue Goblin's own access
// warnings that are not notes, whatever an old look holds; then, once
// there is a look, its items and those warnings, as Snapshot.Overview
// merges them; before the first look, nothing ("Looking at your stack").
func shellNeeds(sn *Snapshot, setup bool, now time.Time, access []Attention) []Attention {
	var needs []Attention
	switch {
	case setup:
	case sn != nil:
		needs, _ = sn.Attention(now)
	default:
		return nil
	}
	for _, a := range access {
		if a.Status != "info" {
			needs = append(needs, a)
		}
	}
	return needs
}

// badgeView is what a badge shows; N 0 shows none. Past 99 it shows
// "99+" (three digits push a tab off a phone's row); Words keep the count.
type badgeView struct {
	N            int
	Class, Words string
}

// Shown is the number on the badge.
func (b badgeView) Shown() string {
	if b.N > 99 {
		return "99+"
	}
	return strconv.Itoa(b.N)
}

func badgeOfCount(c placeCount) badgeView {
	return badgeView{N: c.Total(), Class: c.Status(), Words: c.Words()}
}

// placeView is one place, or the gear, in the top bar. Current is its
// aria-current: "page" when it leads to this very page, "true" on another
// of its pages (WAI-ARIA: the current item of a set), "" elsewhere.
type placeView struct {
	Name, Href, Icon string
	Current          string
	Badge            badgeView
}

// tabView is one tab of a place.
type tabView struct {
	Name, Href string
	Current    bool
	Badge      badgeView
}

// tabsView is the tabs of the place a page is in.
type tabsView struct {
	Label string
	Tabs  []tabView
}

// shellView is the shell of one page: the places, the gear and the tabs.
type shellView struct {
	Places   []placeView
	Gear     placeView
	Tabs     *tabsView
	Insecure bool // the "Not secure" chip (page.Insecure, render's own test)
}

// buildShell is the shell for the page nav, from the counts by page. A
// child page (one app's settings, under Settings) is in its place but not
// one of its tabs, so it shows none: its crumb leads back.
func buildShell(nav string, child, insecure bool, counts map[string]placeCount) *shellView {
	v := &shellView{Insecure: insecure}
	for _, p := range shellPlaces() {
		var c placeCount
		current := false
		for _, pg := range p.pages {
			c = c.plus(counts[pg])
			current = current || pg == nav
		}
		pv := placeView{Name: p.Name, Href: p.Href(), Icon: p.Icon}
		switch {
		case current && nav == p.pages[0] && !child:
			pv.Current = "page"
		case current:
			pv.Current = "true"
		}
		if p.badge {
			pv.Badge = badgeOfCount(c)
		}
		if p.Name == "Settings" {
			v.Gear = pv
		} else {
			v.Places = append(v.Places, pv)
		}
		if current && !child && len(p.tabs) > 1 {
			tv := &tabsView{Label: p.Name}
			for _, t := range p.tabs {
				tab := tabView{Name: t[1], Href: navHref(t[0]), Current: t[0] == nav}
				if p.badge {
					tab.Badge = badgeOfCount(counts[t[0]])
				}
				tv.Tabs = append(tv.Tabs, tab)
			}
			v.Tabs = tv
		}
	}
	return v
}

// shellTemplate is web/shell.html. It is drawn apart from the pages, so a
// page view writes the finished shell in one piece instead of drawing it
// again each time.
var shellTemplate = sync.OnceValues(func() (*template.Template, error) {
	return template.New("shell.html").Funcs(template.FuncMap{"asset": assetPath}).ParseFS(webFS, "web/shell.html")
})

// shellKey is one drawn shell: the page, whether it is a child page, and
// whether the chip shows.
type shellKey struct {
	nav             string
	child, insecure bool
}

// shellCache keeps the drawn shells of one snapshot: counting walks the
// whole snapshot, and every page view shows the shell. It counts and draws
// again when the snapshot, the access warnings or whether any app is set
// up change, and once a minute, since a stale look and a certificate's
// days left depend on the time. It knows the snapshot by a weak pointer,
// so it never keeps an old one alive.
type shellCache struct {
	mu     sync.Mutex
	snap   weak.Pointer[Snapshot]
	minute int64
	setup  bool
	access []Attention
	counts map[string]placeCount
	hidden map[string]struct{}
	drawn  map[shellKey]template.HTML
}

func (c *shellCache) shell(s *Server, p page) (template.HTML, error) {
	now, sn := s.deps.Now(), p.Snapshot
	access, setup := s.accessAttention(), s.needsSetup()
	hidden := p.snoozed
	c.mu.Lock()
	defer c.mu.Unlock()
	if ws := weak.Make(sn); c.drawn == nil || ws != c.snap || now.Unix()/60 != c.minute || setup != c.setup || !slices.Equal(access, c.access) || !maps.Equal(hidden, c.hidden) {
		c.snap, c.minute, c.setup, c.access = ws, now.Unix()/60, setup, access
		c.hidden = hidden
		c.counts = placeCounts(withoutSnoozes(shellNeeds(sn, setup, now, access), hidden), sn)
		c.drawn = map[shellKey]template.HTML{}
	}
	k := shellKey{p.Nav, childPage(p), p.Insecure}
	if h, ok := c.drawn[k]; ok {
		return h, nil
	}
	tpl, err := shellTemplate()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "shell", buildShell(k.nav, k.child, k.insecure, c.counts)); err != nil {
		return "", err
	}
	h := template.HTML(b.String()) // drawn by html/template above, so escaped
	c.drawn[k] = h
	return h, nil
}

// childPage reports whether p is a page under one of its place's tabs
// rather than the tab's own page: its title is not the tab's name ("Sonarr
// settings" under Settings). A test checks every tab's own page still
// shows its tabs.
func childPage(p page) bool {
	for _, pl := range shellPlaces() {
		for _, t := range pl.tabs {
			if t[0] == p.Nav {
				return p.Title != t[1]
			}
		}
	}
	return false
}

// shellFuncs are the shell's template funcs: "shell" is the drawn shell of
// a page, from its Nav, Title, Snapshot and Insecure. layout.html calls it
// only for a signed-in page (one with a CSRF token), so nothing it counts
// reaches anyone who is not signed in. "accessLine" is an access warning's
// line on Account.
func shellFuncs(s *Server) template.FuncMap {
	c := &shellCache{}
	return template.FuncMap{
		"shell":      func(p page) (template.HTML, error) { return c.shell(s, p) },
		"accessLine": accessLine,
	}
}

// accessLines say in a few plain words what each of Queue Goblin's own access
// warnings (readTokenAttention, labelsAttention, alertsAttention) leaves
// open, for its cell on Account; the warning's whole text, with the
// setting that closes it, is in the cell's fold.
var accessLines = map[string]string{
	"Read token": "Also opens the API",
	"Metrics":    "Shows names, not IDs",
	"Alerts":     "Full messages leave the LAN",
}

// accessLine is a's line on Account: accessLines, or its brief for a
// warning without one.
func accessLine(a Attention) string {
	if l, ok := accessLines[a.Who]; ok {
		return l
	}
	return a.Brief()
}

func init() { registerView("the shell (places.go)", shellFuncs) }
