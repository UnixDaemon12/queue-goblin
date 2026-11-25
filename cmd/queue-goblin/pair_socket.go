package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
)

// The admin socket (pairing spec 7): a Unix socket in a 0700 runtime
// directory of Queue Goblin's own, outside the data directory, that only
// Queue Goblin's own user may use. The CLI (queue-goblin pairs, pair_cli.go) opens
// and closes a pairing window there, lists and shows requests and
// pairings, approves and denies, grants bundles, sets the reverse
// direction's address, revokes, resumes and disconnects all:
// the one way to pair under QUEUE_GOBLIN_UI_LOCKDOWN or without HTTPS. The
// peer's user is checked on every connection with SO_PEERCRED on Linux;
// where the standard library has no peer-credential call the socket is
// not opened at all (every connection would have to be refused), and the
// log says so once.
//
// One request per connection: one JSON line in, one JSON line out, then
// the connection closes. The open command's reply carries the pairing
// code, the one other place it is ever shown (section 1); nothing logs it.

// socketName is the socket's file name in the runtime directory.
const socketName = "admin.sock"

// Limits of the admin socket (documented defaults).
const (
	sockMaxRequest = 8 << 10          // one request line
	sockMaxReply   = 8 << 20          // one reply line, as the CLI reads it
	sockDeadline   = 10 * time.Second // to send a request and read the reply
	sockConns      = 4                // connections served at once; more are closed
)

// peerFunc reports the user ID of the process at the other end of a Unix
// socket connection, and false when it cannot tell.
type peerFunc func(*net.UnixConn) (uid int, ok bool)

// Errors that keep the socket off, each a fixed text.
var (
	errSockNoPeer    = errors.New("the admin socket is off: it needs Linux, where Queue Goblin can check which user connects (SO_PEERCRED). Pair in the web UI over HTTPS instead")
	errSockDir       = errors.New("the admin socket is off: its runtime directory must be an absolute path, a directory Queue Goblin's user owns with mode 0700, and not a link (RUNTIME_DIRECTORY, or /run/queue-goblin)")
	errSockInData    = errors.New("the admin socket is off: its runtime directory must be outside the data directory")
	errSockBusy      = errors.New("the admin socket is off: another Queue Goblin answers on it")
	errSockNotSocket = errors.New("the admin socket is off: something other than a socket has its name in the runtime directory")
	errSockListen    = errors.New("the admin socket is off: Queue Goblin cannot listen on it")
)

// socketDir is the runtime directory: systemd's RUNTIME_DIRECTORY (its
// first entry), or /run/queue-goblin.
func socketDir(getenv func(string) string) string {
	if d, _, _ := strings.Cut(getenv("RUNTIME_DIRECTORY"), ":"); d != "" {
		return d
	}
	return "/run/queue-goblin"
}

// adminSocket is the listening socket and what it serves.
type adminSocket struct {
	ln   net.Listener
	path string
	p    *provider.Provider
	logf func(level, format string, args ...any)
	peer peerFunc
	uid  int
	slot chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

// openAdminSocket checks the runtime directory and listens in it. peer is
// the platform's peer check (peerUID); nil keeps the socket off.
func openAdminSocket(dir, dataDir string, p *provider.Provider, peer peerFunc, logf func(level, format string, args ...any)) (*adminSocket, error) {
	if peer == nil {
		return nil, errSockNoPeer
	}
	if !filepath.IsAbs(dir) {
		return nil, errSockDir
	}
	dir = filepath.Clean(dir)
	// The directory may not exist yet, so resolve its parent's links too:
	// a parent that links into the data directory must not put the socket
	// there.
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return nil, errSockDir
	}
	if insideEither(dir, dataDir) || insideEither(filepath.Join(parent, filepath.Base(dir)), dataDir) {
		return nil, errSockInData
	}
	made := os.Mkdir(dir, 0o700) == nil
	if !made {
		if _, err := os.Lstat(dir); err != nil {
			return nil, errSockDir
		}
	}
	// Once more now that it exists, as files: a bind mount or a link
	// swapped in meanwhile shows here.
	if insideEither(dir, dataDir) || sameOrUnder(dir, dataDir) || sameOrUnder(dataDir, dir) {
		if made {
			_ = os.Remove(dir)
		}
		return nil, errSockInData
	}
	if !ownPrivateDir(dir) {
		return nil, errSockDir
	}
	path := filepath.Join(dir, socketName)
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, errSockNotSocket
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			_ = c.Close()
			return nil, errSockBusy
		}
		if err := os.Remove(path); err != nil {
			return nil, errSockListen
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, errSockListen
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, errSockListen
	}
	s := &adminSocket{ln: ln, path: path, p: p, logf: logf, peer: peer, uid: os.Getuid(), slot: make(chan struct{}, sockConns)}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// insideEither reports whether a or b lies inside the other, or they are
// the same folder, as written or with links resolved.
func insideEither(a, b string) bool {
	if b == "" {
		return false
	}
	resolve := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	for _, x := range []string{filepath.Clean(a), resolve(a)} {
		for _, y := range []string{filepath.Clean(b), resolve(b)} {
			if x == y || strings.HasPrefix(x, y+string(filepath.Separator)) || strings.HasPrefix(y, x+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

// sameOrUnder reports whether a, with its links resolved, is the folder
// b or lies under it, compared as files (os.SameFile), so another
// spelling, a link or a bind mount of b counts. Both must exist; when
// either does not, it reports false and the path checks decide.
func sameOrUnder(a, b string) bool {
	if b == "" {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	for d := ra; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && os.SameFile(fi, bi) {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

// close stops listening, removes the socket and waits for the requests
// being served.
func (s *adminSocket) close() {
	s.once.Do(func() {
		_ = s.ln.Close()
		_ = os.Remove(s.path)
	})
	s.wg.Wait()
}

func (s *adminSocket) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond) // a transient accept error (too many files): back off
			continue
		}
		select {
		case s.slot <- struct{}{}:
		default:
			_ = c.Close() // busy: the CLI says to try again
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.slot }()
			s.serveConn(c)
		}()
	}
}

// serveConn checks the peer's user, then answers one request.
func (s *adminSocket) serveConn(c net.Conn) {
	defer c.Close()
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return
	}
	uid, ok := s.peer(uc)
	if !ok || uid != s.uid {
		s.logf("warn", "admin socket: refused a connection from another user (uid %d); only Queue Goblin's own user may pair", uid)
		return
	}
	_ = c.SetDeadline(time.Now().Add(sockDeadline))
	line, err := bufio.NewReader(io.LimitReader(c, sockMaxRequest+1)).ReadBytes('\n')
	if err != nil || len(line) > sockMaxRequest {
		writeReply(c, failReply(errors.New("the request was not one line of at most 8 KiB")))
		return
	}
	var req sockRequest
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeReply(c, failReply(errors.New("the request is not one the admin socket knows")))
		return
	}
	writeReply(c, s.handle(req))
}

func writeReply(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{"ok":false,"error":"the reply could not be written"}`)
	}
	_, _ = w.Write(append(b, '\n'))
}

// sockRequest is one command. Words are the other tool's three words as
// the admin typed them on the terminal (approve), never an argument. It
// prints only its name.
type sockRequest struct {
	Cmd      string   `json:"cmd"`
	Address  string   `json:"address,omitempty"`
	OnlyFrom []string `json:"only_from,omitempty"`
	ID       string   `json:"id,omitempty"`
	Words    string   `json:"words,omitempty"`
	Bundles  []string `json:"bundles,omitempty"`
	Shown    []string `json:"shown,omitempty"` // the requested list the CLI printed (approve, grant)
	Choice   string   `json:"choice,omitempty"`
	Pair     string   `json:"pair,omitempty"`
}

// String gives "main.sockRequest".
func (sockRequest) String() string { return "main.sockRequest" }

// GoString gives the same as String.
func (r sockRequest) GoString() string { return r.String() }

// Format gives the same as String for every verb and flag.
func (r sockRequest) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue gives the same as String in log/slog.
func (r sockRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }

// sockReply is every answer. Opened holds the code of a window just
// opened, one pointer deep; the reply prints only its name.
type sockReply struct {
	OK      bool                   `json:"ok"`
	Error   string                 `json:"error,omitempty"`
	Message string                 `json:"message,omitempty"`
	Opened  *openedReply           `json:"opened,omitempty"`
	Window  *provider.WindowView   `json:"window,omitempty"`
	Pending []provider.PendingView `json:"pending,omitempty"`
	Pairs   []provider.PairView    `json:"pairs,omitempty"`
}

// openedReply is a window just opened: its code (section 1: this reply is
// the one exception), the authority and the absolute expiry.
type openedReply struct {
	Code      *string   `json:"code"`
	Authority string    `json:"authority"`
	Expires   time.Time `json:"expires"`
}

// String gives "main.sockReply".
func (sockReply) String() string { return "main.sockReply" }

// GoString gives the same as String.
func (r sockReply) GoString() string { return r.String() }

// Format gives the same as String for every verb and flag.
func (r sockReply) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue gives the same as String in log/slog.
func (r sockReply) LogValue() slog.Value { return slog.StringValue(r.String()) }

// String gives "main.openedReply".
func (openedReply) String() string { return "main.openedReply" }

// GoString gives the same as String.
func (o openedReply) GoString() string { return o.String() }

// Format gives the same as String for every verb and flag.
func (o openedReply) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, o.String()) }

// LogValue gives the same as String in log/slog.
func (o openedReply) LogValue() slog.Value { return slog.StringValue(o.String()) }

func failReply(err error) sockReply { return sockReply{Error: redact.Error(err)} }

func okReply(msg string) sockReply { return sockReply{OK: true, Message: msg} }

// sockCommands are the commands the admin socket knows, each in the
// tested socket inventory with an allowed and a refused peer (pairing
// spec 7, 10). handle answers anything else as
// unknown.
var sockCommands = []string{"open", "close", "list", "show", "approve", "deny", "grant", "reverse", "revoke", "resume", "disconnect-all"}

// handle runs one command for the CLI (provider.ViaCLI: allowed under
// lockdown, no HTTPS needed: the socket's peer check stands in for the
// password and the CSRF token).
func (s *adminSocket) handle(req sockRequest) sockReply {
	p := s.p
	if p == nil {
		return failReply(errors.New("pairing is off; see Paired tools in the web UI or the log"))
	}
	switch req.Cmd {
	case "open":
		only := ""
		if len(req.OnlyFrom) > 0 {
			only = req.OnlyFrom[0]
		}
		o, err := p.OpenWindowCLI(provider.OpenRequest{Address: req.Address, OnlyFrom: only})
		if err != nil {
			return failReply(err)
		}
		code := o.Code.Text()
		o.Code.Erase()
		s.logf("info", "admin socket: a pairing window for %s was opened, until %s", o.Authority, o.Expires.UTC().Format(time.RFC3339))
		return sockReply{OK: true, Opened: &openedReply{Code: &code, Authority: o.Authority, Expires: o.Expires}}
	case "close":
		p.CloseWindow()
		return okReply("Window closed. Its code no longer works.")
	case "list":
		r := sockReply{OK: true, Pending: p.Pending(), Pairs: p.Pairs()}
		if w, ok := p.Window(); ok {
			r.Window = &w
		}
		return r
	case "show":
		for _, pv := range p.Pending() {
			if pv.ShortID == req.ID || strings.ReplaceAll(pv.Fingerprint, " ", "") == req.ID {
				return sockReply{OK: true, Pending: []provider.PendingView{pv}}
			}
		}
		return failReply(provider.ErrNoPending)
	case "approve":
		ar := provider.AllowRequest{ID: req.ID, Words: hidden.New(req.Words), Bundles: req.Bundles, Shown: req.Shown, OnlyFrom: req.OnlyFrom, Via: provider.ViaCLI}
		switch req.Choice {
		case "replace":
			ar.Choice = provider.ChoiceReplace
		case "second":
			ar.Choice = provider.ChoiceSecond
		}
		pv, err := p.Allow(ar)
		if err != nil {
			return failReply(err)
		}
		s.logf("info", "admin socket: a pairing was allowed")
		return okReply("Paired with " + pv.Name + ". It must confirm on its side within 30 min.")
	case "deny":
		if err := p.Deny(req.ID); err != nil {
			return failReply(err)
		}
		return okReply("Denied.")
	case "grant":
		pv, err := p.Grant(provider.GrantRequest{Pair: req.Pair, Bundles: req.Bundles, Shown: req.Shown, Via: provider.ViaCLI})
		if err != nil {
			return failReply(err)
		}
		s.logf("info", "admin socket: bundles were granted to a pairing")
		return okReply("Granted. " + pv.Name + " now has " + strings.Join(pv.Grants, ", ") + ".")
	case "reverse":
		pv, err := p.SetReverseAddress(provider.ReverseRequest{Pair: req.Pair, Address: req.Address, Via: provider.ViaCLI})
		if err != nil {
			return failReply(err)
		}
		s.logf("info", "admin socket: the address of a paired tool's reverse direction was set")
		return okReply("Saved " + pv.Reverse.Address + " for the data " + pv.Name + " offers back. This version of Queue Goblin does not pull it yet.")
	case "revoke":
		if err := p.Revoke(req.Pair); err != nil {
			return failReply(err)
		}
		s.logf("info", "admin socket: a pairing was revoked")
		return okReply("Revoked. Remove Queue Goblin on that tool too.")
	case "resume":
		if err := p.Resume(req.Pair); err != nil {
			return failReply(err)
		}
		return okReply("Resumed.")
	case "disconnect-all":
		if err := p.DisconnectAll(); err != nil {
			return failReply(err)
		}
		s.logf("warn", "admin socket: Disconnect all: every pairing ended and Queue Goblin's pairing key was replaced")
		return okReply("Every pairing ended and Queue Goblin's pairing key was replaced. Remove Queue Goblin on each tool too.")
	}
	return failReply(errors.New("the request is not one the admin socket knows"))
}
