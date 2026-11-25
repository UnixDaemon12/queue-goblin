package server

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
)

// The design system's template funcs. The partials in
// layout.html ("chip", "state", "empty") use them; pages use the
// partials. Each page adds its own funcs with registerView in their
// view_<page>.go, never in the funcs literal in server.go.

// uiFuncs are the design system's own template funcs.
func uiFuncs(*Server) template.FuncMap {
	return template.FuncMap{
		// asset is the immutable path of an embedded static file (static.go).
		"asset":      assetPath,
		"stateOf":    stateOf,
		"chipOf":     chipOf,
		"emptyState": func(title, sub string) emptyView { return emptyView{Title: title, Sub: sub} },
	}
}

// itemState is one word from the closed list of item states (roadmap
// 1.5): downloads, requests and Trace steps. Class is its status colour;
// Key picks its shape in style.css (.s-<key>).
type itemState struct{ Key, Class, Label string }

// itemStates is the closed list. A word not in it renders as Unknown.
var itemStates = map[string]itemState{}

func init() {
	for _, s := range []itemState{
		{"downloading", "info", "Downloading"}, {"waiting", "unknown", "Waiting"}, {"paused", "unknown", "Paused"},
		{"stalled", "warn", "Stalled"}, {"importing", "info", "Importing"}, {"stuck", "fail", "Stuck"},
		{"recovered", "ok", "Recovered"}, {"snoozed", "unknown", "Snoozed"},
		{"requested", "unknown", "Requested"}, {"approved", "info", "Approved"}, {"searching", "info", "Searching"},
		{"imported", "info", "Imported"}, {"available", "ok", "Available"}, {"declined", "unknown", "Declined"},
		{"failed", "fail", "Failed"},
	} {
		itemStates[s.Key] = s
	}
}

// stateOf looks a state word up, in any case.
func stateOf(word any) itemState {
	if s, ok := itemStates[strings.ToLower(strings.TrimSpace(fmt.Sprint(word)))]; ok {
		return s
	}
	return itemState{"unknown", "unknown", "Unknown"}
}

// chipView is a status chip's colour class and word.
type chipView struct{ Class, Label string }

// chipOf is the chip for a status (roadmap 1.5). Unlike today's pill, a
// word it does not know (a typo, an item state meant for "state") shows
// as Unknown, never as a calm OK.
func chipOf(status any) chipView {
	switch s := fmt.Sprint(status); s {
	case "fail", "warn", "info", "unknown", "ok":
		return chipView{s, statusLabel(s)}
	}
	return chipView{"unknown", "Unknown"}
}

// emptyView is what the "empty" partial shows: a positive one-liner.
type emptyView struct{ Title, Sub string }

// subnavPlaces are the places whose pages have tabs (roadmap 2.0, C3);
// Overview and Settings have none. The shell (places.go) draws the tabs
// above every page of a place; pages never draw them.
var subnavPlaces = []struct {
	label string
	tabs  [][2]string // nav, name
}{
	{"Downloads", [][2]string{{"downloads", "Downloads"}, {"stuck", "Stuck"}}},
	{"Library", [][2]string{{"library", "Library"}, {"requests", "Requests"}}},
	{"Stack", [][2]string{{"apps", "Apps"}, {"links", "Links"}, {"config", "Config"}, {"indexers", "Indexers"}}},
	{"Tools", [][2]string{{"trace", "Trace"}, {"profiles", "Profiles"}, {"history", "History"}}},
}

// viewReg is one page's template funcs.
type viewReg struct {
	page  string
	funcs func(*Server) template.FuncMap
}

// views are the pages' template funcs, in registration order.
var views []viewReg

// registerView adds a page's template funcs; call it from an init in
// view_<page>.go. A name that another view, the design system or the
// funcs literal in server.go already has stops the start (mergeFuncs), so
// no page can change another's func by accident.
func registerView(page string, funcs func(*Server) template.FuncMap) {
	views = append(views, viewReg{page, funcs})
}

// The design system's own funcs are the first registration.
func init() { registerView("the design system (ui.go)", uiFuncs) }

// addUIFuncs adds the registered funcs, the design system's first, to the
// funcs parse built.
func (s *Server) addUIFuncs(base template.FuncMap) error { return mergeFuncs(s, base, views) }

// mergeFuncs adds each registration's funcs to base, and refuses a name
// that is already there.
func mergeFuncs(s *Server, base template.FuncMap, regs []viewReg) error {
	owner := map[string]string{}
	for name := range base {
		owner[name] = "server.go"
	}
	for _, r := range regs {
		fm := r.funcs(s)
		names := make([]string, 0, len(fm))
		for name := range fm {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if was, dup := owner[name]; dup {
				return fmt.Errorf("template func %q of %s is already defined by %s", name, r.page, was)
			}
			owner[name] = r.page
			base[name] = fm[name]
		}
	}
	return nil
}
