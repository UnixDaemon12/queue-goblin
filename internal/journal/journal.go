// Package journal remembers what changed in the stack and when: a link that
// broke, a client that paused, a disk that crossed a line, a version that
// changed, a mapping someone edited. It answers "what changed before it
// broke", and it feeds notifications.
//
// Each snapshot is turned into an Observation: the things that are not fine
// right now (by a stable key), and values worth watching (versions,
// mappings, folder lists). Observe compares it with what it saw before. A
// new status must be seen in Confirm snapshots in a row before it counts,
// so a single blip neither enters the journal nor sends an alert.
//
// Fix-it actions add events of their own through Record (kind action,
// fixed keys): a run's result, a bad follow-up, and two security events.
// Pairing's audit records come through RecordPairing (pairing.go), also
// of kind action. They are never problems and never tracked.
//
// The journal lives in the data directory: journal-state.json (what was
// last confirmed) and journal.jsonl (the events, newest last, bounded).
package journal

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/regfile"
)

// Status values, as elsewhere in Queue Goblin. A key absent from an Observation
// is OK, and so is Info: the journal records problems, not notes.
const (
	OK      = "ok"
	Info    = "info"
	Unknown = "unknown"
	Warn    = "warn"
	Fail    = "fail"
)

var rank = map[string]int{OK: 0, Info: 1, Unknown: 2, Warn: 3, Fail: 4}

// Rank orders statuses from ok (0) to fail (4).
func Rank(status string) int { return rank[status] }

// State is something that is not fine right now.
type State struct {
	Status string
	Text   string // what is wrong, as a sentence
	Href   string // the page that explains it
}

// Value is something worth watching for changes, like a version. Set
// values are compared as sets and described as added and removed items.
type Value struct {
	Label string // "Sonarr's version"
	Value string
	Set   []string
	Href  string
}

// Observation is one snapshot, as the journal sees it.
type Observation struct {
	States map[string]State
	Values map[string]Value
	// Hold names the keys this snapshot could not see (an app that is down
	// takes its own findings with it). A held key that is absent keeps what
	// was confirmed, instead of reading as fixed.
	Hold func(key string) bool
}

// Kinds of event.
const (
	KindStatus = "status" // something became worse, better or fine
	KindChange = "change" // a watched value changed
	KindAction = "action" // a fix-it action, or a wrong password around one (Record)
)

// The keys Record takes, and the only keys of kind action: fixed, never
// per item, so the bound on keys holds (S19). An action event never has
// From or To, so it is never a problem (Problem, Since).
const (
	// One event per fix-it action run, at its result: info when done,
	// warn when it failed or the outcome is unknown. Text is fixed text
	// per verb and outcome with the item's name, never an app message.
	KeyActionQueue    = "action:queue"
	KeyActionSearch   = "action:search"
	KeyActionImport   = "action:import"
	KeyActionRequests = "action:requests"
	// KeyActionFollowup is a follow-up whose news is bad, warn, fixed text.
	KeyActionFollowup = "action:followup"
	// KeyActionRefused is a wrong Queue Goblin password on a fix-it action, and
	// KeySessionEnded a session Queue Goblin signed out after 3 wrong passwords
	// on any password form. Their text is fixed, with the client's address
	// only (ActionRefused, SessionEnded); they are the only action events
	// that are security events.
	KeyActionRefused = "security:action-refused"
	KeySessionEnded  = "security:session-ended"
)

const (
	KeySnoozed   = "snooze:start"
	KeyUnsnoozed = "snooze:end"
)

// Snoozed records the change without copying the problem or its reason.
func Snoozed(at time.Time, active bool) Event {
	e := Event{Time: at, Kind: KindAction, Status: Info, Key: KeySnoozed, Text: "Snoozed a problem."}
	if !active {
		e.Key, e.Text = KeyUnsnoozed, "Unsnoozed a problem."
	}
	return e
}

var recordKeys = map[string]bool{KeyActionQueue: true, KeyActionSearch: true, KeyActionImport: true,
	KeyActionRequests: true, KeyActionFollowup: true, KeyActionRefused: true, KeySessionEnded: true, KeySnoozed: true, KeyUnsnoozed: true}

// The fixed sentences of the two security action events, without the
// address; with one, ", from <address>" goes before the full stop.
var fixedSentence = map[string]string{
	KeyActionRefused: "A fix-it action was refused: wrong Queue Goblin password",
	KeySessionEnded:  "Queue Goblin signed a session out after 3 wrong passwords",
}

// ActionRefused is the event for a wrong Queue Goblin password on a fix-it
// action, from addr (the zero Addr leaves the address out).
func ActionRefused(at time.Time, addr netip.Addr) Event {
	return securityEvent(KeyActionRefused, at, addr)
}

// SessionEnded is the event for a session Queue Goblin signed out after 3 wrong
// passwords on any password form, from addr (the zero Addr leaves the
// address out).
func SessionEnded(at time.Time, addr netip.Addr) Event {
	return securityEvent(KeySessionEnded, at, addr)
}

func securityEvent(key string, at time.Time, addr netip.Addr) Event {
	return Event{Time: at, Key: key, Kind: KindAction, Status: Warn, Text: fixedText(key, addr)}
}

// fixedText is key's sentence with addr, when it is one; an address with
// a zone (an interface name) is left out, since the zone is not an
// address.
func fixedText(key string, addr netip.Addr) string {
	if !addr.IsValid() || addr.Zone() != "" {
		return fixedSentence[key] + "."
	}
	return fixedSentence[key] + ", from " + addr.String() + "."
}

// FixedText gives the text a security:action-refused or
// security:session-ended event may carry: its fixed sentence with the
// address its Text names, when the Text is exactly that, and the sentence
// without an address otherwise, so no title, host or target can ride on
// it. ok is false for any other key.
func FixedText(e Event) (text string, ok bool) {
	sentence, ok := fixedSentence[e.Key]
	if !ok {
		return "", false
	}
	if rest, found := strings.CutPrefix(e.Text, sentence+", from "); found {
		if a, err := netip.ParseAddr(strings.TrimSuffix(rest, ".")); err == nil && fixedText(e.Key, a) == e.Text {
			return e.Text, true
		}
	}
	return fixedText(e.Key, netip.Addr{}), true
}

// Record adds one fix-it action event (S19) to the journal, clipped and
// written like the events a look confirms; it is never tracked, so it
// never counts against the bound on keys. Only the fixed keys above are
// taken, as kind action (an event without a kind is given it), without
// From, To or Initial, at info or warn, with a time, and with a link to a
// page of Queue Goblin's own or none; the two security events must carry the
// text FixedText gives. Anything else is refused and nothing is kept.
func (j *Journal) Record(e Event) error {
	if e.Kind == "" {
		e.Kind = KindAction
	}
	switch {
	case !recordKeys[e.Key]:
		return errors.New("journal: not a fix-it action key")
	case e.Kind != KindAction:
		return errors.New("journal: a fix-it action event is of kind action")
	case e.From != "" || e.To != "" || e.Initial:
		return errors.New("journal: a fix-it action event has no From, To or Initial")
	case e.Status != Info && e.Status != Warn:
		return errors.New("journal: a fix-it action event is info or warn")
	case e.Time.IsZero():
		return errors.New("journal: a fix-it action event needs a time")
	case e.Href != "" && (!strings.HasPrefix(e.Href, "/") || strings.HasPrefix(e.Href, "//") || strings.ContainsAny(e.Href, `\:`)):
		return errors.New("journal: a fix-it action event links only to a page of Queue Goblin's")
	}
	if text, fixed := FixedText(e); fixed && text != e.Text {
		return errors.New("journal: a security action event carries its fixed text only")
	}
	e.Text = clip(e.Text)
	_ = j.add(e, false) // a fix-it event not written is logged; the action happened
	return nil
}

// add keeps one event that is never tracked (Record, RecordPairing) and
// appends it to journal.jsonl, in the order the events were added. It
// returns the error of writing the event, when it was not written. Such an
// event is kept in memory all the same, unless forget is set: then it is
// dropped from memory, and no later rewrite of the kept events puts it on
// disk (unsaved), so it never takes effect after a restart either.
func (j *Journal) add(e Event, forget bool) error {
	j.mu.Lock()
	j.events = bound(append(j.events, e))
	var w pending
	if j.dir != "" {
		w = pending{events: []Event{e}, all: append([]Event(nil), j.events...)}
	}
	j.io.Lock() // before mu is released, so writes keep the order of the events
	j.mu.Unlock()
	err := j.write(w)
	if err != nil && forget {
		// Writes queued behind this one may already hold e in their copy of
		// the kept events; their rewrite leaves it out.
		j.unsaved = append(j.unsaved, e)
	}
	j.io.Unlock()
	if err != nil && forget {
		j.mu.Lock()
		for i := len(j.events) - 1; i >= 0; i-- {
			if j.events[i] == e {
				j.events = append(j.events[:i:i], j.events[i+1:]...)
				break
			}
		}
		j.mu.Unlock()
	}
	return err
}

// Pairing records are bounded apart from the other events, and an admin's
// records apart from the rest, so a flood of records a paired peer causes
// (a bad rotate statement per request, say) evicts only older records of
// its own class: never a fix-it or security event, never a problem's
// history, never an admin's own pairing record (documented defaults).
const (
	MaxPairingAdmin = 500  // pairing records of an admin's change (PairingRecord.Admin)
	MaxPairingPeer  = 1000 // every other pairing record
	// MaxKept is every event the journal keeps.
	MaxKept = MaxEvents + MaxPairingAdmin + MaxPairingPeer
)

// The classes of event, each with its own bound.
const (
	classOther = iota
	classPairingAdmin
	classPairingPeer
)

var classBound = [...]int{classOther: MaxEvents, classPairingAdmin: MaxPairingAdmin, classPairingPeer: MaxPairingPeer}

// classOf is an event's class. Record never takes a pairing key, so only
// RecordPairing makes the pairing classes.
func classOf(e Event) int {
	switch {
	case !strings.HasPrefix(e.Key, PairingPrefix):
		return classOther
	case strings.HasSuffix(e.Text, pairingAdminMark+"."):
		return classPairingAdmin
	}
	return classPairingPeer
}

// bound keeps the newest events of each class within its bound, in their
// order; events itself when nothing goes.
func bound(events []Event) []Event {
	var over [len(classBound)]int
	for _, e := range events {
		over[classOf(e)]++
	}
	drop := false
	for c := range over {
		over[c] = max(over[c]-classBound[c], 0)
		drop = drop || over[c] > 0
	}
	if !drop {
		return events
	}
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if c := classOf(e); over[c] > 0 {
			over[c]--
			continue
		}
		out = append(out, e)
	}
	return out
}

// Bound keeps what the journal keeps of events (oldest first): the newest
// of each class within its bound. For a reader of journal.jsonl.
func Bound(events []Event) []Event { return bound(events) }

// Event is one confirmed change.
type Event struct {
	Time   time.Time `json:"time"`
	Key    string    `json:"key"`
	Kind   string    `json:"kind"`
	From   string    `json:"from,omitempty"` // previous status, or previous value
	To     string    `json:"to,omitempty"`   // new status, or new value
	Status string    `json:"status"`         // how it reads: the new status, ok when resolved, info for changes
	Text   string    `json:"text"`
	Href   string    `json:"href,omitempty"`
	// Initial marks problems found on the very first look, with nothing to
	// compare against. They are recorded but never sent as alerts.
	Initial bool `json:"initial,omitempty"`
}

// Problem reports whether the event is something getting worse.
func (e Event) Problem() bool {
	return e.Kind == KindStatus && rank[e.To] > rank[e.From]
}

// Limits.
const (
	MaxEvents  = 2000     // kept in memory and on disk, pairing records apart
	maxFile    = 8 << 20  // journal.jsonl never passes this; a write that would is a rewrite
	maxState   = 4 << 20  // journal-state.json larger than this is ignored
	maxText    = 500      // characters per event text
	maxKeys    = 5000     // tracked keys; beyond this, new keys are ignored
	maxSetItem = 20       // items named in a set change
	maxLine    = 64 << 10 // longer lines in journal.jsonl are skipped
	stateFile  = "journal-state.json"
	eventsFile = "journal.jsonl"
)

type tracked struct {
	Status    string `json:"status"` // confirmed status
	Text      string `json:"text"`
	Href      string `json:"href,omitempty"`
	Candidate string `json:"candidate,omitempty"`
	Seen      int    `json:"seen,omitempty"` // snapshots in a row with Candidate
}

type savedState struct {
	Version int                 `json:"version"`
	Tracked map[string]*tracked `json:"tracked"`
	Values  map[string]string   `json:"values"`
	// Began is the time of the journal's first look, when it started with
	// no state and no events; zero when not known (a journal older than
	// this field, or one whose state was set aside).
	Began time.Time `json:"began,omitzero"`
}

// The opens regfile does (never waiting, a regular file only), in
// variables so a test can put something in place between regfile's look at
// the path and its open.
var (
	openRead   = regfile.Open
	openAppend = regfile.OpenAppend
)

// closeAppended closes the events file after an append; a variable so a
// test can make the close fail after the write went through.
var closeAppended = (*os.File).Close

// Journal is safe for concurrent use.
type Journal struct {
	mu sync.Mutex
	// io orders the writes: Observe takes it before it lets go of mu, so
	// files are written in the order the looks were made, while readers
	// only wait for mu.
	io      sync.Mutex
	saved   [sha256.Size]byte // under io: the state last written, to skip unchanged writes
	unsaved []Event           // under io: events add was told to forget, which a rewrite leaves out
	dir     string
	confirm int
	tracked map[string]*tracked
	values  map[string]string
	pending map[string]*pendingValue // value changes not yet confirmed
	events  []Event
	fresh   bool      // no saved state: the next Observe is the first look
	began   time.Time // the first look's time, when known (savedState.Began)
	logf    func(level, format string, args ...any)
}

// pendingValue is a new value seen in Seen snapshots in a row.
type pendingValue struct {
	val  string
	seen int
}

// Open loads the journal from dir ("" keeps it in memory only). Confirm is
// how many snapshots in a row a new status needs (at least 1).
func Open(dir string, confirm int, logf func(string, string, ...any)) (*Journal, error) {
	if confirm < 1 {
		confirm = 1
	}
	if logf == nil {
		logf = func(string, string, ...any) {}
	}
	j := &Journal{dir: dir, confirm: confirm, tracked: map[string]*tracked{}, values: map[string]string{},
		pending: map[string]*pendingValue{}, fresh: true, logf: logf}
	if dir == "" {
		return j, nil
	}
	if err := j.loadState(); err != nil {
		return nil, err
	}
	if err := j.loadEvents(); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *Journal) loadState() error {
	path := filepath.Join(j.dir, stateFile)
	f, err := openRead(path, maxState)
	err = swappedIn(path, err)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case errors.Is(err, regfile.ErrNotRegular):
		j.setAside(stateFile, "is not a regular file", "starting fresh")
		return nil
	case errors.Is(err, regfile.ErrTooLarge):
		j.setAside(stateFile, "is unreadable or too large", "starting fresh")
		return nil
	case err != nil:
		return fmt.Errorf("journal: cannot read %s", stateFile)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxState+1))
	f.Close()
	var st savedState
	switch {
	case err != nil || len(raw) > maxState:
		j.setAside(stateFile, "is unreadable or too large", "starting fresh")
		return nil
	case json.Unmarshal(raw, &st) != nil || st.Version != 1:
		j.setAside(stateFile, "is not valid", "starting fresh")
		return nil
	}
	for k, t := range st.Tracked {
		if t != nil && rank[t.Status] > rank[Info] && len(j.tracked) < maxKeys {
			j.tracked[k] = t
		}
	}
	for k, v := range st.Values {
		if len(j.values) < maxKeys {
			j.values[k] = v
		}
	}
	j.began = st.Began
	j.fresh = false
	return nil
}

// Began is when the journal began: the time of its first look, when it
// started with neither state nor events. Zero when not known.
func (j *Journal) Began() time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.began
}

// ReadBegan reads when the journal in dir began (see Began) from its state
// file, for a reader that does not open the journal. Zero when the file is
// missing, unreadable or damaged, or holds no start.
func ReadBegan(dir string) time.Time {
	f, err := openRead(filepath.Join(dir, stateFile), maxState)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	var st struct {
		Version int       `json:"version"`
		Began   time.Time `json:"began"`
	}
	if json.NewDecoder(io.LimitReader(f, maxState)).Decode(&st) != nil || st.Version != 1 {
		return time.Time{}
	}
	return st.Began
}

func (j *Journal) loadEvents() error {
	path := filepath.Join(j.dir, eventsFile)
	f, err := openRead(path, maxFile*2)
	err = swappedIn(path, err)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case errors.Is(err, regfile.ErrNotRegular):
		j.setAside(eventsFile, "is not a regular file", "starting fresh")
		return nil
	case errors.Is(err, regfile.ErrTooLarge):
		// Queue Goblin never writes it past maxFile (see write): something else,
		// or an older Queue Goblin, made it this large.
		j.setAside(eventsFile, "is too large", "starting fresh")
		return nil
	case err != nil:
		return fmt.Errorf("journal: cannot read %s", eventsFile)
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, maxFile*2), maxLine)
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Queue Goblin never writes a line this long: skip it to its end.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			if err != nil {
				break
			}
			continue
		}
		var e Event
		if len(line) > 0 && json.Unmarshal(line, &e) == nil && e.Key != "" && !e.Time.IsZero() {
			j.events = append(j.events, e)
		}
		if err != nil {
			break
		}
	}
	j.events = bound(j.events)
	return nil
}

// Observe compares an observation with what was confirmed before, records
// the confirmed changes, and returns them (oldest first).
func (j *Journal) Observe(o Observation, now time.Time) []Event {
	j.mu.Lock()
	out := j.observe(o, now)
	w := j.snapshot(out)
	j.io.Lock() // before mu is released, so writes keep the order of the looks
	j.mu.Unlock()
	defer j.io.Unlock()
	_ = j.write(w) // logged; the next look writes the state again
	return out
}

func (j *Journal) observe(o Observation, now time.Time) []Event {
	var out []Event
	first := j.fresh
	j.fresh = false
	if first && len(j.events) == 0 && j.dir != "" {
		j.began = now // History begins with this look
	}

	keys := make([]string, 0, len(o.States)+len(j.tracked))
	seen := map[string]bool{}
	for k := range o.States {
		keys, seen[k] = append(keys, k), true
	}
	for k := range j.tracked {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		cur, present := o.States[k]
		if !present && o.Hold != nil && o.Hold(k) {
			continue // not seen this time: neither fixed nor still broken
		}
		if !present || rank[cur.Status] <= rank[Info] { // notes are not problems
			cur = State{Status: OK}
		}
		t := j.tracked[k]
		if t == nil {
			if cur.Status == OK {
				continue
			}
			if len(j.tracked) >= maxKeys {
				continue
			}
			t = &tracked{Status: OK}
			j.tracked[k] = t
		}
		if cur.Status != OK {
			t.Text, t.Href = clip(cur.Text), cur.Href // keep the latest wording
		}
		if cur.Status == t.Status {
			if t.Status == OK {
				delete(j.tracked, k) // a blip that never became a problem
			} else {
				t.Candidate, t.Seen = "", 0
			}
			continue
		}
		// Checks in a row that are all not fine confirm a problem even when
		// it moves between warn and fail; the latest status is the one kept.
		if t.Candidate == "" || (cur.Status == OK) != (t.Candidate == OK) {
			t.Seen = 0
		}
		t.Candidate = cur.Status
		t.Seen++
		if t.Seen < j.confirm && !first {
			continue
		}
		e := Event{Time: now, Key: k, Kind: KindStatus, From: t.Status, To: cur.Status, Status: cur.Status, Text: t.Text, Href: t.Href, Initial: first}
		if cur.Status == OK {
			e.Status, e.Text = OK, "Resolved: "+t.Text
		}
		out = append(out, e)
		t.Status, t.Candidate, t.Seen = cur.Status, "", 0
		if t.Status == OK {
			delete(j.tracked, k)
		}
	}

	vkeys := make([]string, 0, len(o.Values))
	for k := range o.Values {
		vkeys = append(vkeys, k)
	}
	sort.Strings(vkeys)
	for _, k := range vkeys {
		v := o.Values[k]
		val := v.Value
		if v.Set != nil {
			s := append([]string(nil), v.Set...)
			sort.Strings(s)
			val = strings.Join(s, "\n")
		}
		old, known := j.values[k]
		if !known {
			if len(j.values) < maxKeys {
				j.values[k] = val
			}
			continue
		}
		if old == val {
			delete(j.pending, k)
			continue
		}
		// A change, like a status, counts once it is seen in Confirm
		// snapshots in a row: a one-check blip is not a change.
		p := j.pending[k]
		if p == nil || p.val != val {
			p = &pendingValue{val: val}
			j.pending[k] = p
		}
		p.seen++
		if p.seen < j.confirm {
			continue
		}
		delete(j.pending, k)
		j.values[k] = val
		e := Event{Time: now, Key: k, Kind: KindChange, From: clip(old), To: clip(val), Status: Info, Href: v.Href}
		if v.Set != nil {
			e.Text = clip(setChange(v.Label, split(old), split(val)))
		} else {
			e.Text = clip(fmt.Sprintf("%s changed from %s to %s.", v.Label, orNone(old), orNone(val)))
		}
		out = append(out, e)
	}
	for k := range j.pending {
		if _, ok := o.Values[k]; !ok {
			delete(j.pending, k)
		}
	}

	if len(out) > 0 {
		j.events = bound(append(j.events, out...))
	}
	return out
}

// Recent returns up to n events, newest first.
func (j *Journal) Recent(n int) []Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	if n <= 0 || n > len(j.events) {
		n = len(j.events)
	}
	out := make([]Event, 0, n)
	for i := len(j.events) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, j.events[i])
	}
	return out
}

// Since reports when each key's current problem was confirmed, for "since
// 14:05" next to it. Keys that are fine are absent.
func (j *Journal) Since() map[string]time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]time.Time{}
	for i := len(j.events) - 1; i >= 0; i-- {
		e := j.events[i]
		if e.Kind != KindStatus {
			continue
		}
		if _, done := out[e.Key]; done {
			continue
		}
		if t, ok := j.tracked[e.Key]; ok && t.Status != OK && t.Status == e.To {
			out[e.Key] = e.Time
		}
	}
	return out
}

// pending is what one look writes, taken under mu and written after it.
type pending struct {
	state  []byte
	events []Event // the new events
	all    []Event // every event kept, for a rewrite; nil without new events
}

// snapshot takes what this look must write. The caller holds mu.
func (j *Journal) snapshot(out []Event) pending {
	var w pending
	if j.dir == "" {
		return w
	}
	raw, err := json.Marshal(savedState{Version: 1, Tracked: j.tracked, Values: j.values, Began: j.began})
	if err != nil {
		j.logf("warn", "journal: saving state failed: %v", err)
	}
	w.state = raw
	if len(out) > 0 {
		w.events = out
		w.all = append([]Event(nil), j.events...)
	}
	return w
}

// write saves a look's state and appends its events. The caller holds io.
//
// It returns the error of writing w's events, nil when they were written
// or there were none; a state that was not saved is only logged.
func (j *Journal) write(w pending) error {
	if j.dir == "" {
		return nil
	}
	// Most looks change nothing: the state is written only when it differs.
	if sum := sha256.Sum256(w.state); w.state != nil && sum != j.saved {
		if err := writeAtomic(filepath.Join(j.dir, stateFile), w.state); err != nil {
			j.logf("warn", "journal: saving state failed: %v", err)
		} else {
			j.saved = sum
		}
	}
	if len(w.events) == 0 {
		return nil
	}
	path := filepath.Join(j.dir, eventsFile)
	f, err := openAppend(path, 0o600)
	if errors.Is(swappedIn(path, err), regfile.ErrNotRegular) {
		// Put there while Queue Goblin runs: a named pipe would take the events
		// until its buffer is full and then hold every later look.
		j.setAside(eventsFile, "is not a regular file", "writing the events kept to a new one")
		return j.rewrite(path, w.all)
	}
	if err != nil {
		j.logf("warn", "journal: cannot append events: %v", err)
		return err
	}
	// The size is the open file's, which regfile judged a regular file:
	// anything else was moved aside above, whatever size it reports.
	fi, err := f.Stat()
	var b bytes.Buffer
	// A write cut short (a crash, a full disk) leaves a line without its
	// newline; start on a fresh line so the next event is not lost with it.
	if err == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
			b.WriteByte('\n')
		}
	}
	for _, e := range w.events {
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	// Judged with this look's lines: one look has no size bound, and a file
	// past twice maxFile is set aside at the next start.
	if err != nil || fi.Size()+int64(b.Len()) > maxFile {
		f.Close()
		return j.rewrite(path, w.all) // with only what is kept in memory
	}
	if _, err := f.Write(b.Bytes()); err != nil {
		f.Close()
		j.logf("warn", "journal: cannot append events: %v", err)
		return err
	}
	// The lines are in the file once Write returns: a restart reads them
	// back. A close that fails after that does not unwrite them, so the
	// events stay kept and the write counts as done; the failure is logged.
	if err := closeAppended(f); err != nil {
		j.logf("warn", "journal: events written, but closing the file failed: %v", err)
	}
	return nil
}

// rewrite replaces the events file with all, the events kept: the newest
// of them whose lines fit in maxFile, as kept events have no size bound
// either. It returns the error of writing it.
func (j *Journal) rewrite(path string, all []Event) error {
	if len(j.unsaved) > 0 {
		// Copies are written in the order they were taken, so once one no
		// longer holds a forgotten event, no later one does: it is let go.
		kept, still := make([]Event, 0, len(all)), j.unsaved[:0]
		for _, u := range j.unsaved {
			if slices.Contains(all, u) {
				still = append(still, u)
			}
		}
		for _, e := range all {
			if !slices.Contains(still, e) {
				kept = append(kept, e)
			}
		}
		all, j.unsaved = kept, still
	}
	lines := make([][]byte, len(all))
	from, size := len(all), 0
	for ; from > 0; from-- {
		line, _ := json.Marshal(all[from-1])
		if size+len(line)+1 > maxFile {
			break
		}
		lines[from-1] = append(line, '\n')
		size += len(line) + 1
	}
	if err := writeAtomic(path, bytes.Join(lines[from:], nil)); err != nil {
		j.logf("warn", "journal: rewriting events failed: %v", err)
		return err
	}
	return nil
}

// swappedIn reports a failed open as regfile.ErrNotRegular when what is at
// path now is not a regular file: one put there after regfile's look (a
// socket cannot be opened at all) is then moved aside like one the look
// found, as a damaged file is, never waited on and never a reason to stop.
func swappedIn(path string, err error) error {
	if err != nil {
		if fi, serr := os.Stat(path); serr == nil && !fi.Mode().IsRegular() {
			return regfile.ErrNotRegular
		}
	}
	return err
}

// keepAside is how many set-aside copies of each file are kept.
const keepAside = 2

// setAside moves a damaged file out of the way, so the next save does not
// overwrite it, keeps only the newest copies set aside before, and logs
// what happens next.
func (j *Journal) setAside(name, why, next string) {
	to, err := SetAside(j.dir, name, time.Now())
	if err != nil && to != "" {
		j.logf("warn", "journal: %s %s; moved it to %s, but %v; %s", name, why, filepath.Base(to), err, next)
		return
	}
	if err != nil {
		j.logf("warn", "journal: %s %s, and it could not be moved aside (%v); %s", name, why, err, next)
		return
	}
	j.logf("warn", "journal: %s %s; moved it to %s and %s", name, why, filepath.Base(to), next)
}

// ErrAsideCleanup means the rename succeeded, but old copies could not be
// listed or removed. The retention limit is not guaranteed until a later
// cleanup succeeds.
var ErrAsideCleanup = errors.New("old copies could not be removed")

// SetAside renames dir/name to name.corrupt-<time> and keeps that new copy
// plus the newest prior copy, even when the clock moved backwards. It never
// replaces one: a copy set aside in the same second as others is numbered
// after them (-001, -002, ...), so
// the names still sort oldest first. A nonempty returned path means the
// rename succeeded, even when ErrAsideCleanup reports incomplete pruning.
// Nonempty directories are never recursively removed to satisfy retention.
func SetAside(dir, name string, now time.Time) (string, error) {
	prefix := name + ".corrupt-"
	base := prefix + now.UTC().Format("20060102-150405")
	next := 0
	copies, err := asideCopies(dir, prefix)
	if err != nil {
		return "", errors.New("cannot list old copies before moving the damaged file")
	}
	for _, n := range copies {
		if n == base {
			next = max(next, 1)
		} else if c, ok := strings.CutPrefix(n, base+"-"); ok {
			if k, err := strconv.Atoi(c); err == nil && k >= next {
				next = k + 1
			}
		}
	}
	to := filepath.Join(dir, base)
	if next > 999 {
		return "", errors.New("too many copies set aside this second")
	} else if next > 0 {
		to += fmt.Sprintf("-%03d", next)
	}
	if _, err := os.Lstat(to); err == nil { // the folder could not be listed, say
		return "", fmt.Errorf("%s is there already", filepath.Base(to))
	}
	if err := os.Rename(filepath.Join(dir, name), to); err != nil {
		return "", err
	}
	old, err := asideCopies(dir, prefix) // sorted: oldest first
	if err != nil {
		return to, ErrAsideCleanup
	}
	// Never prune the evidence just preserved, even when earlier copies
	// have timestamps in the future after a clock correction.
	prior := old[:0]
	for _, n := range old {
		if n != filepath.Base(to) {
			prior = append(prior, n)
		}
	}
	var cleanupErr error
	for len(prior) > keepAside-1 {
		if err := os.Remove(filepath.Join(dir, prior[0])); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr = ErrAsideCleanup
		}
		prior = prior[1:]
	}
	return to, cleanupErr
}

// readDir lists a folder for asideCopies. Tests replace it to inject a
// listing failure; nothing else does. It is package state: a test that
// replaces it must not call t.Parallel, and must put it back.
var readDir = os.ReadDir

// asideCopies returns the names in dir that start with prefix, sorted.
func asideCopies(dir, prefix string) ([]string, error) {
	entries, err := readDir(dir) // sorted by name
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// TempPattern names writeAtomic's temporary files, beside the journal's
// files in the data directory (an os.CreateTemp pattern). One left by a
// stop mid-write is removed at the next start (cmd/queue-goblin
// staletemp.go).
const TempPattern = ".journal-*"

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), TempPattern)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil { // on disk before the rename replaces the old file
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func setChange(label string, old, cur []string) string {
	was := map[string]bool{}
	for _, s := range old {
		was[s] = true
	}
	is := map[string]bool{}
	for _, s := range cur {
		is[s] = true
	}
	var added, removed []string
	for _, s := range cur {
		if !was[s] {
			added = append(added, s)
		}
	}
	for _, s := range old {
		if !is[s] {
			removed = append(removed, s)
		}
	}
	var parts []string
	if len(added) > 0 {
		parts = append(parts, "added "+list(added))
	}
	if len(removed) > 0 {
		parts = append(parts, "removed "+list(removed))
	}
	if len(parts) == 0 {
		return label + " changed."
	}
	return label + ": " + strings.Join(parts, "; ") + "."
}

func list(items []string) string {
	if len(items) > maxSetItem {
		return strings.Join(items[:maxSetItem], ", ") + fmt.Sprintf(" and %d more", len(items)-maxSetItem)
	}
	return strings.Join(items, ", ")
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func clip(s string) string {
	if len(s) <= maxText {
		return s
	}
	cut := maxText
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
