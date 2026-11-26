// Package snooze keeps the problems an admin chose to snooze: hidden from
// "Needs you" and from alerts for a day, a week, or until the problem
// changes. A standby client or an app left open on purpose then stops
// keeping the overview yellow for good. /metrics keeps the real status.
//
// The store is Queue Goblin's own file, <data>/snoozes.json. It is written whole
// (a temporary file in the same folder, synced, then renamed over the old
// one) and only its owner may read or write it. It is read as a plain file
// only: a link, pipe, device, socket or folder at its path is refused, the
// way internal/regfile refuses what is not a regular file, and so is a
// file other users may write. Reads stop at 1 MiB.
//
// Every limit fails closed, towards showing problems:
//   - a snooze lasts 30 days at most, however it was made, and is in force
//     only between its start and its end, so a clock set back cannot
//     stretch it; one that starts more than five minutes from now (made
//     while the clock was ahead, or written by hand) is over for good, and
//     never takes room among the 500;
//   - every snooze ends when its problem gets worse or takes a status
//     Queue Goblin does not know, and "until it changes" also ends when the
//     problem's detail changes or it is fixed;
//   - only the kinds of problem Queue Goblin makes can be snoozed (a key needs
//     one of its namespaces, "client:", "setup:" ...); Queue Goblin's own access
//     warnings ("access:...", and the Docker socket proxy self-test,
//     "hostsource:docker:proxy") and other own items ("queue-goblin:...") never
//     can;
//   - at most 500 snoozes;
//   - a damaged file is reported and left exactly as it is: nothing is
//     snoozed and nothing is written until it is fixed or removed. It is
//     never silently emptied. The file is judged again before every write
//     and on every Prune: changed outside Queue Goblin while it runs, it is
//     refused the same way until Queue Goblin reads it again.
//
// The file holds each problem's key and status and a hash of its detail,
// never the detail itself, which can name titles and folders. The reason
// is the admin's own words; it belongs on the snoozes page only, never in
// metrics or alerts.
package snooze

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// File is the store's file in the data directory.
const File = "snoozes.json"

// Limits.
const (
	// MaxEntries is the most snoozes the store holds.
	MaxEntries = 500
	// MaxFor is the longest a snooze lasts, and how long "until it
	// changes" lasts when nothing changes.
	MaxFor = 30 * 24 * time.Hour
	// maxFile is the largest file read, in bytes. A full store of the
	// longest keys and reasons stays well under it.
	maxFile = 1 << 20
	// drift is how far a snooze's start may be ahead of now and still be
	// kept: the clock drifting back a little. Further ahead, the snooze
	// came from a clock that was ahead, or a hand edit, and is over.
	drift = 5 * time.Minute
	// maxKey is the longest key, in bytes.
	maxKey = 256
	// maxReason is the longest reason, in characters.
	maxReason = 120
	// version is the file format.
	version = 1
)

// Mode is how long a snooze lasts.
type Mode string

// The modes.
const (
	Day         Mode = "day"    // 24 hours
	Week        Mode = "week"   // 7 days
	UntilChange Mode = "change" // until the problem changes, 30 days at most
)

// lasts is how long each mode lasts.
var lasts = map[Mode]time.Duration{Day: 24 * time.Hour, Week: 7 * 24 * time.Hour, UntilChange: MaxFor}

// Errors. Their text is for the admin: what is wrong and what to do.
var (
	ErrNotSnoozable = errors.New("access warnings about Queue Goblin itself cannot be snoozed")
	ErrFull         = errors.New("500 problems are snoozed already; unsnooze some first")
	ErrBadKey       = errors.New("that problem cannot be snoozed: its name is not one Queue Goblin made")
	ErrBadMode      = errors.New("a snooze lasts a day, a week, or until the problem changes")
	ErrBadStatus    = errors.New("only a problem can be snoozed")
	ErrBadReason    = errors.New("the reason must be one line of 120 characters at most")
	// ErrDamaged is a file that cannot be trusted. The error that wraps it
	// says why, never what the file holds. The store reads the file only
	// when Queue Goblin starts, so every fix ends with a restart.
	ErrDamaged = errors.New("snoozes.json in Queue Goblin's data folder is damaged, so nothing is snoozed; fix or remove it, then restart Queue Goblin")
)

// rank orders the statuses a problem can have. ok is not a problem: a
// snooze cannot be made for it, and it means the problem was fixed.
var rank = map[string]int{"ok": 0, "info": 1, "unknown": 2, "warn": 3, "fail": 4}

// isProblem reports whether status is one a snooze can be made for.
func isProblem(status string) bool {
	r, ok := rank[status]
	return ok && r > 0
}

// namespaces are the kinds of problem Queue Goblin makes that may be snoozed: the
// part of a key before its first colon. Everything else is refused, so a
// new kind of item (a new access warning, say) stays unsnoozable until it
// is added here on purpose. "exposure" is the lock check's (F02), whose
// open apps are accepted through a snooze.
var namespaces = map[string]bool{
	"app": true, "backup": true, "cert": true, "client": true, "exposure": true, "folder": true, "forecast": true,
	"health": true, "host": true, "hostsource": true, "indexer": true, "link": true, "media": true,
	"request": true, "rootfolder": true, "seerr": true, "service": true, "setup": true, "storage": true,
	"stuck": true,
}

// reserved are the namespaces of Queue Goblin's own items, never snoozed and
// never in namespaces: its access warnings and its own state (a stale
// look, say). They get their own error.
var reserved = []string{"access", "gluarr", "queue-goblin"}

// ownAccess are the keys, in namespaces that hold ordinary problems, of
// warnings about the access Queue Goblin itself holds: never snoozed, in any case
// (decision D6). The Docker socket proxy self-test says Queue Goblin can read
// more than it needs on a Docker endpoint, up to root on its host.
var ownAccess = []string{"hostsource:docker:proxy"}

// Entry is one snooze.
type Entry struct {
	Key  string `json:"key"`
	Mode Mode   `json:"mode"`
	// Status is the problem's status when it was snoozed.
	Status string `json:"status"`
	// Detail is a hash of the problem's detail when it was snoozed.
	Detail string `json:"detail"`
	// Reason is the admin's own words, optional.
	Reason  string    `json:"reason"`
	Created time.Time `json:"created"`
	Until   time.Time `json:"until"`
}

// fileForm is the file.
type fileForm struct {
	Version int      `json:"version"`
	Snoozes *[]Entry `json:"snoozes"`
}

// Problem is a problem as it stands now: its status and its detail (the
// text that says what is wrong, whose change ends "until it changes").
// Status "ok" says the problem is fixed; a status Queue Goblin does not know
// ends every snooze on it. The detail must be stable from look to look
// (no counters or times), or "until it changes" ends at once.
type Problem struct{ Status, Detail string }

// Store holds the snoozes. It is safe for concurrent use.
type Store struct {
	mu      sync.Mutex
	path    string // "" keeps the store in memory only
	entries map[string]Entry
	broken  error     // the file is damaged: nothing is snoozed, nothing written
	disk    fileState // what the file held when Queue Goblin last read or wrote it
}

// fileState is what the file held: whether it was there, and a hash of it.
type fileState struct {
	exists bool
	sum    [sha256.Size]byte
}

// Open loads the store from <dataDir>/snoozes.json; dataDir "" keeps it in
// memory only. A missing file is an empty store. A damaged one gives an
// error that wraps ErrDamaged, and a store that snoozes nothing and writes
// nothing (Err keeps saying why), so the problems keep showing.
func Open(dataDir string) (*Store, error) {
	s := &Store{entries: map[string]Entry{}}
	if dataDir == "" {
		return s, nil
	}
	s.path = filepath.Join(dataDir, File)
	b, exists, err := readFile(s.path)
	if err == nil && exists {
		s.entries, err = parse(b)
	}
	if err != nil {
		s.entries = map[string]Entry{}
		s.broken = err
		return s, err
	}
	s.disk = fileState{exists: exists, sum: sha256.Sum256(b)}
	return s, nil
}

// Err is why the store is damaged, or nil.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.broken
}

// Snoozable reports whether a problem's key may ever be snoozed: a name
// after one of the namespaces Queue Goblin makes. Queue Goblin's own access warnings
// and other own items never are.
func Snoozable(key string) bool {
	ns, name, ok := strings.Cut(key, ":")
	return ok && name != "" && namespaces[ns] && !isReserved(key) &&
		len(key) <= maxKey && utf8.ValidString(key) && strings.TrimSpace(key) == key && printable(key)
}

// isReserved reports whether key is in one of Queue Goblin's own namespaces, or
// is one of its own access warnings, in any case.
func isReserved(key string) bool {
	ns, _, _ := strings.Cut(key, ":")
	for _, r := range reserved {
		if strings.EqualFold(ns, r) {
			return true
		}
	}
	for _, k := range ownAccess {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

// Add snoozes the problem key, as it stands (p), for mode, from now. A
// snooze already there for key is replaced. Nothing changes unless the
// store is saved.
func (s *Store) Add(key string, mode Mode, p Problem, reason string, now time.Time) error {
	if err := checkKey(key); err != nil {
		return err
	}
	d, ok := lasts[mode]
	if !ok {
		return ErrBadMode
	}
	if !isProblem(p.Status) {
		return ErrBadStatus
	}
	if err := checkReason(reason); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return s.broken
	}
	created := now.UTC().Truncate(time.Second)
	next := map[string]Entry{}
	for k, e := range s.entries {
		if !ended(e, Problem{}, false, now) {
			next[k] = e
		}
	}
	if _, there := next[key]; !there && len(next) >= MaxEntries {
		return ErrFull
	}
	next[key] = Entry{Key: key, Mode: mode, Status: p.Status, Detail: hash(p.Detail), Reason: reason,
		Created: created, Until: created.Add(d)}
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.entries = next
	return nil
}

// Remove unsnoozes key. It is in force at once, even when the file cannot
// be written (then the error says so, and the snooze returns on restart).
func (s *Store) Remove(key string) error {
	_, err := s.End(key)
	return err
}

// End removes a snooze like Remove and reports whether it was present.
func (s *Store) End(key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return false, s.broken
	}
	if _, ok := s.entries[key]; !ok {
		return false, nil
	}
	next := make(map[string]Entry, len(s.entries))
	for k, e := range s.entries {
		if k != key {
			next[k] = e
		}
	}
	s.entries = next
	return true, s.saveLocked(next)
}

// Active reports whether the problem key, as it stands now (p), is
// snoozed: a snooze is in force at now, the problem is no worse than when
// it was snoozed, and for "until it changes" it is unchanged.
func (s *Store) Active(key string, p Problem, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return false
	}
	e, ok := s.entries[key]
	return ok && inForce(e, now) && !ended(e, p, true, now)
}

// inForce reports whether e covers now by time: from its start, before its
// end, and no longer than its mode allows. Before its start (a clock set
// back, or a start written into the file by hand) it is not in force, so
// the clock can never stretch a snooze.
func inForce(e Entry, now time.Time) bool {
	d, ok := lasts[e.Mode]
	return ok && Snoozable(e.Key) && !now.Before(e.Created) && now.Before(e.Until) && e.Until.Sub(e.Created) <= d
}

// ended reports whether e is over for good at now, for the problem as it
// stands (p; present says this look judged it at all): its time is up, it
// starts more than drift after now, the problem got worse or has a status
// Queue Goblin does not know, or, for "until it changes", the problem changed or
// was fixed. A clock drifted back a little ends nothing; inForce keeps the
// snooze out of force until the clock is right.
func ended(e Entry, p Problem, present bool, now time.Time) bool {
	switch {
	case !Snoozable(e.Key):
		return true
	case !now.Before(e.Until):
		return true // over
	case e.Created.After(now.Add(drift)):
		return true // from the future: a clock that was ahead, or a hand edit
	case !present:
		return false
	}
	r, known := rank[p.Status]
	switch {
	case !known || r > rank[e.Status]:
		return true // worse, or a status not trusted to be no worse
	case e.Mode == UntilChange && (r == 0 || hash(p.Detail) != e.Detail):
		return true // fixed, or changed
	}
	return false
}

// ActiveKeys returns just the in-force keys, without private reasons.
func (s *Store) ActiveKeys(now time.Time) map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil || len(s.entries) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(s.entries))
	for key, entry := range s.entries {
		if inForce(entry, now) {
			out[key] = struct{}{}
		}
	}
	return out
}

// List is the snoozes in force by time at now, soonest to end first. The
// problems' current state is not weighed here; Prune ends the snoozes
// whose problem got worse or changed.
func (s *Store) List(now time.Time) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return nil
	}
	var out []Entry
	for _, e := range s.entries {
		if inForce(e, now) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Until.Equal(out[j].Until) {
			return out[i].Until.Before(out[j].Until)
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Prune ends, for good, the snoozes that are over at now, and those whose
// problem in current (by key) got worse, has a status Queue Goblin does not
// know or, for "until it changes", changed or was fixed (status ok). A
// problem left out of current is one this look could not judge: it keeps
// its snooze until that is over. So pass a problem this look found fixed
// as ok. The ended snoozes are gone from memory even when the file cannot
// be written (the error then says so).
func (s *Store) Prune(current map[string]Problem, now time.Time) error {
	return s.prune(current, nil, now)
}

// PruneObserved also treats absent problems as fixed, except where hold
// says the latest look could not judge them.
func (s *Store) PruneObserved(current map[string]Problem, hold func(string) bool, now time.Time) error {
	return s.prune(current, func(key string) bool { return hold == nil || !hold(key) }, now)
}

func (s *Store) prune(current map[string]Problem, fixed func(string) bool, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return s.broken
	}
	next := make(map[string]Entry, len(s.entries))
	for k, e := range s.entries {
		p, present := current[k]
		if !present && fixed != nil && fixed(k) {
			p.Status, present = "ok", true
		}
		if !ended(e, p, present, now) {
			next[k] = e
		}
	}
	if len(next) == len(s.entries) {
		return s.verifyLocked() // nothing to write; still judge the file
	}
	s.entries = next
	return s.saveLocked(next)
}

// hash is the stored form of a detail: its SHA-256, in hex.
func hash(detail string) string {
	sum := sha256.Sum256([]byte(detail))
	return hex.EncodeToString(sum[:])
}

// checkKey refuses Queue Goblin's own keys, and any key Queue Goblin would not have
// made.
func checkKey(key string) error {
	switch {
	case isReserved(key):
		return ErrNotSnoozable
	case !Snoozable(key):
		return ErrBadKey
	}
	return nil
}

// checkReason refuses a reason that is not one short line.
func checkReason(r string) error {
	if !utf8.ValidString(r) || utf8.RuneCountInString(r) > maxReason || !printable(r) {
		return ErrBadReason
	}
	return nil
}

// printable reports whether s has no control or format characters (bidi
// overrides among them) and no line or paragraph separators.
func printable(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

// damaged is an error that wraps ErrDamaged and says why, in words that
// never come from the file.
func damaged(why string) error {
	return fmt.Errorf("%w (%s)", ErrDamaged, why)
}

// readFile reads the file as a plain file only, and says whether it was
// there at all.
func readFile(path string) (b []byte, exists bool, err error) {
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, damaged("it cannot be read")
	}
	b, err = readPlain(path, before)
	return b, err == nil, err
}

// readPlain reads path, which Lstat found as before: refused unless it is
// the same plain file when open, no one else may write it, and it fits
// the cap.
func readPlain(path string, before fs.FileInfo) ([]byte, error) {
	if !before.Mode().IsRegular() {
		return nil, damaged("it is not a plain file") // never opened: a pipe would wait, a device could act
	}
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, damaged("it cannot be read")
	}
	defer f.Close()
	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, damaged("it cannot be read")
	case !info.Mode().IsRegular() || !os.SameFile(before, info):
		return nil, damaged("it changed while Queue Goblin read it")
	case othersMayWrite(info.Mode()):
		return nil, damaged("other users may write it; run chmod 600 on it")
	case info.Size() > maxFile:
		return nil, damaged("it is larger than 1 MiB")
	}
	return readCapped(f) // the file may have grown since the look
}

// readCapped reads r to its end, but never more than the cap and one byte:
// more than the cap is refused.
func readCapped(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	switch {
	case err != nil:
		return nil, damaged("it cannot be read")
	case len(b) > maxFile:
		return nil, damaged("it is larger than 1 MiB")
	}
	return b, nil
}

// verifyLocked checks that the file is still what Queue Goblin last read or
// wrote. When it is not (damaged or edited by hand, replaced or removed
// while Queue Goblin ran), the store is broken from now on: nothing is snoozed
// and nothing is written until Queue Goblin reads it again. s.mu is held.
func (s *Store) verifyLocked() error {
	if s.path == "" {
		return nil
	}
	b, exists, err := readFile(s.path)
	if err == nil && (exists != s.disk.exists || (exists && sha256.Sum256(b) != s.disk.sum)) {
		err = damaged("it changed outside Queue Goblin while Queue Goblin ran")
	}
	if err != nil {
		s.broken = err
	}
	return err
}

// parse decodes and checks the file's bytes: one JSON object of the
// current version, no unknown fields, nothing after it, and every entry
// one Add could have made.
func parse(b []byte) (map[string]Entry, error) {
	var ff fileForm
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ff); err != nil {
		return nil, damaged("it is not a snooze list")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, damaged("it has more after the snooze list")
	}
	switch {
	case ff.Version != version:
		return nil, damaged("it is from another version of Queue Goblin")
	case ff.Snoozes == nil:
		return nil, damaged("it is not a snooze list")
	case len(*ff.Snoozes) > MaxEntries:
		return nil, damaged("it holds more than 500 snoozes")
	}
	out := make(map[string]Entry, len(*ff.Snoozes))
	for _, e := range *ff.Snoozes {
		if err := checkEntry(e); err != nil {
			return nil, err
		}
		if _, dup := out[e.Key]; dup {
			return nil, damaged("it names one problem twice")
		}
		out[e.Key] = e
	}
	return out, nil
}

// checkEntry checks one stored entry.
func checkEntry(e Entry) error {
	if err := checkKey(e.Key); err != nil {
		if errors.Is(err, ErrNotSnoozable) {
			return damaged("it snoozes one of Queue Goblin's own access warnings")
		}
		return damaged("it names a problem Queue Goblin would not")
	}
	d, ok := lasts[e.Mode]
	switch {
	case !ok:
		return damaged("a snooze has no known length")
	case !isProblem(e.Status):
		return damaged("a snooze has no known status")
	case !isHash(e.Detail):
		return damaged("a snooze has no detail hash")
	case checkReason(e.Reason) != nil:
		return damaged("a reason is not one short line")
	case e.Created.IsZero() || !e.Until.After(e.Created) || e.Until.Sub(e.Created) > d:
		return damaged("a snooze lasts longer than its mode allows")
	}
	return nil
}

// isHash reports whether s is a SHA-256 in lower-case hex.
func isHash(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// saveLocked writes entries as the whole file, or does nothing in memory
// only. It first checks the file is still the one Queue Goblin last read or
// wrote (verifyLocked), so a link or a file changed by hand is never
// written over. s.mu is held.
func (s *Store) saveLocked(entries map[string]Entry) error {
	if s.path == "" {
		return nil
	}
	if err := s.verifyLocked(); err != nil {
		return err
	}
	list := make([]Entry, 0, len(entries))
	for _, e := range entries {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fileForm{Version: version, Snoozes: &list}); err != nil {
		return errSave
	}
	if buf.Len() > maxFile {
		return errSave // cannot happen within the limits; never write what could not be read back
	}
	if err := writeAtomic(s.path, buf.Bytes()); err != nil {
		return err
	}
	s.disk = fileState{exists: true, sum: sha256.Sum256(buf.Bytes())}
	return nil
}

var errSave = errors.New("could not save the snoozes in Queue Goblin's data folder; check that Queue Goblin can write there")

// rename is os.Rename; a test makes it fail.
var rename = os.Rename

// writeAtomic replaces path with data, readable and writable only by the
// owner: a temporary file in the same folder, synced, renamed over path,
// then the folder synced. On error the temporary file is removed and path
// is untouched.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, TempPattern)
	if err != nil {
		return errSave
	}
	tmp := f.Name()
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return errSave
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// TempPattern names writeAtomic's temporary file (an os.CreateTemp pattern),
// beside the file it replaces in the data directory. One left by a stop
// mid-write is removed at the next start (cmd/queue-goblin staletemp.go).
const TempPattern = ".snoozes-*.tmp"
