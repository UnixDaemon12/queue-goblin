package server

import (
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Stuck page: what stuck.html shows, worked out once per
// view. The header counts the stuck downloads by their own verdict, as the
// Downloads tab's badge does (placeCounts); each cause is a section with
// its chip and count, a cell per download (its title, app, client and
// when it was added; the release name, indexer and a possible wrong
// release in its fold), and one "What to check" fold with the cause's hint
// and what its downloads share.

func init() {
	registerView("stuck", func(s *Server) template.FuncMap {
		return template.FuncMap{"stuckView": func(fix *fixitView) stuckView { return stuckViewOf(fix.snap, s.deps.Now(), fix) }}
	})
}

// stuckView is the Stuck page.
type stuckView struct {
	Chips  []libChip
	Facts  string
	Groups []stuckGroup
	Errors []stuckErr
}

// stuckErr is a source that could not be read: its app, then why.
type stuckErr struct{ Title, Sub string }

// stuckGroup is one cause: its section.
type stuckGroup struct {
	Class, Title, Hint string
	Patterns           []string
	Items              []stuckCell
}

// stuckCell is one stuck download, in its own verdict's class. Chip is set
// only when that differs from its cause's chip, so the word is never lost.
type stuckCell struct {
	Class, Title, Facts, Release, Indexer, Mismatch, Chip string
	RemoveApp, RemoveNote                                 string
	RemoveID                                              int
}

// stuckClass is a verdict's status class.
func stuckClass(s trace.Severity) string {
	if s == trace.SevFail {
		return "fail"
	}
	return "warn" // stuck.Build keeps only warn and fail
}

func stuckViewOf(sn *Snapshot, now time.Time, fix *fixitView) stuckView {
	var v stuckView
	if sn == nil {
		return v
	}
	r := sn.Stuck
	downloads, offers := stuckRemovalOptions(r, fix)
	fail, warn := 0, 0
	for _, g := range r.Groups {
		cls := stuckClass(g.Severity)
		sg := stuckGroup{Class: cls, Title: trace.Clean(g.Title), Hint: trace.Clean(g.Hint)}
		for _, p := range g.Patterns {
			sg.Patterns = append(sg.Patterns, title(trace.Clean(p)))
		}
		for _, it := range g.Items {
			own := stuckClass(it.Verdict.Severity)
			if own == "fail" {
				fail++
			} else {
				warn++
			}
			cell := stuckCellOf(it, own, cls, now)
			if key := stuckDownload(it); downloads[key] > 0 {
				first := downloads[key]
				offered := offers[action.Target{Do: action.Queue, App: key.app, What: action.WhatQueue, Item: first}]
				switch {
				case key.protocol == "usenet" && it.Entry.ID == first:
					cell.RemoveNote = "Usenet downloads: Queue Goblin can't prove this download's folder holds nothing else. Remove it in " + key.app.Name() + "."
				case key.protocol == "torrent" && it.Entry.ID == first && fix.CanAct():
					cell.RemoveNote = fix.Recent(string(key.app), string(action.QueueEntry), first)
					if cell.RemoveNote == "" && offered {
						cell.RemoveApp, cell.RemoveID = string(key.app), first
					}
				case key.protocol == "torrent" && offered:
					cell.RemoveNote = "Part of the same download."
				}
			}
			sg.Items = append(sg.Items, cell)
		}
		v.Groups = append(v.Groups, sg)
	}
	if fail > 0 {
		v.Chips = append(v.Chips, libChip{"fail", strconv.Itoa(fail) + " failing"})
	}
	if warn > 0 {
		v.Chips = append(v.Chips, libChip{"warn", library.Plural(warn, "needs", "need") + " attention"})
	}
	var facts []string
	for _, app := range []string{"sonarr", "radarr"} {
		if n := r.PerService[app]; n > 0 {
			facts = append(facts, title(app)+" "+strconv.Itoa(n))
		}
	}
	v.Facts = strings.Join(facts, " · ")
	v.Errors = unreadCells(r.Errors)
	return v
}

// The snapshot omits download IDs. The live preview resolves the exact pack.
type stuckDownloadKey struct {
	app                     action.App
	client, title, protocol string
}

func stuckDownload(it stuck.Item) stuckDownloadKey {
	return stuckDownloadKey{action.App(strings.ToLower(it.Service)), it.Entry.Client, it.Entry.Title, it.Entry.Protocol}
}

func stuckRemovalOptions(report stuck.Report, fix *fixitView) (map[stuckDownloadKey]int, map[action.Target]bool) {
	if fix == nil || !fix.On || !fix.s.cfg.Actions.Has(action.Queue) {
		return nil, nil
	}
	first := make(map[stuckDownloadKey]int)
	for _, group := range report.Groups {
		for _, item := range group.Items {
			key := stuckDownload(item)
			id := item.Entry.ID
			if (key.app != action.Sonarr && key.app != action.Radarr) ||
				(key.protocol != "torrent" && key.protocol != "usenet") || id <= 0 || id > 1<<31-1 {
				continue
			}
			if old := first[key]; old == 0 || id < old {
				first[key] = id
			}
		}
	}
	offers := make(map[action.Target]bool)
	if fix.CanAct() && len(first) > 0 {
		for _, target := range fix.offeredTargets().Targets {
			if target.Do == action.Queue && target.What == action.WhatQueue {
				target.ExternalID, target.Wanted = 0, 0
				offers[target] = true
			}
		}
	}
	return first, offers
}

// stuckCellOf is one download's cell.
func stuckCellOf(it stuck.Item, own, group string, now time.Time) stuckCell {
	e := it.Entry
	facts := []string{title(it.Service)}
	if e.Client != "" {
		facts = append(facts, trace.Clean(e.Client))
	}
	if w := words.When(e.Added, now); w != "" {
		facts = append(facts, "added "+w)
	}
	c := stuckCell{Class: own, Title: trace.Clean(it.Label()), Facts: factsJoin(facts), Release: trace.Clean(e.Title), Indexer: trace.Clean(e.Indexer), Mismatch: trace.Clean(it.Mismatch)}
	if own != group {
		c.Chip = own
	}
	return c
}
