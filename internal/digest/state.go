package digest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/regfile"
)

// The schedule's fixed rules: guarantees, not settings.
const (
	// MinGap: at most one scheduled digest in this time.
	MinGap = 6 * 24 * time.Hour
	// MaxTries: sends tried per slot before it is skipped.
	MaxTries = 3
	// RetryEvery: the least time between two tries.
	RetryEvery = 15 * time.Minute
	// MissedAfter: a slot Queue Goblin was not running at is sent when it
	// started within this time after it, and skipped when it started
	// later (no backlog). A Queue Goblin running at the slot sends it at its
	// first check after it: the refresh interval bounds that.
	MissedAfter = 24 * time.Hour
	// LateMargin: beyond MissedAfter plus one refresh interval
	// (Schedule.Refresh), room for retries and a slow look. A slot later
	// than that (the host was paused or asleep for days) is skipped.
	LateMargin = time.Hour
)

// StateFile holds the schedule's state in the data directory.
const StateFile = "digest-state.json"

// maxState is the most of StateFile that is read.
const maxState = 4 << 10

// State is what the schedule remembers across restarts, in UTC.
type State struct {
	Version int `json:"version"`
	// LastEnd is the slot of the last digest sent or skipped: the next
	// window starts there.
	LastEnd time.Time `json:"lastEnd"`
	// LastAttempt is when the last send was tried. It is written before
	// the send, and LastEnd after the delivery, so a crash between the two
	// sends the digest again rather than losing it (at least once).
	LastAttempt time.Time `json:"lastAttempt"`
	// Attempts counts the tries for the slot after LastEnd.
	Attempts int `json:"attempts"`
	// LastSent is when the last digest was delivered: the next one waits
	// until MinGap after it, across restarts.
	LastSent time.Time `json:"lastSent,omitzero"`
	// Began is when Queue Goblin's History began, recorded at a first start
	// that also made the journal's first look; zero when the journal is
	// older than this state. The first digest's window starts no earlier.
	Began time.Time `json:"began,omitzero"`
}

// Init is the state of a first start: the slot at or before now counts as
// done, so nothing is sent at start and the first digest waits for the
// next slot. Its window is then the week before that slot, from Began
// when that is later (set it when the journal is fresh: JournalFresh).
func Init(s Schedule, now time.Time) State {
	return State{Version: 1, LastEnd: s.Last(now)}
}

// JournalFresh reports whether the journal in dir has never been written:
// neither of its files is there, so this start makes Queue Goblin's first look
// and its History begins now. Anything else, an error included, is not
// fresh.
func JournalFresh(dir string) bool {
	for _, f := range []string{"journal-state.json", "journal.jsonl"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

// Began is when Queue Goblin's History began, as far as known: the state's Began,
// or else the journal's own record of its first look (journal.ReadBegan,
// which knows it even when that look was healthy and left no event), or
// else the first look's time when the journal's oldest event is from it
// (JournalStart); zero when not known.
func Began(st State, journalBegan time.Time, events []journal.Event) time.Time {
	if !st.Began.IsZero() {
		return st.Began
	}
	if !journalBegan.IsZero() {
		return journalBegan
	}
	return JournalStart(events)
}

// valid reports whether a state read from the file can be used. Times
// more than a day after now (a damaged file, or a clock set far back)
// would hold every digest back, so they cannot.
func (st State) valid(now time.Time) bool {
	limit := now.Add(24 * time.Hour)
	return st.Version == 1 && st.Attempts >= 0 && st.Attempts <= MaxTries && !st.LastEnd.IsZero() &&
		!st.LastEnd.After(limit) && !st.LastAttempt.After(limit) && !st.LastSent.After(limit) && !st.Began.After(limit)
}

// read reads and checks the state file; damaged says why it cannot be used
// when it is there.
func read(dir string, now time.Time) (st State, found bool, damaged string, err error) {
	raw, err := regfile.Read(filepath.Join(dir, StateFile), maxState)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return State{}, false, "", nil
	case errors.Is(err, regfile.ErrNotRegular):
		return State{}, false, "is not a regular file", nil
	case errors.Is(err, regfile.ErrTooLarge):
		return State{}, false, "is too large", nil
	case err != nil:
		return State{}, false, "", err
	}
	if json.Unmarshal(raw, &st) != nil || !st.valid(now) {
		return State{}, false, "is not valid", nil
	}
	return st, true, "", nil
}

// LoadState reads the state from dir, through regfile (never waiting on a
// pipe) with a 4 KiB cap. A damaged file (not a regular file, too large,
// not valid) is moved aside as <name>.corrupt-<time>, with one log line,
// and the schedule starts fresh; found is then false, as for a missing
// file.
func LoadState(dir string, now time.Time, logf func(level, format string, args ...any)) (State, bool) {
	if logf == nil {
		logf = func(string, string, ...any) {}
	}
	st, found, damaged, err := read(dir, now)
	if err != nil {
		logf("warn", "weekly digest: cannot read %s; starting fresh", StateFile)
		return State{}, false
	}
	if damaged != "" {
		if to, err := journal.SetAside(dir, StateFile, now); err == nil {
			logf("warn", "weekly digest: %s %s; moved it to %s and starting fresh", StateFile, damaged, filepath.Base(to))
		} else if to != "" {
			logf("warn", "weekly digest: %s %s; moved it to %s, but %v; starting fresh", StateFile, damaged, filepath.Base(to), err)
		} else {
			logf("warn", "weekly digest: %s %s, and it could not be moved aside (%v); starting fresh", StateFile, damaged, err)
		}
	}
	return st, found
}

// PeekState reads the state from dir like LoadState, but changes nothing:
// a damaged file stays where it is and counts as missing. For queue-goblin
// digest, which only reads.
func PeekState(dir string, now time.Time) (State, bool) {
	st, found, _, _ := read(dir, now)
	return st, found
}

// SaveState writes the state to dir atomically (a temporary file, synced,
// then renamed over the old one), mode 0600, with its times in UTC.
func SaveState(dir string, st State) error {
	st.LastEnd, st.LastAttempt, st.LastSent, st.Began = st.LastEnd.UTC(), st.LastAttempt.UTC(), st.LastSent.UTC(), st.Began.UTC()
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return fmt.Errorf("cannot save %s: %w", StateFile, err)
	}
	defer os.Remove(tmp.Name())
	err = tmp.Chmod(0o600)
	if err == nil {
		_, err = tmp.Write(raw)
	}
	if err == nil {
		err = tmp.Sync() // on disk before the rename replaces the old file
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, StateFile))
	}
	if err != nil {
		return fmt.Errorf("cannot save %s: %w", StateFile, err)
	}
	return nil
}

// Action is what a due check does.
type Action int

// What a due check does.
const (
	Idle Action = iota // nothing is due
	Wait               // a send failed less than RetryEvery ago
	Skip               // the slot is skipped, for Why: LastEnd moves on to it
	Send               // send the digest for the slot
)

func (a Action) String() string {
	return [...]string{"idle", "wait", "skip", "send"}[a]
}

// Decision is one due check's answer.
type Decision struct {
	Action Action
	Slot   time.Time // the slot it is about
	Why    string    // for Skip: why, as words for the log
	// Until is, for a Wait on the budget, when the digest may go: MinGap
	// after the last delivery.
	Until time.Time
}

// Decide is the due check at now (each look, after the journal and the
// alerts), for a Queue Goblin that started at up (zero: not known, as if now):
//   - a slot is due when it has passed and LastEnd is before it;
//   - a slot Queue Goblin was not running at is sent when it started within
//     MissedAfter after it, and skipped when it started later (no backlog);
//     one it was running at is sent at the first check after it, unless
//     that is more than MissedAfter plus one refresh plus LateMargin late
//     (a paused host), when it is skipped;
//   - a slot less than MinGap after the last one (the schedule moved) is
//     skipped;
//   - after MaxTries failed sends, skipped;
//   - after a failed send, the next try waits RetryEvery;
//   - within MinGap of the last delivery (a late one, or a short week at a
//     clock change), it waits until MinGap has passed.
//
// A state with no LastEnd (no Init) is idle: nothing is ever sent at start.
func Decide(st State, s Schedule, now, up time.Time) Decision {
	slot := s.Last(now)
	d := Decision{Action: Send, Slot: slot}
	if up.IsZero() {
		up = now
	}
	switch {
	case st.LastEnd.IsZero() || !st.LastEnd.Before(slot):
		d.Action = Idle
	case up.Sub(slot) > MissedAfter:
		d.Action, d.Why = Skip, "Queue Goblin started more than a day after that time, and a digest is never sent more than a day late"
	case now.Sub(slot) > MissedAfter+max(s.Refresh, 0)+LateMargin:
		d.Action, d.Why = Skip, "it would go out more than a day late, as when Queue Goblin's host was paused or asleep"
	case slot.Sub(st.LastEnd) < MinGap:
		d.Action, d.Why = Skip, "the schedule changed, and it comes less than 6 days after the last digest's time"
	case st.Attempts >= MaxTries:
		d.Action, d.Why = Skip, fmt.Sprintf("%d tries to send it failed", st.Attempts)
	case st.Attempts > 0 && now.Sub(st.LastAttempt) < RetryEvery:
		d.Action = Wait
	case !st.LastSent.IsZero() && now.Sub(st.LastSent) < MinGap:
		d.Action, d.Until = Wait, st.LastSent.Add(MinGap)
	}
	return d
}

// maxEventsFile is the most of journal.jsonl that ReadEvents reads (the
// journal's own cap), and maxEventLine the longest line it keeps.
const (
	maxEventsFile = 16 << 20
	maxEventLine  = 64 << 10
)

// ReadEvents reads the journal's events from dir, oldest first, those the
// journal keeps (journal.Bound), without changing anything: unlike
// journal.Open, it never moves a damaged file aside. It reads through
// regfile (a pipe is refused, never waited on) at most 16 MiB, and skips
// malformed lines and lines over 64 KiB. A missing file is no events. For
// queue-goblin digest, which only reads.
func ReadEvents(dir string) ([]journal.Event, error) {
	f, err := regfile.Open(filepath.Join(dir, "journal.jsonl"), maxEventsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxEventsFile))
	if err != nil {
		return nil, err
	}
	var out []journal.Event
	for len(raw) > 0 {
		line := raw
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			line, raw = raw[:i], raw[i+1:]
		} else {
			raw = nil
		}
		var e journal.Event
		if len(line) > 0 && len(line) <= maxEventLine && json.Unmarshal(line, &e) == nil && e.Key != "" && !e.Time.IsZero() {
			out = append(out, e)
		}
	}
	return journal.Bound(out), nil
}

// TempPattern names SaveState's temporary file (an os.CreateTemp pattern),
// beside the file it replaces in the data directory. One left by a stop
// mid-write is removed at the next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".digest-state-*"
