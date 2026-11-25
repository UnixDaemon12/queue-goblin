package server

import (
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
)

// stuckImportView is deliberately app-level: an import re-check is not a
// command to import an individual queue item.
type stuckImportView struct {
	App        string
	Label      string
	Offered    bool
	FailedPath bool
	Message    string
}

// StuckImports reads the current snapshot and the backend's authoritative
// offers only. It never probes a client or registers an action.
func (v *fixitView) StuckImports() []stuckImportView {
	if !v.CanAct() || !v.s.cfg.Actions.Has(action.Import) || v.snap == nil {
		return nil
	}
	var result []stuckImportView
	for _, app := range []string{"sonarr", "radarr"} {
		waiting, downloading, failed := false, false, false
		failedClients := make(map[string]bool)
		if v.snap.Downloads != nil {
			for _, row := range v.snap.Downloads.Rows {
				if strings.EqualFold(row.Service, app) && row.Status == paths.Fail {
					failedClients[row.Client] = true
				}
			}
		}
		for _, group := range v.snap.Stuck.Groups {
			for _, item := range group.Items {
				if !strings.EqualFold(item.Service, app) {
					continue
				}
				switch item.Entry.TrackedState {
				case "downloading":
					downloading = true
				case "importPending", "importBlocked":
					waiting = true
					if failedClients[item.Entry.Client] {
						failed = true
					}
				}
			}
		}
		if !waiting && !downloading {
			continue
		}
		row := stuckImportView{App: app, Label: strings.ToUpper(app[:1]) + app[1:], FailedPath: failed}
		switch {
		case !waiting:
			row.Message = "The app still marks these downloads as downloading. Check its queue reasons and Downloads before retrying an import."
		default:
			row.Message = v.Gate(app)
			if row.Message == "" {
				row.Offered = v.Offered("import", app, "imports", 0, 0, 0)
				if !row.Offered {
					row.Message = "An import re-check is not available in this check. Check Downloads and refresh after any fixes or cooldown."
				}
			}
		}
		result = append(result, row)
	}
	return result
}
