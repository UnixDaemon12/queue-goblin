package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/digest"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/notify"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// digestSchedule reads QUEUE_GOBLIN_DIGEST, from the environment only (the web
// UI cannot set it: vault refuses the name): unset or off, or a day and a
// time in local time from TZ, such as "sun 18:00" or "sun-18:00". A typo
// refuses start.
func digestSchedule(getenv func(string) string) (digest.Schedule, bool, error) {
	return digest.Parse(getenv("QUEUE_GOBLIN_DIGEST"), time.Local)
}

// Timeouts for the digest's own work at the slot: the history reads (at
// most 8 pages per app), and the send with its retries.
const (
	digestReadTimeout = 90 * time.Second
	digestSendTimeout = 20 * time.Second
)

// weeklyDigest is the weekly digest's schedule while serve runs: a due
// check after each look's journal and alerts, the history reads and the
// send at the slot, and the state file (see digest.Decide).
type weeklyDigest struct {
	sched  digest.Schedule
	dir    string
	logf   func(level, format string, args ...any)
	events func() []journal.Event
	svc    func() *services
	now    func() time.Time
	up     time.Time // when this run of Queue Goblin started

	busy   atomic.Bool // a due check is running
	mu     sync.Mutex  // guards st and waited
	st     digest.State
	waited time.Time // the slot whose wait for the budget was logged
}

// newWeeklyDigest reads QUEUE_GOBLIN_DIGEST and the state file, and says the
// schedule, with its zone, in the start log. It is nil when the digest is
// off. A first start (no state, or a damaged one set aside) writes a state
// in which the slot before now counts as done: nothing is sent at start.
// When the journal has never been written either, Queue Goblin's History begins
// now, and the state records it: the first digest covers no more.
func newWeeklyDigest(getenv func(string) string, dir string, logf func(string, string, ...any), events func() []journal.Event,
	svc func() *services, now func() time.Time) (*weeklyDigest, error) {
	s, on, err := digestSchedule(getenv)
	if err != nil || !on {
		return nil, err
	}
	// The look interval bounds how late a slot may go out.
	if s.Refresh, err = refreshEvery(getenv); err != nil {
		return nil, err
	}
	t := now()
	w := &weeklyDigest{sched: s, dir: dir, logf: logf, events: events, svc: svc, now: now, up: t}
	st, found := digest.LoadState(dir, t, logf)
	if !found {
		st = digest.Init(s, t)
		if digest.JournalFresh(dir) {
			st.Began = t
		}
		if err := digest.SaveState(dir, st); err != nil {
			logf("warn", "weekly digest: %v", err)
		}
	}
	w.st = st
	logf("info", "weekly digest: %s, sent after the first check at or after that time", s.Describe(t))
	if svc().notifier == nil {
		logf("warn", "QUEUE_GOBLIN_DIGEST is set but no alert destination is configured; no digest will be sent until one is.")
	}
	return w, nil
}

// note is the Settings page's line about the weekly digest, with or
// without an alert destination as things are now; "" when the digest is
// off (w nil).
func (w *weeklyDigest) note() string {
	if w == nil {
		return ""
	}
	return w.sched.Note(w.now(), w.svc().notifier != nil)
}

// noDest reports whether the digest is on but no alert destination is set,
// so nothing will be sent: the Settings page shows its note as a warning.
func (w *weeklyDigest) noDest() bool {
	return w != nil && w.svc().notifier == nil
}

// due starts the digest's work, through spawn, when a slot needs it; one at
// a time. A wait for the budget is logged once per slot.
func (w *weeklyDigest) due(snap server.Snapshot, spawn func(func())) {
	w.mu.Lock()
	d := digest.Decide(w.st, w.sched, w.now(), w.up)
	noted := !d.Until.IsZero() && !w.waited.Equal(d.Slot)
	if noted {
		w.waited = d.Slot
	}
	w.mu.Unlock()
	if noted {
		w.logf("info", "weekly digest for %s waits until %s: one went out less than 6 days before.",
			d.Slot.In(w.sched.Loc).Format("Mon 2 Jan 15:04"), d.Until.In(w.sched.Loc).Format("Mon 2 Jan 15:04"))
	}
	if d.Action != digest.Send && d.Action != digest.Skip {
		return
	}
	if !w.busy.CompareAndSwap(false, true) {
		return
	}
	spawn(func() {
		defer w.busy.Store(false)
		w.run(snap)
	})
}

// run sends, retries or skips the slot due now.
func (w *weeklyDigest) run(snap server.Snapshot) {
	now := w.now()
	w.mu.Lock()
	d := digest.Decide(w.st, w.sched, now, w.up)
	st := w.st
	w.mu.Unlock()
	slot := d.Slot.In(w.sched.Loc).Format("Mon 2 Jan 15:04")
	switch d.Action {
	case digest.Skip:
		w.logf("warn", "weekly digest for %s skipped: %s.", slot, d.Why)
		w.moveOn(d.Slot)
		return
	case digest.Send:
	default:
		return
	}
	svc := w.svc()
	n := svc.notifier
	if n == nil {
		w.logf("warn", "weekly digest for %s not sent: no alert destination is configured.", slot)
		w.moveOn(d.Slot)
		return
	}
	// The try is written before the send, LastEnd after the delivery: a
	// crash in between sends it again rather than losing it.
	st.LastAttempt, st.Attempts = now, st.Attempts+1
	w.save(st)
	rctx, cancel := context.WithTimeout(context.Background(), digestReadTimeout)
	events := w.events()
	start, clipped := digest.Window(d.Slot, st.LastEnd, digest.Began(st, journal.ReadBegan(w.dir), events))
	hist := readWeekHistories(rctx, arrClients(svc.st.clients), digest.HistorySince(start))
	cancel()
	dg := digest.Build(digest.Input{Start: start, End: d.Slot, Clipped: clipped, Now: now, Loc: w.sched.Loc,
		History: hist, Events: events, Live: liveOf(snap)})
	sctx, cancel := context.WithTimeout(context.Background(), digestSendTimeout)
	err := n.SendDigest(sctx, dg)
	cancel()
	switch {
	case err == nil:
		a, f, _, wt := dg.Counts()
		w.logf("info", "weekly digest for %s sent to %s: %d arrived, %d failed, %d waiting", slot, n.Describe(), a, f, wt)
		w.sent(d.Slot, w.now())
	case errors.Is(err, notify.ErrDigestBudget):
		// The alert budget refused what the state allowed (each keeps its
		// own time of the last delivery, and the state's is checked
		// first, so this is a guard): nothing was sent, so the try is
		// given back, and the digest waits for the budget, taking its
		// time over, rather than being dropped.
		st.Attempts--
		if t := n.DigestSent(); t.After(st.LastSent) {
			st.LastSent = t
		}
		w.save(st)
		w.logf("info", "weekly digest for %s waits: one went out less than 6 days ago.", slot)
	case st.Attempts >= digest.MaxTries:
		w.logf("warn", "weekly digest for %s not sent after %d tries (%s); skipping this week.", slot, st.Attempts, redact.Error(err))
		w.moveOn(d.Slot)
	default:
		w.logf("warn", "weekly digest for %s not sent (%s); trying again in 15 minutes.", slot, redact.Error(err))
	}
}

// moveOn records the slot as done without a delivery (skipped, or no
// destination).
func (w *weeklyDigest) moveOn(slot time.Time) {
	w.mu.Lock()
	st := w.st
	w.mu.Unlock()
	st.LastEnd, st.Attempts = slot, 0
	w.save(st)
}

// sent records the slot as done, delivered at: the next digest waits until
// 6 days after it.
func (w *weeklyDigest) sent(slot, at time.Time) {
	w.mu.Lock()
	st := w.st
	w.mu.Unlock()
	st.LastEnd, st.Attempts, st.LastSent = slot, 0, at
	w.save(st)
}

// save keeps the state in memory, which counts while serve runs, and
// writes it; a failed write is logged.
func (w *weeklyDigest) save(st digest.State) {
	w.mu.Lock()
	w.st = st
	w.mu.Unlock()
	if err := digest.SaveState(w.dir, st); err != nil {
		w.logf("warn", "weekly digest: %v", err)
	}
}

// arrClients is Sonarr and Radarr among the clients: the digest reads
// their history.
func arrClients(clients []*arr.Client) []*arr.Client {
	var out []*arr.Client
	for _, c := range clients {
		if c.Flavor() == arr.Sonarr || c.Flavor() == arr.Radarr {
			out = append(out, c)
		}
	}
	return out
}

// readWeekHistories reads each app's history back to since, at once.
func readWeekHistories(ctx context.Context, clients []*arr.Client, since time.Time) []digest.AppHistory {
	out := make([]digest.AppHistory, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs, cut, err := c.WeekHistory(ctx, since)
			out[i] = digest.AppHistory{App: string(c.Flavor()), Records: recs, Cut: cut, Err: err}
		}()
	}
	wg.Wait()
	return out
}

// liveOf is what waits on the user, from the latest look: the stuck
// report, Seerr's pending requests, the apps with an update waiting
// (Updates and backups) and the upcoming items at risk in the next 7 days
// (Coming up). Each is nil when the look did not read it, and its line is
// left out.
func liveOf(snap server.Snapshot) digest.Live {
	rep := snap.Stuck
	l := digest.Live{Stuck: &rep}
	if rq := snap.Requests; rq != nil && rq.Seerr && rq.Up {
		p := rq.Counts.Pending
		l.Pending = &p
	}
	if u := snap.Updates; u != nil {
		n := 0
		for _, r := range u.Rows {
			if r.Update.IsWaiting() {
				n++
			}
		}
		l.UpdatesWaiting = &n
	}
	if lib := snap.Library; lib != nil && lib.ComingUp != nil {
		n := lib.AtRiskSoon()
		l.AtRisk = &n
	}
	return l
}

// runDigest is queue-goblin digest: the full text of the digest for the last 7
// days, or since the last digest, printed and never sent. It only reads:
// the apps (GETs; the same reads as a look's queue and Seerr reads, plus
// the history), the journal and digest-state.json. It writes nothing, not
// even a damaged file set aside, and makes no data directory.
func runDigest(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin digest   (prints this week's digest; sends nothing)")
		return 2
	}
	if _, _, err := digestSchedule(getenv); err != nil {
		printError(stderr, err)
		return 1
	}
	dir, dirNotice, err := dataDirFor(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if dirNotice != "" {
		fmt.Fprintln(stderr, "queue-goblin: notice:", dirNotice)
	}
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	media, err := loadMedia(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	now := time.Now()
	events, err := digest.ReadEvents(dir)
	if err != nil {
		fmt.Fprintln(stderr, "queue-goblin: cannot read the journal, so the digest leaves out Queue Goblin's own checks:", redact.Error(err))
	}
	var st digest.State
	if s, ok := digest.PeekState(dir, now); ok {
		st = s
	}
	start, clipped := digest.Window(now, st.LastEnd, digest.Began(st, journal.ReadBegan(dir), events))
	ctx, cancel := context.WithTimeout(context.Background(), digestReadTimeout)
	defer cancel()
	var (
		hist []digest.AppHistory
		live digest.Live
		wg   sync.WaitGroup
	)
	wg.Add(2)
	go func() { defer wg.Done(); hist = readWeekHistories(ctx, clients, digest.HistorySince(start)) }()
	go func() {
		defer wg.Done()
		rep := stuck.BuildWith(readQueues(ctx, clients), stuck.Baseline{})
		live.Stuck = &rep
		if media.seerr != nil {
			if st, err := media.seerr.Read(ctx); err == nil {
				p := st.Counts.Pending
				live.Pending = &p
			}
		}
	}()
	wg.Wait()
	d := digest.Build(digest.Input{Start: start, End: now, Clipped: clipped, Now: now, Loc: time.Local,
		History: hist, Events: events, Live: live})
	title, body := d.Text(digest.Options{Clean: trace.Clean, Link: previewLink(getenv("QUEUE_GOBLIN_PUBLIC_URL"))})
	fmt.Fprintln(stdout, title)
	fmt.Fprintln(stdout, body)
	return 0
}

// previewLink is QUEUE_GOBLIN_PUBLIC_URL when it is an http(s) address without
// credentials, as alerts take it; otherwise none.
func previewLink(raw string) string {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// digestEvents is the weekly digest's read of the journal: every event it
// keeps (journal.MaxKept), pairing records' own bounds included, so a busy
// week of pairing records never pushes the week's other events out of it.
func digestEvents(jr *journal.Journal) func() []journal.Event {
	return func() []journal.Event { return jr.Recent(journal.MaxKept) }
}
