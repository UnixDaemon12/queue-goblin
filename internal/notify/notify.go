// Package notify sends the journal's confirmed changes to a phone or chat:
// ntfy, Gotify, Discord, or any service that takes a JSON webhook.
//
// One check sends at most one message (and a security summary when one is
// due), so a single cause that breaks five links arrives as one alert that
// lists them, not five. Only problems at or
// above the chosen level, and their recoveries, are sent; version and
// setting changes only when asked for. Problems found on Queue Goblin's very first
// look are never sent (they are already on the Overview).
//
// The alert budget. MaxPerHour (default 12, a setting) caps the messages
// delivered in an hour; past it, warnings, recoveries and changes are
// dropped and counted, and the next message delivered says how many. Two
// guarantees are fixed, not settings:
//   - A new failure is never dropped by the cap. Past it, the check's
//     message becomes a short summary (counts only), which is still sent.
//   - Security events, those whose Key starts with SecurityPrefix, have a
//     budget of their own: at most one summary an hour, sent apart from the
//     check's message, counting every event since the last one. They never
//     use the cap, so a flood of them cannot hold back a failure.
//
// Fix-it actions (journal kind action) share the security summary's
// budget: one summary an hour counts the actions per verb, never their
// text, in brief and full messages alike, so no title, request name or
// app message reaches an alert. Done actions are info, never raised to
// warn; actions are never open problems and never use MaxPerHour; a
// follow-up (action:followup) is never sent. A wrong password on a fix-it
// action and a session ended by wrong passwords are ordinary security
// events whose text is fixed (journal.FixedText).
//
// A summary that is not delivered keeps its counts, with what comes since,
// and is tried again after a pause: 5 minutes, then twice as long after
// each failure in a row, at most an hour, so a destination that refuses (a
// wrong token, a topic that is gone) is not asked again at every check or
// timer. Settings that name another destination try at once.
//
// Messages can carry paths and names from the stack. A public ntfy topic is
// readable by anyone who guesses it. Brief messages carry counts only: no
// names, paths, links or host names. With BriefOutsideLAN they are the
// default for a destination outside the LAN, such as ntfy.sh or Discord,
// which would otherwise learn the stack's host names from every alert.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
)

// Kinds of destination.
const (
	Ntfy    = "ntfy"
	Gotify  = "gotify"
	Discord = "discord"
	Webhook = "webhook"
)

// Config is where and what to send. It prints as "notify.Config", for
// every fmt verb and in log/slog (String, GoString, Format, LogValue);
// where fmt prints the fields instead, the destination (an ntfy topic or a
// hook's path is itself a secret) and the token are hidden.Text.
type Config struct {
	Kind  string      // ntfy (default), gotify, discord or webhook
	URL   hidden.Text // ntfy: the topic URL; gotify: the server; discord, webhook: the hook URL
	Token hidden.Text // ntfy: access token (optional); gotify: the app token (required)
	// Min is the lowest problem status sent: "warn" (default) or "fail".
	// "unknown" also sends checks that could not run.
	Min string
	// Changes also sends version and setting changes.
	Changes bool
	// Brief sends counts only: no names, paths, summaries, links or host
	// names. It wins over BriefOutsideLAN.
	Brief bool
	// BriefOutsideLAN makes messages brief when the destination is outside
	// the LAN (see New). Queue Goblin sets it when QUEUE_GOBLIN_NOTIFY_BRIEF is unset.
	BriefOutsideLAN bool
	// Link is Queue Goblin's own address, added to full messages so a tap opens
	// it. Brief messages leave it out.
	Link string
	// MaxPerHour caps the messages delivered in an hour (default 12). The
	// last one says so. Later warnings, recoveries and changes are dropped
	// (Send returns ErrCapped); a new failure still goes out, as a summary.
	// Security summaries do not count.
	MaxPerHour int
}

// String gives "notify.Config", never the destination or the token.
func (c Config) String() string { return "notify.Config" }

// GoString gives the same as String.
func (c Config) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c Config) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

// SecurityPrefix marks a security event: a journal.Event whose Key starts
// with it, such as "security:bearer" for a refused token or
// "security:pairing" for a failed pairing. Its Text says what happened (in
// full messages only) and its Status how bad it is. The journal's own
// events are about the stack; the fix-it ones are
// journal.KeyActionRefused and journal.KeySessionEnded, whose text is
// fixed (journal.FixedText).
const SecurityPrefix = "security:"

// actionPrefix starts the key of every fix-it action event that is not a
// security event (journal.KeyActionQueue and the like).
const actionPrefix = "action:"

// isAction reports a fix-it action event: kind action, or a key that says
// so. They go to the summary as counts, before any status rule.
func isAction(e journal.Event) bool {
	return e.Kind == journal.KindAction || strings.HasPrefix(e.Key, actionPrefix)
}

// actionVerbs are the fix-it action keys the summary counts, in the order
// it names them, with the words for one and for many.
var actionVerbs = [...]struct{ key, one, many string }{
	{journal.KeyActionSearch, "search", "searches"},
	{journal.KeyActionQueue, "download removal", "download removals"},
	{journal.KeyActionImport, "import retry", "import retries"},
	{journal.KeyActionRequests, "request retry", "request retries"},
}

// IsSecurity reports whether e is a security event.
func IsSecurity(e journal.Event) bool { return strings.HasPrefix(e.Key, SecurityPrefix) }

// Mode is how much messages say, and why.
type Mode struct {
	Brief bool
	// Auto is true when the destination decided: brief outside the LAN,
	// full on it.
	Auto bool
	// Outside is true when the destination counts as outside the LAN. Known
	// unless messages are brief by setting, which needs no check.
	Outside bool
	// Where says why the destination counts as on or outside the LAN: "a
	// private address", "its name did not resolve", ...; "" when brief by
	// setting.
	Where string
}

// Notifier sends messages. Safe for concurrent use.
type Notifier struct {
	// The settings (the token) and the destination (an ntfy topic or a
	// hook's path is itself a secret) sit two pointers deep.
	*notifierRef
	host string // the destination's host name or address, for the LAN check
	link *url.URL
	hc   *http.Client
	now  func() time.Time
	// wait is the pause before each retry of a failed send.
	wait []time.Duration
	// mode is how much messages say, once known: New sets it, except for a
	// destination named by a host name, whose name is looked up on first
	// use (see modeOf) and the answer kept. lookMu makes it one lookup at a
	// time.
	mode   atomic.Pointer[Mode]
	lookMu sync.Mutex

	// The alert budget, which a notifier built from saved settings takes
	// over (see Carry).
	*budget
}

// notifierRef is the first of a Notifier's two pointers to its secrets:
// where fmt prints the fields instead of calling Format (%w with a format
// that is not a constant, an unexported field), it follows one pointer at
// most and prints the next as an address.
type notifierRef struct{ *notifierSecrets }

// notifierSecrets is what a Notifier holds two pointers deep.
type notifierSecrets struct {
	cfg  Config
	dest *url.URL
}

// String gives "notify.Notifier", never the destination or the token, for
// every fmt verb and in log/slog (GoString, Format, LogValue).
func (n *Notifier) String() string { return "notify.Notifier" }

// GoString gives the same as String.
func (n *Notifier) GoString() string { return n.String() }

// Format gives the same as String for every verb and flag.
func (n *Notifier) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, n.String()) }

// LogValue gives the same as String in log/slog.
func (n *Notifier) LogValue() slog.Value { return slog.StringValue(n.String()) }

// budget is the alert budget's state, and what Send remembers between
// checks. Fields are guarded by mu.
type budget struct {
	mu sync.Mutex
	// sent is the check messages delivered, or being delivered, in the
	// last hour, within the cap.
	sent []time.Time
	// held counts the changes the cap dropped since the last message.
	held int
	// open holds the problems at or above the level, by key, with the last
	// status seen, so their recovery is sent even when it comes through a
	// lower status (warn, then unknown, then fine).
	open map[string]string
	sec  security
}

// security is the security events waiting for their summary.
type security struct {
	last time.Time // when the last summary went out
	// tried is when the last summary failed to go out, and fails how many
	// failed in a row since one went out: the next try waits
	// retryPause(fails) after tried. Zero once one is delivered.
	tried  time.Time
	fails  int
	count  int
	status string   // the worst
	texts  []string // the first few distinct ones
	// Of count: wrong passwords on fix-it actions, and sessions ended.
	refused, ended int
	// The fix-it actions waiting, per actionVerbs, and the worst of their
	// statuses (info unless one failed).
	actions      [len(actionVerbs)]int
	actionStatus string
}

func (s *security) add(e journal.Event) {
	st := e.Status
	if journal.Rank(st) < journal.Rank(journal.Warn) {
		st = journal.Warn // a security event is never fine
	}
	if journal.Rank(st) > journal.Rank(s.status) {
		s.status = st
	}
	s.count++
	switch e.Key {
	case journal.KeyActionRefused:
		s.refused++
	case journal.KeySessionEnded:
		s.ended++
	}
	text := e.Text
	if fixed, ok := journal.FixedText(e); ok {
		text = fixed // the sentence and the address, nothing else
	}
	if len(s.texts) < maxLines && !slices.Contains(s.texts, text) {
		s.texts = append(s.texts, text)
	}
}

// addAction counts a fix-it action by its verb. A follow-up, or a key
// that is not a verb's, is not counted. Its status is never raised: done
// is info.
func (s *security) addAction(e journal.Event) {
	for i, v := range actionVerbs {
		if e.Key != v.key {
			continue
		}
		s.actions[i]++
		st := journal.Info
		if e.Status == journal.Warn || e.Status == journal.Fail {
			st = e.Status
		}
		if journal.Rank(st) > journal.Rank(s.actionStatus) {
			s.actionStatus = st
		}
	}
}

// merge adds what next counted to s: a summary that was not delivered
// keeps its counts, with what came since.
func (s *security) merge(next security) {
	s.count += next.count
	s.refused += next.refused
	s.ended += next.ended
	for _, t := range next.texts {
		if len(s.texts) < maxLines && !slices.Contains(s.texts, t) {
			s.texts = append(s.texts, t)
		}
	}
	if journal.Rank(next.status) > journal.Rank(s.status) {
		s.status = next.status
	}
	for i, c := range next.actions {
		s.actions[i] += c
	}
	if journal.Rank(next.actionStatus) > journal.Rank(s.actionStatus) {
		s.actionStatus = next.actionStatus
	}
}

// actionCount is the number of fix-it actions waiting.
func (s *security) actionCount() int {
	total := 0
	for _, c := range s.actions {
		total += c
	}
	return total
}

// waiting reports whether the summary has anything to say.
func (s *security) waiting() bool { return s.count > 0 || s.actionCount() > 0 }

// next is the soonest the summary may go out, never before now: an hour
// after the last one, and after the pause that follows a failed try.
func (s *security) next(now time.Time) time.Time {
	at := now
	if !s.last.IsZero() && s.last.Add(securityEvery).After(at) {
		at = s.last.Add(securityEvery)
	}
	if !s.tried.IsZero() && s.tried.Add(retryPause(s.fails)).After(at) {
		at = s.tried.Add(retryPause(s.fails))
	}
	return at
}

// retryPause is the wait after fails failed summaries in a row: 5 minutes,
// twice as long after each one more, at most securityEvery.
func retryPause(fails int) time.Duration {
	pause := summaryRetry
	for i := 1; i < fails && pause < securityEvery; i++ {
		pause *= 2
	}
	return min(pause, securityEvery)
}

const (
	timeout  = 10 * time.Second
	maxLines = 8
	maxOpen  = 5000
	// securityEvery is the security budget: one summary in this time. A
	// guarantee, not a setting.
	securityEvery = time.Hour
	// summaryRetry is the first pause before a summary that failed is
	// tried again (see retryPause). A guarantee, not a setting.
	summaryRetry = 5 * time.Minute
	// resolveTimeout bounds looking up the destination's name, once, on
	// first use.
	resolveTimeout = 3 * time.Second
)

// ErrCapped is returned when a message is dropped by the hourly cap.
var ErrCapped = errors.New("notify: alert not sent: the hourly limit is reached; see History")

// transport is Go's default transport without a proxy: HTTP_PROXY and the
// like are ignored, so the token, the topic and the text go only to the
// destination (and the LAN check below is about where they really go).
// Timeouts, HTTP/2 and idle connections stay as Go sets them.
var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

// lookupIP resolves a destination's name. A variable so tests can replace
// it.
var lookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// New checks a Config.
func New(cfg Config) (*Notifier, error) {
	if cfg.Kind == "" {
		cfg.Kind = Ntfy
	}
	switch cfg.Kind {
	case Ntfy, Gotify, Discord, Webhook:
	default:
		return nil, fmt.Errorf("notify: unknown kind %q (ntfy, gotify, discord or webhook)", cfg.Kind)
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL.Value()))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("notify: the URL must be http(s) with a host")
	}
	if u.User != nil {
		return nil, errors.New("notify: the URL must not contain credentials; use the token")
	}
	if _, topic := path.Split(strings.TrimRight(u.Path, "/")); cfg.Kind == Ntfy && topic == "" {
		return nil, errors.New("notify: the ntfy URL must end with the topic, like https://ntfy.example/queue-goblin")
	}
	if cfg.Kind == Gotify && strings.TrimSpace(cfg.Token.Value()) == "" {
		return nil, errors.New("notify: Gotify needs an application token")
	}
	switch cfg.Min {
	case "":
		cfg.Min = journal.Warn
	case journal.Warn, journal.Fail, journal.Unknown:
	default:
		return nil, fmt.Errorf("notify: the level must be warn, fail or unknown, not %q", cfg.Min)
	}
	if cfg.MaxPerHour <= 0 {
		cfg.MaxPerHour = 12
	}
	n := &Notifier{notifierRef: &notifierRef{&notifierSecrets{cfg: cfg, dest: u}}, host: u.Hostname(), now: time.Now, wait: []time.Duration{2 * time.Second, 5 * time.Second},
		budget: &budget{open: map[string]string{}},
		hc: &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}
	if cfg.Link != "" {
		l, err := url.Parse(cfg.Link)
		if err != nil || (l.Scheme != "http" && l.Scheme != "https") || l.Host == "" || l.User != nil {
			return nil, errors.New("notify: the link must be Queue Goblin's http(s) address")
		}
		n.link = l
	}
	// New never looks a name up: Settings builds a notifier on every save
	// while it holds its lock. Full messages by setting are checked too,
	// only to say whether they leave the LAN (see FullOutsideLAN).
	if cfg.Brief {
		n.mode.Store(&Mode{Brief: true})
	} else if _, err := netip.ParseAddr(n.host); err == nil {
		n.modeOf(context.Background()) // an address: nothing to look up
	}
	return n, nil
}

// brief says whether messages are brief, looking the destination's name up
// only when that decides it.
func (n *Notifier) brief(ctx context.Context) bool {
	if n.cfg.Brief || !n.cfg.BriefOutsideLAN {
		return n.cfg.Brief
	}
	return n.modeOf(ctx).Brief
}

// modeOf is how much messages say and whether the destination is outside
// the LAN, looking its name up first when that is not known yet. The lookup
// is bounded by ctx and by resolveTimeout, and its answer is kept; a name
// that does not resolve in time counts as outside the LAN. A lookup cut
// short by ctx counts as outside for this caller only, and is not kept.
// Automatic full messages also check and pin the dial address on every
// new connection (lanTransport); cached classification cannot authorize
// sending private text to a later public DNS answer.
func (n *Notifier) modeOf(ctx context.Context) Mode {
	if m := n.mode.Load(); m != nil {
		return *m
	}
	n.lookMu.Lock()
	defer n.lookMu.Unlock()
	if m := n.mode.Load(); m != nil {
		return *m
	}
	lan, where := onLAN(ctx, n.host)
	m := Mode{Outside: !lan, Where: where}
	if n.cfg.BriefOutsideLAN {
		m.Brief, m.Auto = !lan, true
	}
	if ctx.Err() == nil {
		n.mode.Store(&m)
	}
	return m
}

// onLAN reports whether host is on the LAN, and why: an IP literal in a
// private, loopback, link-local or unique local range, or a name that
// resolves only to such addresses, looked up within ctx and resolveTimeout.
// One that does not resolve in time counts as outside.
func onLAN(ctx context.Context, host string) (bool, string) {
	if a, err := netip.ParseAddr(host); err == nil {
		if r := lanRange(a); r != "" {
			return true, "a " + r + " address"
		}
		return false, "a public address"
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	addrs, err := lookupIP(ctx, host)
	if err != nil || len(addrs) == 0 {
		return false, "its name did not resolve"
	}
	for _, a := range addrs {
		if lanRange(a) == "" {
			return false, "its name resolves to a public address"
		}
	}
	return true, "its name resolves only to LAN addresses"
}

// lanRange names the LAN range a is in, or "" for any other address.
func lanRange(a netip.Addr) string {
	a = a.Unmap()
	switch {
	case a.IsLoopback():
		return "loopback"
	case a.IsPrivate() && a.Is4():
		return "private"
	case a.IsPrivate():
		return "unique local"
	case a.IsLinkLocalUnicast():
		return "link-local"
	}
	return ""
}

// Carry returns the notifier to use in place of old once settings are
// saved, so a save never resets the alert budget. With the same alert
// settings that is old itself: nothing is looked up again and nothing
// changes. With new ones (another destination, kind, token or level) it is
// n, which takes over old's budget whole: the messages sent this hour
// still count against the cap, the changes the cap held back are still
// reported with the next message, the open problems still get their
// recovery, and the security events waiting for their summary still wait,
// with the time of the last summary, so no second one goes out inside the
// hour (but the pause after a failed summary ends: the new destination is
// tried at once). The cap limits what one Queue Goblin sends in an hour; a new destination
// does not reset what it has sent. A send still running on old counts in
// the same budget. n nil (alerts now off) gives nil; old nil gives n.
func (n *Notifier) Carry(old *Notifier) *Notifier {
	if n == nil || old == nil {
		return n
	}
	if n.cfg.same(old.cfg) {
		return old
	}
	n.budget = old.budget
	// The pause after a failed summary was about the old destination: the
	// new one is tried at once (still within the hourly budget).
	n.mu.Lock()
	n.sec.tried, n.sec.fails = time.Time{}, 0
	n.mu.Unlock()
	return n
}

// same reports whether c and o are the same settings. Every field is
// compared (a test fails when a field is added and not compared).
func (c Config) same(o Config) bool {
	return c.Kind == o.Kind && c.URL.Value() == o.URL.Value() && c.Token.Value() == o.Token.Value() && c.Min == o.Min &&
		c.Changes == o.Changes && c.Brief == o.Brief && c.BriefOutsideLAN == o.BriefOutsideLAN && c.Link == o.Link &&
		c.MaxPerHour == o.MaxPerHour
}

// Describe names the destination without its path or token, for logs.
func (n *Notifier) Describe() string { return n.cfg.Kind + " at " + n.dest.Host }

// Mode says how much messages say, and why. For a destination named by a
// host name, unless messages are brief by setting, the first call (or the
// first send, when the destination decides) looks the name up, for at most
// 3 s; never call it while holding a lock others wait on.
func (n *Notifier) Mode() Mode { return n.modeOf(context.Background()) }

// FullOutsideLAN reports whether alerts send full messages (names, paths
// and links) to a destination outside the LAN, such as ntfy.sh or Discord:
// that happens only when brief messages are switched off by setting
// (QUEUE_GOBLIN_NOTIFY_BRIEF=0). It is the signal for a warning that stays
// visible while that is on (design D7). It never looks anything up and
// never waits: until the destination's name has been looked up (Mode does
// it), full messages by setting count as outside. A nil Notifier (alerts
// off) gives false.
func (n *Notifier) FullOutsideLAN() bool {
	if n == nil || n.cfg.Brief || n.cfg.BriefOutsideLAN {
		return false
	}
	if m := n.mode.Load(); m != nil {
		return m.Outside
	}
	return true
}

// Message is what one send says.
type Message struct {
	Title    string
	Body     string
	Status   string // the worst status in it ("ok" when everything recovered)
	Priority int    // 1 (min) to 5 (max), ntfy's scale
	Href     string // the page to open
}

// picked are the events worth sending, by kind. eased are problems that
// got better without being fixed (fail to warn): still problems, so never
// sent as "resolved". security events and fix-it actions go to the
// summary.
type picked struct{ problems, eased, recovered, changes, security, actions []journal.Event }

// size counts the events for the check's message.
func (p picked) size() int {
	return len(p.problems) + len(p.eased) + len(p.recovered) + len(p.changes)
}

// failing reports a new failure: the cap never drops it.
func (p picked) failing() bool {
	for _, e := range p.problems {
		if e.To == journal.Fail {
			return true
		}
	}
	return false
}

// pick chooses the events worth sending. The caller holds n.mu.
func (n *Notifier) pick(events []journal.Event) picked {
	min := journal.Rank(n.cfg.Min)
	var p picked
	for _, e := range events {
		if IsSecurity(e) {
			// Always counted, whatever the level, and never tracked.
			p.security = append(p.security, e)
			continue
		}
		if isAction(e) {
			// Counted in the summary, never a problem, whatever its status,
			// From or To; a follow-up is never sent at all.
			if e.Key != journal.KeyActionFollowup {
				p.actions = append(p.actions, e)
			}
			continue
		}
		if e.Initial {
			continue
		}
		was, open := n.open[e.Key]
		switch {
		case e.Kind == journal.KindChange:
			if n.cfg.Changes {
				p.changes = append(p.changes, e)
			}
		case e.To == journal.OK:
			if open || journal.Rank(e.From) >= min {
				p.recovered = append(p.recovered, e)
			}
		case e.Problem():
			// Back where it was after a spell of unknown (warn, unknown,
			// warn) is not new.
			back := open && e.From == journal.Unknown && journal.Rank(e.To) <= journal.Rank(was)
			if journal.Rank(e.To) >= min && !back {
				p.problems = append(p.problems, e)
			}
		case e.To == journal.Unknown && journal.Rank(journal.Unknown) < min:
			// Cannot tell is neither better nor fixed: wait and see.
		case open || journal.Rank(e.From) >= min:
			p.eased = append(p.eased, e)
		}
	}
	return p
}

// track remembers the open problems these events leave. The caller holds
// n.mu.
func (n *Notifier) track(events []journal.Event) {
	min := journal.Rank(n.cfg.Min)
	for _, e := range events {
		if e.Kind != journal.KindStatus || IsSecurity(e) || isAction(e) {
			continue
		}
		_, open := n.open[e.Key]
		switch {
		case e.To == journal.OK:
			delete(n.open, e.Key)
		case e.To == journal.Unknown && journal.Rank(journal.Unknown) < min:
			// keep what it was
		case open || journal.Rank(e.To) >= min:
			if open || len(n.open) < maxOpen {
				n.open[e.Key] = e.To
			}
		}
	}
}

// Compose picks the events worth sending and words one message, or reports
// false when there is nothing to send.
func (n *Notifier) Compose(events []journal.Event) (Message, bool) {
	brief := n.brief(context.Background())
	n.mu.Lock()
	p := n.pick(events)
	n.mu.Unlock()
	return n.word(p, brief, brief)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// word writes the check's message. short leaves names and paths out (only
// counts); notes are added at the end. The link to Queue Goblin is added unless
// messages are brief.
func (n *Notifier) word(p picked, short, brief bool, notes ...string) (Message, bool) {
	problems, eased, recovered, changes := p.problems, p.eased, p.recovered, p.changes
	if p.size() == 0 {
		return Message{}, false
	}
	m := Message{Status: journal.OK, Priority: 2}
	for _, e := range append(append([]journal.Event(nil), problems...), eased...) {
		if journal.Rank(e.To) > journal.Rank(m.Status) {
			m.Status, m.Href = e.To, e.Href
		}
	}
	switch m.Status {
	case journal.Fail:
		m.Priority = 4
	case journal.Warn, journal.Unknown:
		m.Priority = 3
	}
	text := func(e journal.Event, max int) string { return n.clean(shorten(e.Text, max)) }
	switch {
	case len(problems) == 1 && !short:
		m.Title = text(problems[0], 120)
	case len(problems) > 0:
		m.Title = "Queue Goblin: " + plural(len(problems), "new problem", "new problems")
	case len(eased) == 1 && !short:
		m.Title = text(eased[0], 120)
	case len(eased) > 0:
		m.Title = "Queue Goblin: " + plural(len(eased), "problem is less severe", "problems are less severe")
	case len(recovered) > 0:
		m.Title = "Queue Goblin: " + plural(len(recovered), "problem resolved", "problems resolved")
		if len(recovered) == 1 && !short {
			m.Title = text(recovered[0], 120)
		}
		m.Href = recovered[0].Href
	case len(changes) == 1 && !short:
		m.Title = text(changes[0], 120)
		m.Href = changes[0].Href
	default:
		m.Title = "Queue Goblin: " + plural(len(changes), "change", "changes")
		m.Href = changes[0].Href
	}
	var lines []string
	if short {
		if len(problems) > 0 {
			lines = append(lines, plural(len(problems), "new problem", "new problems")+".")
		}
		if len(eased) > 0 {
			lines = append(lines, plural(len(eased), "problem is less severe", "problems are less severe")+".")
		}
		if len(recovered) > 0 {
			lines = append(lines, plural(len(recovered), "problem resolved", "problems resolved")+".")
		}
		if len(changes) > 0 {
			lines = append(lines, plural(len(changes), "setting or version change", "setting or version changes")+".")
		}
	} else if all := append(append(append(append([]journal.Event(nil), problems...), eased...), recovered...), changes...); len(all) > 1 || len([]rune(all[0].Text)) > 120 {
		// One short event is already the title.
		for i, e := range all {
			if i == maxLines {
				lines = append(lines, fmt.Sprintf("And %d more; see Queue Goblin's History.", len(all)-maxLines))
				break
			}
			lines = append(lines, "- "+text(e, 300))
		}
	}
	for _, note := range notes {
		if note != "" {
			lines = append(lines, note)
		}
	}
	m.Href = n.linkTo(m.Href, short, brief)
	if m.Href != "" {
		lines = append(lines, m.Href)
	}
	m.Body = strings.Join(lines, "\n")
	return m, true
}

// linkTo is the address of Queue Goblin's page href, or of its History when
// short; "" when there is no link or messages are brief.
func (n *Notifier) linkTo(href string, short, brief bool) string {
	if n.link == nil || brief {
		return ""
	}
	target := *n.link
	target.Path = strings.TrimRight(target.Path, "/") + "/history"
	if href != "" && !short {
		target.Path = strings.TrimRight(n.link.Path, "/") + href
	}
	return target.String()
}

// Send composes and sends one message for these events, trying again
// briefly when the destination cannot be reached or answers with a server
// error, and then a security summary when one is due (see the package
// comment). It returns nil when there was nothing to send, and ErrCapped
// when the hourly cap dropped the message. With no events it still sends a
// security summary that is due.
func (n *Notifier) Send(ctx context.Context, events []journal.Event) error {
	brief := n.brief(ctx)
	n.mu.Lock()
	p := n.pick(events)
	n.track(events)
	for _, e := range p.security {
		n.sec.add(e)
	}
	for _, e := range p.actions {
		n.sec.addAction(e)
	}
	n.mu.Unlock()
	return errors.Join(n.sendCheck(ctx, p, brief), n.sendSecurity(ctx, brief))
}

// summaryNote ends a failure's summary sent past the cap.
const summaryNote = "Queue Goblin's hourly alert limit is reached, so this is a summary: open Queue Goblin for details."

// sendCheck sends the check's message within the cap, or past it as a
// summary when it has a new failure.
func (n *Notifier) sendCheck(ctx context.Context, p picked, brief bool) error {
	if p.size() == 0 {
		return nil
	}
	slot, last, held, ok := n.reserve(p)
	if !ok && !p.failing() {
		return ErrCapped
	}
	var m Message
	if ok {
		lastNote := ""
		if last {
			lastNote = fmt.Sprintf("(Queue Goblin sends at most %d alerts an hour. Later warnings and changes this hour are only in its History; a new failure still comes, as a summary.)", n.cfg.MaxPerHour)
		}
		m, _ = n.word(p, brief, brief, heldNote(held), lastNote)
	} else {
		m, _ = n.word(p, true, brief, heldNote(held), summaryNote)
	}
	err := n.retry(ctx, m)
	if err != nil {
		n.mu.Lock()
		n.held += held // still not sent
		n.mu.Unlock()
		if ok {
			n.release(slot) // only delivered messages count
		}
	}
	return err
}

func heldNote(held int) string {
	if held == 0 {
		return ""
	}
	return plural(held, "earlier change was", "earlier changes were") + " not sent (hourly alert limit); see Queue Goblin's History."
}

// Due reports whether the summary (security events and fix-it actions)
// can go out now, so a check with no new events still sends the events
// held since the last one.
func (n *Notifier) Due() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.securityDue()
}

// NextSummary says when the next summary may go out and whether one is
// waiting (security events or fix-it actions held since the last one).
// The time is now when it is due already; otherwise an hour after the last
// summary, or the end of the pause after a failed one, whichever is later
// (never now while either holds, so Due agrees); zero when nothing waits.
// The actions backend sets one timer for it that calls Send(ctx, nil) when
// Due (S19), so a fix-it action reaches an alert within an hour whatever
// the refresh interval, and a destination that refuses is asked again only
// after the pause.
func (n *Notifier) NextSummary() (at time.Time, waiting bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.sec.waiting() {
		return time.Time{}, false
	}
	return n.sec.next(n.now()), true
}

// securityDue: the caller holds n.mu.
func (n *Notifier) securityDue() bool {
	now := n.now()
	return n.sec.waiting() && !n.sec.next(now).After(now)
}

// sendSecurity sends the summary (security events and fix-it actions) when
// one is due: at most one an hour, counting every one since the last.
func (n *Notifier) sendSecurity(ctx context.Context, brief bool) error {
	n.mu.Lock()
	if !n.securityDue() {
		n.mu.Unlock()
		return nil
	}
	s := n.sec
	n.sec = security{last: n.now()}
	n.mu.Unlock()

	m := n.summary(s, brief)
	err := n.retry(ctx, m)
	if err != nil {
		// Not delivered: keep them for the next try, with what came since,
		// after a pause.
		n.mu.Lock()
		next := n.sec
		n.sec = s
		n.sec.merge(next)
		n.sec.tried, n.sec.fails = n.now(), s.fails+1
		n.mu.Unlock()
	}
	return err
}

// summary words the hourly summary: the fix-it actions as counts per verb
// (in brief and full messages alike, never their text), then the security
// events: their texts in full messages (fixed for the fix-it ones), counts
// in brief ones.
func (n *Notifier) summary(s security, brief bool) Message {
	acts := s.actionCount()
	var m Message
	switch {
	case acts == 0:
		m.Title = "Queue Goblin: " + plural(s.count, "security event", "security events")
	case s.count == 0:
		m.Title = "Queue Goblin: " + plural(acts, "fix-it action", "fix-it actions") + " ran"
	default:
		m.Title = "Queue Goblin: " + plural(acts, "fix-it action", "fix-it actions") + ", " + plural(s.count, "security event", "security events")
	}
	m.Status = journal.Info
	if acts > 0 && s.actionStatus != "" {
		m.Status = s.actionStatus
	}
	if s.count > 0 && journal.Rank(s.status) > journal.Rank(m.Status) {
		m.Status = s.status
	}
	switch m.Status {
	case journal.Fail:
		m.Priority = 4
	case journal.Warn, journal.Unknown:
		m.Priority = 3
	default:
		m.Priority = 2
	}
	var lines []string
	if acts > 0 {
		var verbs []string
		for i, v := range actionVerbs {
			if c := s.actions[i]; c > 0 {
				verbs = append(verbs, plural(c, v.one, v.many))
			}
		}
		lines = append(lines, plural(acts, "fix-it action", "fix-it actions")+": "+strings.Join(verbs, ", ")+".")
	}
	switch {
	case s.count == 0:
	case brief:
		if s.refused > 0 {
			lines = append(lines, plural(s.refused, "wrong password on a fix-it action", "wrong passwords on fix-it actions")+".")
		}
		if s.ended > 0 {
			lines = append(lines, plural(s.ended, "session signed out after 3 wrong passwords", "sessions signed out after 3 wrong passwords")+".")
		}
		if other := s.count - s.refused - s.ended; other > 0 && other == s.count {
			lines = append(lines, plural(other, "security event", "security events")+" since the last summary.")
		} else if other > 0 {
			lines = append(lines, plural(other, "other security event", "other security events")+" since the last summary.")
		}
	default:
		for _, t := range s.texts {
			lines = append(lines, "- "+n.clean(shorten(t, 300)))
		}
		if more := s.count - len(s.texts); more > 0 {
			lines = append(lines, fmt.Sprintf("And %d more.", more))
		}
	}
	if acts == 0 {
		lines = append(lines, "Queue Goblin sends at most one security summary an hour: open Queue Goblin for details.")
	} else {
		lines = append(lines, "Queue Goblin sends at most one summary an hour: open Queue Goblin for details.")
	}
	if m.Href = n.linkTo("", true, brief); m.Href != "" {
		lines = append(lines, m.Href)
	}
	m.Body = strings.Join(lines, "\n")
	return m
}

// retry delivers m, trying again after each pause in n.wait while the
// failure may pass and the context leaves time for it.
func (n *Notifier) retry(ctx context.Context, m Message) error {
	for i := 0; ; i++ {
		err := n.deliver(ctx, m)
		if err == nil || !passing(err) || i >= len(n.wait) || ctx.Err() != nil {
			return err
		}
		pause := n.wait[i]
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < pause+time.Second {
			return err
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

// statusError is a destination's error answer.
type statusError struct {
	dest string
	code int
}

func (e statusError) Error() string {
	return fmt.Sprintf("notify: %s answered HTTP %d", e.dest, e.code)
}

// passing reports a failure worth another try: no answer, too many
// requests, or a server error. Other answers (a wrong token, a wrong
// address) will not change.
func passing(err error) bool {
	var se statusError
	if errors.As(err, &se) {
		return se.code == http.StatusTooManyRequests || se.code >= 500
	}
	return !errors.Is(err, errBuild)
}

var errBuild = errors.New("notify: cannot build the request")

// Test sends a test message, for `queue-goblin notify-test`.
func (n *Notifier) Test(ctx context.Context) error {
	m := Message{Title: "Queue Goblin test message", Body: "If you can read this, Queue Goblin's alerts reach you.", Status: journal.OK, Priority: 2}
	if n.link != nil && !n.brief(ctx) {
		m.Href = n.link.String()
		m.Body += "\n" + m.Href
	}
	return n.deliver(ctx, m)
}

// reserve applies the hourly cap to the check's message p. Within it, it
// holds a place, says whether it is the last one this hour (which says so)
// and takes the count of changes dropped since the last message. Past it
// (ok false), p is dropped and counted, unless it has a new failure: its
// summary goes out anyway and takes the count.
func (n *Notifier) reserve(p picked) (slot time.Time, last bool, held int, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	keep := n.sent[:0]
	for _, t := range n.sent {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	n.sent = keep
	if len(n.sent) >= n.cfg.MaxPerHour {
		if !p.failing() {
			n.held += p.size()
			return time.Time{}, false, 0, false
		}
		held, n.held = n.held, 0
		return time.Time{}, false, held, false
	}
	n.sent = append(n.sent, now)
	held, n.held = n.held, 0
	return now, len(n.sent) == n.cfg.MaxPerHour, held, true
}

// release gives back a place that was not used: the message failed.
func (n *Notifier) release(slot time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, t := range n.sent {
		if t.Equal(slot) {
			n.sent = append(n.sent[:i], n.sent[i+1:]...)
			return
		}
	}
}

func (n *Notifier) deliver(ctx context.Context, m Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Gotify refuses an empty message, and ntfy shows "triggered": one
	// short alert is its title, so the title is the text too.
	text := m.Body
	if text == "" {
		text = m.Title
	}
	var (
		body  []byte
		ctype = "application/json"
		dest  = *n.dest
		hdr   = http.Header{}
	)
	switch n.cfg.Kind {
	case Ntfy:
		// JSON publishing to the server root, so titles may hold any text.
		dir, topic := path.Split(strings.TrimRight(dest.Path, "/"))
		dest.Path = dir
		msg := map[string]any{"topic": topic, "title": headerSafe(m.Title), "message": text, "priority": m.Priority,
			"tags": []string{map[string]string{journal.Fail: "rotating_light", journal.Warn: "warning", journal.Unknown: "grey_question",
				journal.OK: "white_check_mark", journal.Info: "information_source"}[m.Status]}}
		if m.Href != "" {
			msg["click"] = m.Href
		}
		body, _ = json.Marshal(msg)
		if tok := n.cfg.Token.Value(); tok != "" {
			hdr.Set("Authorization", "Bearer "+tok)
		}
	case Gotify:
		dest.Path = strings.TrimRight(dest.Path, "/") + "/message"
		hdr.Set("X-Gotify-Key", n.cfg.Token.Value())
		body, _ = json.Marshal(map[string]any{"title": m.Title, "message": text, "priority": m.Priority * 2})
	case Discord:
		content := "**" + m.Title + "**"
		if m.Body != "" {
			content += "\n" + m.Body
		}
		body, _ = json.Marshal(map[string]any{"content": shorten(content, 1900), "allowed_mentions": map[string]any{"parse": []string{}}})
	default:
		body, _ = json.Marshal(map[string]any{"title": m.Title, "message": text, "status": m.Status, "priority": m.Priority, "link": m.Href, "source": "queue-goblin"})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dest.String(), bytes.NewReader(body))
	if err != nil {
		return errBuild
	}
	req.Header = hdr
	req.Header.Set("Content-Type", ctype)
	start := time.Now()
	hc := *n.hc
	if n.cfg.BriefOutsideLAN && !n.brief(ctx) {
		hc.Transport = lanTransport
	}
	resp, err := hc.Do(req)
	calllog.CallHost(n.cfg.Kind, req, resp, err, start) // the path can be a secret
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL can hold a webhook secret
		}
		return fmt.Errorf("notify: sending to %s failed: %w", n.Describe(), err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return statusError{n.Describe(), resp.StatusCode}
	}
	return nil
}

// clean makes text from the stack safe to place in a message: control
// characters (a newline would split a line) become spaces, and for Discord
// its markdown is escaped, so a title cannot become a link or a heading.
func (n *Notifier) clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029:
			b.WriteByte(' ')
		case n.cfg.Kind == Discord && strings.ContainsRune("\\*_~`|<>#[]", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// headerSafe keeps a title fit for an HTTP header: one line, printable.
func headerSafe(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return shorten(s, 200)
}

func shorten(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
