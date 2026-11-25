// Package demo is `queue-goblin demo`: the real web UI over an invented,
// in-memory stack, so people can try Queue Goblin without any *arr apps.
//
// It is built to be safe to run anywhere:
//   - it listens on 127.0.0.1 or ::1 only, and refuses any other address;
//   - it makes no app clients and never dials out: every page is drawn
//     from invented data held in memory (data.go);
//   - its data directory is a new temporary folder, removed when it stops,
//     and it never reads QUEUE_GOBLIN_DATA_DIR, the settings or any key;
//   - every page still needs a session: the admin password is random, made
//     at start and printed to the terminal only;
//   - every change (fix-it actions, Settings, pairing, the password) is
//     refused with a plain notice, and every page says "Demo".
package demo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// DefaultListen is where the demo listens unless told otherwise. It is
// not serve's port, so a demo can run beside a real Queue Goblin.
const DefaultListen = "127.0.0.1:8485"

// refreshEvery is how often the invented stack is looked at again, so the
// pages never say the look is old.
const refreshEvery = 5 * time.Minute

// Options are the demo's settings.
type Options struct {
	// Listen is host:port, the host 127.0.0.1 or ::1 only; "" is
	// DefaultListen. Port 0 picks a free one.
	Listen  string
	Version string
	// Logf is the server's log; nil logs nothing.
	Logf func(level, format string, args ...any)
	// Ready, when set, is called once the demo listens, with the address
	// it listens on.
	Ready func(addr string)
}

// CheckListen refuses any listen address but 127.0.0.1 or ::1 with a
// port: no name (not even localhost, which a hosts file may point
// anywhere), no other loopback address, no wildcard.
func CheckListen(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("the demo's address must be 127.0.0.1:PORT or [::1]:PORT, not %q", listen)
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || strconv.FormatUint(n, 10) != port {
		return fmt.Errorf("the demo's port must be a number from 0 to 65535, not %q", port)
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" || (a != netip.MustParseAddr("127.0.0.1") && a != netip.IPv6Loopback()) {
		return fmt.Errorf("the demo listens on this machine only: use 127.0.0.1 or [::1], not %q", host)
	}
	return nil
}

// Demo is one demo server: its handler, its one-time password and its
// temporary data directory.
type Demo struct {
	// Handler is the web UI, with the same routes and checks as serve.
	Handler http.Handler
	// password is the admin password, made at New; it is never stored
	// anywhere but in memory and as a hash in the temporary directory.
	password hidden.Text
	// Routes are the server's routes and who may reach each.
	Routes []server.Route

	dir     string
	ref     *server.Refresher
	closing sync.Once
}

// New makes a demo: a new temporary data directory holding only the hash
// of a new random password, and a server over the invented stack.
func New(opts Options) (d *Demo, err error) {
	dir, err := os.MkdirTemp("", "queue-goblin-demo-")
	if err != nil {
		return nil, errors.New("cannot make a temporary folder for the demo")
	}
	d = &Demo{dir: dir}
	defer func() {
		if err != nil {
			_ = d.Close()
		}
	}()
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, errors.New("cannot make the demo's temporary folder private")
	}
	d.password = hidden.New(auth.Token(15))
	h, err := auth.NewHash(d.password.Value())
	if err != nil {
		return nil, err
	}
	if err := auth.CreateHash(dir, h); err != nil {
		return nil, errors.New("cannot write the demo's password hash")
	}
	jr, err := journal.Open("", 1, nil) // in memory only
	if err != nil {
		return nil, err
	}
	seen := inflight.NewTracker()
	var seenMu sync.Mutex
	d.ref = server.NewRefresher(func(context.Context) server.Snapshot {
		seenMu.Lock()
		defer seenMu.Unlock()
		return snapshot(time.Now(), seen)
	}, refreshEvery)
	d.ref.Refresh(context.Background())
	if snap := d.ref.Latest(); snap != nil {
		now := time.Now()
		cur := snap.Observation(now)
		obs, at := history(now, cur)
		for i, o := range obs {
			jr.Observe(o, at[i])
		}
		jr.Observe(cur, now)
	}
	snoozes, err := snooze.Open("") // in memory only; snoozing is a change, so refused
	if err != nil {
		return nil, err
	}
	srv, err := server.New(server.Config{DataDir: dir, Version: opts.Version, Demo: true}, server.Deps{
		Refresher: d.ref, Journal: jr, Logf: opts.Logf, Settings: settings{},
		Trace:         func(ctx context.Context, q string) trace.Outcome { return traceRun(ctx, q, time.Now()) },
		TraceServices: 2,
		Profiles:      func(_ context.Context, req profile.Request) profile.Outcome { return profilesRun(req) },
		SuiteDeps:     server.SuiteDeps{SuiteOff: "Pairing is off in the demo."},
		SnoozeDeps:    server.SnoozeDeps{Snoozes: snoozes},
	})
	if err != nil {
		return nil, err
	}
	d.Handler, d.Routes = srv.Handler(), srv.Routes()
	return d, nil
}

// Password is the one-time admin password, for the terminal only.
func (d *Demo) Password() string { return d.password.Value() }

// String gives "demo.Demo", never the password.
func (d *Demo) String() string { return "demo.Demo" }

// GoString gives the same as String.
func (d *Demo) GoString() string { return d.String() }

// Format gives the same as String for every verb and flag.
func (d *Demo) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, d.String()) }

// LogValue gives the same as String in log/slog.
func (d *Demo) LogValue() slog.Value { return slog.StringValue(d.String()) }

// Dir is the demo's temporary data directory.
func (d *Demo) Dir() string { return d.dir }

// Close removes the temporary data directory. It is safe to call twice.
func (d *Demo) Close() error {
	var err error
	d.closing.Do(func() { err = os.RemoveAll(d.dir) })
	return err
}

// Run checks the address, starts the demo, tells out how to sign in, and
// serves until ctx ends; then it stops and removes its temporary folder.
func Run(ctx context.Context, opts Options, out io.Writer) error {
	listen := opts.Listen
	if listen == "" {
		listen = DefaultListen
	}
	if err := CheckListen(listen); err != nil {
		return err
	}
	d, err := New(opts)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %v", listen, err)
	}
	hs := &http.Server{Handler: d.Handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	addr := ln.Addr().String()
	fmt.Fprintf(out, "Queue Goblin demo: invented data only. It talks to no app and sends nothing anywhere.\n"+
		"Open http://%s/ and sign in with this one-time password:\n\n    %s\n\n"+
		"Settings, fix-it buttons and pairing are off. Press Ctrl-C to stop; the demo's temporary folder is then deleted.\n", addr, d.Password())
	if opts.Ready != nil {
		opts.Ready(addr)
	}
	tick := time.NewTicker(refreshEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			d.ref.Refresh(ctx)
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = hs.Shutdown(sctx)
			return d.Close()
		case err := <-errc:
			if errors.Is(err, http.ErrServerClosed) {
				return d.Close()
			}
			return err
		}
	}
}
