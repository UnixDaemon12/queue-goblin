package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
)

// Demo mode (`queue-goblin demo`, internal/demo): the real pages over
// invented data. Config.Demo puts the demo banner on every page (layout.html)
// and, here, refuses every change. The route table and who may reach each
// route stay exactly as they are: a refused change still needs its session
// and its CSRF token first, so the demo is never more open than a real
// Queue Goblin.

// demoAllowed are the requests, other than GETs, that still run in demo
// mode: signing in and out, and "Check now", which only reads the invented
// data again.
var demoAllowed = map[string]bool{"POST /login": true, "POST /logout": true, "POST /refresh": true}

// DemoRefused is the notice a refused change shows.
const DemoRefused = "Demo: changes are off here. Nothing was saved, changed or sent."

// demoTable is table with every change refused when Config.Demo is set,
// and table itself otherwise. Only handlers change: patterns and access
// levels are the same, so the guard in front of each route still runs.
func (s *Server) demoTable(table []routeEntry) []routeEntry {
	if !s.cfg.Demo {
		return table
	}
	back := map[string]bool{}
	for _, e := range table {
		if method, path, _ := strings.Cut(e.Pattern, " "); method == http.MethodGet && e.Access == Admin {
			back[strings.TrimSuffix(path, "{$}")] = true
		}
	}
	out := slices.Clone(table)
	for i, e := range out {
		method, _, _ := strings.Cut(e.Pattern, " ")
		if method == http.MethodGet || demoAllowed[e.Pattern] {
			continue
		}
		out[i].wrapper, out[i].inner = nil, nil
		if e.Access == Admin {
			out[i].admin = func(w http.ResponseWriter, r *http.Request, v viewer) { s.demoRefuse(w, r, v, back) }
			continue
		}
		out[i].open = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, DemoRefused, http.StatusForbidden) }
	}
	return out
}

// demoRefuse answers a signed-in change in demo mode: the notice as this
// session's one-shot banner, and back to the page the form was on when
// that is one of the signed-in pages (back), else the Overview. The page
// comes from the Referer's path only, checked against that list, so no
// request can send the browser anywhere else.
func (s *Server) demoRefuse(w http.ResponseWriter, r *http.Request, v viewer, back map[string]bool) {
	s.flashes.add(v.key(), action.BannerWarn, DemoRefused)
	dest := "/"
	if u, err := url.Parse(r.Referer()); err == nil && back[u.EscapedPath()] {
		dest = u.EscapedPath()
	}
	if dest == "/settings/app" { // it needs the app's id, which is not kept
		dest = "/settings"
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
