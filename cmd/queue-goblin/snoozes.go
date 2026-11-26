package main

import (
	"context"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/notify"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
)

type serveSnoozes struct {
	store   *snooze.Store
	journal *journal.Journal
	confirm int
	spawn   func(func())
	logf    func(string, string, ...any)
	now     func() time.Time
	weekly  *weeklyDigest
	// views takes each published look for the homelab/1 views (nil: none).
	views func(*server.Snapshot, *services)

	// A refresh runs alone. The next complete look replaces these if the
	// previous one was canceled before passing the publication boundary.
	observation journal.Observation
	checkedAt   time.Time
	services    *services
}

func newSnoozeRefresher(take func(context.Context) server.Snapshot, interval time.Duration, dir string, jr *journal.Journal,
	confirm int, spawn func(func()), logf func(string, string, ...any)) (*server.Refresher, *serveSnoozes) {
	store, err := snooze.Open(dir)
	if err != nil {
		logf("warn", "%v", err)
	}
	now := serveNow
	if now == nil {
		now = time.Now
	}
	s := &serveSnoozes{store: store, journal: jr, confirm: confirm, spawn: spawn, logf: logf, now: now}
	ref := server.NewRefresher(take, interval)
	ref.OnPublish(s.publish)
	return ref, s
}

func (s *serveSnoozes) stage(observation journal.Observation, at time.Time, svc *services) {
	s.observation, s.checkedAt, s.services = observation, at, svc
}

func (s *serveSnoozes) publish(snap *server.Snapshot) func() {
	observation, checkedAt, svc := s.observation, s.checkedAt, s.services
	s.observation, s.checkedAt, s.services = journal.Observation{}, time.Time{}, nil
	events := s.journal.Observe(observation, checkedAt)
	if len(events) > 0 {
		s.logf("info", "journal: %s", library.Plural(len(events), "new entry", "new entries"))
	}
	// Coming up uses the problems confirmed by this look's journal.
	svc.st.coming.assess(snap, s.journal.Since(), s.confirm, checkedAt)
	alreadyDamaged := s.store.Err() != nil
	if err := snap.PruneSnoozes(s.store, observation, s.now()); err != nil && !alreadyDamaged {
		s.logf("warn", "%v", err)
	}
	n := svc.notifier
	return func() {
		if s.views != nil {
			s.views(snap, svc)
		}
		s.send(snap, n, events)
		if s.weekly != nil {
			s.weekly.due(*snap, s.spawn)
		}
	}
}

func (s *serveSnoozes) send(snap *server.Snapshot, n *notify.Notifier, events []journal.Event) {
	// A quiet look can still send a security summary that has come due.
	if n == nil || (len(events) == 0 && !n.Due()) {
		return
	}
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		filtered := snap.AlertsWithoutSnoozes(s.store, events, s.now())
		if err := n.Send(ctx, filtered); err != nil {
			s.logf("warn", "%s", strings.ReplaceAll(redact.Error(err), "\n", "; "))
		}
	})
}
