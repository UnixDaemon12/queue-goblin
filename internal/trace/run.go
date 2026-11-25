package trace

import (
	"context"
	"fmt"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// Backend is what Run needs from a service; *arr.Client satisfies it.
type Backend interface {
	Flavor() arr.Flavor
	Find(ctx context.Context, query string) ([]arr.Item, error)
	Queue(ctx context.Context) ([]arr.QueueEntry, error)
	History(ctx context.Context, itemID int) ([]arr.HistoryEvent, error)
	Health(ctx context.Context) ([]arr.HealthIssue, error)
}

// Report is the trace of one item on one service.
type Report struct {
	Service  string             `json:"service"`
	Item     arr.Item           `json:"item"`
	Verdicts []Verdict          `json:"verdicts"`
	History  []arr.HistoryEvent `json:"history,omitempty"`
}

// Outcome is the result of tracing a query across all backends.
type Outcome struct {
	Reports []Report `json:"reports"`
	// Errors lists services that could not be searched at all.
	Errors []string `json:"errors,omitempty"`
}

const (
	maxItems   = 5
	maxHistory = 10
)

// Run finds query on each backend and diagnoses every match. A failing
// backend is reported in Errors and never stops the others.
func Run(ctx context.Context, backends []Backend, query string, now time.Time) Outcome {
	var out Outcome
	for _, b := range backends {
		name := string(b.Flavor())
		app := words.App(name)
		// Errors in plain words (words.Reason redacts first), never Go's
		// "dial tcp …" text.
		items, err := b.Find(ctx, query)
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s could not be searched: %s.", app, words.Reason(err)))
			continue
		}
		if len(items) > maxItems {
			out.Errors = append(out.Errors,
				fmt.Sprintf("%s: %d matches, showing the first %d. Use a more specific title.", app, len(items), maxItems))
			items = items[:maxItems]
		}
		if len(items) == 0 {
			continue
		}
		queue, qerr := b.Queue(ctx)
		health, herr := b.Health(ctx)
		if herr != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s's health checks could not be read: %s.", app, words.Reason(herr)))
		}
		for _, it := range items {
			in := Input{Flavor: b.Flavor(), Item: it, Available: it.Available, Health: health, QueueUnknown: qerr != nil}
			if qerr == nil {
				for _, q := range queue {
					if q.ItemID == it.ID {
						in.Queue = append(in.Queue, q)
					}
				}
			}
			hist, err := b.History(ctx, it.ID)
			in.HistoryUnknown = err != nil
			in.History = hist
			rep := Report{Service: name, Item: it, Verdicts: Diagnose(in, now)}
			if len(hist) > maxHistory {
				hist = hist[:maxHistory]
			}
			rep.History = hist
			out.Reports = append(out.Reports, rep)
		}
		if qerr != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s's queue could not be read: %s.", app, words.Reason(qerr)))
		}
	}
	return out
}
