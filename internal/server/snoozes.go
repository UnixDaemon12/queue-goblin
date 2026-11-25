package server

import (
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
)

// SnoozeDeps holds the shared store for the admin pages and metrics.
type SnoozeDeps struct {
	Snoozes *snooze.Store
}

// PruneSnoozes prepares the completed look's evidence and retires snoozes
// before this look can be used for the UI or notification delivery.
func (s *Snapshot) PruneSnoozes(store *snooze.Store, observation journal.Observation, now time.Time) error {
	current := make(map[string]snooze.Problem, len(observation.States))
	needs, _ := s.Attention(now)
	for _, a := range needs {
		if !snooze.Snoozable(a.Key) {
			continue
		}
		if old, ok := current[a.Key]; !ok || statusRank(a.Status) > statusRank(old.Status) {
			current[a.Key] = snooze.Problem{Status: a.Status, Detail: a.Text}
		}
	}
	// Journal text describes a problem without moving values such as free
	// space or download counts. Keep the worse verdict if the views differ.
	for key, state := range observation.States {
		if snooze.Snoozable(key) && statusRank(state.Status) >= statusRank(current[key].Status) {
			current[key] = snooze.Problem{Status: state.Status, Detail: state.Text}
		}
	}
	s.snoozeProblems = current
	return store.PruneObserved(current, observation.Hold, now)
}

// AlertsWithoutSnoozes filters a send, leaving the original journal
// entries intact. Only stack status alerts can be suppressed.
func (s *Snapshot) AlertsWithoutSnoozes(store *snooze.Store, events []journal.Event, now time.Time) []journal.Event {
	return slices.DeleteFunc(slices.Clone(events), func(e journal.Event) bool {
		if e.Kind != journal.KindStatus && e.Kind != journal.KindChange {
			return false
		}
		p, ok := s.snoozeProblems[e.Key]
		if !ok {
			p.Status = journal.OK
		}
		if e.Kind == journal.KindStatus && statusRank(e.To) > statusRank(p.Status) {
			p.Status = e.To
		}
		return store.Active(e.Key, p, now)
	})
}

func (s *Server) snoozedKeys(now time.Time) map[string]struct{} {
	if s.deps.Snoozes == nil {
		return nil
	}
	return s.deps.Snoozes.ActiveKeys(now)
}

func withoutSnoozes(needs []Attention, hidden map[string]struct{}) []Attention {
	if len(hidden) == 0 {
		return needs
	}
	return slices.DeleteFunc(needs, func(a Attention) bool {
		_, ok := hidden[a.Key]
		return ok
	})
}

func (s *Server) snoozeAttention() []Attention {
	if s.deps.Snoozes == nil || s.deps.Snoozes.Err() == nil {
		return nil
	}
	return []Attention{{Status: "warn", Key: "queue-goblin:snoozes", Who: "Snoozes", Area: "Queue Goblin",
		Href: "/snoozes", Short: redact.Error(snooze.ErrDamaged)}}
}

func (s *Server) writeSnoozeMetrics(w io.Writer) {
	fmt.Fprintf(w, "# HELP queue_goblin_snoozed Number of active snoozes.\n# TYPE queue_goblin_snoozed gauge\nqueue_goblin_snoozed %d\n", len(s.snoozedKeys(s.deps.Now())))
}
