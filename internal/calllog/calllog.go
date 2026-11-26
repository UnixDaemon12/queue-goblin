// Package calllog writes one line per HTTP request Queue Goblin answers and per
// call it makes, for QUEUE_GOBLIN_LOG_LEVEL=trace.
//
// A line holds the method, the route (for a request) or the path without
// its query (for a call), the status and the time taken; for a call, also
// the app kind and host. Never a query string, a fragment, a header, a
// cookie, a key, a body or an error text (Go's error for a failed call
// repeats the whole URL, query and all): a failed call is logged by kind of
// failure only. A request no route matched is "(unmatched)", never the
// path the client sent, and a method that is not a standard one is
// "(other)".
//
// It also counts every call by the kind of app it went to (stats.go), for
// the Apps page and /metrics: the kind only, never a path or a host.
package calllog

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Logf prints one formatted trace line.
type Logf func(format string, args ...any)

var out atomic.Pointer[Logf]

// Enable sends call lines to f; nil turns them off (the default).
func Enable(f Logf) {
	if f == nil {
		out.Store(nil)
		return
	}
	out.Store(&f)
}

// On reports whether call lines are written.
func On() bool { return out.Load() != nil }

// maxPath bounds a logged path, in bytes.
const maxPath = 160

// Call logs one call Queue Goblin made to an app, after client.Do(req) gave resp
// and err: kind (sonarr, ntfy, ...), the host, the path without its query,
// the status (or the kind of failure) and the time since start. Nothing
// when trace lines are off. Either way the call is counted by its kind
// (stats.go), so a connector calls it for every call it makes.
func Call(kind string, req *http.Request, resp *http.Response, err error, start time.Time) {
	call(kind, req, true, resp, err, start)
}

// CallHost is Call without the path, for destinations whose path is itself
// a secret: a webhook URL, an ntfy topic.
func CallHost(kind string, req *http.Request, resp *http.Response, err error, start time.Time) {
	call(kind, req, false, resp, err, start)
}

func call(kind string, req *http.Request, withPath bool, resp *http.Response, err error, start time.Time) {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	stats.Record(kind, status, err, time.Since(start)) // stats.go: counted whether trace lines are on or not
	if resp != nil && resp.Body != nil && appKind(kind) {
		resp.Body = &countedBody{ReadCloser: resp.Body, kind: kind} // its bytes count as the connector reads them
	}
	f := out.Load()
	if f == nil {
		return
	}
	host, p := "?", "(path not shown)"
	if req != nil && req.URL != nil {
		host = safe(req.URL.Host, 100)
		if withPath {
			p = Path(req.URL)
		}
	}
	result := "failed (" + failure(err) + ")"
	if err == nil && resp != nil {
		result = strconv.Itoa(resp.StatusCode)
	}
	method := "?"
	if req != nil {
		method = safe(req.Method, 10)
	}
	(*f)("call %s %s %s %s %s %s", safe(kind, 20), method, host, p, result, took(start))
}

// Handler logs each request h answers, with logf: the method, the route
// pattern, the status and the time taken. A request no route matched is
// logged as "(unmatched)": its path is the client's, and could pass for a
// route ("/static/") or carry anything. For the same reason a method that
// is not a standard one is logged as "(other)".
func Handler(h http.Handler, logf Logf) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		finished := false
		defer func() {
			// The router names the route on this same request.
			route := r.Pattern
			if i := strings.IndexByte(route, ' '); i >= 0 {
				route = route[i+1:]
			}
			if route == "" {
				route = "(unmatched)"
			}
			result := "aborted" // the handler panicked
			if finished {
				result = strconv.Itoa(http.StatusOK)
				if rec.code != 0 {
					result = strconv.Itoa(rec.code)
				}
			}
			logf("http %s %s %s %s", stdMethod(r.Method), safe(route, maxPath), result, took(start))
		}()
		h.ServeHTTP(rec, r)
		finished = true
	})
}

// stdMethod is m if it is a standard HTTP method, else "(other)".
func stdMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "(other)"
}

// Path is u's path, escaped (so no control character), without the query
// or fragment, and bounded.
func Path(u *url.URL) string {
	if u == nil {
		return "/"
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	return safe(p, maxPath)
}

// safe keeps printable ASCII, one word, and at most max bytes.
func safe(s string, max int) string {
	b := []byte(s)
	for i, c := range b {
		if c <= ' ' || c >= 0x7f {
			b[i] = '_'
		}
	}
	if len(b) > max {
		return string(b[:max]) + "..."
	}
	return string(b)
}

// failure names the kind of a failed call without its text.
func failure(err error) string {
	var ne net.Error
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "name not found"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.As(err, &cert), errors.As(err, &unknown), errors.As(err, &host):
		return "certificate"
	case err == nil:
		return "no answer"
	}
	return "error"
}

func took(start time.Time) string {
	d := time.Since(start)
	if d < time.Millisecond {
		return d.Round(time.Microsecond).String()
	}
	return d.Round(time.Millisecond).String()
}

// recorder notes the status a handler sets, and passes everything else on.
type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(code int) {
	if r.code == 0 && code >= 200 {
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (Flush,
// deadlines).
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// countedBody counts the bytes read from an answer's body by its kind.
type countedBody struct {
	io.ReadCloser
	kind string
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	stats.AddBytes(b.kind, n)
	return n, err
}

// Trace is ctx with a client trace that counts a new connection to kind
// when a call opens one rather than reusing one (F12). A connector sends
// its request with it: req.WithContext(calllog.Trace(req.Context(), kind)).
// It sees nothing of the request.
func Trace(ctx context.Context, kind string) context.Context {
	if !appKind(kind) {
		return ctx
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if !info.Reused {
				stats.AddConn(kind)
			}
		},
	})
}
