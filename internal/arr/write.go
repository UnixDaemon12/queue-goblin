package arr

// The writer: the only code in package arr that changes an app. The reader
// (Client) stays GET only. Writer sends exactly the requests in writeRules
// (the fix-it actions' allowlist; docs/actions.md) and nothing else:
//   - send checks method, path, query and body against writeRules before it
//     builds a request; anything else is an error, and no request is made;
//   - a query is compared parsed, never as a string: each allowed key once,
//     with exactly its value, and no other key;
//   - the key travels only in X-Api-Key, never in the URL or Authorization;
//   - no proxy from the environment, no redirect followed, keep-alives off;
//   - 15 s per call, answers read up to 64 KiB, then drained and dropped;
//   - a write is never retried: an answer that does not come is reported as
//     an unknown outcome, never sent again;
//   - errors name the app, method, path pattern and status only. An app's
//     error body (a .NET stack trace) is never decoded, shown or logged.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// The two queue removals, one constant per variant. Both carry all four
// flags: a DELETE without them removes the download and deletes its data
// (removeFromClient defaults to true). The keys are in url.Values.Encode
// order, the shape the lab checks; send compares the parsed query anyway.
const (
	// removeAndSearch removes the download (deleting its files), blocklists
	// the release, and lets the app search again by its own settings.
	removeAndSearch = "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=false"
	// removeNoSearch does the same, and tells the app not to search.
	removeNoSearch = "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=true"
)

// Path patterns. {id} is a decimal id from 1 to 2147483647 (writeIDOK).
const (
	writePathQueueItem   = "/api/v3/queue/{id}"
	writePathCommand     = "/api/v3/command"
	writePathCommandItem = "/api/v3/command/{id}"
)

const (
	defaultWriteTimeout = 15 * time.Second
	// maxWriteAnswer bounds the part of an answer that is read; the rest is
	// drained, up to maxWriteDrain, and dropped.
	maxWriteAnswer = 64 << 10
	maxWriteDrain  = 1 << 20
	// A Writer reads the status only of commands it started: at most
	// maxWriteCommandIDs of them, each for writeCommandIDLife.
	maxWriteCommandIDs = 256
	writeCommandIDLife = time.Hour
	// maxWriteSearchIDs bounds the ids of one search command.
	maxWriteSearchIDs = 10
	// maxWriteMessage bounds an app's command message, in characters (S17).
	maxWriteMessage = 200
	maxWriteID      = 1<<31 - 1
)

// writeTimeout is a variable so tests can lower it.
var writeTimeout = defaultWriteTimeout

// writeTransport is the package's proxy-free transport with keep-alives
// off: every write goes on a fresh connection, so Go's transport never
// replays it on a reused one.
var writeTransport = func() *http.Transport {
	t := transport.Clone()
	t.Proxy = nil
	t.DisableKeepAlives = true
	return t
}()

// writeRule is one request a Writer may send.
type writeRule struct {
	method string
	path   string // a pattern; {id} is one decimal id segment
	apps   []Flavor
	// query is the exact query, compared parsed; "" means no query at all.
	query string
	// command is the name a POST /command body must carry ("" means no
	// body at all), and ids the id list it carries ("" for none).
	command string
	ids     string
	note    string
}

// writeRules is the whole allowlist (pinned by a golden file). The read
// scan refuses a writeRules other than a function returning one literal
// whose every leaf is a constant, a row made or changed anywhere else,
// and a matcher other than writeRuleFor's pinned form.
func writeRules() []writeRule {
	return []writeRule{
		{method: http.MethodDelete, path: writePathQueueItem, apps: []Flavor{Sonarr, Radarr}, query: removeAndSearch,
			note: "remove, blocklist, and let the app search again"},
		{method: http.MethodDelete, path: writePathQueueItem, apps: []Flavor{Sonarr, Radarr}, query: removeNoSearch,
			note: "remove and blocklist, no search"},
		{method: http.MethodPost, path: writePathCommand, apps: []Flavor{Sonarr}, command: "EpisodeSearch", ids: "episodeIds"},
		{method: http.MethodPost, path: writePathCommand, apps: []Flavor{Radarr}, command: "MoviesSearch", ids: "movieIds"},
		{method: http.MethodPost, path: writePathCommand, apps: []Flavor{Sonarr, Radarr}, command: "RefreshMonitoredDownloads"},
		{method: http.MethodGet, path: writePathCommandItem, apps: []Flavor{Sonarr, Radarr},
			note: "only ids this Writer created in the last hour"},
	}
}

// writeRuleFor returns the rule that allows flavor to send c, if any.
func writeRuleFor(flavor Flavor, c WriteCall) (writeRule, bool) {
	for _, r := range writeRules() {
		if r.fits(flavor, c) {
			return r, true
		}
	}
	return writeRule{}, false
}

// fits reports whether the rule allows flavor to send c. The zero rule
// names no app, so it allows nothing.
func (r writeRule) fits(flavor Flavor, c WriteCall) bool {
	return c.Method == r.method && slices.Contains(r.apps, flavor) && writePathFits(r.path, c.Path) &&
		writeQueryFits(r.query, c.Query) && writeBodyFits(r, c.Body)
}

// writePathFits reports whether p is pattern with each {id} a valid id.
func writePathFits(pattern, p string) bool {
	want, got := strings.Split(pattern, "/"), strings.Split(p, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] == "{id}" {
			if !writeIDOK(got[i]) {
				return false
			}
		} else if want[i] != got[i] {
			return false
		}
	}
	return true
}

// writeIDOK: a decimal from 1 to 2147483647, no sign, no leading zero.
func writeIDOK(s string) bool {
	if len(s) == 0 || len(s) > 10 || s[0] < '1' || s[0] > '9' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n <= maxWriteID
}

// writeQueryFits compares got with want parsed: every key of want exactly once
// with exactly its value, and no other key. An empty want allows no query.
func writeQueryFits(want, got string) bool {
	if want == "" {
		return got == ""
	}
	w, err := url.ParseQuery(want)
	if err != nil {
		return false
	}
	g, err := url.ParseQuery(got)
	if err != nil || len(g) != len(w) {
		return false
	}
	for k, wv := range w {
		gv, ok := g[k]
		if !ok || len(gv) != 1 || len(wv) != 1 || gv[0] != wv[0] {
			return false
		}
	}
	return true
}

// writeBodyFits checks a body against r: none for a rule without a command;
// otherwise exactly the JSON writeCommandBody gives for that command and a
// valid id list.
func writeBodyFits(r writeRule, body string) bool {
	if r.command == "" {
		return body == ""
	}
	var v struct {
		Name       *string `json:"name"`
		EpisodeIDs *[]int  `json:"episodeIds"`
		MovieIDs   *[]int  `json:"movieIds"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.More() || v.Name == nil || *v.Name != r.command {
		return false
	}
	var ids []int
	switch r.ids {
	case "episodeIds":
		if v.EpisodeIDs == nil || v.MovieIDs != nil {
			return false
		}
		ids = *v.EpisodeIDs
	case "movieIds":
		if v.MovieIDs == nil || v.EpisodeIDs != nil {
			return false
		}
		ids = *v.MovieIDs
	default:
		if v.EpisodeIDs != nil || v.MovieIDs != nil {
			return false
		}
	}
	if r.ids != "" && !writeIDsOK(ids) {
		return false
	}
	// The exact bytes: no duplicate key, other order, spacing or trailer.
	return body == writeCommandBody(r.command, r.ids, ids)
}

// writeIDsOK: 1 to maxWriteSearchIDs distinct ids from 1 to 2147483647.
func writeIDsOK(ids []int) bool {
	if len(ids) == 0 || len(ids) > maxWriteSearchIDs {
		return false
	}
	seen := map[int]bool{}
	for _, id := range ids {
		if id < 1 || id > maxWriteID || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// writeCommandBody is the one JSON form of a command.
func writeCommandBody(name, idsKey string, ids []int) string {
	var b strings.Builder
	b.WriteString(`{"name":`)
	n, _ := json.Marshal(name)
	b.Write(n)
	if idsKey != "" {
		fmt.Fprintf(&b, ",%q:[", idsKey)
		for i, id := range ids {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(id))
		}
		b.WriteByte(']')
	}
	b.WriteByte('}')
	return b.String()
}

// WriteCall is one request a Writer sends, without the address or the
// key: what a confirmation page shows and the action log records.
type WriteCall struct {
	Method string
	Path   string // the API path, such as /api/v3/queue/381932952
	Query  string // "" for none
	Body   string // JSON, "" for none
}

// String gives the call as one line: method, path, query and body.
func (c WriteCall) String() string {
	s := c.Method + " " + c.Path
	if c.Query != "" {
		s += "?" + c.Query
	}
	if c.Body != "" {
		s += " " + c.Body
	}
	return s
}

// WriteCommand is a command a Writer can start. Only EpisodeSearch,
// MoviesSearch and RefreshMonitoredDownloads make one; the zero value is
// refused.
type WriteCommand struct {
	name string
	ids  []int
}

var errWriteSearchIDs = fmt.Errorf("arr: a search needs 1 to %d distinct ids from 1 to %d", maxWriteSearchIDs, maxWriteID)

// EpisodeSearch searches Sonarr's indexers for 1 to 10 episodes, by id.
func EpisodeSearch(ids []int) (WriteCommand, error) {
	if !writeIDsOK(ids) {
		return WriteCommand{}, errWriteSearchIDs
	}
	return WriteCommand{name: "EpisodeSearch", ids: slices.Clone(ids)}, nil
}

// MoviesSearch searches Radarr's indexers for 1 to 10 movies, by id.
func MoviesSearch(ids []int) (WriteCommand, error) {
	if !writeIDsOK(ids) {
		return WriteCommand{}, errWriteSearchIDs
	}
	return WriteCommand{name: "MoviesSearch", ids: slices.Clone(ids)}, nil
}

// RefreshMonitoredDownloads asks the app to re-check its download queue
// now, the work it schedules every minute by itself.
func RefreshMonitoredDownloads() WriteCommand {
	return WriteCommand{name: "RefreshMonitoredDownloads"}
}

// RemoveQueueCall is the call RemoveQueueItem sends.
func RemoveQueueCall(queueID int, research bool) (WriteCall, error) {
	if queueID < 1 || queueID > maxWriteID {
		return WriteCall{}, errors.New("arr: a queue id is a number from 1 to 2147483647")
	}
	q := removeNoSearch
	if research {
		q = removeAndSearch
	}
	return WriteCall{Method: http.MethodDelete, Path: "/api/v3/queue/" + strconv.Itoa(queueID), Query: q}, nil
}

// CommandCall is the call Command sends.
func CommandCall(cmd WriteCommand) (WriteCall, error) {
	idsKey := ""
	switch cmd.name {
	case "EpisodeSearch":
		idsKey = "episodeIds"
	case "MoviesSearch":
		idsKey = "movieIds"
	case "RefreshMonitoredDownloads":
		if len(cmd.ids) != 0 {
			return WriteCall{}, errors.New("arr: not a command Queue Goblin sends")
		}
	default:
		return WriteCall{}, errors.New("arr: not a command Queue Goblin sends")
	}
	if idsKey != "" && !writeIDsOK(cmd.ids) {
		return WriteCall{}, errWriteSearchIDs
	}
	return WriteCall{Method: http.MethodPost, Path: writePathCommand, Body: writeCommandBody(cmd.name, idsKey, cmd.ids)}, nil
}

// WriteFailure says how a call failed.
type WriteFailure int

const (
	// WriteRefused: not on the allowlist, or not a command this Writer
	// started. Nothing was sent.
	WriteRefused WriteFailure = iota + 1
	// WriteNotSent: Queue Goblin could not connect. Nothing reached the app.
	WriteNotSent
	// WriteUnknown: the request may have reached the app, but no answer
	// Queue Goblin can use came back. The app may or may not have done it.
	WriteUnknown
	// WriteStatus: the app answered with a status Queue Goblin does not accept.
	WriteStatus
)

// WriteError is why a call did not succeed, by kind, method, path pattern
// and status only: never the address, the key, an id, the query or the
// app's answer.
type WriteError struct {
	Flavor Flavor
	Method string // "" when the call matched no rule
	Path   string // the pattern, such as /api/v3/queue/{id}
	Kind   WriteFailure
	Status int // the app's HTTP status, when it answered
}

func (e *WriteError) Error() string {
	call := e.Method + " " + e.Path
	var s string
	switch {
	case e.Kind == WriteRefused && e.Flavor == "":
		s = "arr: this writer is not set up, so nothing was sent"
	case e.Kind == WriteRefused && e.Method == "":
		s = fmt.Sprintf("%s: a request outside Queue Goblin's allowlist was refused, so nothing was sent", e.Flavor)
	case e.Kind == WriteRefused:
		s = fmt.Sprintf("%s: %s: not a command this writer started in the last hour, so nothing was sent", e.Flavor, call)
	case e.Kind == WriteNotSent:
		s = fmt.Sprintf("%s: %s: could not connect, so nothing was sent", e.Flavor, call)
	case e.Kind == WriteUnknown && e.Status != 0:
		s = fmt.Sprintf("%s: %s: HTTP %d, but the answer could not be read; it may or may not have been done", e.Flavor, call, e.Status)
	case e.Kind == WriteUnknown:
		s = fmt.Sprintf("%s: %s: no answer; it may or may not have been done", e.Flavor, call)
	default:
		s = fmt.Sprintf("%s: %s: HTTP %d", e.Flavor, call, e.Status)
	}
	return redact.Text(s)
}

// Sent reports whether the request may have reached the app. A write that
// may have reached it counts as spent.
func (e *WriteError) Sent() bool { return e.Kind == WriteUnknown || e.Kind == WriteStatus }

// CommandProgress is what the app says about a command it runs.
type CommandProgress struct {
	Status  string    // queued, started, completed, failed, aborted, cancelled, orphaned; "" for anything else
	Result  string    // unknown, successful, unsuccessful, indeterminate; "" for anything else
	Message string    // the app's message: redacted, one line, no control characters, at most 200 characters
	Started time.Time // zero when the command has not started
}

// Done reports whether the command has finished, one way or another.
func (s CommandProgress) Done() bool {
	switch s.Status {
	case "completed", "failed", "aborted", "cancelled", "orphaned":
		return true
	}
	return false
}

var (
	writeCommandStatuses = []string{"queued", "started", "completed", "failed", "aborted", "cancelled", "orphaned"}
	writeCommandResults  = []string{"unknown", "successful", "unsuccessful", "indeterminate"}
)

// writerIDs remembers the command ids a Writer created, oldest first.
type writerIDs struct {
	mu    sync.Mutex
	now   func() time.Time
	at    map[int]time.Time
	order []int
}

func (o *writerIDs) add(id int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t := o.now()
	if _, ok := o.at[id]; ok {
		o.order = slices.DeleteFunc(o.order, func(x int) bool { return x == id })
	}
	o.at[id] = t
	o.order = append(o.order, id)
	for len(o.order) > 0 && (len(o.order) > maxWriteCommandIDs || t.Sub(o.at[o.order[0]]) >= writeCommandIDLife) {
		delete(o.at, o.order[0])
		o.order = o.order[1:]
	}
}

func (o *writerIDs) has(id int) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.at[id]
	return ok && o.now().Sub(t) < writeCommandIDLife
}

// Writer changes one Sonarr or Radarr, through the allowlist only. Use
// NewWriter: a nil or zero Writer refuses every call. No fmt verb prints
// its key (see Format). Where fmt prints the
// fields instead (a value copy, %w with a format that is not a constant),
// it can show the address, which is not treated as a secret (SECURITY.md,
// Known limits).
type Writer struct {
	flavor Flavor
	base   *url.URL
	// key is behind a pointer: fmt prints a pointer to a string as an
	// address at any depth, so even a struct that holds a Writer, printed
	// with any verb, never shows the key.
	key *string
	hc  *http.Client
	ids *writerIDs
}

// String gives "arr.Writer(sonarr)": the app only, never the address or
// the key.
func (w *Writer) String() string {
	if w == nil {
		return "arr.Writer(nil)"
	}
	return "arr.Writer(" + string(w.flavor) + ")"
}

// GoString gives the same as String.
func (w *Writer) GoString() string { return w.String() }

// Format gives the same as String for every verb and flag, %d and %x too.
func (w *Writer) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, w.String()) }

// LogValue gives the same as String in log/slog.
func (w *Writer) LogValue() slog.Value { return slog.StringValue(w.String()) }

// ready reports whether w was built by NewWriter. A nil or zero Writer, or
// one missing a part, refuses every call instead of panicking.
func (w *Writer) ready() bool {
	return w != nil && w.base != nil && w.key != nil && w.hc != nil && w.ids != nil
}

// errWriterUnset is the refusal of a Writer that is not ready. Its Flavor
// is empty: a Writer that NewWriter did not build has no app to name.
func errWriterUnset() error { return &WriteError{Kind: WriteRefused} }

// NewWriter checks the address and key as New does and returns a Writer.
// Sonarr and Radarr only. Errors never include the URL or the key.
func NewWriter(flavor Flavor, rawURL, apiKey string) (*Writer, error) {
	if flavor != Sonarr && flavor != Radarr {
		return nil, errors.New("arr: Queue Goblin changes only Sonarr and Radarr")
	}
	c, err := New(flavor, rawURL, apiKey)
	if err != nil {
		return nil, err
	}
	key := *c.key
	return &Writer{
		flavor: flavor,
		base:   c.base,
		key:    &key,
		hc:     &http.Client{Timeout: writeTimeout, Transport: writeTransport, CheckRedirect: noRedirect},
		ids:    &writerIDs{now: time.Now, at: map[int]time.Time{}},
	}, nil
}

// writeAnswer is the start of an app's answer.
type writeAnswer struct {
	status int
	body   []byte // at most maxWriteAnswer bytes
	cut    bool   // the answer was longer, or could not be read to its end
}

// send is the one place in package arr that builds a request other than a
// GET. It checks c against writeRules first, and a command-status read
// against the ids this Writer created; a call that fails either is
// refused, and no request is made. It sends once, never again.
func (w *Writer) send(ctx context.Context, c WriteCall) (writeAnswer, error) {
	if !w.ready() {
		return writeAnswer{}, errWriterUnset()
	}
	r, ok := writeRuleFor(w.flavor, c)
	if !ok {
		return writeAnswer{}, &WriteError{Flavor: w.flavor, Kind: WriteRefused}
	}
	// A command's state is read only for a command this Writer created in
	// the last hour (S15), checked here so no caller can skip it.
	if r.path == writePathCommandItem {
		id, err := strconv.Atoi(strings.TrimPrefix(c.Path, "/api/v3/command/"))
		if err != nil || !w.ids.has(id) {
			return writeAnswer{}, &WriteError{Flavor: w.flavor, Method: r.method, Path: r.path, Kind: WriteRefused}
		}
	}
	fail := func(kind WriteFailure, status int) error {
		return &WriteError{Flavor: w.flavor, Method: r.method, Path: r.path, Kind: kind, Status: status}
	}
	if ctx.Err() != nil {
		return writeAnswer{}, fail(WriteNotSent, 0)
	}
	u := w.base.JoinPath(c.Path)
	u.RawQuery = c.Query
	var body io.Reader
	if c.Body != "" {
		body = strings.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return writeAnswer{}, fail(WriteNotSent, 0)
	}
	req.GetBody = nil // the transport may never send the body again
	req.Header.Set("X-Api-Key", *w.key)
	req.Header.Set("Accept", "application/json")
	if c.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(calllog.Trace(req.Context(), string(w.flavor))) // counts a new connection (F12)
	start := time.Now()
	resp, err := w.hc.Do(req)
	// The API path, never the base path (it can hold a secret) or the query.
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call(string(w.flavor), &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: c.Path}}, resp, err, start)
	if err != nil {
		if writeNotSent(err) {
			return writeAnswer{}, fail(WriteNotSent, 0)
		}
		return writeAnswer{}, fail(WriteUnknown, 0)
	}
	defer resp.Body.Close()
	b, rerr := io.ReadAll(io.LimitReader(resp.Body, maxWriteAnswer+1))
	a := writeAnswer{status: resp.StatusCode, body: b, cut: rerr != nil || len(b) > maxWriteAnswer}
	if len(a.body) > maxWriteAnswer {
		a.body = a.body[:maxWriteAnswer]
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxWriteDrain))
	}
	return a, nil
}

// writeNotSent reports whether err shows the request never left Queue Goblin: the
// connection, or its TLS handshake, failed. Anything else may have reached
// the app.
func writeNotSent(err error) bool {
	var op *net.OpError
	var cv *tls.CertificateVerificationError
	var rh tls.RecordHeaderError
	return errors.As(err, &op) && op.Op == "dial" || errors.As(err, &cv) || errors.As(err, &rh)
}

// RemoveQueueItem removes a download from the app's queue and its download
// client, deleting its files, and blocklists the release. With research
// the app may search again by its own settings; without, it is told not
// to. The app removes the whole download, every queue entry of it.
// Answers 200 and 204 are success.
func (w *Writer) RemoveQueueItem(ctx context.Context, queueID int, research bool) error {
	if !w.ready() {
		return errWriterUnset()
	}
	c, err := RemoveQueueCall(queueID, research)
	if err != nil {
		return &WriteError{Flavor: w.flavor, Kind: WriteRefused}
	}
	a, err := w.send(ctx, c)
	if err != nil {
		return err
	}
	if a.status != http.StatusOK && a.status != http.StatusNoContent {
		return &WriteError{Flavor: w.flavor, Method: http.MethodDelete, Path: writePathQueueItem, Kind: WriteStatus, Status: a.status}
	}
	return nil
}

// Command starts cmd and returns the app's command id. Answers 200 and 201
// are success; one without an id Queue Goblin can follow is an unknown outcome.
func (w *Writer) Command(ctx context.Context, cmd WriteCommand) (int, error) {
	if !w.ready() {
		return 0, errWriterUnset()
	}
	c, err := CommandCall(cmd)
	if err != nil {
		return 0, &WriteError{Flavor: w.flavor, Kind: WriteRefused}
	}
	a, err := w.send(ctx, c)
	if err != nil {
		return 0, err
	}
	fail := func(kind WriteFailure) error {
		return &WriteError{Flavor: w.flavor, Method: http.MethodPost, Path: writePathCommand, Kind: kind, Status: a.status}
	}
	if a.status != http.StatusOK && a.status != http.StatusCreated {
		return 0, fail(WriteStatus)
	}
	var v struct {
		ID int `json:"id"`
	}
	if a.cut || json.Unmarshal(a.body, &v) != nil || v.ID < 1 || v.ID > maxWriteID {
		return 0, fail(WriteUnknown)
	}
	w.ids.add(v.ID)
	return v.ID, nil
}

// CommandStatus reads the state of a command this Writer started in the
// last hour. Any other id is refused before a request is made, and an
// answer about another command is an unknown outcome.
func (w *Writer) CommandStatus(ctx context.Context, id int) (CommandProgress, error) {
	if !w.ready() {
		return CommandProgress{}, errWriterUnset()
	}
	refused := &WriteError{Flavor: w.flavor, Method: http.MethodGet, Path: writePathCommandItem, Kind: WriteRefused}
	if id < 1 || id > maxWriteID || !w.ids.has(id) {
		return CommandProgress{}, refused
	}
	a, err := w.send(ctx, WriteCall{Method: http.MethodGet, Path: "/api/v3/command/" + strconv.Itoa(id)})
	if err != nil {
		return CommandProgress{}, err
	}
	fail := func(kind WriteFailure) error {
		return &WriteError{Flavor: w.flavor, Method: http.MethodGet, Path: writePathCommandItem, Kind: kind, Status: a.status}
	}
	if a.status != http.StatusOK {
		return CommandProgress{}, fail(WriteStatus)
	}
	// Named fields only: never exception (a stack trace) or body. The
	// answer must name the command asked about (S26): one that names
	// another, or none, is an unknown outcome, never this command's state.
	var raw struct {
		ID      int  `json:"id"`
		Status  text `json:"status"`
		Result  text `json:"result"`
		Message text `json:"message"`
		Started text `json:"started"`
	}
	if a.cut || !bytes.HasPrefix(bytes.TrimSpace(a.body), []byte("{")) || json.Unmarshal(a.body, &raw) != nil || raw.ID != id {
		return CommandProgress{}, fail(WriteUnknown)
	}
	st := CommandProgress{
		Status:  writeOneOf(string(raw.Status), writeCommandStatuses),
		Result:  writeOneOf(string(raw.Result), writeCommandResults),
		Message: cleanWriterMessage(string(raw.Message)),
	}
	if t, err := time.Parse(time.RFC3339Nano, string(raw.Started)); err == nil {
		st.Started = t
	}
	return st, nil
}

// writeOneOf returns s in lower case when it is one of known, else "".
func writeOneOf(s string, known []string) string {
	s = strings.ToLower(s)
	if slices.Contains(known, s) {
		return s
	}
	return ""
}

// writeLineEnd reports whether r ends a line: CR, LF, VT, FF, NEL, LINE
// SEPARATOR or PARAGRAPH SEPARATOR.
func writeLineEnd(r rune) bool {
	switch r {
	case '\r', '\n', '\v', '\f', 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// cleanWriterMessage keeps the first line of an app's message, without
// control or format characters, redacted and at most maxWriteMessage
// characters (S17). It cuts at the first line end of any kind before it
// drops control characters, so a second line is never joined to the first.
func cleanWriterMessage(s string) string {
	if i := strings.IndexFunc(s, writeLineEnd); i >= 0 {
		s = s[:i]
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(redact.Text(s))
	if utf8.RuneCountInString(s) <= maxWriteMessage {
		return s
	}
	r := []rune(s)
	return string(r[:maxWriteMessage-1]) + "…"
}
