package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/datafmt"
	"github.com/UnixDaemon12/queue-goblin/internal/dl"
	"github.com/UnixDaemon12/queue-goblin/internal/forecast"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/indexers"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/notify"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

var levels = map[string]int{"off": 0, "error": 1, "warn": 2, "info": 3, "debug": 4, "trace": 5}

// logLevel reads QUEUE_GOBLIN_LOG_LEVEL: off, error, warn, info (the default,
// when empty), debug or trace.
func logLevel(level string) (int, error) {
	if strings.TrimSpace(level) == "" {
		return levels["info"], nil
	}
	max, ok := levels[strings.ToLower(strings.TrimSpace(level))]
	if !ok {
		return 0, errors.New("QUEUE_GOBLIN_LOG_LEVEL must be off, error, warn, info, debug or trace")
	}
	return max, nil
}

// newLogger prints lines at level and above; see logLevel. Trace adds one
// line per request answered and per call made (internal/calllog), never
// with a query string, header, cookie, key or body. Every line, at every
// level, goes through redact.Text first, as a second line of defence: a
// secret in a shape redact knows (a key=value, a URL query, a bearer
// token, a long hex string) that reaches the log by mistake is masked,
// from net/http's own lines (serverLog), Go's standard logger (stdLogTo)
// or an error text. It is best effort, not a licence to log secrets: call
// sites never log one on purpose, and their words avoid "key: value"
// shapes, which read as a secret. GODEBUG=http2debug, whose dumps
// redaction cannot make safe, is refused (see run). The one-time setup
// code is printed apart from this logger (printSetupCode).
func newLogger(w io.Writer, level string) (func(level, format string, args ...any), error) {
	max, err := logLevel(level)
	if err != nil {
		return nil, err
	}
	l := log.New(w, "", log.LstdFlags)
	return func(lv, format string, args ...any) {
		if n, ok := levels[lv]; ok && n <= max && n > 0 {
			l.Printf("%-5s %s", lv, redact.Text(fmt.Sprintf(format, args...)))
		}
	}, nil
}

// syncWriter serialises writes to one writer from several goroutines.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// stdLogTo sends Go's standard logger to logf, at error as serverLog does,
// and returns what puts it back. Queue Goblin itself never uses that logger, but
// net/http does for a few lines (the start of a response an app sent on an
// idle connection, a cookie it drops), so they get serve's level, writer
// and redaction.
func stdLogTo(logf func(level, format string, args ...any)) (restore func()) {
	w, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(serverLog(logf))
	log.SetFlags(0)
	log.SetPrefix("")
	return func() {
		log.SetOutput(w)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	}
}

// envBool reads an on/off setting. Unset is off; anything but 1, true, yes,
// on, 0, false, no or off is refused, so a typo never quietly means off.
func envBool(getenv func(string) string, name string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(getenv(name))) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be 1, true, yes or on, or 0, false, no or off", name)
}

// metricLabels reads QUEUE_GOBLIN_METRICS_LABELS: minimal (the default, when
// unset) or full. Anything else is refused, so a typo never quietly picks
// one. Minimal labels need the per-install key in the data directory, made
// the first time; a key file Queue Goblin cannot use stops it from starting.
func metricLabels(getenv func(string) string, dir string) (server.MetricLabels, error) {
	switch strings.ToLower(strings.TrimSpace(getenv("QUEUE_GOBLIN_METRICS_LABELS"))) {
	case "", "minimal":
		key, _, err := server.LoadLabelKey(dir)
		if err != nil {
			return server.MetricLabels{}, err
		}
		return server.MetricLabels{Key: key}, nil
	case "full":
		return server.MetricLabels{Full: true}, nil
	}
	return server.MetricLabels{}, errors.New("QUEUE_GOBLIN_METRICS_LABELS must be minimal or full")
}

// dataDir is dataDirFor, with its notice as a warning (serve's log while
// serving, else stderr).
func dataDir(getenv func(string) string) (string, error) {
	dir, notice, err := dataDirFor(getenv)
	if notice != "" {
		warnf("%s", notice)
	}
	return dir, err
}

// Blocks parseProxies checks entries against.
var (
	mappedBlock  = netip.MustParsePrefix("::ffff:0:0/96") // IPv4-mapped
	compatBlock  = netip.MustParsePrefix("::/96")         // IPv4-compatible (deprecated), plus :: and ::1
	linkLocal    = netip.MustParsePrefix("fe80::/10")
	ipv6Loopback = netip.IPv6Loopback()
)

// parseProxies reads QUEUE_GOBLIN_TRUSTED_PROXIES. A range that covers every
// address is refused; a wide one (shorter than /16 for IPv4, /48 for IPv6)
// comes back as a warning, because anything in it can set X-Forwarded-For.
// Peers are compared as IPv4 when they are IPv4-mapped, so an IPv4-mapped
// entry (::ffff:192.0.2.10, ::ffff:192.0.2.0/120) is turned into the IPv4
// address or range it names. An entry that could never name a proxy is
// refused rather than kept as one that trusts nothing: an IPv6 range that
// takes in the whole mapped block (::/80), a link-local address (the same
// one can be another host on each link), an address with an interface zone,
// an IPv4-compatible address (::192.0.2.10), and the unspecified address.
// Every refusal quotes the entry as typed.
func parseProxies(raw string) ([]netip.Prefix, []string, error) {
	var out []netip.Prefix
	var warnings []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		bad := func(format string, args ...any) error {
			return fmt.Errorf("QUEUE_GOBLIN_TRUSTED_PROXIES: %q "+format, append([]any{entry}, args...)...)
		}
		var p netip.Prefix
		zone := ""
		if strings.Contains(entry, "/") {
			var err error
			if p, err = netip.ParsePrefix(entry); err != nil {
				return nil, nil, bad("is not an address or CIDR")
			}
		} else {
			a, err := netip.ParseAddr(entry)
			if err != nil {
				return nil, nil, bad("is not an address or CIDR")
			}
			zone, a = a.Zone(), a.WithZone("")
			p = netip.PrefixFrom(a, a.BitLen())
		}
		p = p.Masked()
		if p.Addr().Is4In6() { // masked, so /96 or longer
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		switch {
		case p.Bits() <= 0:
			return nil, nil, bad("trusts every address (%s); name your reverse proxy instead", p)
		case p.IsSingleIP() && p.Addr().IsUnspecified():
			return nil, nil, bad("is the unspecified address, which no peer has; name your reverse proxy instead")
		case p.Bits() >= linkLocal.Bits() && linkLocal.Contains(p.Addr()):
			return nil, nil, bad("is a link-local address: the same address can be a different host on each network link, so it cannot name one proxy. List the proxy's IPv4 or routable IPv6 address")
		case zone != "":
			return nil, nil, bad("names a network interface (%%%s); list the proxy's address without it", zone)
		case p.Bits() >= 96 && compatBlock.Contains(p.Addr()) && !p.Contains(ipv6Loopback):
			b := p.Addr().As16()
			v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), p.Bits()-96)
			return nil, nil, bad("is an IPv4-compatible IPv6 address, a form no peer connects with; write the IPv4 proxy as IPv4 (%s)", v4)
		case p.Addr().Is6() && p.Overlaps(mappedBlock):
			return nil, nil, bad("takes in the whole IPv4-mapped block ::ffff:0:0/96. Queue Goblin compares IPv4-mapped peers as IPv4, so that part would never match. Name your reverse proxy, and write an IPv4 proxy as IPv4 (192.0.2.10 or 192.0.2.0/24)")
		}
		min := 48
		if p.Addr().Is4() {
			min = 16
		}
		if p.Bits() < min {
			warnings = append(warnings, fmt.Sprintf("QUEUE_GOBLIN_TRUSTED_PROXIES: %s is a wide range, and every address in it can set X-Forwarded-For. Name your reverse proxy if you can.", p))
		}
		out = append(out, p)
	}
	return out, warnings, nil
}

// serverLog is the HTTP server's own log. Panics and accept errors go to
// the log; failed TLS handshakes (scanners, old clients) are left out.
type serverLog func(level, format string, args ...any)

func (l serverLog) Write(p []byte) (int, error) {
	if msg := strings.TrimRight(string(p), "\n"); !strings.Contains(msg, "TLS handshake error") {
		l("error", "%s", msg)
	}
	return len(p), nil
}

// certReloader serves the TLS certificate and reads the files again when
// either one changes, so a renewed certificate is used without a restart.
// A pair that does not load keeps the previous certificate in use. The
// pair, private key included, sits behind an atomic pointer, which fmt
// prints as an address even where it prints the fields; the reloader
// prints only its name (String, GoString, Format, LogValue).
type certReloader struct {
	certFile, keyFile string
	logf              func(level, format string, args ...any)
	mu                sync.Mutex
	cert              atomic.Pointer[tls.Certificate] // written under mu
	certMod, keyMod   time.Time
	bad               [2]time.Time // the pair that last failed, logged once
}

// String gives "certReloader".
func (c *certReloader) String() string { return "certReloader" }

// GoString gives the same as String.
func (c *certReloader) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c *certReloader) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c *certReloader) LogValue() slog.Value { return slog.StringValue(c.String()) }

func newCertReloader(certFile, keyFile string, logf func(level, format string, args ...any)) (*certReloader, error) {
	c := &certReloader{certFile: certFile, keyFile: keyFile, logf: logf}
	if _, err := c.get(nil); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.cert.Load()
	cs, cerr := os.Stat(c.certFile)
	ks, kerr := os.Stat(c.keyFile)
	if cerr != nil || kerr != nil {
		if cur == nil {
			return nil, errors.New("cannot read QUEUE_GOBLIN_TLS_CERT_FILE or QUEUE_GOBLIN_TLS_KEY_FILE")
		}
		return cur, nil
	}
	cm, km := cs.ModTime(), ks.ModTime()
	if cur != nil && cm.Equal(c.certMod) && km.Equal(c.keyMod) {
		return cur, nil
	}
	cert, err := loadKeyPair(c.certFile, c.keyFile)
	if err != nil {
		if cur == nil {
			// In brackets: redaction takes the word after "key:" for a secret.
			return nil, errors.New("cannot load the TLS certificate and key (" + err.Error() + ")")
		}
		if c.bad != [2]time.Time{cm, km} {
			c.bad = [2]time.Time{cm, km}
			c.logf("warn", "the TLS certificate files changed but do not load (%v); still using the previous certificate", err)
		}
		return cur, nil
	}
	if cur != nil {
		c.logf("info", "TLS certificate files changed; using the new certificate")
	}
	c.cert.Store(&cert)
	c.certMod, c.keyMod = cm, km
	return &cert, nil
}

func runServe(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return runServeNotice(args, getenv, stdout, stderr, "")
}

// runServeNotice is runServe that logs notice (renameNotice) once, at
// warn, when it is not "".
func runServeNotice(args []string, getenv func(string) string, stdout, stderr io.Writer, notice string) int {
	// Several loggers share stderr (the level logger, the setup-code line,
	// net/http's lines), each with its own lock: serialise them onto it.
	stderr = &syncWriter{w: stderr}
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin serve   (configured with QUEUE_GOBLIN_* environment variables; see README)")
		return 2
	}
	fail := func(err error) int {
		printError(stderr, err)
		return 1
	}
	logf, err := newLogger(stderr, getenv("QUEUE_GOBLIN_LOG_LEVEL"))
	if err != nil {
		return fail(err)
	}
	// Warnings from reading key files (warnf), and Go's standard logger,
	// are log lines while serving.
	serveLog.Store(&logf)
	defer serveLog.CompareAndSwap(&logf, nil)
	if notice != "" {
		logf("warn", "%s", notice)
	}
	defer stdLogTo(logf)()
	// Trace: one line per call to an app, and (below) per request answered.
	var tracef calllog.Logf
	if lv, _ := logLevel(getenv("QUEUE_GOBLIN_LOG_LEVEL")); lv >= levels["trace"] {
		tracef = func(format string, args ...any) { logf("trace", format, args...) }
		calllog.Enable(tracef)
		defer calllog.Enable(nil)
	}
	allowHTTP, err := envBool(getenv, "QUEUE_GOBLIN_ALLOW_HTTP")
	if err != nil {
		return fail(err)
	}
	lockdown, err := envBool(getenv, "QUEUE_GOBLIN_UI_LOCKDOWN")
	if err != nil {
		return fail(err)
	}
	// A3 actions-wiring: begin
	// QUEUE_GOBLIN_ACTIONS and QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET, from the process
	// environment only (vault refuses both names): a typo stops the start,
	// never quietly off or on (S1). Only verbs this Queue Goblin has can be on.
	fixit, err := parseActionSwitch(getenv, lockdown, builtVerbs())
	if err != nil {
		return fail(err)
	}
	// A3 actions-wiring: end
	dir, err := dataDir(getenv)
	if err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(errors.New("cannot create the data directory " + dir))
	}
	if err := datafmt.Check(dir); err != nil { // refuse data a newer release wrote
		return fail(err)
	}
	// F4: temporary files a kill left in the data directory (staletemp.go).
	removeStaleTemps(dir, logf)
	labels, err := metricLabels(getenv, dir)
	if err != nil {
		return fail(err)
	}
	readToken, readTokenFile, warn, err := secretFile(getenv, "QUEUE_GOBLIN_READ_TOKEN")
	if warn != nil {
		warn()
	}
	if err != nil {
		return fail(err)
	}
	if readToken != "" {
		if err := checkReadToken(readToken); err != nil {
			return fail(err)
		}
	}
	// From the environment only, never from settings saved in the web UI
	// (vault.Allowed refuses the name).
	readScope, err := server.ParseScope(getenv("QUEUE_GOBLIN_READ_TOKEN_SCOPE"))
	if err != nil {
		return fail(err)
	}
	proxies, proxyWarnings, err := parseProxies(getenv("QUEUE_GOBLIN_TRUSTED_PROXIES"))
	if err != nil {
		return fail(err)
	}
	refresh, err := refreshEvery(getenv)
	if err != nil {
		return fail(err)
	}
	listen := getenv("QUEUE_GOBLIN_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:8484"
	}
	certFile, keyFile := getenv("QUEUE_GOBLIN_TLS_CERT_FILE"), getenv("QUEUE_GOBLIN_TLS_KEY_FILE")
	if (certFile == "") != (keyFile == "") {
		return fail(errors.New("set both QUEUE_GOBLIN_TLS_CERT_FILE and QUEUE_GOBLIN_TLS_KEY_FILE, or neither"))
	}
	var certs *certReloader
	if certFile != "" {
		if certs, err = newCertReloader(certFile, keyFile, logf); err != nil {
			return fail(err)
		}
	}

	// The apps come from the environment and from what was saved in the
	// web UI (sealed with the master key); the environment wins, per app.
	store, problem, master := openVaultKey(getenv, dir, logf)
	// One secret never serves two roles (see keyRoles): the read token is
	// never the master key, and no app's secret is either of them. One in
	// the environment stops the start as itself, before the saved settings
	// are tried; every build below checks what it reads too.
	roles := keyRoles{key: master, token: hideText(readToken), tokenName: tokenSetting(getenv), tokenFile: readTokenFile}
	if err := roles.checkToken(); err != nil {
		return fail(err)
	}
	if err := newSecretReads(getenv, roles).preload(); err != nil {
		return fail(err)
	}
	// A3 actions-wiring: the writers of the verbs that are on, never under
	// lockdown (S4), from the same settings as the readers (S21).
	build := serveBuild(fixit, logf, roles)
	settings := &settingsBackend{getenv: getenv, envNames: renameNames(environNames(os.Environ())), store: store, problem: problem, roles: roles}
	svc, err := build(settings.effective())
	if err != nil && store != nil && len(store.Names()) > 0 {
		logf("error", "the settings saved in the web UI do not work (%v); starting without them", err)
		svc, err = build(getenv)
	}
	if err != nil {
		return fail(err)
	}
	if svc.apps == 0 {
		logf("info", "no apps set up yet: open the web UI and add them under Settings")
	}
	var cur atomic.Pointer[services]
	cur.Store(svc)
	confirm := 2
	if v := getenv("QUEUE_GOBLIN_JOURNAL_CONFIRM"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10 {
			return fail(errors.New("QUEUE_GOBLIN_JOURNAL_CONFIRM must be 1 to 10 (checks in a row before a change counts)"))
		}
		confirm = n
	}
	jr, err := journal.Open(dir, confirm, logf)
	if err != nil {
		return fail(err)
	}
	samples := forecast.Open(dir, logf)
	// Background work (the refresher, alerts being sent) goes through spawn,
	// so shutdown can wait for it, briefly; once closing, nothing new starts.
	var (
		bgMu    sync.Mutex
		bg      sync.WaitGroup
		closing bool
	)
	spawn := func(f func()) {
		bgMu.Lock()
		defer bgMu.Unlock()
		if closing {
			return
		}
		bg.Add(1)
		go func() {
			defer bg.Done()
			f()
		}()
	}
	var ref *server.Refresher // set below, before the first look
	var snoozes *serveSnoozes // set with ref
	take := func(ctx context.Context) server.Snapshot {
		ctx, readAttempts := arr.WithReadAttemptScope(ctx)
		now := time.Now()
		var prev []journey.Journey
		if last := ref.Latest(); last != nil && last.Requests != nil {
			prev = last.Requests.Journeys
		}
		svc := cur.Load()
		snap := svc.st.look(ctx, prev, now)
		snap.ActionGeneration = svc.life.n
		// R1 updates-backups: begin
		// Each app's update check and backups (updates.go), from what the
		// look found reachable; asked only when due.
		snap.Updates = liveUpdates.read(ctx, svc.st, &snap, now)
		// R1 updates-backups: end
		// Storage warnings clear only past a margin (see library.Settle),
		// so a disk near a line does not flap.
		if last := ref.Latest(); last != nil && snap.Library != nil {
			snap.Library.Settle(last.Library)
		}
		if ctx.Err() != nil {
			// Cut short (shutting down, or out of time): every call not made
			// yet failed for that reason alone. The refresher keeps the
			// previous snapshot, and nothing goes to the forecast, the
			// journal or the alerts.
			logf("info", "check cut short: %v", ctx.Err())
			return snap
		}
		snap.ServarrReadAttempts = readAttempts.Counts()
		snap.AppCalls = calllog.EndLook() // F12: calls and slow looks by app kind (internal/calllog/stats.go)
		if snap.Library != nil {
			snap.Forecast = map[string]forecast.Result{}
			added := false
			for _, vol := range snap.Library.Storage {
				k := server.StorageKey(vol)
				added = samples.Add(k, vol.Free, now) || added
				snap.Forecast[k] = samples.Forecast(k, vol.Free, now)
			}
			if added {
				samples.Save()
			}
		}
		snoozes.stage(snap.Observation(now), now, svc)
		logf("debug", "snapshot: %d links, worst %s, %d stuck, %s", len(snap.Links), snap.Worst, snap.Stuck.Total, time.Since(now).Round(time.Millisecond))
		return snap
	}
	// --- R3 weekly-digest (hook 3) ---
	// QUEUE_GOBLIN_DIGEST: the due check follows publication of a look.
	weekly, err := newWeeklyDigest(getenv, dir, logf, digestEvents(jr), cur.Load, time.Now)
	if err != nil {
		return fail(err)
	}
	settings.digest = weekly.note // the Settings note; "" when off (weekly nil)
	settings.digestNoDest = weekly.noDest
	// --- end R3 weekly-digest ---
	ref, snoozes = newSnoozeRefresher(take, refresh, dir, jr, confirm, spawn, logf)
	snoozes.weekly = weekly
	settings.apply = applySettings(build, &cur, logf, spawn, func(ctx context.Context) { ref.ForceRefresh(ctx) })
	// A3 actions-wiring: begin
	// The fix-it backend (nil while no verb is on; the locked stub under
	// QUEUE_GOBLIN_UI_LOCKDOWN), the limits seeded from the action log, and the
	// recorder of the password forms' security events (S19), which serve
	// every password form whatever QUEUE_GOBLIN_ACTIONS says.
	acts := startActions(actionDeps{latest: ref.Latest, hold: ref.HoldEvidence, sw: fixit, dir: dir, cur: cur.Load, jr: jr, logf: logf,
		refresh: func(ctx context.Context) bool { return ref.ForceRefresh(ctx) }})
	// A3 actions-wiring: end
	// s1-wiring: begin. Pairing (pair_serve.go): QUEUE_GOBLIN_ALLOWED_HOSTS (a bad
	// value stops the start), the provider on its sealed records when the
	// master key file is outside the data directory (otherwise pairing is
	// off, said once, and Queue Goblin runs on), lockdown, the served
	// certificate's SPKI, and the admin socket. The stop closes the socket
	// and waits for the audit records queued.
	suite, err := startSuite(getenv, dir, certs, lockdown, proxies, logf, jr)
	if err != nil {
		acts.close() // integration: the A3 block above has started
		return fail(err)
	}
	defer suite.close()
	snoozes.views = suite.observe // the homelab/1 views take each published look
	// s1-wiring: end
	srv, err := server.New(server.Config{
		DataDir: dir, ReadToken: hidden.New(readToken), ReadTokenScope: readScope, AllowHTTP: allowHTTP,
		TrustedProxies: proxies, Lockdown: lockdown, Version: version, Commit: buildCommit(), MetricLabels: labels,
		Actions: fixit.verbs, // A3 actions-wiring
	}, server.Deps{
		// A3 actions-wiring: begin
		Actions: acts.backend, ActionLimits: acts.limits, SecurityEvent: acts.securityEvent,
		// A3 actions-wiring: end
		Refresher: ref, Logf: logf, Journal: jr,
		Now: serveNow, Snoozes: snoozes.store,
		Trace: func(ctx context.Context, q string) trace.Outcome {
			return trace.Run(ctx, cur.Load().backends, q, time.Now())
		},
		TraceCount: func() int { return len(cur.Load().backends) },
		Profiles: func(ctx context.Context, req profile.Request) profile.Outcome {
			return profile.Run(ctx, cur.Load().pbackends, req)
		},
		Settings: settings,
		// Full alerts to a destination outside the LAN stay on the
		// Overview while on (D7); asked at every overview, never blocks.
		AlertsFullOutsideLAN: func() bool { return cur.Load().notifier.FullOutsideLAN() },
		Suite:                suite.p, SuiteOff: suite.off, SuiteLog: suite.log, // s1-wiring
	})
	if err != nil {
		acts.close()
		return fail(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), stopSignals(signal.Ignored(syscall.SIGHUP))...)
	defer stop()
	setCgroupMemoryLimit(logf) // memlimit.go: GOMEMLIMIT from the cgroup when unset
	spawn(func() { ref.Run(ctx) })
	// finish stops background work and waits for it, at most 25 s: the
	// check in progress ends at once (its context is cancelled) and an alert
	// being sent has 20 s. With the 10 s for open requests, a stop takes at
	// most 35 s; compose.yaml allows 40.
	finish := func() {
		stop()
		// A3 actions-wiring: the follow-ups, the summary timer and their
		// sends stop at the same time, inside the same 25 s (acts.close
		// waits at most 10 s). So do the admin socket's connections (10 s
		// each at most) and pairing's queued audit records (suite.close;
		// the deferred call after this one returns at once).
		var closers sync.WaitGroup
		closers.Add(2)
		go func() { defer closers.Done(); acts.close() }()
		go func() { defer closers.Done(); suite.close() }()
		bgMu.Lock()
		closing = true
		bgMu.Unlock()
		done := make(chan struct{})
		go func() { bg.Wait(); closers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(25 * time.Second):
			logf("warn", "stopped without waiting any longer for the last check or alert")
		}
	}

	handler := srv.Handler()
	if tracef != nil {
		handler = calllog.Handler(handler, tracef)
	}
	hs := newHTTPServer(listen, handler, logf)
	if certs != nil {
		hs.TLSConfig.GetCertificate = certs.get
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		acts.close()
		return fail(fmt.Errorf("cannot listen on %s: %v", listen, err))
	}
	scheme := "http"
	if certs != nil {
		scheme = "https"
	}
	logf("info", "Queue Goblin %s listening on %s://%s (data in %s, refresh every %s)", version, scheme, ln.Addr(), dir, refresh)
	for _, w := range proxyWarnings {
		logf("warn", "%s", w)
	}
	logMetricLabels(logf, readToken != "", labels.Full)
	logReadToken(logf, readToken != "", readScope, srv.ReadTokenExtra())
	if n := cur.Load().notifier; n != nil {
		logAlertLine(logf, n)
	}
	acts.logStart() // A3 actions-wiring: the S3 start warning and notes
	// The one-time setup code, while no admin password exists: in the log
	// (GUI platforms show nothing else) and, now that Queue Goblin listens, in
	// setup-code in the data directory for queue-goblin setup-code. A fresh code
	// replaces it every 60 minutes and prints the same line again. The stop
	// removes the file (after finish, so the sweep has ended).
	defer srv.CloseSetupCode()
	if code := srv.PublishSetupCode(); code != "" {
		printSetupCode(stderr, code)
		spawn(func() { keepSetupCode(ctx, srv, func(code string) { printSetupCode(stderr, code) }) })
	}
	errc := make(chan error, 1)
	go func() {
		if certs != nil {
			errc <- hs.ServeTLS(ln, "", "")
		} else {
			errc <- hs.Serve(ln)
		}
	}()
	select {
	case <-ctx.Done():
		logf("info", "shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
		finish()
		return 0
	case err := <-errc:
		finish()
		if errors.Is(err, http.ErrServerClosed) {
			return 0
		}
		return fail(err)
	}
}

// stopSignals are the signals that stop serve cleanly: open requests get
// 10 s, the check in progress ends, background work is waited for, and the
// exit code is 0. They are Ctrl-C, SIGTERM and SIGHUP (a closed terminal;
// some supervisors stop with it), but not SIGHUP when Queue Goblin started with
// it ignored (nohup): catching it would undo that, and Queue Goblin would stop
// when the terminal closes. SIGQUIT is left to Go, which ends the process
// with a dump of every goroutine, for debugging.
func stopSignals(hupIgnored bool) []os.Signal {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !hupIgnored {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

// logMetricLabels says at start-up, as a warning, that full metric labels
// are on (the overview also warns while they are), or that the setting does
// nothing without a read token, as /metrics is then off. Minimal labels,
// the default, say nothing.
func logMetricLabels(logf func(level, format string, args ...any), haveToken, full bool) {
	switch {
	case full && haveToken:
		logf("warn", "metric labels are full: /metrics shows paths and indexer names. Set QUEUE_GOBLIN_METRICS_LABELS=minimal to hide them.")
	case full:
		logf("info", "QUEUE_GOBLIN_METRICS_LABELS=full does nothing without a read token")
	}
}

// logReadToken says at start-up what the read token opens: nothing without
// one, and a warning naming the routes when QUEUE_GOBLIN_READ_TOKEN_SCOPE opens
// more than /metrics (extra, from the server's route table).
func logReadToken(logf func(level, format string, args ...any), haveToken bool, scope server.Scope, extra []string) {
	switch {
	case !haveToken:
		logf("info", "/metrics is off and /api/v1 answers only signed-in browsers: set QUEUE_GOBLIN_READ_TOKEN_FILE for token access")
		if scope != server.DefaultScope {
			logf("info", "QUEUE_GOBLIN_READ_TOKEN_SCOPE=%s does nothing without a read token", scope)
		}
	case len(extra) > 0:
		carry, them := "carry", "them"
		if len(extra) == 1 {
			carry, them = "carries", "it"
		}
		logf("warn", "QUEUE_GOBLIN_READ_TOKEN_SCOPE=%s: the read token also opens %s, which %s release titles, paths and indexer names. Set QUEUE_GOBLIN_READ_TOKEN_SCOPE=metrics to close %s.",
			scope, strings.Join(extra, " and "), carry, them)
	}
}

func newHTTPServer(listen string, h http.Handler, logf func(level, format string, args ...any)) *http.Server {
	return &http.Server{
		Addr: listen, Handler: h,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog:  log.New(serverLog(logf), "", 0),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		// net/http would answer "OPTIONS *" itself, with a bare 200 and none
		// of the handler's headers; the handler answers it as an unknown path.
		DisableGeneralOptionsHandler: true,
	}
}

// applySettings is settings.apply, which Save and Remove call while they
// hold the settings lock. Saved settings take effect at once: the new
// services replace the old ones and a fresh look starts (refresh, through
// spawn). build is buildChecked with the role check (see keyRoles), so
// settings with a secret in two roles do not build. The alert budget is kept (see notify's Carry): the same alert
// settings keep the notifier itself. Nothing here waits on the network:
// where alerts go is logged through spawn, as saying it can look the
// destination's name up.
func applySettings(build func(func(string) string) (*services, error), cur *atomic.Pointer[services], logf func(string, string, ...any), spawn func(func()),
	refresh func(context.Context)) func(func(string) string) error {
	return func(g func(string) string) error {
		next, err := build(g)
		if err != nil {
			return err
		}
		old := cur.Load()
		prev := old.notifier
		next.notifier = next.notifier.Carry(prev)
		cur.Store(next)
		// A3 actions-wiring: the old services' generation ends (S21). A run
		// planned under it is refused, its follow-ups stop and record "Not
		// checked: Queue Goblin's settings changed.", so the old key never goes
		// on to the old address; the summary timer is set again for the
		// new notifier.
		old.life.end()
		spawn(func() {
			// When it changed, and on every save while full messages go
			// outside the LAN (D7).
			if line := alertLine(next.notifier); line != alertLine(prev) || next.notifier.FullOutsideLAN() {
				logAlertLine(logf, next.notifier)
			}
		})
		spawn(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			refresh(ctx)
		})
		return nil
	}
}

// services is everything built from the settings: what each look reads,
// what Trace and Profiles search, and where alerts go. Settings saved in
// the web UI build a new one.
type services struct {
	st        *stack
	notifier  *notify.Notifier
	backends  []trace.Backend
	pbackends []profile.Backend
	apps      int // apps set up
	// A3 actions-wiring: begin
	// writers change the apps, for the fix-it verbs that are on: built
	// only for those verbs and never under lockdown (S4), from the same
	// settings as the readers, so a Settings save swaps them together
	// (S21). life is this build's generation: a plan records it, a run
	// under another is refused, and its end stops the follow-ups.
	writers actionWriters
	life    *generation
	// A3 actions-wiring: end
}

func buildServices(getenv func(string) string, logf func(string, string, ...any)) (*services, error) {
	return buildChecked(getenv, logf, keyRoles{})
}

// buildChecked is buildServices with every secret the loaders read checked
// against roles as it is read (secretReads): a secret in two roles is never
// used, and stops the build, naming the two settings. It builds no writer.
func buildChecked(getenv func(string) string, logf func(string, string, ...any), roles keyRoles) (*services, error) {
	return buildActions(getenv, logf, roles, 0)
}

// buildActions is buildChecked that also builds the writers the verbs in
// writing need (A3 actions-wiring, S4, S21): an arr.Writer for each
// Sonarr and Radarr set up while queue, search or import is on, and a
// media.SeerrWriter while requests is on, from the same settings, read
// through the same role check. Serve passes no verb under lockdown, so no
// writer is built then, and the reads that serve only actions stay off
// (stack.acts).
func buildActions(getenv func(string) string, logf func(string, string, ...any), roles keyRoles, writing action.Set) (*services, error) {
	reads := newSecretReads(getenv, roles)
	svc, err := build(reads.get, logf)
	if err != nil {
		return nil, err
	}
	if svc.writers, err = buildWriters(reads.quiet, writing); err != nil {
		return nil, err
	}
	svc.st.acts = writing
	return svc, nil
}

func build(getenv func(string) string, logf func(string, string, ...any)) (*services, error) {
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr, arr.Prowlarr)
	if err != nil {
		return nil, err
	}
	dlClients, err := loadDownloadClients(getenv)
	if err != nil {
		return nil, err
	}
	mediaApps, err := loadMedia(getenv)
	if err != nil {
		return nil, err
	}
	appClients, err := loadApps(getenv)
	if err != nil {
		return nil, err
	}
	hostCfg, err := loadHosts(getenv)
	if err != nil {
		return nil, err
	}
	notifier, err := loadNotifier(getenv)
	if err != nil {
		return nil, err
	}
	every, err := refreshEvery(getenv)
	if err != nil {
		return nil, err
	}
	svc := &services{notifier: notifier, life: newGeneration(), // A3 actions-wiring: a new generation (S21)
		st: &stack{setupCache: &setupCadence{}, prober: probe.New(), clients: clients, dlClients: dlClients, media: mediaApps,
			appClients: appClients, gluetun: getenv("QUEUE_GOBLIN_GLUETUN_CLIENT"), logf: logf,
			hosts: hostCfg, hostServices: hostServices(getenv), keep: &links.HistoryKeeper{For: every}}}
	for _, c := range clients {
		if c.Flavor() != arr.Prowlarr {
			svc.backends = append(svc.backends, c)
			svc.pbackends = append(svc.pbackends, c)
		}
	}
	// R2 coming-up: begin. QUEUE_GOBLIN_UPCOMING_DAYS; a typo stops the start.
	if svc.st.coming, err = newComingUp(getenv); err != nil {
		return nil, err
	}
	// R2 coming-up: end
	svc.apps = len(clients) + len(dlClients) + len(appClients)
	if mediaApps.seerr != nil {
		svc.apps++
	}
	if mediaApps.server != nil {
		svc.apps++
	}
	return svc, nil
}

// stack is everything one look at the services reads.
type stack struct {
	setupCache *setupCadence
	prober     *probe.Prober
	clients    []*arr.Client // Sonarr, Radarr and Prowlarr, as configured
	dlClients  []*dl.Client
	media      mediaClients
	appClients []*apps.Client
	gluetun    string // QUEUE_GOBLIN_GLUETUN_CLIENT
	logf       func(level, format string, args ...any)
	// hosts reads Proxmox and Docker, when set, for where each app runs.
	hosts        hostsConfig
	hostServices []hosts.Service
	// keep stands in Prowlarr's history read from the look before when
	// this look's fails (nil: never).
	keep *links.HistoryKeeper
	// R2 coming-up: the Library's Coming up window and Radarr's delay.
	coming *comingUp
	// A3 actions-wiring: acts are the fix-it verbs whose action-only reads
	// run (the Wanted lists, Seerr's failed list at take=20, the server
	// proof's lookups): the verbs that are on, and none under
	// QUEUE_GOBLIN_UI_LOCKDOWN (S4), so Queue Goblin then reads exactly what it reads
	// with the switch off.
	acts action.Set
}

// refreshEvery is QUEUE_GOBLIN_REFRESH: how often the stack is looked at, from
// 1m to 24h, 5m when unset.
func refreshEvery(getenv func(string) string) (time.Duration, error) {
	v := getenv("QUEUE_GOBLIN_REFRESH")
	if v == "" {
		return 5 * time.Minute, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Minute || d > 24*time.Hour {
		return 0, errors.New("QUEUE_GOBLIN_REFRESH must be a duration from 1m to 24h")
	}
	return d, nil
}

// look reads the whole stack once: the links first, then everything that
// needs only reachable apps, all at once. The requests view waits only for
// the queues, the indexer numbers and the library it uses. prev is the
// last look's journeys.
func (st *stack) look(ctx context.Context, prev []journey.Journey, now time.Time) server.Snapshot {
	// Share only this look's repeatable reads; live action reads bypass the memo.
	ctx, endMemo := arr.WithLookMemo(ctx)
	defer endMemo()
	svcs := links.Gather(ctx, st.prober, st.clients)
	if st.keep != nil {
		st.keep.Keep(svcs, now)
	}
	ls := links.Evaluate(links.Input{Services: svcs, Now: now})
	snap := server.Snapshot{Taken: now, Links: ls, Worst: links.Worst(ls)}
	up := map[string]bool{}
	for _, s := range svcs {
		ok := s.Probe.Passed() && s.StatusErr == nil
		up[s.Name] = ok
		snap.Services = append(snap.Services, server.ServiceSummary{Name: s.Name, Up: ok,
			Version: s.Status.Version, CertNotAfter: s.Probe.CertNotAfter})
	}
	var reachable []*arr.Client
	var queues []stuck.Queue
	down := map[string]bool{}
	for _, c := range st.clients {
		if c.Flavor() == arr.Prowlarr {
			continue
		}
		if up[string(c.Flavor())] {
			reachable = append(reachable, c)
		} else {
			down[string(c.Flavor())] = true
			queues = append(queues, stuck.Queue{Service: string(c.Flavor()),
				Err: fmt.Errorf("%s: queue not read because the service is not reachable (see Links)", c.Flavor())})
		}
	}
	prowlarr := prowlarrClient(st.clients)
	if prowlarr != nil && !up[string(arr.Prowlarr)] {
		prowlarr = nil
	}
	// Prowlarr's own settings (sync level, categories, FlareSolverr tags)
	// are part of the setup check.
	setupClients := append([]*arr.Client{}, reachable...)
	if prowlarr != nil {
		setupClients = append(setupClients, prowlarr)
	}
	jackett := false
	for _, a := range st.appClients {
		jackett = jackett || a.Kind() == apps.Jackett
	}

	var (
		first, rest sync.WaitGroup // first: what the requests view needs
		read        []stuck.Queue
		sb          indexers.Report
		sbErr       error
		lib         library.Report
		su          setup.Report
		appStatus   []apps.Status
		dls         paths.Report
		refs        []apps.IndexerRef
		refsKnown   bool
		where       *hosts.Report
	)
	run := func(wg *sync.WaitGroup, f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	run(&first, func() { read = readQueues(ctx, reachable) })
	if prowlarr != nil {
		run(&first, func() { sb, sbErr = scoreboard(ctx, prowlarr, 7, now) })
	}
	if len(reachable) > 0 {
		run(&first, func() { lib = st.coming.read(ctx, reachable, svcs, st.dlClients, now) }) // R2 coming-up
	}
	if len(setupClients) > 0 {
		run(&rest, func() { su = st.setupCache.read(ctx, setupClients, now, readSetup) })
	} else {
		st.setupCache.clear()
	}
	if len(st.appClients) > 0 {
		run(&rest, func() { appStatus = apps.ReadAll(ctx, st.appClients) })
	}
	if len(reachable) > 0 || len(st.dlClients) > 0 {
		run(&rest, func() { dls = readDownloads(ctx, reachable, down, st.dlClients, st.hosts.docker != nil) })
	}
	if jackett {
		run(&rest, func() { refs, refsKnown = jackettRefs(ctx, reachable, down) })
	}
	if st.hosts.set() {
		run(&rest, func() { where = readHosts(ctx, st.hosts, st.hostServices) })
	}

	first.Wait()
	queues = append(queues, read...)
	var base stuck.Baseline
	if prowlarr != nil {
		if sbErr == nil {
			snap.Indexers = &sb
			base = stuck.Baseline{Share: sb.Shares(), Days: 7}
		} else {
			st.logf("warn", "indexer statistics: %v", sbErr)
		}
	}
	snap.Stuck = stuck.BuildWith(queues, base)
	// feat/in-flight: begin. Every download in the queues, one per
	// download, for the Downloads page (inflight.go); never logged.
	snap.InFlight = inFlight(queues, now)
	// feat/in-flight: end
	if len(reachable) > 0 {
		snap.Library = &lib
	}
	if st.media.any() {
		roots := map[string][]string{}
		if snap.Library != nil {
			for _, s := range snap.Library.Storage {
				for _, f := range s.Folders {
					roots[f.Service] = append(roots[f.Service], f.Path)
				}
			}
		}
		rq := readJourneys(ctx, st.media, reachable, down, prev, queues, snap.Stuck, roots, now, st.acts.Has(action.Requests))
		snap.Requests = &rq
	}

	rest.Wait()
	if len(setupClients) > 0 {
		snap.Setup = &su
	}
	snap.Apps = appStatus
	if where != nil && where.Docker != nil {
		dls.ApplyDockerMounts(where.TakeMountEvidence().Compare)
	}
	if len(reachable) > 0 || len(st.dlClients) > 0 {
		snap.Downloads = &dls
		snap.Links = paths.Reconcile(snap.Links, dls)
		snap.Worst = links.Worst(snap.Links)
	}
	if len(snap.Apps) > 0 && snap.Downloads != nil {
		apps.CheckVPN(snap.Apps, vpnPeers(*snap.Downloads), st.gluetun)
	}
	if jackett {
		apps.CheckJackett(snap.Apps, refs, refsKnown)
	}
	snap.Hosts = where
	return snap
}
