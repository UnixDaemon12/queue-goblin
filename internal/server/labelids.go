package server

import (
	"io"
	"sort"
	"time"
)

// labelID is one ID that minimal labels put in /metrics, the label it is a
// value of, and the name it stands for.
type labelID struct {
	ID, Label, Value string
}

// labelIDs lists the IDs /metrics shows for snap at now, each once, sorted by
// label and name. It writes the metrics with a key that notes every ID it
// makes, so the list is exactly what /metrics shows. It is empty with full
// labels (no IDs) and before the first look.
//
// The list pairs IDs with the names they hide, so only the Settings page
// shows it, to a signed-in admin, who sees those names on other pages
// anyway. The read token and the API never get it, and the key itself is
// never part of it.
func labelIDs(snap *Snapshot, ml MetricLabels, now time.Time) []labelID {
	if snap == nil || ml.Full {
		return nil
	}
	key := ml.labeler().key
	seen := map[labelID]bool{}
	var out []labelID
	noting := MetricLabels{Key: LabelKey{id: func(label, value string) string {
		id := key.id(label, value)
		if e := (labelID{ID: id, Label: label, Value: value}); !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
		return id
	}}}
	WriteMetrics(io.Discard, snap, "", now, noting)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Value < out[j].Value
	})
	return out
}
