package server

import (
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Requests page: what requests.html shows, worked out once
// per view. The header counts what Seerr's findings say needs someone,
// worst first, and names the Seerr version; each request is a cell (its
// title and seasons, what is happening and when it was asked for, its
// stage as a chip in its status), worked out here so the page draws 60
// requests within its allocation budget; what could not be read is a cell
// per source, as on Stuck.

func init() {
	registerView("requests", func(s *Server) template.FuncMap {
		return template.FuncMap{"requestsView": func(sn *Snapshot) requestsView { return requestsViewOf(sn, s.deps.Now()) }}
	})
}

// requestsView is the Requests page.
type requestsView struct {
	Chips  []libChip
	Facts  string
	Rows   []reqRow
	Errors []stuckErr
}

// reqRow is one request's cell. J is the request itself, for the retry
// entry (fixit's RequestRetry decides from the backend's offers). Word is
// the status word screen readers hear before the stage, on a request that
// needs someone: the stage alone ("Searching") is drawn in more than one
// status.
type reqRow struct {
	J                             journey.Journey
	Class, Title, Sub, Chip, Word string
	// Search is where the app's own search is, when its app has found no
	// release for too long (requestSearchGuidance); "" otherwise.
	Search string
}

func requestsViewOf(sn *Snapshot, now time.Time) requestsView {
	var v requestsView
	if sn == nil || sn.Requests == nil || !sn.Requests.Seerr {
		return v
	}
	r := sn.Requests
	n := map[string]int{}
	for _, f := range r.Findings {
		n[pillClass(f.Status)]++
	}
	for _, c := range []struct{ class, one, many string }{
		{"fail", "failing", "failing"}, {"warn", "needs attention", "need attention"}, {"unknown", "unknown", "unknown"},
	} {
		if k := n[c.class]; k > 0 {
			v.Chips = append(v.Chips, libChip{c.class, library.Plural(k, c.one, c.many)})
		}
	}
	if r.Up && r.Version != "" {
		v.Facts = "Seerr " + trace.Clean(r.Version)
	}
	v.Errors = unreadCells(r.Errors)
	for _, j := range r.Journeys {
		row := reqRow{J: j, Class: pillClass(j.Status), Title: trace.Clean(j.Title), Sub: trace.Clean(j.Detail), Search: requestSearchGuidance(j)}
		row.Chip = row.Class
		switch row.Class {
		case "fail", "warn", "unknown":
			row.Word = statusLabel(row.Class)
		}
		if j.Stage == journey.StageAvailable {
			row.Chip += " s-available"
		}
		if n := len(j.Seasons); n > 0 {
			parts := make([]string, n)
			for i, k := range j.Seasons {
				parts[i] = strconv.Itoa(k)
			}
			word := " · season "
			if n > 1 {
				word = " · seasons "
			}
			row.Title += word + strings.Join(parts, ", ")
		}
		if !j.Requested.IsZero() {
			asked := "asked " + words.When(j.Requested, now)
			if d := strings.TrimSuffix(row.Sub, "."); d != "" {
				asked = factsJoin([]string{d, asked})
			}
			row.Sub = asked
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// unreadCells are errors as cells: the source ("radarr: …" is Radarr),
// then why, with a capital.
func unreadCells(errs []string) []stuckErr {
	var out []stuckErr
	for _, e := range errs {
		e = trace.Clean(e)
		app, why, ok := strings.Cut(e, ": ")
		if !ok || strings.Contains(app, " ") {
			app, why = "A source", e
		}
		out = append(out, stuckErr{title(app), title(why)})
	}
	return out
}
