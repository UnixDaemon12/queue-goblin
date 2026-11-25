package server

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

const snoozeKeyRefused = "This problem cannot be snoozed."

func init() { registerRoutes("snooze", 110, (*Server).snoozeRoutes) }

func (s *Server) snoozeRoutes() []routeEntry {
	return []routeEntry{
		routeAdmin("GET /snoozes", s.snoozesPage),
		routeAdmin("POST /snooze", s.snoozePost),
		routeAdmin("POST /snooze/end", s.snoozePost),
	}
}

type snoozeOption struct {
	Problem, Detail string
	Selected        bool
}

type snoozeRow struct {
	Problem, Detail, Reason string
	Until                   time.Time
}

type snoozesView struct {
	Options []snoozeOption
	Rows    []snoozeRow
	Damaged bool
}

func (s *Server) showSnoozes(w http.ResponseWriter, r *http.Request, v viewer, status int, problem, message string) {
	store := s.deps.Snoozes
	if store == nil {
		http.NotFound(w, r)
		return
	}
	now := s.deps.Now()
	p := page{Title: "Snoozes", Nav: "settings", CSRF: v.sess.CSRF, Error: message}
	var d snoozesView
	var current map[string]snooze.Problem
	if ref := s.deps.Refresher; ref != nil {
		p.Snapshot = ref.Latest()
		if p.Snapshot != nil {
			current = p.Snapshot.snoozeProblems
		}
	}
	d.Damaged = store.Err() != nil
	if d.Damaged {
		p.Error = redact.Error(snooze.ErrDamaged)
	} else {
		list := store.List(now)
		active := make(map[string]bool, len(list))
		for _, e := range list {
			active[e.Key] = true
			detail := current[e.Key].Detail
			if detail == "" {
				detail = e.Key
			}
			d.Rows = append(d.Rows, snoozeRow{e.Key, trace.Clean(detail), e.Reason, e.Until})
		}
		for _, key := range slices.Sorted(maps.Keys(current)) {
			if !active[key] {
				d.Options = append(d.Options, snoozeOption{key, trace.Clean(current[key].Detail), key == problem})
			}
		}
	}
	p.Data = d
	s.render(w, r, "snoozes", status, p)
}

func (s *Server) snoozesPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.showSnoozes(w, r, v, http.StatusOK, r.URL.Query().Get("problem"), "")
}

func (s *Server) snoozePost(w http.ResponseWriter, r *http.Request, v viewer) {
	store := s.deps.Snoozes
	if store == nil {
		http.NotFound(w, r)
		return
	}
	key := r.PostForm.Get("key")
	end := r.URL.Path == "/snooze/end"
	fail := func(code int, message string) { s.showSnoozes(w, r, v, code, key, message) }
	if !snooze.Snoozable(key) {
		fail(http.StatusBadRequest, snoozeKeyRefused)
		return
	}
	if err := s.changeSnooze(r, key, end); err != nil {
		switch {
		case errors.Is(err, snooze.ErrDamaged):
			fail(http.StatusServiceUnavailable, redact.Error(snooze.ErrDamaged))
		case errors.Is(err, snooze.ErrBadStatus):
			fail(http.StatusConflict, "This problem is no longer listed. Choose a current problem.")
		case errors.Is(err, snooze.ErrBadKey), errors.Is(err, snooze.ErrBadMode), errors.Is(err, snooze.ErrBadReason), errors.Is(err, snooze.ErrFull):
			fail(http.StatusBadRequest, redact.Error(err))
		default:
			s.deps.Logf("warn", "snoozes: %v", err)
			message := "The snooze could not be saved."
			if end {
				message = "The snooze ended here, but could return after a restart because it could not be saved."
			}
			fail(http.StatusServiceUnavailable, message)
		}
		return
	}
	http.Redirect(w, r, "/snoozes", http.StatusSeeOther)
}

func (s *Server) changeSnooze(r *http.Request, key string, end bool) error {
	s.snoozeChanges.Lock()
	defer s.snoozeChanges.Unlock()
	store := s.deps.Snoozes
	ref := s.deps.Refresher
	if ref != nil {
		// Serialize new snoozes with publish-time pruning and status lookup.
		release := ref.HoldEvidence()
		defer release()
	}
	if err := store.Err(); err != nil {
		return err
	}
	now := s.deps.Now()
	if end {
		if changed, err := store.End(key); err != nil || !changed {
			return err
		}
	} else {
		if ref == nil {
			return snooze.ErrBadStatus
		}
		snap := ref.Latest()
		if snap == nil {
			return snooze.ErrBadStatus
		}
		p, ok := snap.snoozeProblems[key]
		if !ok {
			return snooze.ErrBadStatus
		}
		if err := store.Add(key, snooze.Mode(r.PostForm.Get("mode")), p, r.PostForm.Get("reason"), now); err != nil {
			return err
		}
	}
	if s.deps.Journal != nil {
		if err := s.deps.Journal.Record(journal.Snoozed(now, !end)); err != nil {
			s.deps.Logf("warn", "snoozes: %v", err)
		}
	}
	return nil
}
