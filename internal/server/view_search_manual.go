package server

import (
	"html/template"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
)

// Search is cut from 1.0 (programme decision, 2026-11-23): where the last
// look already shows that a search would help, the page says in one line
// where the app's own search is (action.ManualSearch). The guidance takes
// an app name and nothing else: it reads nothing, offers no button, and
// never links to an app address (the configured one is the server's API
// address, not one a browser can be trusted with).

func init() {
	registerView("manual search guidance", func(*Server) template.FuncMap {
		return template.FuncMap{"manualSearch": wantedSearchGuidance}
	})
}

// wantedSearchGuidance is the Library's Wanted lines, one per app that was
// read and has something missing or below the cutoff; nil for none.
func wantedSearchGuidance(counts []library.Counts) []string {
	var out []string
	for _, c := range counts {
		if !c.Known || (c.Missing <= 0 && c.CutoffUnmet <= 0) {
			continue
		}
		if line := action.ManualSearchWanted(action.App(c.Service)); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// requestSearchGuidance is a request's line: only when its app has looked
// for a release past the warning time and found none (Searching, or Partly
// in the library, needing attention).
func requestSearchGuidance(j journey.Journey) string {
	if j.Status != journey.Warn || (j.Stage != journey.StageSearching && j.Stage != journey.StagePartly) {
		return ""
	}
	return action.ManualSearch(action.App(j.Service))
}
