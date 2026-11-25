package server

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// The Links page (roadmap 2.7): what is broken now as problem cards, one
// per cause; links Queue Goblin could not check apart from them; recovered links,
// notes and working links folded below.

func init() {
	registerView("links", func(s *Server) template.FuncMap {
		return template.FuncMap{
			"linksView": func(sn *Snapshot) *linksView { return newLinksView(sn, s.deps.Now()) },
			"linkFold":  func(name, state string, rows []linkRow) linkFold { return linkFold{name, state, rows} },
			"linkLayer": linkLayer,
		}
	})
}

// linksView is the Links page, sorted.
type linksView struct {
	// Broken are the failing and Needs attention links that have not gone
	// quiet, grouped by cause, worst first.
	Broken []linkCard
	// BrokenN counts the links in Broken; Worst is their worst status.
	BrokenN int
	Worst   links.Status
	// Unknown are the links Queue Goblin could not check, grouped the same way:
	// not broken, so neither counted nor titled as broken.
	Unknown  []linkCard
	UnknownN int
	// Recovered are the links whose errors stopped (links.Link.Recovered),
	// newest error first; Notes the other notes; Working the OK links.
	Recovered, Notes, Working []linkRow
	// Facts is the summary line after the broken chip: "11 recovered ·
	// 3 notes · 18 working", the counts that are not zero.
	Facts string
}

// linkCard is one cause's problem card.
type linkCard struct {
	Status links.Status
	Title  string // the ends of a card of one link, else the cause
	// Facts is a card of one link's facts line; a card of several links
	// says how many and its newest error: "6 links · 4 min ago".
	Facts string
	Ends  []string  // a card of several links: a tag for each of the first cardTags
	More  int       // the links past those tags, which only the fold names
	Links []linkRow // each link's details, for the fold
	Hints []string  // each fix once
	// Detail: the fold has something to say (a summary longer than the
	// facts line, layers, evidence, where it runs, a fix, or the links of
	// a group), so the card has one; never an empty fold.
	Detail bool
}

// cardTags bounds the tags on a card of several links, so a cause on
// twelve links is not a wall of tags on a phone.
const cardTags = 4

// linkFold is one fold of the "Other links" section: its name, its status
// class (ok or info, for its shape) and its links.
type linkFold struct {
	Name, State string
	Rows        []linkRow
}

// linkRow is one link with what its cell and its details show.
type linkRow struct {
	links.Link
	Ends  string   // "Sonarr → Deluge"
	Facts string   // "Name not found · 17 h ago"
	Where []string // where the app runs, for Queue Goblin's own links
	// Named: its details name it, as its card holds other links too.
	Named bool
	// Word is its status word when it is named on a card whose chip
	// shows another status ("Needs attention" on a Failing card).
	Word string
	// Said is its summary in full when that says more than Facts.
	Said string
	// Details: there is more to show than the facts line (evidence, a
	// layer that is not OK, a fix, where it runs), so its cell folds.
	Details bool
}

func newLinksView(sn *Snapshot, now time.Time) *linksView {
	if sn == nil {
		return nil
	}
	v := &linksView{}
	row := func(l links.Link) linkRow {
		r := linkRow{Link: l, Ends: trace.Clean(links.Display(l.From) + " → " + links.Display(l.To)), Facts: linkFacts(l, now)}
		if l.From == "gluarr" {
			for _, p := range sn.Placements(l.To) {
				r.Where = append(r.Where, p.Summary)
			}
		}
		shown := l.Cause() // what the facts line says of it
		if shown == "" {
			shown = linkBrief(l.Summary)
		}
		if full := title(strings.TrimSpace(l.Summary)); full != shown {
			r.Said = full
		}
		r.Details = l.Status != links.OK || len(l.Evidence) > 0 || l.Hint != "" || len(r.Where) > 0
		for _, st := range l.Steps {
			r.Details = r.Details || st.Status != probe.OK
		}
		return r
	}
	cards := func(ls []links.Link) (out []linkCard, n int) {
		for _, g := range links.GroupByCause(ls) {
			c := linkCard{Status: g.Status, Hints: g.Hints, Detail: len(g.Hints) > 0}
			for _, l := range g.Links {
				r := row(l)
				if r.Named = len(g.Links) > 1; r.Named {
					r.Said = title(strings.TrimSpace(l.Summary))
					if l.Status != g.Status {
						r.Word = statusLabel(l.Status)
					}
				}
				c.Detail = c.Detail || r.Named || r.Said != "" || len(l.Steps) > 0 || len(l.Evidence) > 0 || len(r.Where) > 0
				c.Links = append(c.Links, r)
			}
			if len(g.Links) == 1 {
				c.Title, c.Facts = c.Links[0].Ends, c.Links[0].Facts
			} else {
				c.Title = linkBrief(g.Says)
				c.Facts = fmt.Sprintf("%d links", len(g.Links))
				if !g.Last.IsZero() {
					c.Facts += " · " + ago(now.Sub(g.Last)) + " ago"
				}
				for _, r := range c.Links[:min(cardTags, len(c.Links))] {
					c.Ends = append(c.Ends, r.Ends)
				}
				c.More = len(c.Links) - len(c.Ends)
			}
			out = append(out, c)
			n += len(g.Links)
		}
		return out, n
	}
	var broken, unknown []links.Link
	for _, l := range sn.Links {
		switch {
		case l.Recovered(now):
			v.Recovered = append(v.Recovered, row(l))
		case l.Status == links.OK:
			v.Working = append(v.Working, row(l))
		case l.Status == links.Info:
			v.Notes = append(v.Notes, row(l))
		case l.Status == links.Unknown:
			unknown = append(unknown, l)
		default:
			broken = append(broken, l)
		}
	}
	sort.SliceStable(v.Recovered, func(i, j int) bool { return v.Recovered[i].LastError.After(v.Recovered[j].LastError) })
	v.Broken, v.BrokenN = cards(broken)
	v.Unknown, v.UnknownN = cards(unknown)
	if len(v.Broken) > 0 {
		v.Worst = v.Broken[0].Status
	}
	var facts []string
	for _, n := range []struct {
		n         int
		one, many string
	}{{len(v.Recovered), "recovered", "recovered"}, {len(v.Notes), "note", "notes"}, {len(v.Working), "working", "working"}} {
		if n.n > 0 {
			facts = append(facts, fmt.Sprintf("%d %s", n.n, map[bool]string{true: n.one, false: n.many}[n.n == 1]))
		}
	}
	v.Facts = strings.Join(facts, " · ")
	return v
}

// linkFacts is a link's facts line: its cause in plain words, else the
// first clause of its summary, then when its newest error was.
func linkFacts(l links.Link, now time.Time) string {
	s := l.Cause()
	if s == "" {
		s = linkBrief(l.Summary)
	}
	if !l.LastError.IsZero() {
		s += " · " + ago(now.Sub(l.LastError)) + " ago"
	}
	return s
}

// briefWords bounds a facts line (design page rule 2).
const briefWords = 12

// linkBrief is the start of a summary for a facts line: its first clause
// (up to ". ", "; " or " ("), at most briefWords words with an ellipsis
// when it cut, never cut inside a bracket, with a capital first.
func linkBrief(s string) string {
	s = strings.TrimSpace(s)
	for _, brk := range []string{". ", "; ", " ("} {
		if i := strings.Index(s, brk); i >= 0 {
			s = s[:i]
		}
	}
	if w := strings.Fields(s); len(w) > briefWords {
		s = strings.Join(w[:briefWords], " ")
		if strings.Count(s, "(") > strings.Count(s, ")") {
			s = strings.TrimSpace(s[:strings.LastIndex(s, "(")])
		}
		s += "…"
	}
	return title(s)
}

// linkLayer names a layer Queue Goblin tested as people write it: "DNS", "TLS",
// "HTTP"; any other is left as it is.
func linkLayer(layer string) string {
	switch l := strings.ToLower(layer); l {
	case "dns", "tcp", "tls", "http", "api":
		return strings.ToUpper(l)
	case "app":
		return "App"
	}
	return layer
}
