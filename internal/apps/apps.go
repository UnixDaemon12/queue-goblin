// Package apps reads the supporting apps around the *arr stack, read-only:
// Bazarr, Lidarr, FlareSolverr, Autobrr, Tautulli, Unpackerr, Maintainerr,
// Cleanuparr, Gluetun, Jackett and Tdarr. Each one answers the same
// question: is it up, and is it still connected to the apps it works with?
// Most of them hand out full-access keys (Unpackerr and Gluetun have
// roles), so each reader makes a fixed list of read calls and decodes only
// the fields it needs. The calls each one never makes are listed with it.
// Maintainerr has no login of its own; when a login sits in front of it (a
// reverse proxy), it can be given a user name and password (see Login). It
// can also be given its API key, which no Maintainerr release checks yet
// (through 3.32.0): Queue Goblin sends it so it keeps working once one does.
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Status values, as elsewhere in Queue Goblin.
const (
	OK      = "ok"
	Info    = "info"
	Unknown = "unknown"
	Warn    = "warn"
	Fail    = "fail"
)

var rank = map[string]int{OK: 0, Info: 1, Unknown: 2, Warn: 3, Fail: 4}

func worse(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Kind names a supported app.
type Kind string

// The supported apps.
const (
	Bazarr       Kind = "bazarr"
	Lidarr       Kind = "lidarr"
	FlareSolverr Kind = "flaresolverr"
	Autobrr      Kind = "autobrr"
	Tautulli     Kind = "tautulli"
	Unpackerr    Kind = "unpackerr"
	Maintainerr  Kind = "maintainerr"
	Cleanuparr   Kind = "cleanuparr"
	Gluetun      Kind = "gluetun"
	Jackett      Kind = "jackett"
	Tdarr        Kind = "tdarr"
)

// Kinds lists them in the order they are shown.
var Kinds = []Kind{Bazarr, Lidarr, Jackett, FlareSolverr, Gluetun, Autobrr, Tautulli, Unpackerr, Tdarr, Maintainerr, Cleanuparr}

// Title is the app's own name.
func (k Kind) Title() string {
	switch k {
	case FlareSolverr:
		return "FlareSolverr"
	}
	s := string(k)
	return strings.ToUpper(s[:1]) + s[1:]
}

// NeedsKey reports whether the app's reader needs an API key. Tdarr's is
// optional (it has one only when its authentication is on), and so is
// Maintainerr's (no release checks it yet); the other apps that take none
// ignore a key they are given.
func (k Kind) NeedsKey() bool {
	switch k {
	case FlareSolverr, Maintainerr, Cleanuparr, Tdarr:
		return false
	}
	return true
}

// Fact is one figure on the app's card ("Wanted subtitles": "12 episodes").
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Status is one read of one app.
type Status struct {
	Kind    Kind     `json:"kind"`
	Name    string   `json:"name"`
	Up      bool     `json:"up"`
	Version string   `json:"version,omitempty"`
	Status  string   `json:"status"`
	Summary string   `json:"summary"`
	Notes   []string `json:"notes,omitempty"` // what is wrong, one sentence each
	Facts   []Fact   `json:"facts,omitempty"`
	Error   string   `json:"error,omitempty"`
	// ForwardedPort is Gluetun's forwarded port, 0 when it forwards none
	// or the port could not be read (portUnknown).
	ForwardedPort int `json:"forwardedPort,omitempty"`

	portUnknown   bool            // Gluetun: the forwarded port could not be read
	updateWaiting *bool           // Maintainerr: its status read's updateAvailable, nil when it gave none
	indexes       map[string]bool // Jackett: the ids of its configured indexers
	jackettAt     string          // Jackett: host:port of the configured URL
	levels        []string        // each note's status, for the summary's order
}

func (s *Status) note(status, text string) {
	s.Status = worse(s.Status, status)
	s.Notes = append(s.Notes, text)
	s.levels = append(s.levels, status)
}

// couldNot notes a check that did not run, so the app does not read as
// fine for it.
func (s *Status) couldNot(what string, err error) {
	s.note(Info, fmt.Sprintf("Queue Goblin could not check %s: %s.", what, strings.TrimPrefix(redact.Error(err), s.Name+": ")))
}

// summarise writes the one-line summary from the notes.
func (s *Status) summarise() {
	if !s.Up {
		return
	}
	if len(s.Notes) == 0 {
		s.Summary = fmt.Sprintf("%s is up.", s.Name)
		if s.Version != "" {
			s.Summary = fmt.Sprintf("%s %s is up.", s.Name, s.Version)
		}
		return
	}
	// The worst problem, and a count of the rest: the Apps page lists them.
	if len(s.levels) == len(s.Notes) {
		idx := make([]int, len(s.Notes))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool {
			return worse(s.levels[idx[a]], s.levels[idx[b]]) == s.levels[idx[a]] && s.levels[idx[a]] != s.levels[idx[b]]
		})
		notes, levels := make([]string, len(idx)), make([]string, len(idx))
		for i, j := range idx {
			notes[i], levels[i] = s.Notes[j], s.levels[j]
		}
		s.Notes, s.levels = notes, levels
	}
	s.Summary = s.Notes[0]
	switch n := len(s.Notes) - 1; n {
	case 0:
	case 1:
		s.Summary += " And 1 more problem."
	default:
		s.Summary += fmt.Sprintf(" And %d more problems.", n)
	}
}

// Client reads one app.
type Client struct {
	kind Kind
	w    web

	mu   sync.Mutex
	prev map[string]fetchCount // Unpackerr: each app's queue reads at the last check
}

// Login is a user name and password that Queue Goblin sends as HTTP Basic auth,
// only over HTTPS and only to the configured address. Only Maintainerr
// takes one: it has no login of its own, so this is for a login in front of
// it (a reverse proxy) when its address asks for a password. It prints as
// "apps.Login", for every fmt verb and in log/slog (String, GoString,
// Format, LogValue); where fmt prints the fields instead, the password is a
// hidden.Text.
type Login struct {
	User     string
	Password hidden.Text
}

// String gives "apps.Login", never the user name or the password.
func (l Login) String() string { return "apps.Login" }

// GoString gives the same as String.
func (l Login) GoString() string { return l.String() }

// Format gives the same as String for every verb and flag.
func (l Login) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, l.String()) }

// LogValue gives the same as String in log/slog.
func (l Login) LogValue() slog.Value { return slog.StringValue(l.String()) }

// takesLogin reports whether the app can be given a Login.
func (k Kind) takesLogin() bool { return k == Maintainerr }

// checkLogin refuses a login Queue Goblin would not send: for another app, half
// of one, a user name HTTP Basic auth cannot carry, or control characters.
// Its errors never hold the values.
func checkLogin(kind Kind, login Login) error {
	pass := login.Password.Value()
	if login.User == "" && pass == "" {
		return nil
	}
	switch {
	case !kind.takesLogin():
		return fmt.Errorf("%s: a user name and password are only for Maintainerr", kind.Title())
	case login.User == "" || pass == "":
		return fmt.Errorf("%s: give both a user name and a password, or neither", kind.Title())
	case strings.Contains(login.User, ":"):
		return fmt.Errorf("%s: the user name cannot contain a colon", kind.Title())
	case strings.IndexFunc(login.User+pass, unicode.IsControl) >= 0:
		return fmt.Errorf("%s: the user name or password has a line break or another control character", kind.Title())
	}
	return nil
}

// New checks the address and key.
func New(kind Kind, rawURL, key string) (*Client, error) {
	return NewWithLogin(kind, rawURL, key, Login{})
}

// NewWithLogin is New with a login for the app's address (Maintainerr
// only). With a password set the address must be https: over http the
// password would cross the network in clear.
func NewWithLogin(kind Kind, rawURL, key string, login Login) (*Client, error) {
	known := false
	for _, k := range Kinds {
		known = known || k == kind
	}
	if !known {
		return nil, fmt.Errorf("unknown app %q", kind)
	}
	key = strings.TrimSpace(key)
	if kind.NeedsKey() && key == "" {
		return nil, fmt.Errorf("%s: API key is empty", kind.Title())
	}
	if strings.ContainsAny(key, "\r\n") {
		return nil, fmt.Errorf("%s: API key has a line break", kind.Title())
	}
	if err := checkLogin(kind, login); err != nil {
		return nil, err
	}
	header := map[Kind]string{Bazarr: "X-API-KEY", Lidarr: "X-Api-Key", Autobrr: "X-API-Token", Tautulli: "X-Api-Key",
		Gluetun: "X-API-Key", Tdarr: "x-api-key"}[kind]
	sendsKey := key != "" && (header != "" || kind == Unpackerr || kind == Jackett)
	auth := func(r *http.Request) {
		switch {
		case key == "":
		case header != "":
			r.Header.Set(header, key)
		case kind == Unpackerr:
			r.Header.Set("Authorization", "Bearer "+key)
		case kind == Jackett:
			// Jackett takes its key only in the query. Errors never print
			// the URL (see web.get), and redirects are not followed.
			q := r.URL.Query()
			q.Set("apikey", key)
			r.URL.RawQuery = q.Encode()
		}
	}
	w, err := newWeb(kind.Title(), rawURL, auth)
	if err != nil {
		return nil, err
	}
	if kind == Maintainerr && key != "" {
		// Maintainerr's key, as X-Api-Key, over http too, as the other
		// apps' keys go on a LAN (only the login needs https). Only to the
		// configured address: the same scheme, host and port, checked on
		// every request, as for the login.
		base, inner := w.base, w.auth
		w.auth = func(r *http.Request) {
			inner(r)
			if sameAddress(r.URL, base) {
				r.Header.Set("X-Api-Key", key)
			}
		}
		sendsKey = true
	}
	w.keyed = sendsKey
	w.takesLogin = kind.takesLogin()
	if pass := login.Password.Value(); pass != "" {
		if w.base.Scheme != "https" {
			return nil, fmt.Errorf("%s: the address must start with https:// when a password is set; over http:// the password would cross the network in clear", kind.Title())
		}
		// Only to the configured address, only over HTTPS. Requests are
		// built from w.base, and redirects are never followed (newWeb);
		// this check holds even if either changes. A key goes on the same
		// request (inner).
		base, inner := w.base, w.auth
		w.auth = func(r *http.Request) {
			inner(r)
			if r.URL.Scheme == "https" && strings.EqualFold(r.URL.Host, base.Host) {
				r.SetBasicAuth(login.User, pass)
			}
		}
		w.login = true
	}
	return &Client{kind: kind, w: w}, nil
}

// Kind is the app this client reads.
func (c *Client) Kind() Kind { return c.kind }

// Read asks the app how it is. It never fails: an app that cannot be read
// is a status with the reason.
func (c *Client) Read(ctx context.Context) Status {
	s := Status{Kind: c.kind, Name: c.kind.Title(), Status: OK}
	var err error
	switch c.kind {
	case Bazarr:
		err = c.bazarr(ctx, &s)
	case Lidarr:
		err = c.lidarr(ctx, &s)
	case FlareSolverr:
		err = c.flaresolverr(ctx, &s)
	case Autobrr:
		err = c.autobrr(ctx, &s)
	case Tautulli:
		err = c.tautulli(ctx, &s)
	case Unpackerr:
		err = c.unpackerr(ctx, &s)
	case Maintainerr, Cleanuparr:
		err = c.liveness(ctx, &s)
	case Gluetun:
		err = c.gluetun(ctx, &s)
	case Jackett:
		s.jackettAt = hostPort(c.w.base)
		err = c.jackett(ctx, &s)
	case Tdarr:
		err = c.tdarr(ctx, &s)
	}
	if err != nil {
		s.Up, s.Status, s.Error = false, Fail, redact.Error(err)
		s.Summary = fmt.Sprintf("Queue Goblin cannot read %s: %s.", s.Name, strings.TrimPrefix(redact.Error(err), s.Name+": "))
		var he *httpError
		if errors.As(err, &he) && he.say != "" {
			s.Summary = he.say
		}
		s.Notes, s.Facts = nil, nil
		return s
	}
	s.Up = true
	s.summarise()
	return s
}

// ReadAll reads every client at once.
func ReadAll(ctx context.Context, clients []*Client) []Status {
	out := make([]Status, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() { defer wg.Done(); out[i] = c.Read(ctx) }()
	}
	wg.Wait()
	order := map[Kind]int{}
	for i, k := range Kinds {
		order[k] = i
	}
	sort.SliceStable(out, func(i, j int) bool { return order[out[i].Kind] < order[out[j].Kind] })
	return out
}

// --- shared HTTP ----------------------------------------------------------

const (
	maxBody = 4 << 20
	timeout = 15 * time.Second
)

type web struct {
	name  string
	base  *url.URL
	hc    *http.Client
	auth  func(*http.Request)
	keyed bool // a key goes with each call
	// login: a user name and password go with each call (HTTP Basic auth);
	// takesLogin: the app can be given one (Maintainerr), so a 401 that
	// asks for Basic auth says where to add it.
	login, takesLogin bool
}

// idleConnsPerApp is how many connections to one app are kept open for the
// next call (Go keeps 2 by default), as for the *arr apps and the download
// clients. Each client has its own transport. Open connections are not
// bounded (decision D2): a bound made calls to a slow app queue for a free
// connection, and the wait counted against their own time limit.
const idleConnsPerApp = 8

// directTransport is Go's default transport without a proxy: a proxy set in
// the environment (HTTP_PROXY) would see every key. Connections are kept
// for reuse (idleConnsPerApp).
func directTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxIdleConnsPerHost = idleConnsPerApp
	return t
}

func newWeb(name, rawURL string, auth func(*http.Request)) (web, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return web{}, fmt.Errorf("%s: URL must be http(s) with a host", name)
	}
	if u.User != nil {
		return web{}, fmt.Errorf("%s: URL must not contain credentials", name)
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	return web{name: name, base: u, auth: auth, hc: &http.Client{Timeout: timeout, Transport: directTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// get reads one GET call; JSON into out, or the raw text when out is a
// *string. Errors name the path only, never the key or the query.
func (w web) get(ctx context.Context, p string, q url.Values, out any) error {
	return w.getLimit(ctx, p, q, out, maxBody)
}

// getLimit is get with an answer of at most limit bytes.
func (w web) getLimit(ctx context.Context, p string, q url.Values, out any, limit int) error {
	u := *w.base
	u.Path = w.base.Path + p
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%s: cannot build request", w.name)
	}
	return w.do(req, p, out, limit)
}

// post sends one read call that the app takes as a POST (Tdarr's database
// reads), with a JSON body. The body is a constant (the read scan refuses
// anything else) and is on the apps' read list in full.
func (w web) post(ctx context.Context, p string, body string, out any) error {
	u := *w.base
	u.Path = w.base.Path + p
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: cannot build request", w.name)
	}
	req.Header.Set("Content-Type", "application/json")
	return w.do(req, p, out, maxBody)
}

// httpError is an answer other than 200, with its status code. say, when
// set, is the whole sentence the Apps page and Settings show for it.
type httpError struct {
	code int
	text string
	say  string
}

func (e *httpError) Error() string { return e.text }

// statusCode is the HTTP status of a failed call, or 0.
func statusCode(err error) int {
	var he *httpError
	if errors.As(err, &he) {
		return he.code
	}
	return 0
}

// trace writes the QUEUE_GOBLIN_LOG_LEVEL=trace line for one call (see
// internal/calllog): the app, the host and p, the API path Queue Goblin chose.
// Never the query (Jackett's key is in it) and never the configured base
// path, which a user can make a secret (a reverse proxy's private prefix).
func (w web) trace(req *http.Request, p string, resp *http.Response, err error, start time.Time) {
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call(strings.ToLower(w.name), &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: p}}, resp, err, start)
}

// do sends req and reads an answer of at most limit bytes.
func (w web) do(req *http.Request, p string, out any, limit int) error {
	req.Header.Set("Accept", "application/json")
	w.auth(req)
	req = req.WithContext(calllog.Trace(req.Context(), strings.ToLower(w.name))) // counts a new connection (F12)
	start := time.Now()
	resp, err := w.hc.Do(req)
	w.trace(req, p, resp, err, start)
	if err != nil {
		// The *url.Error holds the whole URL, query and all (Jackett's key
		// is in it), so only the error inside it is kept.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: %s %s failed: %w", w.name, req.Method, p, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// The challenge's realm and every other header value stay out of
		// the message: they are the other side's text.
		challenge := basicChallenge(resp.Header)
		switch {
		case w.takesLogin && w.keyed && !challenge:
			// The key went, and no Basic challenge came back, so it was not
			// the login in front. It may be Maintainerr refusing its key, or
			// a proxy's own rule (an allow-list, forward auth): Maintainerr
			// checks no key yet (through 3.32.0), so both are named. The say
			// carries no "HTTP 4xx", so Settings → Test keeps it as it is.
			return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: refused with the API key sent (HTTP %d), by %s or a proxy in front of it", w.name, req.Method, p, resp.StatusCode, w.name),
				say: fmt.Sprintf("%s, or a proxy in front of it, refused the request with the API key. Check that Queue Goblin's key (Settings → %s, or QUEUE_GOBLIN_%s_API_KEY_FILE) matches %s's Settings → API key, and check any proxy's rules.",
					w.name, w.name, strings.ToUpper(w.name), w.name)}
		case w.login && resp.StatusCode == http.StatusUnauthorized:
			return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: the user name or password was refused (HTTP 401)", w.name, req.Method, p),
				say: w.name + "'s address refused the user name or password."}
		case w.takesLogin && !w.login && resp.StatusCode == http.StatusUnauthorized && challenge:
			// The login in front asks for a password, whether or not a key
			// was sent: a key never answers it.
			return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: the address asks for a password (HTTP 401)", w.name, req.Method, p),
				// Both places, since this client does not know which one
				// set the app up (queue-goblin apps reads only the environment).
				say: fmt.Sprintf("%s's address asks for a password (a login in front of it). Add its user name and password under Settings → %s, or set QUEUE_GOBLIN_%s_USER and QUEUE_GOBLIN_%s_PASSWORD_FILE.",
					w.name, w.name, strings.ToUpper(w.name), strings.ToUpper(w.name))}
		}
		if !w.keyed || (w.takesLogin && challenge) {
			// No key was sent, or the answer came with a Basic challenge
			// (the login in front of Maintainerr, which has none of its
			// own): something other than the key refused it.
			return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: access refused (HTTP %d); a sign-in or proxy may be in front of it", w.name, req.Method, p, resp.StatusCode)}
		}
		return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: the API key was refused (HTTP %d)", w.name, req.Method, p, resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return &httpError{code: resp.StatusCode, text: fmt.Sprintf("%s: %s %s: HTTP %d", w.name, req.Method, p, resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return fmt.Errorf("%s: %s %s: read failed", w.name, req.Method, p)
	}
	if len(raw) > limit {
		return fmt.Errorf("%s: %s %s: answer larger than %d bytes", w.name, req.Method, p, limit)
	}
	if s, ok := out.(*string); ok {
		*s = string(raw)
		return nil
	}
	if json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%s: %s %s: answer is not the expected JSON", w.name, req.Method, p)
	}
	return nil
}

// sameAddress reports whether u has base's scheme, host and port (the
// scheme's default port when one names none).
func sameAddress(u, base *url.URL) bool {
	return u != nil && strings.EqualFold(u.Scheme, base.Scheme) && hostPort(u) == hostPort(base)
}

// basicChallenge reports whether an answer asks for HTTP Basic auth. Only
// the scheme word is read; the realm is never kept or shown.
func basicChallenge(h http.Header) bool {
	for _, v := range h.Values("WWW-Authenticate") {
		for _, part := range strings.Split(v, ",") {
			scheme, _, _ := strings.Cut(strings.TrimSpace(part), " ")
			if strings.EqualFold(scheme, "Basic") {
				return true
			}
		}
	}
	return false
}

// hostPort is a URL's host and port in lower case, with the scheme's
// default port when it names none.
func hostPort(u *url.URL) string {
	if u == nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
