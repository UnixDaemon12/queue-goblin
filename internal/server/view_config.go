package server

import (
	"html/template"
	"sort"

	"github.com/UnixDaemon12/queue-goblin/internal/setup"
)

// The Config page (roadmap 2.8): the counts in severity order, then a
// section per app with a cell per setting to change, its notes and fine
// settings folded. When nothing needs changing it says so once instead of
// the counts. feat/locks adds a Locks section later.

func init() {
	registerView("config", func(*Server) template.FuncMap {
		return template.FuncMap{"configView": newConfigView}
	})
}

// configView is the Config page, sorted.
type configView struct {
	// Every count counts settings, as the cells show them: a setting an
	// app repeats word for word is one cell with "×N", and counts once,
	// as the Config tab's badge counts it. Checked counts every setting;
	// ToChange the failing and Needs attention ones, the badge's number
	// (a test holds the two equal), and Worst is their worst status,
	// for the header's chip; Unknown the ones Queue Goblin could not read, which
	// the summary says apart.
	Checked, ToChange, Unknown int
	Worst                      string
	// Calm: nothing to change and nothing that could not be read, so the
	// page says "All settings fine" instead of the counts.
	Calm  bool
	Stats []configStat
	Apps  []configApp
}

// configStat is one count: a status class ("" when the count is zero or
// fine, so nothing calm is coloured) and its word.
type configStat struct {
	N            int
	Class, Label string
}

// configApp is one app's checks: the settings to change (failing, Needs
// attention and unknown, worst first, as the report orders them), its
// notes and its fine settings, with how many cells each fold holds.
type configApp struct {
	App                 string
	Change, Notes, Fine []configSetting
	NotesN, FineN       int
}

// configSetting is one cell: what it shows of a check, and how many checks
// in the app showed exactly the same (page rule 8: a repeat is a count, not
// another cell). Its fields are its own, not an embedded setup.Check, as a
// template reads an embedded field through a costly lookup.
type configSetting struct {
	Name, Have, Want, Status, Why, Where, Source string
	N                                            int
}

func newConfigView(r *setup.Report) configView {
	var v configView
	var c setup.StatusSum // cells, not checks: a repeat counts once
	for _, app := range r.Apps {
		a := configApp{App: app}
		// A cell's status picks its list, so its index there is enough.
		at := map[configSetting]int{}
		for _, ch := range r.Checks {
			if ch.App != app {
				continue
			}
			list := &a.Change
			switch ch.Status {
			case "ok":
				list = &a.Fine
			case "info":
				list = &a.Notes
			}
			k := configSetting{Name: ch.Name, Have: ch.Have, Want: ch.Want, Status: ch.Status, Why: ch.Why, Where: ch.Where, Source: ch.Source}
			if i, ok := at[k]; ok {
				(*list)[i].N++
				continue
			}
			at[k] = len(*list)
			k.N = 1
			*list = append(*list, k)
			switch ch.Status {
			case "fail":
				c.Fail++
			case "warn":
				c.Warn++
			case "info":
				c.Info++
			case "ok":
				c.OK++
			default:
				c.Unknown++
			}
		}
		a.NotesN, a.FineN = len(a.Notes), len(a.Fine)
		sort.SliceStable(a.Change, func(i, j int) bool { return order[a.Change[i].Status] > order[a.Change[j].Status] })
		v.Apps = append(v.Apps, a)
	}
	v.Checked, v.ToChange, v.Unknown = c.Fail+c.Warn+c.Unknown+c.Info+c.OK, c.Fail+c.Warn, c.Unknown
	switch {
	case c.Fail > 0:
		v.Worst = "fail"
	case c.Warn > 0:
		v.Worst = "warn"
	}
	v.Calm = v.ToChange == 0 && v.Unknown == 0 && len(r.Errors) == 0
	for _, s := range []struct {
		n            int
		class, label string
	}{{c.Fail, "fail", "Failing"}, {c.Warn, "warn", "Needs attention"}, {c.Unknown, "unknown", "Unknown"},
		{c.Info, "info", "Notes"}, {c.OK, "", "Fine"}} {
		if s.n == 0 && s.class == "unknown" {
			continue // shown only when there is one
		}
		if s.n == 0 {
			s.class = ""
		}
		v.Stats = append(v.Stats, configStat{s.n, s.class, s.label})
	}
	return v
}
