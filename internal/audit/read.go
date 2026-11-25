package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
)

// tail is what readTail found at the end of a log file.
type tail struct {
	recs []Record
	info os.FileInfo // nil when there is no file
	// owed says the file ends with lines cut short and no cut marker after
	// them: the next record must start with one.
	owed bool
}

// readTail reads the records in the last SeedTail bytes of dir/name, in
// order, and the open file's info. The file is read as a plain file only
// (as appendLocked writes it), never waited on, and at most SeedTail
// bytes of it.
func readTail(dir, name string) (tail, error) {
	path := filepath.Join(dir, name)
	before, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return tail{}, nil
	case err != nil:
		return tail{}, damaged(name, "cannot be looked at")
	case !before.Mode().IsRegular():
		return tail{}, damaged(name, "is not a plain file (a link, folder, pipe or device)") // never opened
	}
	if afterLook != nil {
		afterLook(path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return tail{}, damaged(name, "cannot be read")
	}
	defer f.Close()
	info, err := f.Stat()
	switch {
	case err != nil:
		return tail{}, damaged(name, "cannot be read")
	case !info.Mode().IsRegular() || !os.SameFile(before, info):
		return tail{}, damaged(name, "changed while Queue Goblin read it")
	case othersMayWrite(info.Mode()):
		return tail{}, damaged(name, "may be written by other users; run chmod 600 on it")
	}
	// The last SeedTail bytes, and the byte before them when there is one,
	// so a line that starts exactly at the edge is known to be whole.
	from := max(info.Size()-SeedTail-1, 0)
	buf, err := io.ReadAll(io.NewSectionReader(f, from, SeedTail+1))
	if err != nil {
		return tail{}, damaged(name, "cannot be read")
	}
	recs, owed, err := parseTail(name, buf, from > 0)
	if err != nil {
		return tail{}, err
	}
	return tail{recs: recs, info: info, owed: owed}, nil
}

// maxCutRun is the most lines cut short in a row that reading skips: each
// is left by a write that stopped part way (a crash, a full disk), so a
// longer run means that many failed repairs in a row, or damage.
const maxCutRun = 4

// recordStart is how every line Queue Goblin writes starts.
var recordStart = []byte(`{"v":1,`)

// cutShort reports whether line can be a line Queue Goblin was writing when it
// stopped: the start of a record, as much of it as reached the disk (so
// JSON that ends before the record does), or zero bytes, which some file
// systems leave after a crash, alone or after the start of a record.
func cutShort(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	if line[0] == 0 {
		return true
	}
	start := bytes.TrimRight(line, "\x00")
	if !bytes.HasPrefix(start, recordStart) && !bytes.HasPrefix(recordStart, start) {
		return false
	}
	var v json.RawMessage
	return errors.Is(json.NewDecoder(bytes.NewReader(start)).Decode(&v), io.ErrUnexpectedEOF)
}

// parseTail reads the records of buf, the end of a log file; mid says buf
// starts inside the file, so everything up to its first line end is part
// of a line that is not read (just that line end, when buf starts with
// the byte before a whole line). Every whole line must be a record Queue Goblin
// writes, except a run of at most maxCutRun lines cut short (cutShort)
// that a cut marker follows (the next write ended them) or that reaches
// the end of the file: then owed says the next record must start with a
// cut marker. An unterminated last line is kept when it is a whole record
// and is one of the run otherwise.
func parseTail(name string, buf []byte, mid bool) (recs []Record, owed bool, err error) {
	if mid {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return nil, false, damaged(name, "has no line end in its last 512 KiB")
		}
		buf = buf[i+1:]
	}
	notRecord := damaged(name, "has a line in its last 512 KiB that is not a record Queue Goblin writes")
	all := bytes.Split(buf, []byte{'\n'})
	if len(all[len(all)-1]) == 0 {
		all = all[:len(all)-1] // the file ends with a line end
	}
	run := 0 // lines cut short since the last record or cut marker
	for _, line := range all {
		r, err := decode(line)
		switch {
		case err == nil && r.Phase == PhaseCut:
			run = 0
		case err == nil && run > 0:
			return nil, false, notRecord // a record right after lines cut short, with no cut marker
		case err == nil:
			recs = append(recs, r)
		case !cutShort(line) || run == maxCutRun:
			return nil, false, notRecord
		default:
			run++
		}
	}
	return recs, run > 0, nil
}

// decode reads one line as a record Queue Goblin writes: at most MaxLine bytes,
// one JSON object with known fields only and nothing after it, that
// passes check.
func decode(line []byte) (Record, error) {
	var r Record
	if len(line) > MaxLine {
		return r, errors.New("audit: a line over 2 KiB")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, errors.New("audit: a line that is not a record")
	}
	if _, err := dec.Token(); err != io.EOF {
		return r, errors.New("audit: more after the record")
	}
	return r, check(r)
}

var (
	idPattern      = regexp.MustCompile(`^a-[0-9a-f]{12}$`)
	sessionPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)
	pathPattern    = regexp.MustCompile(`^/api/v[0-9]+(/[A-Za-z0-9._-]+)+$`)
	queryPattern   = regexp.MustCompile(`^[A-Za-z0-9._,-]+=[A-Za-z0-9._,-]*(&[A-Za-z0-9._,-]+=[A-Za-z0-9._,-]*)*$`)
	// secretWords may not appear in a call's query or body, in any case.
	secretWords = []string{"apikey", "api_key", "api-key", "token", "password", "passwd", "secret", "cookie", "authorization", "://"}
)

// check reports whether r is a record Queue Goblin writes. It runs before every
// write and on every line read back, so a record that would hold
// something no record may hold is never written.
func check(r Record) error {
	bad := func(what string) error { return fmt.Errorf("audit: a record with %s", what) }
	if r.V != 1 {
		return bad("another version")
	}
	if r.T.IsZero() {
		return bad("no time")
	}
	switch r.Phase {
	case PhaseCut:
		if !reflect.ValueOf(Record{ID: r.ID, Verb: r.Verb, App: r.App, Target: r.Target, Call: r.Call, Weight: r.Weight,
			Items: r.Items, By: r.By, Outcome: r.Outcome, HTTP: r.HTTP, Count: r.Count, Note: r.Note}).IsZero() {
			return bad("more than a cut marker holds")
		}
		return nil
	case PhaseMore:
		if !reflect.ValueOf(Record{ID: r.ID, Verb: r.Verb, App: r.App, Target: r.Target, Call: r.Call, Weight: r.Weight,
			Items: r.Items, By: r.By, Outcome: r.Outcome, HTTP: r.HTTP}).IsZero() || r.Count < 1 || !cleanLine(r.Note, maxNote) {
			return bad("more than a count of refusals")
		}
		return nil
	case PhaseStarted, PhaseResult, PhaseFollowup, PhaseRefused:
	default:
		return bad("an unknown phase")
	}
	if !idPattern.MatchString(r.ID) {
		return bad("no action id")
	}
	if _, ok := action.ParseVerb(string(r.Verb)); !ok {
		return bad("no verb")
	}
	if _, ok := action.ParseApp(string(r.App)); !ok {
		return bad("no app")
	}
	if (r.Verb == action.Requests) != (r.App == action.Seerr) {
		return bad("a verb that does not fit its app")
	}
	if t := r.Target; t == nil || !validWhat(t.What) || t.Item < 0 || t.Season < 0 || t.Season > 999 || t.Req < 0 || !cleanLine(t.Title, maxTitle) {
		return bad("no target")
	}
	if r.Call == nil || checkCall(*r.Call) != nil {
		return bad("a call Queue Goblin does not send")
	}
	if r.Weight < 0 || r.Weight > action.MaxPerClick {
		return bad("a weight out of range")
	}
	n := 0
	for _, g := range r.Items {
		for _, id := range g.IDs {
			if !validItem(g.App, g.Kind, id) {
				return bad("an item id that is not an app item's")
			}
			n++
		}
	}
	if n > MaxItems {
		return bad("too many item ids")
	}
	if r.By == nil || !sessionPattern.MatchString(r.By.Session) || r.By.Addr.Zone() != "" {
		return bad("no session label")
	}
	switch {
	case r.Phase == PhaseStarted && (r.Outcome != "" || r.HTTP != 0 || r.Note != ""):
		return bad("an outcome before the call")
	case (r.Phase == PhaseResult || r.Phase == PhaseFollowup) && r.Outcome != action.Done && r.Outcome != action.Failed && r.Outcome != action.Unknown:
		return bad("no outcome")
	case r.Phase == PhaseRefused && (r.Outcome != action.Refused || len(r.Items) > 0):
		return bad("a refusal that is not one")
	case r.Phase == PhaseResult && len(r.Items) > 0:
		return bad("item ids in a result")
	}
	if r.HTTP != 0 && (r.HTTP < 100 || r.HTTP > 599) {
		return bad("an HTTP status that is not one")
	}
	if r.Count != 0 || !cleanLine(r.Note, maxNote) {
		return bad("a note that is not one line")
	}
	return nil
}

func validWhat(w action.What) bool {
	switch w {
	case action.WhatQueue, action.WhatImports, action.WhatEpisode, action.WhatMovie, action.WhatSeason, action.WhatRequest:
		return true
	}
	return false
}

// checkCall reports whether c is a call a writer makes: DELETE or POST to
// an /api path on the app, a plain query, a JSON body or none, and no
// address or key anywhere.
func checkCall(c Call) error {
	if c.Method != http.MethodDelete && c.Method != http.MethodPost {
		return errors.New("audit: not a write method")
	}
	if len(c.Path) > 128 || !pathPattern.MatchString(c.Path) {
		return errors.New("audit: not an API path")
	}
	if len(c.Query) > 256 || (c.Query != "" && !queryPattern.MatchString(c.Query)) {
		return errors.New("audit: not a plain query")
	}
	if len(c.Body) > 512 || (c.Body != "" && !json.Valid([]byte(c.Body))) {
		return errors.New("audit: not a JSON body")
	}
	lower := strings.ToLower(c.Query + "\n" + c.Body)
	for _, w := range secretWords {
		if strings.Contains(lower, w) {
			return errors.New("audit: a call that names a secret or an address")
		}
	}
	return nil
}

// cleanLine reports whether s is valid UTF-8 of at most limit characters
// with no control characters (no line breaks) and no format characters
// (cleanText).
func cleanLine(s string, limit int) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
	})
}
