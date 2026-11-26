// Package server is Queue Goblin's web UI and machine endpoints.
//
//	/            overview          (signed in)
//	/stuck       stuck downloads   (signed in)
//	/links       link doctor       (signed in)
//	/trace?q=    trace one title   (signed in)
//	/profiles    release dry run and profile check (signed in)
//	/library     storage, wanted counts and what airs soon (signed in)
//	/account     password, sign out (signed in)
//	POST /actions  fix-it actions (signed in, password each time; off unless QUEUE_GOBLIN_ACTIONS)
//	/login, /setup, /logout
//	/healthz     liveness, no data, no sign-in
//	/metrics     Prometheus text   (bearer read token)
//	/api/v1/snapshot  JSON         (signed in, or a read token with scope snapshot)
//	/api/v1/journal   JSON         (signed in, or a read token with scope journal)
//
// Security model (SECURITY.md): one admin password; sessions only over
// HTTPS, or over plain HTTP when explicitly allowed or on localhost; every
// state-changing request is a POST with a CSRF token and a same-origin check;
// strict Content-Security-Policy with no scripts at all; /metrics is off
// unless a read token is configured; the token opens only /metrics unless
// QUEUE_GOBLIN_READ_TOKEN_SCOPE widens it, and otherwise /api/v1 answers only a
// signed-in browser.
package server

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/auth"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

//go:embed web
var webFS embed.FS

// Config is the server's settings; see cmd/queue-goblin serve for the variables.
// It prints as "server.Config", for every fmt verb and in log/slog (String,
// GoString, Format, LogValue); where fmt prints the fields instead, the
// read token is a hidden.Text.
type Config struct {
	DataDir        string
	ReadToken      hidden.Text // empty disables bearer access to /metrics and /api
	ReadTokenScope Scope       // what the read token opens (QUEUE_GOBLIN_READ_TOKEN_SCOPE); zero is DefaultScope
	AllowHTTP      bool        // allow sign-in over plain HTTP from any address
	TrustedProxies []netip.Prefix
	Lockdown       bool // disables security-sensitive UI actions (password change)
	Version        string
	// Commit is the source commit given at build time (-ldflags, from
	// the image's and the installer's build); "" or "unknown" when none
	// was, and the support bundle then reads the toolchain's stamp.
	Commit string
	// MetricLabels says whether /metrics shows paths, indexer names and other
	// names, or IDs in their place; the zero value is minimal (IDs).
	MetricLabels MetricLabels
	// Actions are the fix-it verbs QUEUE_GOBLIN_ACTIONS switches on (S1); the
	// zero Set is off, and POST /actions then answers as an unknown path.
	Actions action.Set
	// Demo is `queue-goblin demo` (internal/demo): every page shows the
	// demo banner and every change is refused with a notice (demo.go).
	Demo bool
}

// String gives "server.Config", never the read token.
func (c Config) String() string { return "server.Config" }

// GoString gives the same as String.
func (c Config) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c Config) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

// Deps are the server's collaborators, injectable for tests.
type Deps struct {
	Refresher *Refresher
	Trace     func(ctx context.Context, q string) trace.Outcome // nil hides /trace results
	// TraceServices is how many services Trace searches, so the page can
	// tell "no service could be read" from "the others could not be".
	TraceServices int
	// TraceCount, when set, gives that number live (it changes when apps
	// are set up in the web UI).
	TraceCount func() int
	Profiles   func(ctx context.Context, req profile.Request) profile.Outcome
	Logf       func(level, format string, args ...any)
	Now        func() time.Time
	// Journal is what changed and when; nil hides the History page's events.
	Journal *journal.Journal
	// Settings lets the web UI set up the apps; nil hides the Settings page.
	Settings SettingsBackend
	// AlertsFullOutsideLAN reports whether alerts now send full messages
	// (names, paths, links) to a destination outside the LAN; while it does,
	// the overview warns. It is asked at every overview, as saved settings
	// can change it. nil never warns.
	AlertsFullOutsideLAN func() bool
	// Actions runs fix-it actions (actions.go): nil while QUEUE_GOBLIN_ACTIONS is
	// unset, and a stub that refuses every call under QUEUE_GOBLIN_UI_LOCKDOWN
	// (S4). It may also implement ActionGate.
	Actions action.Backend[*Snapshot]
	// ActionLimits are the fix-it limits (S12), seeded from the action log
	// at start (S14); nil makes empty ones with the default search budget.
	// Only used while Actions is set.
	ActionLimits *action.Limiter
	// SecurityEvent records the security events of the password forms and
	// fix-it actions (S19), each a fixed key and a fixed text that holds the
	// client's address and nothing else: security:action-refused and
	// security:session-ended. nil records nothing.
	SecurityEvent func(key, text string)
	// SuiteDeps are pairing's (deps_suite.go).
	SuiteDeps
	SnoozeDeps
}

// Server is the HTTP handler. It prints as "server.Server", for every fmt
// verb and in log/slog (String, GoString, Format, LogValue).
type Server struct {
	// The read token (in cfg), the setup code, the tested secrets and the
	// read token's digest sit two pointers deep (serverSecrets).
	*serverRef
	deps     Deps
	sessions *auth.Sessions
	throttle *auth.Throttle
	pages    map[string]*template.Template

	mu       sync.Mutex // guards hash, hasHash, setupToken, hashFile, broken, badFile, and the setup code's fields below
	hash     auth.Hash
	hasHash  bool
	hashFile os.FileInfo // admin.json as last loaded, to notice `queue-goblin passwd`
	broken   bool        // admin.json exists, but its current version does not load
	badFile  os.FileInfo // the version that last failed to load (logged once)

	// The one-time setup code (setupToken; "" once setup is over) and its
	// file (setupcode.go).
	setupMade   time.Time // when setupToken was made
	published   bool      // serve listens: the code is kept in its file too
	fileFailing bool      // the last write of the file failed (logged once)

	traceSem      chan struct{}
	snoozeChanges sync.Mutex

	// The fix-it actions' state (actions.go). strikes and flashes are kept
	// whatever QUEUE_GOBLIN_ACTIONS says: the wrong-password counter serves every
	// password form (S25), and POST /refresh reports through a flash (S10).
	// tickets and limits exist only while actions are on.
	strikes *strikeGate
	flashes *flashStore
	tickets *action.TicketStore
	limits  *action.Limiter

	testedMu sync.Mutex

	proxyMu   sync.Mutex
	untrusted map[netip.Addr]bool // untrusted proxies already named in the log
	// foreignOrigin: a POST from this machine with another site's Origin
	// was logged (once per process).
	foreignOrigin bool

	// Tests only: runs after a secret is checked and before anything is
	// saved or a session made (in setup: after hashing, under the lock).
	afterVerify func()
	// Tests only: runs when a password check inside a session holds its
	// strike slot and the sign-in limit let it through, before the slow
	// check (checkPassword).
	beforeCheck func()

	tokenExtra []string // what the read token opens beyond DefaultScope

	tokenFails tokenLimiter // wrong or missing read tokens per client (readtoken.go)
	started    time.Time    // when New ran: /metrics gives the wait for the first look from it
}

// serverRef is the first of the Server's two pointers to its secrets:
// where fmt prints the fields instead of calling Format (%w with a format
// that is not a constant, an unexported field), it follows one pointer at
// most and prints the next as an address.
type serverRef struct{ *serverSecrets }

// serverSecrets is what the Server holds two pointers deep.
type serverSecrets struct {
	cfg        Config            // the read token is in it
	setupToken string            // guarded by mu
	fileCode   string            // the setup code this process last wrote to its file; "" when none of its own is there; guarded by mu
	tested     map[string]tested // secrets that passed a test, by token; guarded by testedMu
	// tokenDigest is the read token's SHA-256, made once; nil when none
	// is set.
	tokenDigest *tokenSum
}

// String gives "server.Server".
func (s *Server) String() string { return "server.Server" }

// GoString gives the same as String.
func (s *Server) GoString() string { return s.String() }

// Format gives the same as String for every verb and flag.
func (s *Server) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives the same as String in log/slog.
func (s *Server) LogValue() slog.Value { return slog.StringValue(s.String()) }

// adminState is what admin.json says right now.
type adminState int

const (
	// adminNone: no password yet, and first-run setup is open.
	adminNone adminState = iota
	// adminSet: a password is set; setup is closed for good.
	adminSet
	// adminBroken: admin.json exists but does not load, or did and went
	// away before a password was set. Sign-in and setup are both refused
	// until `queue-goblin passwd` writes a good one.
	adminBroken
)

// signInOff is the sign-in page's message while admin.json does not load,
// or went away after it stopped loading. passwd run as another user (root)
// leaves a file Queue Goblin cannot read, hence the user.
const signInOff = "Sign-in is off: Queue Goblin cannot use its admin password file. Run queue-goblin passwd on the server, as Queue Goblin's user, to set the password again."

// New loads the admin hash (or creates a one-time setup token) and parses
// the templates. A password file that exists but does not load does not
// stop the start: sign-in and setup stay off, and the log says why. With a
// password file in any form, a setup code file left from an earlier run is
// removed.
func New(cfg Config, deps Deps) (*Server, error) {
	routesSealed.Store(true)
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logf == nil {
		deps.Logf = func(string, string, ...any) {}
	}
	if cfg.ReadTokenScope == 0 {
		cfg.ReadTokenScope = DefaultScope
	}
	if !cfg.ReadTokenScope.valid() {
		return nil, errors.New("the read token's scope must include metrics and nothing unknown")
	}
	s := &Server{serverRef: &serverRef{&serverSecrets{cfg: cfg, setupToken: auth.Token(16)}}, deps: deps,
		sessions: auth.NewSessions(), throttle: auth.NewThrottle(), traceSem: make(chan struct{}, 1), setupMade: deps.Now()}
	if err := s.initActions(); err != nil {
		return nil, err
	}
	// A password file in any form, loadable or not, takes the setup code
	// away before anyone sees it.
	s.mu.Lock()
	if s.reloadHashLocked() != adminNone {
		s.removeLeftoverSetupFile()
	}
	s.mu.Unlock()
	if err := s.parse(); err != nil {
		return nil, err
	}
	s.tokenExtra = s.readTokenExtra()
	s.started = deps.Now()
	s.tokenDigest = tokenDigest(cfg.ReadToken.Value())
	return s, nil
}

// currentHash re-reads the password file, so a change made with
// `queue-goblin passwd` applies at the next sign-in without a restart, including
// one made before the first browser setup: once a password file exists, the
// one-time setup code stops working. It reports a password only while
// admin.json loads (adminSet). The file is read under the lock, so a read
// that started before a password change can never put the old hash back.
func (s *Server) currentHash() (auth.Hash, bool) {
	h, st := s.currentAdmin()
	return h, st == adminSet
}

// currentAdmin is currentHash with the whole admin state.
func (s *Server) currentAdmin() (auth.Hash, adminState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.reloadHashLocked()
	return s.hash, st
}

// stateLocked is the admin state as last read.
func (s *Server) stateLocked() adminState {
	switch {
	case s.broken:
		return adminBroken
	case s.hasHash:
		return adminSet
	case s.setupToken != "":
		return adminNone
	}
	// No password and no setup code: a password file went bad, and maybe
	// away since. Only `queue-goblin passwd` (or a restart) opens anything again.
	return adminBroken
}

// sameVersion reports whether two looks at admin.json saw the same file:
// the same file, size and time.
func sameVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

// reloadHashLocked reads admin.json again when it changed (another file,
// size or time), so one stat per request is the usual cost. A password set
// outside this process (`queue-goblin passwd`) signs every browser out, as a
// change on the Account page does.
//
// It fails closed: a password file that exists but does not load (damaged,
// unreadable, not a regular file, a link to nowhere) closes setup for good,
// ends every session and refuses sign-in, even with the password held in
// memory, which it forgets: that file may well be a reset that must not
// leave the old password working. Removing a good file while Queue Goblin runs
// keeps the last password until a restart.
func (s *Server) reloadHashLocked() adminState {
	path := auth.HashPath(s.cfg.DataDir)
	fi, err := os.Stat(path)
	if err != nil {
		if _, lerr := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && errors.Is(lerr, fs.ErrNotExist) {
			s.broken = false
			return s.stateLocked()
		}
		why := "it cannot be read"
		if errors.Is(err, fs.ErrNotExist) {
			why = "it is a link to nowhere"
		}
		s.markBrokenLocked(nil, why)
		return adminBroken
	}
	if prev := s.hashFile; prev != nil && sameVersion(prev, fi) {
		return s.stateLocked()
	}
	// A version that did not load is tried again at every request, so a
	// fix that keeps the file's time (chmod, chown) is noticed; it is
	// logged once.
	h, ok, err := auth.LoadHash(s.cfg.DataDir)
	if err != nil || !ok {
		why := "it went away while being read"
		if err != nil {
			why = redact.Error(err)
		}
		s.markBrokenLocked(fi, why)
		return adminBroken
	}
	if s.broken {
		s.deps.Logf("info", "the admin password file loads again; sign-in is back on")
	}
	s.hashFile, s.badFile, s.broken = fi, nil, false
	if s.hasHash && !h.Equal(s.hash) {
		s.sessions.DeleteAll()
		s.deps.Logf("info", "the admin password was changed outside the web page; every browser must sign in again")
	}
	s.hash, s.hasHash = h, true
	s.closeSetupLocked()
	return adminSet
}

// markBrokenLocked records that admin.json exists but does not load: setup
// closes for good, the password in memory is dropped, every session ends,
// and the log says so once per version of the file. fi is nil when the
// file could not even be looked at.
func (s *Server) markBrokenLocked(fi os.FileInfo, why string) {
	var first bool
	if fi == nil {
		first = !s.broken || s.badFile != nil
	} else {
		first = !s.broken || s.badFile == nil || !sameVersion(s.badFile, fi)
	}
	s.broken, s.badFile, s.hashFile = true, fi, nil
	s.hash, s.hasHash = auth.Hash{}, false
	s.closeSetupLocked()
	if first {
		s.sessions.DeleteAll()
		s.deps.Logf("error", "the admin password file %s does not load (%s); sign-in and setup are off until it is fixed: run queue-goblin passwd on the server as Queue Goblin's user", auth.HashPath(s.cfg.DataDir), why)
	}
}

// SetupToken returns the one-time setup code while no password is set,
// expired or not (see SweepSetupCode).
func (s *Server) SetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupToken
}

func (s *Server) parse() error {
	funcs := template.FuncMap{
		"pill":          pillClass,
		"label":         statusLabel,
		"when":          func(t time.Time) string { return words.When(t, s.deps.Now()) },
		"event":         trace.EventWords,
		"date":          words.Date,
		"ago":           func(t time.Time) string { return ago(s.deps.Now().Sub(t)) },
		"certLeft":      func(t time.Time) string { return certText(t, s.deps.Now()) },
		"clean":         trace.Clean,
		"title":         trace.DisplayTitle,
		"lower":         strings.ToLower,
		"ms":            func(d time.Duration) string { return fmt.Sprintf("%.1f\u00a0s", d.Seconds()) },
		"percent":       func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
		"seconds":       func(ms float64) string { return fmt.Sprintf("%.1f\u00a0s", ms/1000) },
		"signed":        func(n int) string { return fmt.Sprintf("%+d", n) },
		"decisionPill":  decisionPill,
		"decisionLabel": decisionLabel,
		"checkLabel":    checkLabel,
		"num":           num,
		"size":          library.Size,
		"rate": func(bps int64) string {
			if bps <= 0 {
				return "Idle"
			}
			return library.Size(bps) + "/s"
		},
		"app":      title,
		"daysText": DaysText,
		"word": func(n int, one, many string) string {
			if n == 1 {
				return one
			}
			return many
		},
		"seasons": func(ns []int) string {
			parts := make([]string, len(ns))
			for i, n := range ns {
				parts[i] = strconv.Itoa(n)
			}
			return strings.Join(parts, ", ")
		},
		"trend": func(perDay int64) string {
			switch {
			case perDay <= -1e9:
				return "about " + library.Size(-perDay) + " a day freed"
			case perDay >= 1e8:
				return "about " + library.Size(perDay) + " a day used"
			}
			return "steady"
		},
		// A release's name, or "" while the app knows only its hash.
		"release": func(name string) string {
			if words.Hash(name) {
				return ""
			}
			return name
		},
		"byApp": byApp,
		"clock": func(t time.Time) string { return t.Local().Format("15:04") },
		// The Allow screen: another tool's software name as a name
		// ("atlas" is Atlas), and an address without its scheme's default
		// port (https://…:443 is https://…).
		"software":   softwareName,
		"authority":  shortAuthority,
		"display":    links.Display,
		"kindName":   kindName,
		"needsSetup": s.needsSetup,
		// Queue Goblin's own access warnings (D7), shown even before the first app
		// is set up, so a widened token or full labels are never hidden.
		"access":     s.envAttention, // s1-wiring: Account lists the settings only, not pairing's alerts (suite.go)
		"settingsOn": func() bool { return s.deps.Settings != nil },
		"where":      where,
		"box":        box,
		"stateText":  stateText,
		"uptime": func(sec int64) string {
			switch d := time.Duration(sec) * time.Second; {
			case sec <= 0:
				return ""
			case d < time.Hour:
				return fmt.Sprintf("%d\u00a0min", int(d.Minutes()))
			case d < 48*time.Hour:
				return fmt.Sprintf("%d\u00a0h", int(d.Hours()))
			default:
				return fmt.Sprintf("%d\u00a0days", int(d.Hours()/24))
			}
		},
		"sentence": func(s string) string { return title(strings.TrimSpace(s)) },
		"splitLinks": func(ls []links.Link) map[string][]links.Link {
			var bad, fine []links.Link
			for _, l := range ls {
				if l.Status == links.OK || l.Status == links.Info {
					fine = append(fine, l)
				} else {
					bad = append(bad, l)
				}
			}
			sort.SliceStable(bad, func(i, j int) bool { return order[string(bad[i].Status)] > order[string(bad[j].Status)] })
			return map[string][]links.Link{"bad": bad, "fine": fine}
		},
		"overview": func(sn *Snapshot) Overview {
			var since map[string]time.Time
			if s.deps.Journal != nil {
				since = s.deps.Journal.Since()
			}
			return sn.Overview(s.deps.Now(), since, s.accessAttention()...)
		},
		"sinceText": func(t time.Time) string {
			now := s.deps.Now()
			switch {
			case t.Local().Format("2006-01-02") == now.Local().Format("2006-01-02"):
				return t.Local().Format("15:04")
			case now.Sub(t) < 6*24*time.Hour:
				return t.Local().Format("Monday 15:04")
			}
			return t.Local().Format("2 January")
		},
		// Coming up by day: the next seven open, later weeks closed.
		"agenda": func(items []library.Item) library.Agenda { return library.AgendaOf(items, s.deps.Now()) },
		// A day ahead, with its year when that is not this one.
		"dayAhead": func(t time.Time) string {
			if t.Local().Year() != s.deps.Now().Local().Year() {
				return t.Local().Format("2 Jan 2006")
			}
			return t.Local().Format("2 Jan")
		},
		"certClass": func(t time.Time) string {
			if t.IsZero() {
				return "unknown"
			}
			switch d, expired := certLeft(t, s.deps.Now()); {
			case expired || d < 7:
				return "fail"
			case d < 21:
				return "warn"
			}
			return "ok"
		},
	}
	if err := s.addUIFuncs(funcs); err != nil {
		return err
	}
	s.pages = map[string]*template.Template{}
	for _, page := range []string{"login", "setup", "overview", "links", "stuck", "trace", "account", "indexers", "profiles", "library", "downloads", "history", "requests", "config", "apps", "settings", "settings_app", "support_preview", "action", "paired", "pairing", "snoozes"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(webFS, "web/layout.html", "web/"+page+".html")
		if err != nil {
			return fmt.Errorf("template %s: %w", page, err)
		}
		s.pages[page] = t
	}
	return nil
}

// Handler returns the full HTTP handler with security headers.
// Access says who may reach a route. Every route declares it where it is
// registered (routes_<feature>.go), and a test pins exactly which routes are
// public, so a new route cannot be open by accident.
type Access int

const (
	// Public: anyone. Only sign-in, first-run setup, static files and the
	// health probe, none of which says anything about the stack.
	Public Access = iota
	// Token: the read token only (Prometheus, Orbit), when its scope
	// includes the route's. Off without a read token.
	Token
	// Reader: a signed-in session, or the read token when its scope
	// includes the route's.
	Reader
	// Admin: a signed-in session; a POST also needs its CSRF token.
	Admin
)

// Route is one registered route and who may reach it. A Token or Reader
// route names the Scope the read token needs for it; without one it is
// refused to everyone.
type Route struct {
	Pattern string
	Access  Access
	Scope   Scope
}

type routeEntry struct {
	Route
	open  http.HandlerFunc                                 // Public, Token, Reader
	admin func(http.ResponseWriter, *http.Request, viewer) // Admin
	// refuse shows a Public form's refusal on its own page, with a fresh
	// form; without it the refusal is plain text.
	refuse func(w http.ResponseWriter, r *http.Request, status int, msg string)
	// wrapper and inner are set by routeAdminWrapped: admin is
	// wrapper(inner). They are kept only so the route table can name the
	// handler inside the wrapper; the route runs admin.
	wrapper, inner any
}

// routeFeature is one feature's routes. Each feature registers them from
// its own file, internal/server/routes_<feature>.go, with registerRoutes in
// an init function, and its authorization-matrix rows from its own test
// file (the development notes say which). Adding a feature needs no edit
// here or in the matrix itself, as long as its routes are Admin routes: a
// new Public, Token or Reader route also goes in the access test's
// publicRoutes and machineScopes, and an opt-out from the POST checks in
// postCheckOptOut below.
type routeFeature struct {
	name   string
	rank   int // where its routes sit in the table: lower first, then by name
	routes func(*Server) []routeEntry
}

// routeFeatures are the registered features, in registration order. Only
// init functions write it; New seals it (routesSealed), so no server ever
// reads it while it is written.
var routeFeatures []routeFeature

// routesSealed is set by New: registerRoutes after it stops.
var routesSealed atomic.Bool

// registerRoutes adds a feature's routes to the table. Call it only from an
// init in routes_<feature>.go: a call after New stops. A feature name
// registered twice stops the start; a method and path routed twice stops
// it in router.
func registerRoutes(name string, rank int, routes func(*Server) []routeEntry) {
	if routesSealed.Load() {
		panic("server: registerRoutes " + name + " after start: call it from an init in routes_<feature>.go")
	}
	routeFeatures = addRouteFeature(routeFeatures, routeFeature{name, rank, routes})
}

// addRouteFeature is features with f added; a name already there stops.
func addRouteFeature(features []routeFeature, f routeFeature) []routeFeature {
	for _, g := range features {
		if g.name == f.name {
			panic("server: route feature " + f.name + " is registered twice")
		}
	}
	return append(features, f)
}

// sortedRouteFeatures is routeFeatures by rank, then name, so the table's
// order never depends on the order init functions ran in.
func sortedRouteFeatures() []routeFeature { return sortRouteFeatures(routeFeatures) }

// sortRouteFeatures is a sorted copy of features, by rank, then name.
func sortRouteFeatures(features []routeFeature) []routeFeature {
	out := slices.Clone(features)
	slices.SortStableFunc(out, func(a, b routeFeature) int {
		if a.rank != b.rank {
			return cmp.Compare(a.rank, b.rank)
		}
		return strings.Compare(a.name, b.name)
	})
	return out
}

// routeTable is every registered feature's routes, feature by feature.
func (s *Server) routeTable() []routeEntry {
	var out []routeEntry
	for _, f := range sortedRouteFeatures() {
		out = append(out, f.routes(s)...)
	}
	return out
}

// routeOpen is a Public route.
func routeOpen(p string, h http.HandlerFunc) routeEntry {
	return routeEntry{Route: Route{Pattern: p, Access: Public}, open: h}
}

// routeForm is a Public form, whose refusal refuse shows on its own page.
func routeForm(p string, h http.HandlerFunc, refuse func(http.ResponseWriter, *http.Request, int, string)) routeEntry {
	return routeEntry{Route: Route{Pattern: p, Access: Public}, open: h, refuse: refuse}
}

// routeToken is a Token or Reader route, which the read token reaches when
// its scope includes need.
func routeToken(p string, a Access, need Scope, h http.HandlerFunc) routeEntry {
	return routeEntry{Route: Route{Pattern: p, Access: a, Scope: need}, open: h}
}

// routeAdmin is an Admin route: a signed-in session, and a POST's CSRF
// token.
func routeAdmin(p string, h func(http.ResponseWriter, *http.Request, viewer)) routeEntry {
	return routeEntry{Route: Route{Pattern: p, Access: Admin}, admin: h}
}

// routeAdminWrapped is an Admin route that runs wrap(h), such as
// withSettings(settingsPage). It keeps wrap and h, so the route table names
// the handler inside the wrapper, not only the wrapper.
func routeAdminWrapped[F any](p string, wrap func(F) func(http.ResponseWriter, *http.Request, viewer), h F) routeEntry {
	e := routeAdmin(p, wrap(h))
	e.wrapper, e.inner = wrap, h
	return e
}

// Routes lists every route and who may reach it.
func (s *Server) Routes() []Route {
	var out []Route
	for _, e := range s.routeTable() {
		out = append(out, e.Route)
	}
	return out
}

// Handler routes by exact path: a request reaches a route only when its
// path, as sent, is exactly the route's ("/" for "/{$}"; each embedded
// file's own path for "/static/"). Anything else (a dot segment, a doubled
// or trailing slash, an escaped letter, another case, "/static", "*") gets
// exactly what an unknown path gets, before any access check. There is no
// ServeMux: it redirected such paths to their clean form, the query copied
// into Location, and matched escaped letters, which told a stranger which
// routes exist. A method a path does not have also gets the unknown path's
// answer (404), never a 405 with an Allow header. HEAD is served as GET.
func (s *Server) Handler() http.Handler { return s.handlerFor(s.demoTable(s.routeTable())) } // s1-wiring: the suite guard first (suite.go); demo.go

// router builds Handler from a route table. It panics, at start-up, on
// a pattern exactPaths refuses, and on a method and path routed twice (the
// later entry would replace the first, access level and all).
func (s *Server) router(table []routeEntry) http.Handler {
	type route struct {
		pattern string // the route table's path, which the request log names
		methods map[string]http.HandlerFunc
	}
	routes := map[string]*route{}
	for _, e := range table {
		method, path, exact := exactPaths(e.Pattern)
		for _, p := range exact {
			if routes[p] == nil {
				routes[p] = &route{pattern: path, methods: map[string]http.HandlerFunc{}}
			}
			if _, dup := routes[p].methods[method]; dup {
				panic("server: " + method + " " + p + " is routed twice")
			}
			routes[p].methods[method] = s.guard(e)
		}
	}
	return s.secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := routes[r.URL.EscapedPath()]
		if rt == nil {
			http.NotFound(w, r)
			return
		}
		r.Pattern = rt.pattern
		m := r.Method
		if m == http.MethodHead {
			m = http.MethodGet
		}
		if h, ok := rt.methods[m]; ok {
			h(w, r)
			return
		}
		http.NotFound(w, r)
	}))
}

// exactPaths splits a route table pattern into its method and path, and
// lists the request paths that reach it. It panics, at start-up, on a
// pattern the exact router would never match as written: one with no
// method or an unknown one (methods are case-sensitive), HEAD (the router
// serves it as GET and never looks it up), a path that does not start with
// "/" (a ServeMux host pattern), a wildcard or a trailing slash (besides
// "/{$}" and "/static/"), or a path with a byte outside pathBytes.
func exactPaths(pattern string) (method, path string, exact []string) {
	method, path, ok := strings.Cut(pattern, " ")
	switch {
	case !ok || method == "":
		panic("server: route " + pattern + " has no method")
	case method == http.MethodHead:
		panic("server: route " + pattern + " names HEAD, which is served as GET")
	case !routeMethods[method]:
		panic("server: route " + pattern + " has an unknown method")
	}
	switch {
	case path == "/{$}":
		return method, path, []string{"/"}
	case path == "/static/":
		return method, path, staticPaths()
	case !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") || !onlyPathBytes(path):
		panic("server: route " + pattern + " is not an exact path")
	}
	return method, path, []string{path}
}

// pathBytes are the bytes a route's path may hold: those the router sees
// as sent, since r.URL.EscapedPath() keeps them (RFC 3986's unreserved
// characters and sub-delimiters, ":", "@", "/", and "[" and "]", which
// net/url leaves alone). Any other byte ("{", a space, "?", "#", "|", a
// control or non-ASCII byte) reaches the router escaped or not at all, and
// a "%" escape in a route would match only that one spelling.
const pathBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~!$&'()*+,;=:@[]/"

// onlyPathBytes reports whether every byte of p is in pathBytes.
func onlyPathBytes(p string) bool {
	for i := 0; i < len(p); i++ {
		if strings.IndexByte(pathBytes, p[i]) < 0 {
			return false
		}
	}
	return true
}

// routeMethods are the methods a route may name: net/http's, but HEAD.
var routeMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodConnect: true,
	http.MethodOptions: true, http.MethodTrace: true,
}

// staticPaths is the path of every embedded static file, by its plain
// name and by its hashed one (static.go).
func staticPaths() []string {
	return staticPathsIn(webFS, func(name string) string { return assets()[name].hashed })
}

// staticPathsIn is staticPaths for the files under web/static in fsys. It
// panics, at start-up, on a file name with a byte outside pathBytes: no
// request could reach it as written, as for a route (exactPaths).
func staticPathsIn(fsys fs.FS, hashed func(name string) string) []string {
	var out []string
	err := fs.WalkDir(fsys, "web/static", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			name := strings.TrimPrefix(p, "web/static/")
			for _, path := range []string{"/static/" + name, "/static/" + hashed(name)} {
				if !onlyPathBytes(path) {
					panic("server: static file " + strconv.Quote(path) + " is not an exact path")
				}
				out = append(out, path)
			}
		}
		return err
	})
	if err != nil {
		panic("server: static files: " + redact.Error(err))
	}
	return out
}

// postCheckOptOut lists routes, other than GETs, that skip guard's
// same-origin and token checks. It is empty, and a test keeps it so:
// adding a route here is a security decision.
var postCheckOptOut = map[string]bool{}

// guard puts a route behind its access check, the read token's scope
// included, so no handler checks access itself. Every route but a GET
// (HEAD is served as GET), whatever its level, also passes the same-origin
// check and the token its level needs here: the session's CSRF token
// (Admin) or the form token (Public, for sign-in and setup). A Token or
// Reader route that is not a GET has no such token and is refused. An
// unknown level, or a Token or Reader route without a scope, refuses.
func (s *Server) guard(e routeEntry) http.HandlerFunc {
	method, _, _ := strings.Cut(e.Pattern, " ")
	checked := method != http.MethodGet && !postCheckOptOut[e.Pattern]
	switch {
	case e.Access == Admin && e.admin != nil:
		return s.requireSession(e.admin, checked)
	case e.Access == Public && e.open != nil:
		if checked {
			return s.requireFormToken(e.open, e.refuse)
		}
		return e.open
	case checked:
	case e.Access == Token && e.open != nil && e.Scope != 0:
		return func(w http.ResponseWriter, r *http.Request) {
			if s.bearerOK(w, r, e.Scope) {
				e.open(w, r)
			}
		}
	case e.Access == Reader && e.open != nil && e.Scope != 0:
		return func(w http.ResponseWriter, r *http.Request) {
			if _, ok := s.currentSession(r); ok || s.bearerOK(w, r, e.Scope) {
				e.open(w, r)
			}
		}
	}
	return func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }
}

// readTokenExtra lists the paths the read token opens beyond DefaultScope,
// from the route table; nil without a read token.
func (s *Server) readTokenExtra() []string {
	if s.cfg.ReadToken.Value() == "" {
		return nil
	}
	var out []string
	for _, e := range s.routeTable() {
		opened := (e.Access == Token || e.Access == Reader) && e.Scope != 0 && s.cfg.ReadTokenScope&e.Scope == e.Scope
		if opened && e.Scope&^DefaultScope != 0 {
			_, path, _ := strings.Cut(e.Pattern, " ")
			out = append(out, path)
		}
	}
	return out
}

// accessAttention is the overview's warnings about Queue Goblin's own settings
// that open more to readers, or send more out, than the default (decision
// D7: warned and visible while on). They count in the headline, never in
// queue_goblin_overall_status (see Snapshot.Overall). Full metric labels warn only
// with a read token, as /metrics is off without one.
func (s *Server) accessAttention() []Attention {
	var out []Attention
	if len(s.tokenExtra) > 0 {
		out = append(out, readTokenAttention(s.tokenExtra))
	}
	if s.cfg.MetricLabels.Full && s.cfg.ReadToken.Value() != "" {
		out = append(out, labelsAttention())
	}
	if f := s.deps.AlertsFullOutsideLAN; f != nil && f() {
		out = append(out, alertsAttention())
	}
	out = append(out, s.suiteAttention()...) // s1-wiring: pairing's Needs you (suite.go)
	return append(out, s.snoozeAttention()...)
}

// ReadTokenExtra lists the paths the read token opens beyond /metrics
// because QUEUE_GOBLIN_READ_TOKEN_SCOPE widened it; nil when it did not or there
// is no read token. They carry release titles, paths and indexer names, so
// the start-up log warns and the overview shows them while they are open.
func (s *Server) ReadTokenExtra() []string { return slices.Clone(s.tokenExtra) }

// secure sets headers on every response and limits request bodies.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.secureHeaders(w, r)
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		next.ServeHTTP(w, r)
	})
}

// secureHeaders sets the headers secure sets on every response; the
// suite guard's answers get them too (suite.go), without secure's
// MaxBytesReader (pairing spec 4.1).
func (s *Server) secureHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self' data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	// Not "no-referrer": under the Fetch standard that makes browsers send
	// "Origin: null" on every form POST, which the same-origin check must
	// reject. "same-origin" keeps the real Origin for our own forms and
	// still sends no referrer (and Origin: null) to other sites.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	if s.secureScheme(r) {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	// Only a static file actually served may be cached (its route drops
	// this); anything else under /static/ answers like any unknown path,
	// headers included.
	h.Set("Cache-Control", "no-store")
}

// clientAddr is the peer address, or the client named by a trusted proxy.
func (s *Server) clientAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	peer := ap.Addr().Unmap()
	if !s.trusted(peer) {
		return peer
	}
	// Every X-Forwarded-For line counts: a proxy that adds its own line
	// (HAProxy) leaves the client's, possibly forged, line first.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return peer
		}
		a = a.Unmap()
		if !s.trusted(a) {
			return a
		}
	}
	return peer
}

// trusted reports whether a is a listed reverse proxy. An IPv4-mapped
// address counts as the IPv4 address it maps (parseProxies lists those as
// IPv4 too), and an interface zone (::1%lo0) is ignored: listed entries
// never have one, and a prefix never contains a zoned address.
func (s *Server) trusted(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// secureScheme reports whether the browser reached us over HTTPS. A
// trusted proxy that sends X-Forwarded-Proto decides, also when it reached
// Queue Goblin over TLS: a re-encrypting proxy may have taken the browser's
// plain HTTP (s1-wiring, as the provider's SecureUI). Otherwise TLS on
// this connection decides. Pairing is stricter (SecureUI): a proxy Queue Goblin
// does not trust is never HTTPS there.
func (s *Server) secureScheme(r *http.Request) bool {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !s.trusted(ap.Addr().Unmap()) || len(r.Header.Values("X-Forwarded-Proto")) == 0 {
		return r.TLS != nil
	}
	// Every value must say https: a proxy appends its own, so a client's
	// "https" in front of the proxy's "http" must not count.
	var vals []string
	for _, line := range r.Header.Values("X-Forwarded-Proto") {
		for _, v := range strings.Split(line, ",") {
			vals = append(vals, strings.TrimSpace(v))
		}
	}
	if len(vals) == 0 {
		return false
	}
	for _, v := range vals {
		if !strings.EqualFold(v, "https") {
			return false
		}
	}
	return true
}

// local reports a plain-HTTP request that never left this machine: a
// loopback peer that is not a listed proxy, no header that proxies add, a
// Host of localhost or a loopback address, and, for anything but GET and
// HEAD, the Origin of a page at that same address. So a reverse proxy on
// this host that is listed, or that adds any forwarding header, never makes
// a client local. One that is not listed, adds none and rewrites Host to a
// loopback address looks like this machine for pages, but not for a POST:
// a browser behind it sends its own Origin, which does not match, and other
// clients send none. A browser on this machine always sends its page's
// Origin on a form POST.
func (s *Server) local(r *http.Request) bool {
	if !s.localPeer(r) {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	return r.Header.Get("Origin") != "" && s.sameOrigin(r)
}

// localPeer is local without the Origin rule: a loopback peer that is not a
// listed proxy, no forwarding header, and a Host of localhost or a loopback
// address.
func (s *Server) localPeer(r *http.Request) bool {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	peer := ap.Addr().Unmap()
	if !peer.IsLoopback() || s.trusted(peer) || forwarded(r.Header) {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	return host == "localhost" || (net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback())
}

// noOriginHint explains a form from this machine refused only because it
// carried no Origin; %s is the request's own host[:port], normalised.
const noOriginHint = "This form had no Origin header. Browsers send one; a script on this machine must add one, e.g. -H 'Origin: http://%s'."

// originRefusal explains a POST refused only for its Origin, or is "" when
// that is not why: plain HTTP is not allowed here, the request is local but
// for its Origin, and it has none. The example uses the request's own Host,
// which local() accepted (localhost or a loopback address), normalised as an
// Origin must be; a Host no Origin could match gives "". It is asked only
// for a refused POST, so it also notes another site's Origin
// (noteForeignOrigin), whether or not sessions are allowed.
func (s *Server) originRefusal(r *http.Request) string {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || !s.localPeer(r) {
		return ""
	}
	if r.Header.Get("Origin") != "" {
		s.noteForeignOrigin(r)
		return ""
	}
	if s.sessionsAllowed(r) {
		return ""
	}
	if host := normHost(r.Host, "http"); host != "" {
		return fmt.Sprintf(noOriginHint, host)
	}
	return ""
}

// noteForeignOrigin is called where a POST is refused. One from this
// machine whose Origin names another site most likely comes from a browser
// behind a reverse proxy on this machine that is not listed, adds no
// forwarding header and rewrites Host (it cannot be told apart from this
// machine otherwise): with plain HTTP refused it fails for want of HTTPS,
// with QUEUE_GOBLIN_ALLOW_HTTP or a certificate for its Origin. The log says so
// once per run (foreignOriginSeen); the refusal is unchanged. A form the
// browser marks as posted from another site's page (Sec-Fetch-Site:
// cross-site) is a page on the web posting to Queue Goblin here, not a proxy,
// and is left out.
func (s *Server) noteForeignOrigin(r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || !s.localPeer(r) ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || normHost(u.Host, u.Scheme) == "" || loopbackName(u.Hostname()) {
		return
	}
	s.foreignOriginSeen(r)
}

// loopbackName reports whether an Origin's host is this machine: localhost,
// a name under .localhost (browsers resolve those to loopback), or a
// loopback address.
func loopbackName(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.Unmap().IsLoopback()
}

// foreignOriginSeen logs, once per process, that a POST from this machine
// named another site in its Origin. Like the untrusted-proxy line in
// httpsNeededFor, it names the peer (a loopback address), never the Origin.
func (s *Server) foreignOriginSeen(r *http.Request) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return
	}
	peer := ap.Addr().Unmap().WithZone("")
	s.proxyMu.Lock()
	first := !s.foreignOrigin
	s.foreignOrigin = true
	s.proxyMu.Unlock()
	if first {
		// Listing the proxy alone is not enough: then nothing makes the
		// request HTTPS or names the browser's host.
		s.deps.Logf("warn", "a form from this machine (%s) named another site in its Origin (logged once). If a reverse proxy on this machine forwards to Queue Goblin, list %s in QUEUE_GOBLIN_TRUSTED_PROXIES, make the proxy pass the Host header with the browser's port (or send X-Forwarded-Host), X-Forwarded-Proto and X-Forwarded-For (nginx: %s), and restart Queue Goblin. If not, a page from another site posted here: change nothing.", peer, peer, nginxHeaders)
	}
}

// forwarded reports whether a request carries a header that proxies or CDNs
// add to name the client (Forwarded, Via, X-Forwarded, any X-Forwarded-*,
// X-Real-IP, X-Client-IP, True-Client-IP, CF-Connecting-IP), in any letter
// case, with "_" for "-", and even with no value: a client that sends one
// only gives up being local.
func forwarded(h http.Header) bool {
	for name := range h {
		switch n := strings.ReplaceAll(strings.ToLower(name), "_", "-"); {
		case n == "forwarded", n == "via", n == "x-forwarded", strings.HasPrefix(n, "x-forwarded-"),
			n == "x-real-ip", n == "x-client-ip", n == "true-client-ip", n == "cf-connecting-ip":
			return true
		}
	}
	return false
}

// sessionsAllowed: HTTPS, explicitly allowed HTTP, or localhost.
func (s *Server) sessionsAllowed(r *http.Request) bool {
	return s.secureScheme(r) || s.cfg.AllowHTTP || s.local(r)
}

func (s *Server) cookieName(r *http.Request) string {
	if s.secureScheme(r) {
		return "__Host-queue_goblin"
	}
	return "queue_goblin_session"
}

// Secure follows the scheme on purpose: over HTTPS (direct or through a
// trusted proxy) the cookie is Secure with the __Host- prefix; on a plain-HTTP
// install, which must be switched on with QUEUE_GOBLIN_ALLOW_HTTP, a Secure cookie
// would never be sent back. Reviewed for Semgrep's cookie-missing-secure.
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(r), Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.secureScheme(r), SameSite: http.SameSiteStrictMode})
}

// viewer is a request's session: the cookie behind a pointer to text,
// which fmt prints as an address even where it prints the fields; it
// prints as "server.viewer".
type viewer struct {
	token *string
	sess  auth.Session
	old   bool // read from the cookie's name before the rename (rename_compat.go)
}

// cookie is the session cookie's value, "" for none.
func (v viewer) cookie() string {
	if v.token == nil {
		return ""
	}
	return *v.token
}

// String gives "server.viewer".
func (viewer) String() string { return "server.viewer" }

// GoString gives the same as String.
func (v viewer) GoString() string { return v.String() }

// Format gives the same as String for every verb and flag.
func (v viewer) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// LogValue gives the same as String in log/slog.
func (v viewer) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (s *Server) currentSession(r *http.Request) (viewer, bool) {
	if !s.sessionsAllowed(r) {
		return viewer{}, false
	}
	s.currentHash() // a password set with `queue-goblin passwd` ends the sessions first
	c, err := r.Cookie(s.cookieName(r))
	old := false
	if err != nil {
		// Only when the new cookie is absent: present, it decides.
		if c, err = r.Cookie(s.oldCookieName(r)); err != nil {
			return viewer{}, false
		}
		old = true
	}
	sess, ok := s.sessions.Get(c.Value)
	tok := c.Value
	return viewer{token: &tok, sess: sess, old: old && ok}, ok
}

// requireSession sends visitors without a session to sign-in or setup. When
// checked (guard: every route but a GET), the request must first come from
// this page's origin, then carry the session's CSRF token.
func (s *Server) requireSession(next func(http.ResponseWriter, *http.Request, viewer), checked bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if checked && !s.sameOrigin(r) {
			s.refuseForm(w, r)
			return
		}
		v, ok := s.currentSession(r)
		if !ok {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				// From this machine with no Origin, the session could not
				// count (local): that is a request to fix, so 403 with why.
				if msg := s.originRefusal(r); msg != "" {
					http.Error(w, msg, http.StatusForbidden)
					return
				}
				http.Error(w, refusedSignIn, http.StatusUnauthorized)
				return
			}
			// Setup only while it is open: with admin.json broken, sign-in
			// is where the page says what to do.
			target := "/login"
			if _, st := s.currentAdmin(); st == adminNone {
				target = "/setup"
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		if checked && !auth.Equal(r.PostFormValue("csrf"), v.sess.CSRF) {
			s.refuseForm(w, r)
			return
		}
		if v.old {
			s.moveOldCookie(w, r, v)
		}
		next(w, r, v)
	}
}

// refuseForm refuses a signed-in route's form that failed the same-origin
// check or its CSRF token (403). A form whose Origin is this host under the
// other scheme is told what to fix (schemeRefused).
func (s *Server) refuseForm(w http.ResponseWriter, r *http.Request) {
	s.noteForeignOrigin(r)
	msg := s.schemeRefused(r)
	if msg == "" {
		msg = refusedCSRF
	}
	http.Error(w, msg, http.StatusForbidden)
}

// requireFormToken checks a public form (sign-in and setup, which start a
// session) in the order requireSession checks a signed-in one: the origin,
// then a transport sessions are allowed on (with the reason when not:
// httpsNeededFor), then this browser's form token (preTokenOK). A refusal
// is shown on the form's own page when it has one (refuse), so the browser
// gets a fresh form.
func (s *Server) requireFormToken(next http.HandlerFunc, refuse func(http.ResponseWriter, *http.Request, int, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var msg string
		switch {
		case !s.sameOrigin(r):
			s.noteForeignOrigin(r)
			if msg = s.schemeRefused(r); msg == "" {
				msg = formRefused(r, false)
			}
		case !s.sessionsAllowed(r):
			msg = s.httpsNeededFor(r)
		case !s.preTokenOK(r):
			msg = formRefused(r, true)
		default:
			next(w, r)
			return
		}
		if refuse == nil {
			http.Error(w, msg, http.StatusForbidden)
			return
		}
		refuse(w, r, http.StatusForbidden, msg)
	}
}

// Refusals with a fixed text, each pinned with its status by the
// authorization matrix test. None says whether a
// credential was close, or names a route.
const (
	// refusedSignIn: a signed-in route's form without a session (401). A
	// page asked for without one redirects to sign-in or setup instead.
	refusedSignIn = "sign in first"
	// refusedCSRF: a signed-in route's form from another origin, or without
	// its CSRF token (403).
	refusedCSRF = "the form expired or came from another site; reload the page and try again"
	// formExpired: a sign-in or setup form without its form token, from
	// this page's origin (403, on the form's page).
	formExpired = "The form expired. Please try again."
	// refusedLockdown: a password change under QUEUE_GOBLIN_UI_LOCKDOWN (403, on
	// the Account page), from a session that passed every other check.
	refusedLockdown = "Password changes are locked (QUEUE_GOBLIN_UI_LOCKDOWN). Use queue-goblin passwd on the server."
)

// sameOrigin rejects cross-site POSTs. Browsers send Origin on POST; when
// it is absent (older clients) the SameSite=Strict cookie and CSRF token
// still apply. An origin is scheme, host and port: the scheme must be the
// one the browser reached us with (https when secureScheme says so, else
// http), so a page on http://host cannot post to https://host, nor the
// other way round.
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return o == ""
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := "http"
	if s.secureScheme(r) {
		scheme = "https"
	}
	if u.Scheme != scheme {
		return false
	}
	want := normHost(u.Host, scheme)
	if want == "" {
		return false
	}
	if want == normHost(r.Host, scheme) {
		return true
	}
	// A trusted proxy that rewrites Host (nginx's default) passes the
	// browser's host in X-Forwarded-Host.
	fh, ok := s.forwardedHost(r)
	return ok && want == normHost(fh, scheme)
}

// forwardedHost is the browser's host as a trusted proxy reports it: the
// last element of the last X-Forwarded-Host line, which the nearest proxy
// wrote. Anything before it may have come from the client, so it is never
// used. Only a peer in QUEUE_GOBLIN_TRUSTED_PROXIES is believed.
func (s *Server) forwardedHost(r *http.Request) (string, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !s.trusted(ap.Addr().Unmap()) {
		return "", false
	}
	fh := r.Header.Values("X-Forwarded-Host")
	if len(fh) == 0 {
		return "", false
	}
	parts := strings.Split(fh[len(fh)-1], ",")
	h := strings.TrimSpace(parts[len(parts)-1])
	return h, h != ""
}

// schemeRefused explains a refused form whose Origin names this very host
// under the other scheme, or is "" when that is not why. Behind an HTTPS
// proxy that is not in QUEUE_GOBLIN_TRUSTED_PROXIES, or that sends no
// X-Forwarded-Proto, Queue Goblin sees plain HTTP while the browser's page is
// https.
func (s *Server) schemeRefused(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || s.sameOrigin(r) {
		return ""
	}
	want := normHost(u.Host, u.Scheme)
	fh, ok := s.forwardedHost(r)
	if want == "" || want != normHost(r.Host, u.Scheme) && !(ok && want == normHost(fh, u.Scheme)) {
		return ""
	}
	if u.Scheme == "https" {
		return "This page was opened over HTTPS, but Queue Goblin received the form over plain HTTP. If your reverse proxy adds the HTTPS, list it in QUEUE_GOBLIN_TRUSTED_PROXIES and make it send X-Forwarded-Proto (nginx: proxy_set_header X-Forwarded-Proto $scheme)."
	}
	return "This page was opened over plain HTTP, but Queue Goblin is reached over HTTPS here. Open Queue Goblin at its https:// address."
}

// normHost puts a host[:port] in one form for comparing origins: lower
// case, no trailing dot, IPv6 in brackets, and no port when it is the
// scheme's default. Anything that is not a plain host[:port] gives "".
func normHost(hostport, scheme string) string {
	hp := strings.ToLower(strings.TrimSpace(hostport))
	if hp == "" || strings.ContainsAny(hp, "/@?#\\ \t") {
		return ""
	}
	host, port := hp, ""
	if h, p, err := net.SplitHostPort(hp); err == nil {
		host, port = h, p
	} else if strings.HasPrefix(hp, "[") && strings.HasSuffix(hp, "]") {
		host = hp[1 : len(hp)-1]
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return ""
	}
	if port != "" {
		// Digits only: Atoi also takes a sign, which no Origin has.
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strings.Trim(port, "0123456789") != "" {
			return ""
		}
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return host + ":" + port
	}
	return host
}

type page struct {
	Title     string
	Nav       string
	CSRF      string
	Version   string
	Snapshot  *Snapshot
	Flash     string // banner ok, role=status
	FlashWarn string // banner warn, role=status: an outcome not known to be done (S10)
	Error     string // banner fail, role=alert
	Insecure  bool   // signed in over plain HTTP (allowed, but say so)
	Lockdown  bool
	Demo      bool // the demo banner (demo.go)
	SetupLink bool
	// SignInOff hides the sign-in form while admin.json does not load: the
	// page only says what to do (signInOff).
	SignInOff bool
	Data      any
	snoozed   map[string]struct{}
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, status int, p page) {
	if p.CSRF != "" { // signed in: the version is not shown to strangers
		p.Version = s.cfg.Version
		// The session's one-shot outcomes (S10), never from the query; a
		// HEAD shows no body, so it leaves them for the next page.
		if r.Method != http.MethodHead {
			s.flashesFor(&p)
		}
	}
	p.Lockdown = s.cfg.Lockdown
	p.Demo = s.cfg.Demo
	p.Insecure = p.CSRF != "" && s.plainHTTP(r)
	if p.Snapshot == nil && s.deps.Refresher != nil {
		p.Snapshot = s.deps.Refresher.Latest()
	}
	if p.CSRF != "" {
		// Publication prunes the store before making a worse look visible.
		p.snoozed = s.snoozedKeys(s.deps.Now())
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages[name].Execute(w, p); err != nil {
		s.deps.Logf("error", "rendering %s failed: %v", name, err)
	}
}

// healthz is liveness only: "ok" while Queue Goblin answers. It says nothing
// else to anyone, not even whether the last look at the stack is old: that
// would tell a stranger when its polling fails. Staleness shows where only
// the admin and the read token look: on the Overview, as unknown in
// queue_goblin_overall_status (Snapshot.Stale), and in
// queue_goblin_snapshot_age_seconds.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, "ok")
}

// bearerOK checks the read token and its scope. A missing or wrong token is
// a 401, and so is every token when none is configured: the answers are the
// same bytes, so a stranger cannot tell whether Queue Goblin has a read token, and
// without one /metrics serves nothing and /api/v1 answers only a signed-in
// browser. Wrong or missing tokens are limited per client (tokenLimiter):
// over the limit every attempt, the right token included, is a 429 with
// Retry-After, and reaching it is logged with the client's address. The
// right token on a route its scope does not open is a 403 that says so and
// carries no data.
func (s *Server) bearerOK(w http.ResponseWriter, r *http.Request, need Scope) bool {
	addr, now := s.clientAddr(r), s.deps.Now()
	k, ok, wait := s.tokenFails.begin(addr, now)
	if !ok {
		w.Header().Set("Retry-After", retryAfter(wait))
		http.Error(w, tokenThrottled, http.StatusTooManyRequests)
		return false
	}
	if !readTokenMatches(r.Header.Get("Authorization"), s.tokenDigest) {
		if s.tokenFails.failed(k, now) {
			who := addr.Unmap().WithZone("").String() // a zone can come from X-Forwarded-For
			if k.addr.Is6() && !k.exact {
				who += " (its /64 counts as one client)"
			}
			s.deps.Logf("warn", "%d wrong or missing read tokens in %d minutes from %s: it gets 429 until they are %d minutes old, even with the right token. If that is your reverse proxy, list it in QUEUE_GOBLIN_TRUSTED_PROXIES", tokenFailLimit, tokenFailMinutes, who, tokenFailMinutes)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="queue-goblin"`)
		http.Error(w, tokenRequired, http.StatusUnauthorized)
		return false
	}
	s.tokenFails.passed(k, addr, now)
	if need == 0 || s.cfg.ReadTokenScope&need != need {
		http.Error(w, scopeRefused, http.StatusForbidden)
		return false
	}
	return true
}

// metrics is behind the read token (routes_core.go: Token, ScopeMetrics).
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var snap *Snapshot
	if s.deps.Refresher != nil {
		snap = s.deps.Refresher.Latest()
	}
	// With the names from before the rename too, until 1.2 (rename_compat.go).
	s.writeMetricsBothNames(w, snap)
}

// apiSnapshot needs a session or the read token with ScopeSnapshot
// (routes_core.go: Reader).
func (s *Server) apiSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var snap *Snapshot
	if s.deps.Refresher != nil {
		snap = s.deps.Refresher.Latest()
	}
	if snap == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"the first look at the stack has not finished yet"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		Version string `json:"version"`
		*Snapshot
	}{s.cfg.Version, snap})
}

// --- sign-in ---------------------------------------------------------------

// The form cookie guards sign-in and setup against posts from other sites,
// with the same-origin check. Over HTTPS it carries the __Host- prefix
// (Secure, Path=/, no Domain), so a sibling host or a plain-HTTP page cannot
// plant one, and the plain name is never read there.
const (
	preCookie       = "queue_goblin_form"
	preCookieSecure = "__Host-queue_goblin_form"
)

// formTokenLen is a form token's length: 24 random bytes, base64.
var formTokenLen = len(auth.Token(24))

func (s *Server) formCookieName(r *http.Request) string {
	if s.secureScheme(r) {
		return preCookieSecure
	}
	return preCookie
}

// preToken sets a short-lived cookie whose value must come back in the form,
// so sign-in and setup forms cannot be submitted from another site.
func (s *Server) preToken(w http.ResponseWriter, r *http.Request) string {
	// Reuse a form cookie this browser already has, so every open sign-in
	// tab keeps working, not only the last one loaded.
	if c, err := r.Cookie(s.formCookieName(r)); err == nil && len(c.Value) == formTokenLen {
		return c.Value
	}
	tok := auth.Token(24)
	// Secure follows the scheme for the same reason as the session cookie.
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{Name: s.formCookieName(r), Value: tok, Path: "/", MaxAge: 900,
		HttpOnly: true, Secure: s.secureScheme(r), SameSite: http.SameSiteStrictMode})
	return tok
}

// preTokenOK checks the form token against the form cookie. Only a value of
// a real token's length counts: an empty or short one in both places would
// otherwise match.
func (s *Server) preTokenOK(r *http.Request) bool {
	c, err := r.Cookie(s.formCookieName(r))
	return err == nil && len(c.Value) == formTokenLen && s.sameOrigin(r) && auth.Equal(c.Value, r.PostFormValue("form"))
}

const httpsNeeded = "Queue Goblin accepts sign-ins only over HTTPS. Put it behind your reverse proxy with TLS (and list the proxy in QUEUE_GOBLIN_TRUSTED_PROXIES), give it a certificate with QUEUE_GOBLIN_TLS_CERT_FILE and QUEUE_GOBLIN_TLS_KEY_FILE, or set QUEUE_GOBLIN_ALLOW_HTTP=1 if this network is trusted."

// maxUntrusted caps how many untrusted proxies the log names.
const maxUntrusted = 16

// httpsNeededFor is the message for a sign-in refused for want of HTTPS. A
// refused request with forwarding headers most likely came through a
// reverse proxy missing from QUEUE_GOBLIN_TRUSTED_PROXIES, often at an internal
// Docker address the admin cannot easily see: the log names that peer, once
// per address, so it can be copied. The page tells a visitor only that the
// log has it. A POST from this machine refused only for want of an Origin
// is told that instead (originRefusal).
func (s *Server) httpsNeededFor(r *http.Request) string {
	if msg := s.originRefusal(r); msg != "" {
		return msg
	}
	if !forwarded(r.Header) {
		return httpsNeeded
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return httpsNeeded
	}
	peer := ap.Addr().Unmap()
	if s.trusted(peer) {
		return httpsNeeded
	}
	s.proxyMu.Lock()
	first := !s.untrusted[peer] && len(s.untrusted) < maxUntrusted
	if first {
		if s.untrusted == nil {
			s.untrusted = map[netip.Addr]bool{}
		}
		s.untrusted[peer] = true
	}
	s.proxyMu.Unlock()
	if first {
		s.deps.Logf("warn", "a request came through a proxy at %s that is not in QUEUE_GOBLIN_TRUSTED_PROXIES; if that is your reverse proxy, set QUEUE_GOBLIN_TRUSTED_PROXIES=%s and restart Queue Goblin", peer, peer)
	}
	return httpsNeeded + " This request came through a proxy Queue Goblin does not trust yet: Queue Goblin's log names its address."
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	_, st := s.currentAdmin()
	if st == adminNone {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if _, ok := s.currentSession(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	p := page{Title: "Sign in", Data: s.preToken(w, r)}
	switch {
	case st == adminBroken:
		// 200, not 503: a proxy that replaces error pages would hide the
		// sentence that says what to do. The form post answers 503.
		p.Error, p.SignInOff = signInOff, true
	case !s.sessionsAllowed(r):
		p.Error = s.httpsNeededFor(r)
	}
	s.render(w, r, "login", http.StatusOK, p)
}

// signInLimited is the sign-in limit's refusal (429): it says how long to
// wait, and sets Retry-After to the same wait, as the read token's limit
// does. Both round up, so waiting as long as either says is enough.
func signInLimited(w http.ResponseWriter, wait time.Duration) string {
	w.Header().Set("Retry-After", retryAfter(wait))
	return "Too many failed attempts. Try again in " + waitText(wait) + "."
}

// waitText is a wait in whole seconds, minutes or hours, rounded up from
// Retry-After's whole seconds: never shorter than the wait, and never a
// whole unit longer.
func waitText(d time.Duration) string {
	secs, _ := strconv.Atoi(retryAfter(d))
	switch {
	case secs < 60:
		return fmt.Sprintf("%d s", secs)
	case secs <= 3600:
		return fmt.Sprintf("%d min", (secs+59)/60)
	}
	return fmt.Sprintf("%d h", (secs+3599)/3600)
}

// loginForm shows the sign-in page with an error and a fresh form.
func (s *Server) loginForm(w http.ResponseWriter, r *http.Request, status int, msg string) {
	s.render(w, r, "login", status, page{Title: "Sign in", Error: msg, Data: s.preToken(w, r)})
}

// signInOffPage says that sign-in is off while admin.json does not load,
// and what to do, with no form.
func (s *Server) signInOffPage(w http.ResponseWriter, r *http.Request, status int) {
	s.render(w, r, "login", status, page{Title: "Sign in", Error: signInOff, SignInOff: true})
}

// signInRefused shows a sign-in or setup form guard refused where GET
// /login and GET /setup lead: the setup page while setup is open (there is
// no password to sign in with yet), the page that says sign-in is off while
// admin.json does not load (no form: none could work), else the sign-in
// page. A page with a form shows why and has a fresh one. A closed setup
// never shows its code field.
func (s *Server) signInRefused(w http.ResponseWriter, r *http.Request, status int, msg string) {
	switch _, st := s.currentAdmin(); st {
	case adminNone:
		s.setupForm(w, r, status, msg)
	case adminBroken:
		s.signInOffPage(w, r, status)
	default:
		s.loginForm(w, r, status, msg)
	}
}

// loginPost is behind guard, which checked the origin, the transport and
// the form token (requireFormToken).
func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	addr := s.clientAddr(r)
	fail := func(status int, msg string) { s.loginForm(w, r, status, msg) }
	switch _, st := s.currentAdmin(); st {
	case adminNone:
		// No password yet, so nothing to try or count: to setup, as GET
		// /login does.
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	case adminBroken:
		s.signInOffPage(w, r, http.StatusServiceUnavailable)
		return
	}
	// Begin counts the attempt before the slow check, so parallel guesses
	// cannot all pass the limit; success takes it back.
	if ok, wait := s.throttle.Begin(addr); !ok {
		fail(http.StatusTooManyRequests, signInLimited(w, wait))
		return
	}
	h, has := s.currentHash()
	if !has || !h.Verify(r.PostFormValue("password")) {
		s.deps.Logf("warn", "failed sign-in from %s", addr)
		fail(http.StatusUnauthorized, "That password is not right.")
		return
	}
	if s.afterVerify != nil {
		s.afterVerify()
	}
	// The session is created under the lock, and only if the password just
	// checked is still the current one, in admin.json too: a password change
	// that finished during the check has already signed everyone out, and a
	// session made after that with the old password must not survive it.
	s.mu.Lock()
	if s.reloadHashLocked() != adminSet || !s.hash.Equal(h) {
		s.mu.Unlock()
		s.deps.Logf("warn", "sign-in from %s used a password that was changed during the check", addr)
		fail(http.StatusUnauthorized, "That password is not right.")
		return
	}
	for _, name := range []string{s.cookieName(r), s.oldCookieName(r)} {
		if old, err := r.Cookie(name); err == nil {
			s.sessions.Delete(old.Value) // no session fixation
		}
	}
	tok, _ := s.sessions.Create()
	s.mu.Unlock()
	s.throttle.Succeed(addr)
	s.setSessionCookie(w, r, tok, int(s.sessions.Absolute.Seconds()))
	if _, err := r.Cookie(s.oldCookieName(r)); err == nil {
		s.clearOldCookie(w, r)
	}
	s.deps.Logf("info", "signed in from %s", addr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logoutPost(w http.ResponseWriter, r *http.Request, v viewer) {
	s.sessions.Delete(v.cookie())
	dropSetCookies(w, s.cookieName(r), s.oldCookieName(r))
	s.setSessionCookie(w, r, "", -1)
	s.clearOldCookie(w, r)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	if _, st := s.currentAdmin(); st != adminNone {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	p := page{Title: "Set up", Data: s.preToken(w, r)}
	if !s.sessionsAllowed(r) {
		p.Error = s.httpsNeededFor(r)
	}
	s.render(w, r, "setup", http.StatusOK, p)
}

// setupForm shows the setup page with an error and a fresh form.
func (s *Server) setupForm(w http.ResponseWriter, r *http.Request, status int, msg string) {
	s.render(w, r, "setup", status, page{Title: "Set up", Error: msg, Data: s.preToken(w, r)})
}

// setupPost is behind guard, which checked the origin, the transport and
// the form token (requireFormToken).
func (s *Server) setupPost(w http.ResponseWriter, r *http.Request) {
	addr := s.clientAddr(r)
	fail := func(status int, msg string) { s.setupForm(w, r, status, msg) }
	// Setup over is not an attempt: to sign-in, as GET /setup does. It is
	// checked again under the lock below.
	if _, st := s.currentAdmin(); st != adminNone {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if ok, wait := s.throttle.Begin(addr); !ok {
		fail(http.StatusTooManyRequests, signInLimited(w, wait))
		return
	}
	pw, confirm := r.PostFormValue("password"), r.PostFormValue("confirm")
	closed := func() {
		s.throttle.Refund(addr)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Read the file again under the lock: `queue-goblin passwd` may have set a
	// password since this server started, and a password file in any form,
	// loadable or not, ends setup. Without a setup code there is nothing to
	// match, so an empty code can never pass for one. A code past its
	// SetupCodeLifetime is a wrong one, even before the sweep replaces it.
	if s.reloadHashLocked() != adminNone || s.setupToken == "" {
		closed()
		return
	}
	if !auth.Equal(strings.TrimSpace(r.PostFormValue("code")), s.setupToken) || s.setupExpiredLocked() {
		s.deps.Logf("warn", "wrong setup code from %s", addr)
		fail(http.StatusUnauthorized, "That setup code is not right. Use the newest one in Queue Goblin's log (a new one comes every hour), or run queue-goblin setup-code on the server.")
		return
	}
	// The code was right: what follows is not a guess, so it does not count.
	if pw != confirm {
		s.throttle.Refund(addr)
		fail(http.StatusBadRequest, "The two passwords do not match.")
		return
	}
	h, err := auth.NewHash(pw)
	if err != nil {
		s.throttle.Refund(addr)
		fail(http.StatusBadRequest, "Choose a password of at least 12 characters. A few random words work well.")
		return
	}
	if s.afterVerify != nil {
		s.afterVerify()
	}
	// Setup only ever creates admin.json: one written meanwhile, by
	// `queue-goblin passwd` or anything else, stands, and setup is over.
	switch err := auth.CreateHash(s.cfg.DataDir, h); {
	case errors.Is(err, auth.ErrHashExists):
		s.closeSetupLocked()
		s.reloadHashLocked()
		s.deps.Logf("info", "setup from %s ended without a change: an admin password file appeared meanwhile (queue-goblin passwd)", addr)
		closed()
		return
	case err != nil:
		s.throttle.Refund(addr)
		s.deps.Logf("error", "saving the admin password failed: %v", err)
		fail(http.StatusInternalServerError, "Queue Goblin could not save the password. Check that its data directory is writable.")
		return
	}
	// hashFile stays unset, so the next look reads the file again and
	// notices if `queue-goblin passwd` replaced it right after.
	s.hash, s.hasHash, s.hashFile = h, true, nil
	s.closeSetupLocked()
	s.throttle.Succeed(addr)
	tok, _ := s.sessions.Create()
	s.setSessionCookie(w, r, tok, int(s.sessions.Absolute.Seconds()))
	s.deps.Logf("info", "admin password set from %s", addr)
	if s.needsSetup() {
		http.Redirect(w, r, "/settings", http.StatusSeeOther) // next: connect the apps
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) traceServices() int {
	if s.deps.TraceCount != nil {
		return s.deps.TraceCount()
	}
	return s.deps.TraceServices
}

// needsSetup reports whether no app is set up yet, so the pages lead to
// Settings.
func (s *Server) needsSetup() bool {
	return s.deps.Settings != nil && !s.deps.Settings.State().anyApp()
}

func (s *Server) passwordPost(w http.ResponseWriter, r *http.Request, v viewer) {
	p := page{Title: "Account", Nav: "account", CSRF: v.sess.CSRF}
	if s.cfg.Lockdown {
		p.Error = refusedLockdown
		s.render(w, r, "account", http.StatusForbidden, p)
		return
	}
	addr := s.clientAddr(r)
	// The current password counts with every other password form of this
	// session (S25), then against the sign-in limit; when it is right, the
	// limit and the session's count are cleared there.
	fail := func(status int, msg string) {
		p.Error = msg
		s.render(w, r, "account", status, p)
	}
	ans, wait, h := s.checkPassword(r, v, r.PostFormValue("current"), passwordChange)
	if !s.pwAnswered(w, r, ans, wait, passwordChange, "The current password is not right.", fail) {
		return
	}
	if s.afterVerify != nil {
		s.afterVerify()
	}
	// The current password was right: what follows is not a guess.
	if r.PostFormValue("new") != r.PostFormValue("confirm") {
		p.Error = "The two new passwords do not match."
		s.render(w, r, "account", http.StatusBadRequest, p)
		return
	}
	nh, err := auth.NewHash(r.PostFormValue("new"))
	if err != nil {
		p.Error = "Choose a password of at least 12 characters."
		s.render(w, r, "account", http.StatusBadRequest, p)
		return
	}
	saveFailed := func(err error) {
		s.deps.Logf("error", "saving the admin password failed: %v", err)
		p.Error = "Queue Goblin could not save the password. Check that its data directory is writable."
		s.render(w, r, "account", http.StatusInternalServerError, p)
	}
	// The new file is written and flushed first, the slow part (an fsync,
	// milliseconds), so only the check and a rename are left for the lock.
	next, err := auth.PrepareHash(s.cfg.DataDir, nh)
	if err != nil {
		saveFailed(err)
		return
	}
	defer next.Discard()
	// Saving, switching the hash, signing everyone out and signing this
	// browser in happen as one step under the lock, so no sign-in checked
	// against the old password can create a session after the wipe. The
	// password just checked must still be the one in admin.json as it is on
	// disk now (read again, not taken from the last look): a password set
	// with `queue-goblin passwd` during the checks above wins (409). Only the time
	// between that read and the rename remains (a stat, a read of the small
	// file and the rename: well under a millisecond as a rule), as a rename
	// cannot refuse a file that changed.
	s.mu.Lock()
	s.hashFile = nil
	if st := s.reloadHashLocked(); st != adminSet || !s.hash.Equal(h) {
		s.mu.Unlock()
		status := http.StatusConflict
		p.Error = "The password was changed somewhere else in the meantime. Sign in again with the new one."
		if st == adminBroken {
			p.Error, status = signInOff, http.StatusServiceUnavailable
		}
		s.render(w, r, "account", status, p)
		return
	}
	if err := next.Replace(); err != nil {
		s.mu.Unlock()
		saveFailed(err)
		return
	}
	s.hash = nh
	s.sessions.DeleteAll() // every other browser must sign in again
	tok, _ := s.sessions.Create()
	s.mu.Unlock()
	s.setSessionCookie(w, r, tok, int(s.sessions.Absolute.Seconds()))
	s.deps.Logf("info", "admin password changed from %s", addr)
	http.Redirect(w, r, "/account?changed=1", http.StatusSeeOther)
}

// passwordChange is the password change's password check (S25): its log
// line reads "a password change from 192.0.2.10 had the wrong password".
var passwordChange = pwForm{what: "a password change"}

// --- pages -----------------------------------------------------------------

func (s *Server) overview(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "overview", http.StatusOK, page{Title: "Overview", Nav: "overview", CSRF: v.sess.CSRF})
}

func (s *Server) linksPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "links", http.StatusOK, page{Title: "Links", Nav: "links", CSRF: v.sess.CSRF})
}

func (s *Server) indexersPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "indexers", http.StatusOK, page{Title: "Indexers", Nav: "indexers", CSRF: v.sess.CSRF})
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "library", http.StatusOK, page{Title: "Library", Nav: "library", CSRF: v.sess.CSRF})
}

func (s *Server) appsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "apps", http.StatusOK, page{Title: "Apps", Nav: "apps", CSRF: v.sess.CSRF})
}

func (s *Server) configPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "config", http.StatusOK, page{Title: "Config", Nav: "config", CSRF: v.sess.CSRF})
}

func (s *Server) downloadsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "downloads", http.StatusOK, page{Title: "Downloads", Nav: "downloads", CSRF: v.sess.CSRF, Data: downloadsQueryOf(r)})
}

func (s *Server) requestsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "requests", http.StatusOK, page{Title: "Requests", Nav: "requests", CSRF: v.sess.CSRF})
}

// historyPage is one page of History (history.go): a filter and a cursor
// from the query, each one Queue Goblin makes or refused with 400 (never echoed),
// over every event the journal keeps, so a page's cells are the same
// whichever page they are reached from.
func (s *Server) historyPage(w http.ResponseWriter, r *http.Request, v viewer) {
	p := page{Title: "History", Nav: "history", CSRF: v.sess.CSRF}
	status := http.StatusOK
	q, ok := parseHistoryQuery(r.URL.Query())
	if !ok {
		p.Error, status = historyRefused, http.StatusBadRequest
	}
	var events []journal.Event
	if s.deps.Journal != nil {
		events = s.deps.Journal.Recent(journal.MaxKept)
	}
	p.Data = historyPageOf(events, q, s.deps.Now())
	s.render(w, r, "history", status, p)
}

// apiJournal serves the recent changes as JSON, newest first. It needs a
// session or the read token with ScopeJournal (routes_core.go: Reader). The
// read token never sees the events of kind action (S19, Q15): the fix-it
// actions and the security events of the password forms are the admin's
// activity; a session and History show them.
func (s *Server) apiJournal(w http.ResponseWriter, r *http.Request) {
	events := []journal.Event{}
	if s.deps.Journal != nil {
		events = s.deps.Journal.Recent(200)
	}
	if _, signedIn := s.currentSession(r); !signedIn {
		events = slices.DeleteFunc(events, actionEvent)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Events []journal.Event `json:"events"`
	}{events})
}

func (s *Server) stuckPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.render(w, r, "stuck", http.StatusOK, page{Title: "Stuck", Nav: "stuck", CSRF: v.sess.CSRF})
}

func (s *Server) accountPage(w http.ResponseWriter, r *http.Request, v viewer) {
	p := page{Title: "Account", Nav: "account", CSRF: v.sess.CSRF}
	if r.URL.Query().Get("changed") == "1" {
		p.Flash = "Password changed. Other browsers have been signed out."
	}
	s.render(w, r, "account", http.StatusOK, p)
}

type traceView struct {
	Query   string
	Ran     bool
	Outcome trace.Outcome
	Failed  bool // nothing found because no service could be searched
}

func (s *Server) tracePage(w http.ResponseWriter, r *http.Request, v viewer) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	p := page{Title: "Trace", Nav: "trace", CSRF: v.sess.CSRF}
	tv := traceView{Query: q}
	status := http.StatusOK
	if q != "" && s.deps.Trace != nil {
		if utf8.RuneCountInString(q) > 200 {
			p.Error, status = "That title is too long.", http.StatusBadRequest
		} else {
			select {
			case s.traceSem <- struct{}{}:
				ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
				tv.Outcome = s.deps.Trace(ctx, q)
				cancel()
				<-s.traceSem
				tv.Ran = true
				// With no match, every error is a failed search (the other
				// reads only happen for a match), as in the command line.
				tv.Failed = len(tv.Outcome.Reports) == 0 && len(tv.Outcome.Errors) > 0 && len(tv.Outcome.Errors) >= s.traceServices()
			default:
				p.Error, status = busy, http.StatusTooManyRequests
				w.Header().Set("Retry-After", "5")
			}
		}
	}
	p.Data = tv
	s.render(w, r, "trace", status, p)
}

const busy = "Another check is running. Try again in a moment."

type profilesView struct {
	Req      profile.Request
	SizeText string
	Ran      bool
	Outcome  profile.Outcome
	Options  []profileOption
}

// profileOption is one profile name for the picker; several applications
// can have a profile with the same name ("Any").
type profileOption struct {
	Name     string
	Services string
}

func profileOptions(ps []profile.ProfileName) []profileOption {
	var out []profileOption
	at := map[string]int{}
	for _, p := range ps {
		key := strings.ToLower(p.Name)
		if i, ok := at[key]; ok {
			out[i].Services += ", " + title(p.Service)
			continue
		}
		at[key] = len(out)
		out = append(out, profileOption{Name: p.Name, Services: title(p.Service)})
	}
	return out
}

// profilesPage shows the form on a plain visit, which asks the apps
// nothing and is never refused (perf fix 7). A check someone asks for (the
// form sent, with a release name for the dry run or empty for the profile
// check alone) calls the applications live (a parse and a few small reads,
// nothing that searches or downloads), one check at a time across Trace
// and Profiles.
func (s *Server) profilesPage(w http.ResponseWriter, r *http.Request, v viewer) {
	q := r.URL.Query()
	asked := q.Has("release") || q.Has("app") || q.Has("profile") || q.Has("size") || q.Has("protocol")
	req := profile.Request{Release: strings.TrimSpace(q.Get("release")), App: q.Get("app"), Profile: strings.TrimSpace(q.Get("profile")),
		Protocol: q.Get("protocol")}
	sizeText := strings.TrimSpace(q.Get("size"))
	size, sizeErr := profile.ParseSize(sizeText)
	req.Size = size
	p := page{Title: "Profiles", Nav: "profiles", CSRF: v.sess.CSRF}
	pv := profilesView{Req: req, SizeText: sizeText}
	status := http.StatusOK
	switch {
	case s.deps.Profiles == nil:
	case len(sizeText) > 32 || sizeErr != nil:
		p.Error, status = "That size is not readable. Write it like 4.2 GB, 4.2 GiB or 700 MB.", http.StatusBadRequest
	case req.Protocol != "" && req.Protocol != profile.Usenet && req.Protocol != profile.Torrent:
		p.Error, status = "Choose usenet, torrent, or either.", http.StatusBadRequest
	case utf8.RuneCountInString(req.Release) > arr.MaxReleaseName:
		p.Error, status = "That release name is too long (300 characters at most).", http.StatusBadRequest
	case req.Release != "" && arr.CheckRelease(req.Release) != nil:
		// The same check the dry run makes, here, so a rejected name is
		// never echoed back (control characters, line breaks).
		p.Error, status = "That release name has characters a release name cannot have. Paste it again as one line.", http.StatusBadRequest
	case utf8.RuneCountInString(req.Profile) > 100:
		p.Error, status = "That profile name is too long.", http.StatusBadRequest
	case req.App != "" && req.App != "sonarr" && req.App != "radarr":
		p.Error, status = "Choose Sonarr, Radarr, or both.", http.StatusBadRequest
	case !asked: // a plain visit: the form only
	default:
		select {
		case s.traceSem <- struct{}{}:
			ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
			pv.Outcome = s.deps.Profiles(ctx, req)
			cancel()
			<-s.traceSem
			pv.Ran = true
			pv.Options = profileOptions(pv.Outcome.Profiles)
		default:
			p.Error, status = busy, http.StatusTooManyRequests
			w.Header().Set("Retry-After", "5")
		}
	}
	if !pv.Ran {
		pv.Req, pv.SizeText = profile.Request{}, "" // never echo a rejected input back
	}
	p.Data = pv
	s.render(w, r, "profiles", status, p)
}

func (s *Server) refreshPost(w http.ResponseWriter, r *http.Request, v viewer) {
	ran := true
	if s.deps.Refresher != nil {
		// Not cancelled when the browser leaves or a proxy gives up: a look
		// cut short would fail every service it had not reached yet. The
		// limit stays well under the server's write timeout (90 s) and a
		// proxy's usual 60 s, so the answer still reaches the browser.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refreshLimit)
		ran = s.deps.Refresher.Refresh(setup.Recheck(hosts.Recheck(ctx)))
		cancel()
	}
	// Redirect only to one of these constants, never to a URL taken from
	// the request.
	dest := "/"
	asked := r.PostFormValue("back")
	for _, page := range []string{"/links", "/stuck", "/indexers", "/library", "/downloads", "/history", "/requests", "/config", "/apps", "/settings"} {
		if asked == page {
			dest = page
		}
	}
	// The outcome reaches the page as this session's one-shot flash (S10,
	// spec 3.4), never as a query a link could forge.
	if ran {
		s.flashes.add(v.key(), action.BannerOK, checkedAgain)
	} else {
		s.flashes.add(v.key(), action.BannerOK, checkSkipped) // nothing is wrong: the calm banner, as before
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// The outcomes of "Check now" (refreshPost).
const (
	checkedAgain = "Checked again just now."
	checkSkipped = "A check was already running or just ran. This page shows the latest."
)

// refreshLimit bounds a "Check now".
const refreshLimit = 50 * time.Second

// nginxHeaders are the lines nginx needs in front of Queue Goblin. Host is
// $http_host, the Host the browser sent, port included: $host drops the
// port, and behind a proxy on a port other than 443 every form then fails
// the same-origin check.
const nginxHeaders = "proxy_set_header Host $http_host; proxy_set_header X-Forwarded-Proto $scheme; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;"

// formRefused says why a sign-in or setup form was refused. It is short,
// as every such refusal from another origin shows it; the log line
// (foreignOriginSeen) and docs/install.md give all of nginxHeaders.
func formRefused(r *http.Request, sameOrigin bool) string {
	if !sameOrigin {
		return "The form came from another address than this page. Behind a proxy? List it in QUEUE_GOBLIN_TRUSTED_PROXIES and have it pass Host with the browser's port (nginx: proxy_set_header Host $http_host;), X-Forwarded-Proto and X-Forwarded-For."
	}
	return formExpired
}

// journalKindAction is the journal's kind for fix-it actions and their two
// security events (S19). journal.Record writes it.
const journalKindAction = "action"

// actionEvent reports an event the read token never sees: kind action, or
// a key of the actions' families, whatever its kind.
func actionEvent(e journal.Event) bool {
	return e.Kind == journalKindAction || strings.HasPrefix(e.Key, "action:") ||
		e.Key == keyActionRefused || e.Key == keySessionEnded
}

// ErrNoData is returned by helpers when the first snapshot is missing.
var ErrNoData = errors.New("no snapshot yet")
