// Package audit keeps the action log: the durable record of every write a
// fix-it action sends (S16 of the actions design). It survives the
// journal's 2,000-event bound and QUEUE_GOBLIN_LOG_LEVEL=off.
//
// Two files in the data folder, one JSON object per line, each line at
// most 2 KiB:
//   - actions.jsonl: a started record before each write call (when it
//     cannot be written, nothing may be sent), a result record after it,
//     and follow-up records for what was found later. At 4 MiB it becomes
//     actions.jsonl.1, replacing the older one, and a new file starts.
//   - actions-refused.jsonl: refused runs that held a live ticket their
//     session owns (Refused looks it up in the ticket store itself), at
//     most 20 in any 10 minutes and then one "N more refusals" record per
//     10 minutes, rotated at 1 MiB on its own, so refusals can never
//     push real records out or change the seeded limits.
//
// Every record of an action carries its id, verb and app, so the records
// of one action are one whatever their order. Notes are fixed text chosen
// from constants by outcome, follow-up or reason: no app message, item
// name or path ever reaches a note, and the API takes no text. A record
// never holds a key, a password, a cookie, a CSRF token, a ticket or its
// digest, a session's digest (only its label), an app's address, a
// download id, an output path, an answer body or a requester. A record
// that does not pass these rules is refused before anything is written.
//
// Both files are 0600 and written only as plain files Queue Goblin owns: a
// link, pipe, device, socket or folder at either path is refused, never
// opened for writing and never waited on (the open is non-blocking and
// does not follow a link, and the open file is judged again), and so is a
// file other users may write. Each record is appended and synced before
// the call returns.
//
// Open reads the last 512 KiB of actions.jsonl (and of actions.jsonl.1
// when that does not reach back an hour) for the limiter's seed (S14). A
// record cut short by a crash or a full disk is skipped, and the next
// write starts on a fresh line after a cut marker; so is a repair that was
// itself cut short (at most 4 lines cut short in a row, each the start of
// a record or zero bytes). Anything else that is not a record
// Queue Goblin writes makes the log damaged: it fails closed and is reported
// (ErrDamaged), nothing more is written, so no action can run, and the
// file is left exactly as it is, never emptied. The same holds when the
// file is emptied, replaced or removed by something else while Queue Goblin
// runs. Queue Goblin reads it again at its next start.
package audit

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
)

// The files and their limits (S16, S14). Each is a guarantee, not a
// setting.
const (
	// MainFile is the action log.
	MainFile = "actions.jsonl"
	// RefusedFile holds the refused runs.
	RefusedFile = "actions-refused.jsonl"
	// MainMax is the size at which MainFile rotates.
	MainMax = 4 << 20
	// RefusedMax is the size at which RefusedFile rotates.
	RefusedMax = 1 << 20
	// MaxLine is the most bytes one record's line takes, without its
	// newline.
	MaxLine = 2 << 10
	// SeedTail is how much of each file's end Open reads for the seed.
	SeedTail = 512 << 10
	// RefusedCap is the most refused records in any RefusedWindow; past
	// it, one record per window counts the rest.
	RefusedCap = 20
	// RefusedWindow is the span RefusedCap counts over.
	RefusedWindow = 10 * time.Minute
	// MaxItems is the most app item ids one record names, as the limiter
	// seeds at most that many per record.
	MaxItems = 64
	// maxTitle is the most characters of an item's name in a record.
	maxTitle = 200
	// maxNote is the most characters of a note read back.
	maxNote = 300
)

// ErrDamaged is a log Queue Goblin cannot trust. Every error that wraps it says
// which file and why, in words that never come from the file.
var ErrDamaged = errors.New("audit: the action log cannot be trusted")

// Phase is what a record says.
type Phase string

// The phases.
const (
	PhaseStarted  Phase = "started"  // before the write call
	PhaseResult   Phase = "result"   // the call's outcome
	PhaseFollowup Phase = "followup" // what was found later
	PhaseRefused  Phase = "refused"  // a refused run (RefusedFile only)
	PhaseMore     Phase = "more"     // the refusals past RefusedCap in a window (RefusedFile only)
	PhaseCut      Phase = "cut"      // the line before it was cut short by a crash
)

// Record is one line of either file. A cut or more record holds only v,
// t, phase (and count and note for more); every other record holds its
// action's id, verb, app, target, call, weight and caller.
type Record struct {
	V       int            `json:"v"`
	ID      string         `json:"id,omitempty"`
	T       time.Time      `json:"t"`
	Phase   Phase          `json:"phase"`
	Verb    action.Verb    `json:"verb,omitempty"`
	App     action.App     `json:"app,omitempty"`
	Target  *Target        `json:"target,omitempty"`
	Call    *Call          `json:"call,omitempty"`
	Weight  int            `json:"weight,omitempty"`
	Items   []Items        `json:"items,omitempty"`
	By      *By            `json:"by,omitempty"`
	Outcome action.Outcome `json:"outcome,omitempty"`
	HTTP    int            `json:"http,omitempty"`
	Count   int            `json:"count,omitempty"`
	Note    string         `json:"note,omitempty"`
}

// Target is what an action acted on: the target tuple and the item's name
// (the snapshot's, or for Requests targets the app's; control characters
// removed, at most 200 characters).
type Target struct {
	What   action.What `json:"what"`
	Item   int         `json:"item,omitempty"`
	Season int         `json:"season,omitempty"`
	Req    int         `json:"req,omitempty"`
	Title  string      `json:"title,omitempty"`
}

// Call is the exact write: method, path, query and body, never the host
// or the key.
type Call struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
}

// Items are the ids of one app's items of one kind that an action acts on
// (the 15-minute memory, S12).
type Items struct {
	App  action.App      `json:"app"`
	Kind action.ItemKind `json:"kind"`
	IDs  []int           `json:"ids"`
}

// By is who started an action: the session's label (action.SessionLabel,
// never the cookie or its digest) and the client's address.
type By struct {
	Session string     `json:"session"`
	Addr    netip.Addr `json:"addr"`
}

// file is one of the two files as Queue Goblin last saw it.
type file struct {
	name string
	max  int64
	// track refuses a file emptied, replaced, removed or put there by
	// something else since Queue Goblin last read or wrote it (MainFile).
	track bool
	known os.FileInfo // nil when there was no file
	size  int64
	// cut says the file may end with a line cut short (Open found one, or
	// a write failed part way): the next write starts with a cut marker.
	cut bool
	// broken is set once the file cannot be trusted; nothing more is
	// written to it until Queue Goblin reads it again.
	broken error
}

// Log is the action log. It is safe for concurrent use.
type Log struct {
	mu      sync.Mutex
	dir     string
	now     func() time.Time
	main    file
	refused file
	seed    []Record
	// The refused cap: when the refused records of the last RefusedWindow
	// were written (oldest first, at most RefusedCap), and the refusals
	// past the cap since moreSince, not yet counted in a record.
	recent    []time.Time
	moreSince time.Time
	more      int
}

// Open opens the action log in dir (Queue Goblin's data folder) with a clock
// (time.Now outside tests), and reads what the limiter is seeded from.
// When actions.jsonl (or actions.jsonl.1, when needed) cannot be trusted,
// it returns the Log with an error that wraps ErrDamaged: that Log writes
// no action record (so no action can run), and Err says why. Refused
// records still go to their own file.
func Open(dir string, now func() time.Time) (*Log, error) {
	if dir == "" {
		return nil, errors.New("audit: the action log needs Queue Goblin's data folder")
	}
	if now == nil {
		return nil, errors.New("audit: the action log needs a clock")
	}
	l := &Log{dir: dir, now: now,
		main:    file{name: MainFile, max: MainMax, track: true},
		refused: file{name: RefusedFile, max: RefusedMax}}
	cur, err := readTail(dir, MainFile)
	recs := cur.recs
	if err == nil && !reachesBack(recs, now()) {
		var older tail
		older, err = readTail(dir, MainFile+".1")
		recs = append(older.recs, recs...)
	}
	if err == nil {
		for _, r := range recs {
			if r.Phase != PhaseStarted && r.Phase != PhaseResult && r.Phase != PhaseFollowup {
				err = damaged(MainFile, "holds a refused record, which Queue Goblin keeps in "+RefusedFile)
				break
			}
		}
	}
	if err != nil {
		l.main.broken = err
		return l, err
	}
	l.seed = recs
	if cur.info != nil {
		l.main.known, l.main.size = cur.info, cur.info.Size()
	}
	l.main.cut = cur.owed
	return l, nil
}

// reachesBack reports whether recs hold a record from a whole window ago
// or before, so older records cannot count any more.
func reachesBack(recs []Record, now time.Time) bool {
	edge := now.Add(-action.Window)
	return slices.ContainsFunc(recs, func(r Record) bool { return !r.T.After(edge) })
}

// Err says why the action log cannot be written: nil while it can.
func (l *Log) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.main.broken
}

// Seed gives the records Open read, for action.Limiter.Seed (S14): those
// of actions.jsonl.1's tail first (when read), then actions.jsonl's, in
// log order. Refused records are never among them. Empty when the log is
// damaged.
func (l *Log) Seed() []action.SeedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]action.SeedRecord, 0, len(l.seed))
	for _, r := range l.seed {
		out = append(out, action.SeedRecord{ID: r.ID, At: r.T, Verb: r.Verb, App: r.App, Weight: r.Weight,
			Items: itemKeys(r.Items), Outcome: r.Outcome})
	}
	return out
}

// Action is one action whose started record is written. Its later records
// repeat its id, verb, app, target, call, weight and caller.
type Action struct {
	log    *Log
	base   Record // the fields every record of the action repeats
	from   action.From
	result bool // the result record is written
}

// Begin writes the started record for plan, started by by (S16, S8 step
// 13): call it after the limits are reserved and before the write call.
// When it returns an error, nothing may be sent: release the reservation
// and answer 503. The record holds the plan's target, item name, call,
// weight and item ids (the checked ones first, at most 64), never its
// warnings, effects or live facts.
func (l *Log) Begin(plan action.Plan, by action.Caller) (*Action, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.flushLocked(l.now()) // a pending count of refusals; it never stops an action
	id, err := newID()
	if err != nil {
		return nil, err
	}
	items, err := groups(plan.Items, plan.Also)
	if err != nil {
		return nil, err
	}
	a := &Action{log: l, base: baseOf(id, plan, by), from: by.From}
	r := a.base
	r.T, r.Phase, r.Items = l.now(), PhaseStarted, items
	if err := l.writeLocked(&l.main, r); err != nil {
		return nil, err
	}
	return a, nil
}

// ID is the action's id, "a-" and 12 hex digits.
func (a *Action) ID() string { return a.base.ID }

// Result writes the action's result record, once: done, failed or
// unknown, the app's HTTP status, and a fixed note for the verb and
// outcome (never r.Text, which may hold an app message, S17).
func (a *Action) Result(r action.Result) error {
	switch r.Outcome {
	case action.Done, action.Failed, action.Unknown:
	default:
		return errors.New("audit: a result is done, failed or unknown")
	}
	l := a.log
	l.mu.Lock()
	defer l.mu.Unlock()
	if a.result {
		return errors.New("audit: the action has its result already")
	}
	rec := a.base
	rec.T, rec.Phase, rec.Outcome, rec.HTTP = l.now(), PhaseResult, r.Outcome, httpStatus(r.HTTP)
	rec.Note = resultNote(a.base.Verb, a.base.App, r.Outcome, r.Pending)
	if err := l.writeLocked(&l.main, rec); err != nil {
		return err
	}
	a.result = true
	return nil
}

// Followup writes a follow-up record: what a later check found, as a fixed
// note, and the app item ids it saw (which the limiter remembers).
func (a *Action) Followup(f Followup) error {
	if !f.validSearch() {
		return errors.New("audit: invalid search follow-up counts")
	}
	if !f.validImport() {
		return errors.New("audit: invalid import follow-up counts")
	}

	n, ok := followNotes[f.Note]
	if !ok {
		return errors.New("audit: not a follow-up note")
	}
	if _, ok := action.ParseApp(string(f.App)); !ok {
		return errors.New("audit: a follow-up names one of the apps")
	}
	items, err := groups(f.Items)
	if err != nil {
		return err
	}
	l := a.log
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := a.base
	rec.T, rec.Phase, rec.Outcome, rec.Note, rec.Items = l.now(), PhaseFollowup, n.outcome, f.text(), items
	return l.writeLocked(&l.main, rec)
}

// Refused writes a refused record (S16) for a run refused at S8 step 9
// (WrongPassword), 11 (StateChanged) or 12 (LimitReached) with status, but
// only when the session (its stored digest) holds a live ticket, token,
// for the posted target t. Refused looks the ticket up in store itself, so
// no caller can hand it a plan or a ticket state: a forged, expired, used,
// finished or other session's ticket, another target's, or no store writes
// nothing. by must be that session's caller (its label is
// action.SessionLabel(session)); another is an error. The record is the
// ticket's own plan, never the form. At most RefusedCap are written in any
// RefusedWindow; past that the refusals are counted, and one record per
// window (10 minutes from the first refusal it counts) says how many once
// it is over.
func (l *Log) Refused(store *action.TicketStore, token, session string, t action.Target, by action.Caller, why Reason, status int) error {
	note, ok := refusedNotes[why]
	if !ok {
		return errors.New("audit: not a reason for a refused record")
	}
	if by.Session != action.SessionLabel(session) {
		return errors.New("audit: the caller is not the session that holds the ticket")
	}
	look := store.Look(token, session, t)
	if look.State != action.TicketLive {
		return nil // a forged, expired, used or other session's ticket (S16)
	}
	id, err := newID()
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	err = l.flushLocked(now)
	l.recent = slices.DeleteFunc(l.recent, func(at time.Time) bool { return now.Sub(at) >= RefusedWindow })
	if len(l.recent) >= RefusedCap {
		if l.more == 0 {
			l.moreSince = now
		}
		l.more++
		return err
	}
	r := baseOf(id, look.Plan, by)
	r.T, r.Phase, r.Outcome, r.HTTP, r.Note = now, PhaseRefused, action.Refused, httpStatus(status), note
	werr := l.writeLocked(&l.refused, r)
	if werr == nil {
		l.recent = append(l.recent, now)
	}
	return errors.Join(err, werr)
}

// Flush writes the record that counts the refusals past RefusedCap, once
// their window (10 minutes from the first of them) is over. Begin and
// Refused do it too; a timer may call it so the count is not held until
// the next action. A count that cannot be written is kept for the next
// try.
func (l *Log) Flush() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flushLocked(l.now())
}

func (l *Log) flushLocked(now time.Time) error {
	end := l.moreSince.Add(RefusedWindow)
	if l.more == 0 || now.Before(end) {
		return nil
	}
	if err := l.writeLocked(&l.refused, Record{V: 1, T: end, Phase: PhaseMore, Count: l.more, Note: moreNote(l.more)}); err != nil {
		return err
	}
	l.more, l.moreSince = 0, time.Time{}
	return nil
}

// baseOf is what every record of an action holds, from its plan and
// caller only.
func baseOf(id string, p action.Plan, by action.Caller) Record {
	return Record{V: 1, ID: id, Verb: p.Target.Do, App: p.Target.App,
		Target: &Target{What: p.Target.What, Item: p.Target.Item, Season: p.Target.Season, Req: p.Target.Req,
			Title: cleanText(p.Item, maxTitle)},
		Call:   &Call{Method: p.Call.Method, Path: p.Call.Path, Query: p.Call.Query, Body: p.Call.Body},
		Weight: p.Weight,
		By:     &By{Session: by.Session, Addr: by.Addr.WithZone("")}}
}

// newID makes an action id: "a-" and 6 random bytes in hex.
func newID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("audit: no random bytes for an action id")
	}
	return "a-" + hex.EncodeToString(b), nil
}

// httpStatus keeps an HTTP status, or 0 for anything that is not one.
func httpStatus(s int) int {
	if s < 100 || s > 599 {
		return 0
	}
	return s
}

// groups puts item ids together by app and kind, in order, without
// repeats, at most MaxItems of them; an id that is not an app item's is
// refused.
func groups(lists ...[]action.ItemKey) ([]Items, error) {
	var out []Items
	n := 0
	for _, list := range lists {
		for _, k := range list {
			if !validItem(k.App, k.Kind, k.ID) {
				return nil, errors.New("audit: an item id that is not an app item's")
			}
			i := slices.IndexFunc(out, func(g Items) bool { return g.App == k.App && g.Kind == k.Kind })
			if i >= 0 && slices.Contains(out[i].IDs, k.ID) {
				continue
			}
			if n == MaxItems {
				continue // the limiter seeds no more per record either
			}
			if i < 0 {
				out = append(out, Items{App: k.App, Kind: k.Kind})
				i = len(out) - 1
			}
			out[i].IDs = append(out[i].IDs, k.ID)
			n++
		}
	}
	return out, nil
}

func itemKeys(gs []Items) []action.ItemKey {
	var out []action.ItemKey
	for _, g := range gs {
		for _, id := range g.IDs {
			out = append(out, action.ItemKey{App: g.App, Kind: g.Kind, ID: id})
		}
	}
	return out
}

func validItem(app action.App, kind action.ItemKind, id int) bool {
	if _, ok := action.ParseApp(string(app)); !ok || id < 1 || id > 1<<31-1 {
		return false
	}
	switch kind {
	case action.Episode, action.Movie, action.Series, action.QueueEntry, action.Request:
		return true
	}
	return false
}

// cleanText turns control characters (and the line and paragraph
// separators) into spaces, drops invisible format characters (Unicode Cf,
// such as the ones that turn text right to left or join words unseen) and
// anything that is not valid UTF-8, and keeps at most limit characters.
func cleanText(s string, limit int) string {
	var b []rune
	for _, r := range s {
		if len(b) == limit {
			break
		}
		switch {
		case r == utf8.RuneError || unicode.Is(unicode.Cf, r):
		case unicode.IsControl(r) || r == 0x2028 || r == 0x2029:
			b = append(b, ' ')
		default:
			b = append(b, r)
		}
	}
	return strings.TrimSpace(string(b))
}

// writeLocked checks r, encodes it and appends it to f. l.mu is held.
func (l *Log) writeLocked(f *file, r Record) error {
	if f.broken != nil {
		return f.broken
	}
	line, err := encode(r)
	if err != nil {
		return err
	}
	err = l.appendLocked(f, line)
	if errors.Is(err, ErrDamaged) {
		f.broken = err
	}
	return err
}

// encode checks a record and gives its line with the newline. A line over
// MaxLine shortens the item's name until it fits; one that cannot fit is
// refused.
func encode(r Record) ([]byte, error) {
	for {
		if err := check(r); err != nil {
			return nil, err
		}
		b, err := marshal(r)
		if err != nil {
			return nil, err
		}
		if len(b)-1 <= MaxLine {
			return b, nil
		}
		if r.Target == nil || r.Target.Title == "" {
			return nil, errors.New("audit: the record does not fit in 2 KiB")
		}
		t := *r.Target
		runes := []rune(t.Title)
		t.Title = string(runes[:len(runes)/2])
		r.Target = &t
	}
}

// marshal is r's JSON line, without HTML escapes, with the newline.
func marshal(r Record) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, errors.New("audit: the record cannot be written as JSON")
	}
	return b.Bytes(), nil
}

// afterLook, when set by a test, runs between the look at a path and its
// open.
var afterLook func(path string)

// damaged wraps ErrDamaged with the file and why, in fixed words, and
// what to do.
func damaged(name, why string) error {
	return fmt.Errorf("%w: %s %s; fix-it actions write nothing to it until it is fixed or moved away and Queue Goblin starts again", ErrDamaged, name, why)
}

// appendLocked appends line to f as a plain file Queue Goblin owns, rotating it
// first when the line would take it past its limit, and syncs it before it
// returns. A file that is not plain, that others may write, or (tracked)
// that changed since Queue Goblin last saw it is damage; any other failure is an
// error, after which the next append tries again. l.mu is held.
func (l *Log) appendLocked(f *file, line []byte) error {
	path := filepath.Join(l.dir, f.name)
	before, err := os.Lstat(path)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("audit: cannot look at %s", f.name)
	case exists && !before.Mode().IsRegular():
		return damaged(f.name, "is not a plain file (a link, folder, pipe or device)")
	case f.track && exists != (f.known != nil):
		return damaged(f.name, "was put there or removed by something else while Queue Goblin ran")
	case f.track && exists && (!os.SameFile(f.known, before) || before.Size() != f.size):
		return damaged(f.name, "was changed by something else while Queue Goblin ran")
	}
	if afterLook != nil {
		afterLook(path)
	}
	fh, info, err := openAppend(path, before, exists)
	if err != nil {
		return err
	}
	defer func() {
		if fh != nil {
			fh.Close()
		}
	}()
	size := info.Size()
	var buf []byte
	open := false // the file ends inside a line
	if size > 0 {
		last := make([]byte, 1)
		if _, err := fh.ReadAt(last, size-1); err != nil {
			return fmt.Errorf("audit: cannot read %s", f.name)
		}
		open = last[0] != '\n'
	}
	if open || f.cut {
		// A record cut short: end its line, and say so, so the log reads
		// back whole (readTail).
		if open {
			buf = append(buf, '\n')
		}
		cut, _ := marshal(Record{V: 1, T: l.now(), Phase: PhaseCut})
		buf = append(buf, cut...)
	}
	created := !exists
	if size > 0 && size+int64(len(buf)+len(line)) > f.max {
		fh.Close()
		fh = nil
		if err := os.Rename(path, path+".1"); err != nil {
			return fmt.Errorf("audit: cannot rotate %s", f.name)
		}
		f.known, f.size = nil, 0 // gone by Queue Goblin's own hand: a failed open below is tried again
		syncDir(l.dir)
		if fh, _, err = openAppend(path, nil, false); err != nil {
			return err
		}
		buf, created = nil, true // the cut line stays at the end of the rotated file, which reads back whole
	}
	buf = append(buf, line...)
	_, werr := fh.Write(buf)
	if werr == nil {
		werr = fh.Sync()
	}
	// A write that failed may have left part of buf: the next one starts
	// with a cut marker.
	f.cut = werr != nil
	if after, err := fh.Stat(); err == nil {
		f.known, f.size = after, after.Size()
	} else if f.track {
		return damaged(f.name, "cannot be looked at after a write")
	}
	if created {
		syncDir(l.dir)
	}
	if werr != nil {
		return fmt.Errorf("audit: cannot write %s", f.name)
	}
	return nil
}

// openAppend opens path for appending without following a link or
// waiting, creating it (0600) when it was not there, and judges the open
// file: the same plain file the look found, which other users may not
// write, narrowed to 0600.
func openAppend(path string, before os.FileInfo, exists bool) (*os.File, os.FileInfo, error) {
	name := filepath.Base(path)
	flag := os.O_RDWR | os.O_APPEND | os.O_CREATE | noFollow | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	if !exists {
		flag |= os.O_EXCL // a file put there since the look is someone else's
	}
	fh, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		// A link (refused by noFollow), a pipe or a file put in place
		// since the look.
		if fi, lerr := os.Lstat(path); errors.Is(err, fs.ErrExist) || (lerr == nil && !fi.Mode().IsRegular()) {
			return nil, nil, damaged(name, "changed while Queue Goblin opened it")
		}
		return nil, nil, fmt.Errorf("audit: cannot open %s; check that Queue Goblin can write its data folder", name)
	}
	info, err := fh.Stat()
	switch {
	case err != nil:
		err = fmt.Errorf("audit: cannot look at %s", name)
	case !info.Mode().IsRegular() || (exists && !os.SameFile(before, info)):
		err = damaged(name, "changed while Queue Goblin opened it")
	case othersMayWrite(info.Mode()):
		err = damaged(name, "may be written by other users; run chmod 600 on it")
	default:
		err = narrow(fh, info)
	}
	if err != nil {
		fh.Close()
		return nil, nil, err
	}
	return fh, info, nil
}

// syncDir makes a new or renamed file's name durable.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

var errNarrow = errors.New("audit: cannot make the action log readable by Queue Goblin's user only (chmod 600)")
