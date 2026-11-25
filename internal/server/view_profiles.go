package server

import (
	"fmt"
	"html/template"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Profiles page (roadmap 2.11): the form (the release name, then the
// app and profile, then the size and protocol), and after a check the
// verdict for the run, a cell per app (its chip, the item and the reason,
// the checks folded), what Queue Goblin cannot check folded once, and the
// profile check: a count when nothing is wrong, else a cell per setting
// that cannot work, its consequence folded. A plain visit asks the apps
// nothing (perf fix 7, profilesPage).

func init() {
	registerView("profiles", func(*Server) template.FuncMap {
		return template.FuncMap{"profilesOf": profilesOf}
	})
}

// profileReasonWords is how many words a cell's reason shows; the whole
// reason is in its fold.
const profileReasonWords = 14

// profileHeadWords is how many words a finding's cell shows; the whole
// finding is in its fold.
const profileHeadWords = 12

// verdictRE is a summary's opening verdict ("Sonarr would not grab it. ",
// "Queue Goblin cannot tell. "), which the cell's chip says instead.
var verdictRE = regexp.MustCompile(`^(?:\S+ would (?:not )?grab it(?: as an upgrade)?|Queue Goblin cannot tell)[.:] `)

// profileCell is one app's answer.
type profileCell struct {
	App, Item, Reason, Why string
	Class, Label           string // the chip: decisionPill and decisionLabel
	Profile, Quality       string
	Parts                  string // "Dolby Vision -1000, English +200"
	WhatIf                 bool
	Score                  int
	Checks                 []profile.Check
}

// profileFinding is one profile setting that cannot work: the fact (Head)
// and what follows from it (Why), split where the sentence says "so".
type profileFinding struct {
	App, Profile, Head, Why, Status string
}

// profilesResult is what the page shows of a check.
type profilesResult struct {
	Verdict    string
	Cells      []profileCell
	NotChecked []string         // each different text once
	Profiles   int              // profiles checked
	Findings   []profileFinding // the worst first
}

// profilesOf lays a check out for the page.
func profilesOf(pv profilesView) profilesResult {
	r := profilesResult{Profiles: len(pv.Outcome.Profiles)}
	if !pv.Ran {
		return r
	}
	var grab []string
	upgrade, reject := false, 0
	seen := map[string]bool{}
	for _, v := range pv.Outcome.Verdicts {
		app := words.App(v.Service)
		if app == "" {
			app = title(v.Service)
		}
		c := profileCell{App: app, Class: decisionPill(v.Decision), Label: decisionLabel(v.Decision), Profile: trace.Clean(v.Profile),
			Quality: trace.Clean(v.Quality), Score: v.Score, WhatIf: v.WhatIf, Checks: v.Checks, Item: trace.Clean(v.Item)}
		var parts []string
		for _, p := range v.Parts {
			parts = append(parts, fmt.Sprintf("%s %+d", trace.Clean(p.Name), p.Score))
		}
		c.Parts = strings.Join(parts, ", ")
		reason := v.Summary
		if m := verdictRE.FindStringIndex(reason); m != nil && m[1] < len(reason) { // the chip says it
			r, size := utf8.DecodeRuneInString(reason[m[1]:])
			reason = string(unicode.ToUpper(r)) + reason[m[1]+size:]
		}
		if c.Item == "" {
			c.Item = "No library match"
			for _, ch := range v.Checks { // how the app read the name says more
				if ch.Name == "Library match" && ch.Status == profile.Fail {
					reason = ch.Detail
				}
			}
		}
		reason = trace.Clean(reason)
		var cut bool
		if c.Reason, cut = firstWords(reason, profileReasonWords); cut || len(strings.Fields(reason)) > phoneFactWords {
			c.Why = reason // cut, or more than a phone's two lines may show
		}
		switch v.Decision {
		case profile.Grab, profile.Upgrade:
			grab = append(grab, app)
			upgrade = v.Decision == profile.Upgrade
		case profile.Reject:
			reject++
		}
		if nc := trace.Clean(v.NotChecked); nc != "" && !seen[nc] {
			seen[nc] = true
			r.NotChecked = append(r.NotChecked, nc)
		}
		r.Cells = append(r.Cells, c)
	}
	n := len(r.Cells)
	switch {
	case n == 0:
	case len(grab) == 1 && n == 1 && upgrade:
		r.Verdict = grab[0] + " would grab it as an upgrade"
	case len(grab) > 0:
		r.Verdict = strings.Join(grab, " and ") + " would grab it"
	case reject == n && n == 1:
		r.Verdict = r.Cells[0].App + " would not grab it"
	case reject == n:
		r.Verdict = "Neither would grab it"
	default:
		r.Verdict = "Queue Goblin cannot tell"
	}

	for _, f := range pv.Outcome.Findings {
		app := words.App(f.Service)
		if app == "" {
			app = title(f.Service)
		}
		pf := profileFinding{App: app, Profile: trace.Clean(f.Profile), Status: pillClass(f.Status)}
		pf.Head, pf.Why = splitFinding(trace.Clean(f.Summary))
		if short, cut := firstWords(pf.Head, profileHeadWords); cut || len(strings.Fields(pf.Head)) > phoneFactWords {
			pf.Head, pf.Why = short, trace.Clean(f.Summary)
		}
		r.Findings = append(r.Findings, pf)
	}
	sort.SliceStable(r.Findings, func(i, j int) bool { return journal.Rank(r.Findings[i].Status) > journal.Rank(r.Findings[j].Status) })
	return r
}

// splitFinding splits a finding at its first ", so " (the fact, then what
// follows from it) or else its first ": ", so the cell shows the fact and
// its fold the rest; a sentence with neither is all fact.
func splitFinding(s string) (head, why string) {
	for _, sep := range []string{", so ", ": "} {
		if h, rest, ok := strings.Cut(s, sep); ok && rest != "" {
			if sep == ", so " {
				rest = "so " + rest
			}
			r, size := utf8.DecodeRuneInString(rest)
			return h, string(unicode.ToUpper(r)) + rest[size:]
		}
	}
	return s, ""
}
