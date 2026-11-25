package server

import (
	"html/template"
	"strings"
)

// The History page's template funcs; the page itself is built in
// history.go.

func init() {
	registerView("history", func(*Server) template.FuncMap {
		return template.FuncMap{"histPlace": histPlace, "histNone": histNone}
	})
}

// histPlaces name Queue Goblin's pages, for the link in a folded cell.
var histPlaces = map[string]string{"/": "Overview", "/downloads": "Downloads", "/stuck": "Stuck", "/library": "Library",
	"/requests": "Requests", "/apps": "Apps", "/links": "Links", "/config": "Config", "/indexers": "Indexers",
	"/settings": "Settings", "/account": "Account", "/history": "History", "/trace": "Trace", "/profiles": "Profiles"}

// histPlace is the link text for one of Queue Goblin's pages: "Open Links".
func histPlace(href string) string {
	path, _, _ := strings.Cut(href, "?")
	path, _, _ = strings.Cut(path, "#")
	if name, ok := histPlaces[path]; ok {
		return "Open " + name
	}
	return "Open the page"
}

// histNone says that a page has no cells: "No problems in the last 7
// days", "Nothing older".
func histNone(show string, older bool) string {
	what := map[string]string{histProblems: "No problems", histChanges: "No changes"}[show]
	switch {
	case older && what == "":
		return "Nothing older"
	case older:
		return what + " before this"
	case what == "":
		return "Nothing in the last 7 days"
	}
	return what + " in the last 7 days"
}
