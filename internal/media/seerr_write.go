package media

// Seerr's one write: sending a failed request through again (the
// "requests" fix-it action). The readers in this package stay GET only;
// this file is the only place in it that can send anything else.
//
// Security properties (SECURITY.md; docs/actions.md):
//   - one call, POST /api/v1/request/{id}/retry, with no query and no body;
//     the id is a number Queue Goblin formats itself;
//   - send checks the method, path, query and body against
//     seerrWriteAllowlist before it builds a request; anything else is an
//     error, and nothing is sent;
//   - the key travels only in X-Api-Key: never in the URL, never in
//     Authorization, and X-API-User (which makes the key act as another
//     Seerr user) is never sent;
//   - no proxy from the environment, no redirect followed, no connection
//     kept open between writes, HTTP/1.1 only, 15 s per call;
//   - a write is never retried: an answer that may or may not have come is
//     reported as unknown, and "not sent" only when no connection was
//     made, since the request is written only once there is one;
//   - the answer is capped at 1 MiB, and only a 200's id and status are
//     decoded (the reply also holds the requester's e-mail and names);
//   - errors name only the method, the path pattern and the status or kind
//     of failure, never the address, the key or Seerr's answer.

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
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// SeerrWriter sends Queue Goblin's one write to Seerr. Nothing builds one yet;
// it will be built only while the requests fix-it action is on, from the
// reader's address and key. It is safe for concurrent use. It prints as
// "media.SeerrWriter", never its address or Seerr's key (an
// administrator's), for every fmt verb and in log/slog (String, GoString,
// Format, LogValue). The key sits behind a pointer to text, which fmt
// prints as an address even where it prints the fields instead of calling
// Format (%w with a format that is not a constant, a value copy, an
// unexported field); there the address can show (SECURITY.md, Known
// limits).
type SeerrWriter struct {
	base *url.URL
	hc   *http.Client
	key  *string
}

// String gives "media.SeerrWriter".
func (s *SeerrWriter) String() string { return "media.SeerrWriter" }

// GoString gives the same as String.
func (s *SeerrWriter) GoString() string { return s.String() }

// Format gives the same as String for every verb and flag.
func (s *SeerrWriter) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives the same as String in log/slog.
func (s *SeerrWriter) LogValue() slog.Value { return slog.StringValue(s.String()) }

// seerrRetryPath is the retry call's path pattern; {id} is a request id.
const seerrRetryPath = "/api/v1/request/{id}/retry"

// seerrWrite is one allowed write: the method, the path pattern ({id} is a
// request id from 1 to 2147483647), and the exact query and body ("" for
// none). The query is compared parsed.
type seerrWrite struct {
	method, path, query, body string
}

// seerrWriteAllowlist is every request the writer can send. A new row
// fails a test until its golden file changes. The read scan refuses an
// allowlist other than a function returning one literal whose every leaf
// is a constant, a row made or changed anywhere else, and a matcher other
// than seerrAllowed's pinned form.
func seerrWriteAllowlist() []seerrWrite {
	return []seerrWrite{
		{method: http.MethodPost, path: seerrRetryPath},
	}
}

// seerrWriteTimeout bounds one write, answer included. A variable so tests
// can lower it.
var seerrWriteTimeout = 15 * time.Second

// seerrWriteMaxBody caps what is read of an answer.
const seerrWriteMaxBody = 1 << 20

// NewSeerrWriter checks the address and key with the reader's rules.
func NewSeerrWriter(rawURL, key string) (*SeerrWriter, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("Seerr: API key is empty")
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, errors.New("Seerr: API key has characters an API key cannot have")
	}
	w, err := newWeb("Seerr", rawURL, nil)
	if err != nil {
		return nil, err
	}
	tr := seerrWriteTransport(w.hc.Transport.(*http.Transport))
	return &SeerrWriter{base: w.base, key: &key, hc: &http.Client{Transport: tr, CheckRedirect: w.hc.CheckRedirect}}, nil
}

// seerrWriteTransport is the reader's transport (no proxy), changed so Go
// never sends a write twice by itself:
//   - no keep-alive: each write gets a fresh connection, so there is no
//     reused connection to resend it on;
//   - HTTP/1.1 only, never offered HTTP/2 (ALPN): Go's HTTP/2 client sends
//     a request again when the server refuses its stream or goes away
//     below it. The reader's transport may already offer h2 (a clone of
//     Go's default transport does once that has made an https call), so
//     every HTTP/2 setting is cleared, not just left unset.
func seerrWriteTransport(reader *http.Transport) *http.Transport {
	tr := reader.Clone()
	tr.DisableKeepAlives = true
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		tr.TLSClientConfig.NextProtos = nil
	}
	return tr
}

// SeerrWriteCall is one write as the confirmation page and the action log
// show it: never the host or the key.
type SeerrWriteCall struct {
	Method, Path, Query, Body string
}

// RetryCall is the exact call RetryRequest sends for requestID.
func RetryCall(requestID int) (SeerrWriteCall, error) {
	if requestID < 1 || requestID > 2147483647 {
		return SeerrWriteCall{}, errors.New("Seerr: not a request id; nothing was sent")
	}
	return SeerrWriteCall{Method: http.MethodPost, Path: strings.Replace(seerrRetryPath, "{id}", strconv.Itoa(requestID), 1)}, nil
}

// RetryKind is what Seerr's answer to a retry says (actions spec 3.5). The
// caller re-reads the request before it says what happened.
type RetryKind int

const (
	// RetryNotSent: nothing reached Seerr. Queue Goblin refused the call, the
	// call was cancelled before it started, or no connection was made (the
	// address refused it, or its TLS handshake failed). The request is
	// written only once a connection is made, so a failure after that is
	// RetryUnknown.
	RetryNotSent RetryKind = iota
	// RetryAccepted: HTTP 200. Seerr marked the request approved and is
	// sending it on. ID and Status hold the request it returned, when that
	// could be read and is the request asked for; otherwise both are 0.
	RetryAccepted
	// RetryConflict: HTTP 409. Seerr says the request is no longer failed,
	// and changed nothing.
	RetryConflict
	// RetryGone: HTTP 404. Seerr no longer has the request.
	RetryGone
	// RetryKeyRefused: HTTP 401 or 403. The key was refused, or Seerr's
	// CSRF protection keeps its API read-only (never worked round).
	RetryKeyRefused
	// RetryRefused: any other HTTP status, a redirect included.
	RetryRefused
	// RetryUnknown: no complete answer (a timeout or a broken connection
	// after the request may have gone out). Seerr may or may not have done
	// it.
	RetryUnknown
)

func (k RetryKind) String() string {
	switch k {
	case RetryNotSent:
		return "not sent"
	case RetryAccepted:
		return "accepted"
	case RetryConflict:
		return "no longer failed"
	case RetryGone:
		return "gone"
	case RetryKeyRefused:
		return "key refused"
	case RetryRefused:
		return "refused"
	case RetryUnknown:
		return "unknown"
	}
	return "kind " + strconv.Itoa(int(k))
}

// RetryAnswer is the outcome of one retry. It holds numbers only, so no
// requester detail can reach it.
type RetryAnswer struct {
	Kind   RetryKind
	HTTP   int // the status Seerr answered; 0 when there was no answer
	ID     int // from a 200: the request's id
	Status int // from a 200: the request's status (RequestApproved, ...)
}

// RetryRequest asks Seerr to send failed request requestID through again.
// The error is nil exactly when the kind is RetryAccepted. It never
// retries.
func (s *SeerrWriter) RetryRequest(ctx context.Context, requestID int) (RetryAnswer, error) {
	c, err := RetryCall(requestID)
	if err != nil {
		return RetryAnswer{Kind: RetryNotSent}, err
	}
	reply, err := s.send(ctx, c.Method, c.Path, nil, nil)
	if err != nil {
		kind := RetryNotSent
		if reply.sent {
			kind = RetryUnknown
		}
		return RetryAnswer{Kind: kind}, err
	}
	a := RetryAnswer{HTTP: reply.status}
	switch reply.status {
	case http.StatusOK:
		a.Kind = RetryAccepted
		var got struct {
			ID     int `json:"id"`
			Status int `json:"status"`
		}
		if reply.body != nil && json.Unmarshal(reply.body, &got) == nil && got.ID == requestID {
			a.ID, a.Status = got.ID, got.Status
		}
		return a, nil
	case http.StatusConflict:
		a.Kind = RetryConflict
	case http.StatusNotFound:
		a.Kind = RetryGone
	case http.StatusUnauthorized, http.StatusForbidden:
		a.Kind = RetryKeyRefused
	default:
		a.Kind = RetryRefused
	}
	return a, seerrWriteError(c.Method, "HTTP "+strconv.Itoa(reply.status))
}

// seerrWriteError is a write's failure in fixed words: the method, the
// path pattern and what happened.
func seerrWriteError(method, what string) error {
	return errors.New(redact.Text("Seerr: " + method + " " + seerrRetryPath + ": " + what))
}

// seerrReply is what send got back.
type seerrReply struct {
	status int    // the answer's status; 0 without an answer
	body   []byte // a 200's body when it fits the cap, else nil
	sent   bool   // the request may have reached Seerr
}

// send sends one allowlisted write and reads its answer. It refuses,
// before building a request, anything that is not exactly a row of
// seerrWriteAllowlist. It never retries.
func (s *SeerrWriter) send(ctx context.Context, method, path string, query url.Values, body []byte) (seerrReply, error) {
	if !seerrAllowed(method, path, query, body) {
		return seerrReply{}, errors.New("Seerr: refused a write that is not on Queue Goblin's list; nothing was sent")
	}
	if s == nil || s.base == nil || s.key == nil || s.hc == nil {
		return seerrReply{}, errors.New("Seerr: the writer was not made by NewSeerrWriter; nothing was sent")
	}
	if ctx.Err() != nil {
		return seerrReply{}, seerrWriteError(method, "cancelled; nothing was sent")
	}
	ctx, cancel := context.WithTimeout(ctx, seerrWriteTimeout)
	defer cancel()
	// Go's transport writes the request only after GotConn (after the TLS
	// handshake on https; there is no proxy and no HTTP/2). Without it,
	// nothing was sent; with it, a failure may come after Seerr had it.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	u := *s.base
	u.Path = s.base.Path + path
	u.RawPath = ""
	u.RawQuery = query.Encode()
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return seerrReply{}, seerrWriteError(method, "cannot build the request; nothing was sent")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Api-Key", *s.key)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(calllog.Trace(req.Context(), "seerr")) // counts a new connection (F12)
	start := time.Now()
	resp, err := s.hc.Do(req)
	// The API path Queue Goblin chose, never the configured base path.
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call("seerr", &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: path}}, resp, err, start)
	if err != nil {
		if !connected.Load() {
			return seerrReply{}, seerrWriteError(method, "could not reach Seerr; nothing was sent")
		}
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return seerrReply{sent: true}, seerrWriteError(method, "no answer in time; Seerr may or may not have done it")
		}
		return seerrReply{sent: true}, seerrWriteError(method, "the connection broke before an answer; Seerr may or may not have done it")
	}
	defer resp.Body.Close()
	reply := seerrReply{status: resp.StatusCode, sent: true}
	if resp.StatusCode != http.StatusOK {
		// Never decoded, shown or logged: drained up to the cap and dropped.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, seerrWriteMaxBody))
		return reply, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, seerrWriteMaxBody+1))
	if err == nil && len(b) <= seerrWriteMaxBody {
		reply.body = b
	}
	return reply, nil
}

// seerrAllowed reports whether the call is exactly a row of the allowlist.
func seerrAllowed(method, path string, query url.Values, body []byte) bool {
	for _, row := range seerrWriteAllowlist() {
		if row.fits(method, path, query, body) {
			return true
		}
	}
	return false
}

// fits reports whether the call is exactly this row. The zero row has no
// method, so it allows nothing.
func (row seerrWrite) fits(method, path string, query url.Values, body []byte) bool {
	return row.method != "" && method == row.method && seerrPathMatches(row.path, path) && seerrQueryMatches(row.query, query) && string(body) == row.body
}

// seerrPathMatches compares path with pattern segment by segment; an {id}
// segment must be a request id: 1 to 2147483647, digits only, no leading
// zero.
func seerrPathMatches(pattern, path string) bool {
	want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] == "{id}" {
			if !seerrRequestID(got[i]) {
				return false
			}
		} else if want[i] != got[i] {
			return false
		}
	}
	return true
}

func seerrRequestID(s string) bool {
	if len(s) == 0 || len(s) > 10 || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n <= 2147483647
}

// seerrQueryMatches compares a query with the allowed one parsed, never as
// a string: each allowed key exactly once with exactly its value, and no
// other key ("" allows no key at all).
func seerrQueryMatches(allowed string, got url.Values) bool {
	want, err := url.ParseQuery(allowed)
	if err != nil || len(got) != len(want) {
		return false
	}
	for k, wv := range want {
		gv, ok := got[k]
		if !ok || len(gv) != 1 || len(wv) != 1 || gv[0] != wv[0] {
			return false
		}
	}
	return true
}
