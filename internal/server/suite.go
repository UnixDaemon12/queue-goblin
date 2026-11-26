package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
)

// Pairing with the suite's other tools (homelab/1), the server's
// side: the suite guard in front of every route, Paired tools (/paired)
// and the Allow screen (/pairing). The protocol is the provider's
// (internal/suite/provider); this file only mounts it and draws its two
// pages. Both are admin pages, every write needs the password and the
// CSRF token, and with pairing off (Deps.Suite nil) every write is an
// unknown path and the pages say why.
//
// Opening a window and Allow need HTTPS on this page (Provider.SecureUI:
// no loopback exception, QUEUE_GOBLIN_ALLOW_HTTP never applies), and neither is
// possible under QUEUE_GOBLIN_UI_LOCKDOWN: the CLI does both (queue-goblin pairs).
// Resume gives a dormant pairing its access back, so under lockdown it is
// the CLI's too (queue-goblin pairs resume). Deny, Close, Revoke and Disconnect
// all only take access away, so they work under lockdown and over any
// connection a session works on.

// handlerFor is Handler for a route table: the suite guard first, then the
// exact router. The guard claims a request when its raw target or its
// decoded path starts with /api/suite (4.1), before the router or any
// other handler sees it, so a route registered in the table under
// /api/suite is never reached.
func (s *Server) handlerFor(table []routeEntry) http.Handler {
	return s.suiteFront(s.router(table))
}

// suiteFront is the suite guard with secure's headers: a claimed
// request's answer carries the same security headers as every other
// answer, but its body read is the guard's own plain bounded read, never
// secure's http.MaxBytesReader (4.1). Any other request goes on to next
// (secure, then the router) untouched; its claim check allocates nothing.
func (s *Server) suiteFront(next http.Handler) http.Handler {
	g := provider.Guard(s.deps.Suite, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if provider.Claims(r) {
			s.secureHeaders(w, r)
		}
		g.ServeHTTP(w, r)
	})
}

// Fixed texts of the pairing pages.
const (
	pairingLocked    = "Pairing is locked (QUEUE_GOBLIN_UI_LOCKDOWN). Use the CLI on the server: queue-goblin pairs."
	pairingNeedsTLS  = "Pairing needs HTTPS. Reach Queue Goblin over HTTPS, or use the CLI on the server: queue-goblin pairs."
	pairingNotSaved  = "Queue Goblin could not save the pairing records, so nothing changed. See the log."
	pairingNotWaited = "That request is no longer waiting. Reload the page."
	pairingNoPair    = "That pairing is no longer listed. Reload the page."
	pairingConfirm   = "Tick the box to confirm."
	pairingTooLong   = "A field is too long. Nothing changed."
)

// pairingPassword is the pairing forms' password check (checkPassword).
var pairingPassword = pwForm{what: "a pairing change"}

// pairingErrors are the provider's refusals the pages show, by error, with
// their status. Anything else is a failed write (pairingNotSaved).
var pairingErrors = []struct {
	err    error
	status int
	text   string
}{
	{provider.ErrLockdown, http.StatusForbidden, pairingLocked},
	{provider.ErrNeedsHTTPS, http.StatusForbidden, pairingNeedsTLS},
	{provider.ErrWindowOpen, http.StatusConflict, "A pairing window is already open. Close it first."},
	{provider.ErrNotAllowed, http.StatusBadRequest, "That address is not in QUEUE_GOBLIN_ALLOWED_HOSTS. Use one of its addresses, exactly."},
	{provider.ErrAddress, http.StatusBadRequest, "Enter the address as https://host or https://host:port, nothing more."},
	{provider.ErrNoAddress, http.StatusBadRequest, "Enter the address the other tool will use."},
	{provider.ErrOnlyFrom, http.StatusBadRequest, "Only accept from: enter one IP address or a CIDR range."},
	{provider.ErrWrongWords, http.StatusBadRequest, "Those are not the three words the other tool shows. Type them again."},
	{provider.ErrWordsCancelled, http.StatusConflict, "The words did not match three times, so the pairing is cancelled and the window closed. Someone may have the code."},
	{provider.ErrChoice, http.StatusBadRequest, "This name or key is already paired. Choose Replace or Add as a second instance."},
	{provider.ErrNotOffered, http.StatusBadRequest, "A ticked feature is not offered by this version."},
	{provider.ErrNoPending, http.StatusConflict, pairingNotWaited},
	{provider.ErrNoPair, http.StatusConflict, pairingNoPair},
	{provider.ErrRequestChanged, http.StatusConflict, "The request changed: review again."},
	{provider.ErrVia, http.StatusInternalServerError, pairingNotSaved},
}

// pairingRefusal is the status and text for err.
func pairingRefusal(err error) (int, string) {
	for _, e := range pairingErrors {
		if errors.Is(err, e.err) {
			return e.status, e.text
		}
	}
	return http.StatusInternalServerError, pairingNotSaved
}

// pairingFieldMax are the pairing forms' fields and their most characters
// (B118), checked here as well as by maxlength: secure's 16 KiB body cap
// alone would let a words entry of thousands reach the provider.
var pairingFieldMax = map[string]int{"address": 300, "only_from": 64, "words": 200, "id": 64, "pair": 64, "shown": 32}

// pairingTooLongForm reports a pairing form with a field over its most.
func pairingTooLongForm(r *http.Request) bool {
	_ = r.ParseForm() // already parsed by the CSRF check; a no-op then
	for name, most := range pairingFieldMax {
		for _, v := range r.PostForm[name] {
			if utf8.RuneCountInString(v) > most {
				return true
			}
		}
	}
	return false
}

// suiteOn answers an unknown path for a pairing write while pairing is
// off, and reports whether it is on.
func (s *Server) suiteOn(w http.ResponseWriter, r *http.Request) bool {
	if s.deps.Suite == nil {
		http.NotFound(w, r)
		return false
	}
	return true
}

// --- Paired tools ----------------------------------------------------------

// pairedView is the Paired tools page.
type pairedView struct {
	Off     string     // why pairing is off; "" when it is on
	Pairs   []pairCell // live pairings, oldest first
	Ended   []pairCell // revoked or replaced
	Waiting int        // requests waiting for Allow
	Window  bool       // a pairing window is open
	// Leads: a pairing is not active, so each cell shows its shape (a
	// check while active); all active, none shows one (calm when fine).
	Leads bool
	// Needs is pairing's one Needs-you item, as its badge and the Overview
	// count it (suiteAttention): its alerts of the last 7 days, newest
	// first; nil without any.
	Needs *pairNeeds
	Wrong string // the form whose password was wrong: "pair:" and a pair ID, "all" or "dismiss"
	// Activity is the newest pairing audit records the journal keeps
	// (lane P7, routes_pairaudit.go), newest first.
	Activity []pairActivity
}

// pairNeeds is pairing's Needs-you item on Paired tools: one cell for one
// alert; for more, one fold whose title is the Overview's ("3 pairing
// alerts this week") and whose list has each alert once, a cell each.
type pairNeeds struct {
	Title, Facts string
	Alerts       []pairAlert
	Upto         string // the newest alert's time, for Dismiss: nanoseconds since 1970
}

// pairAlert is one alert: the other tool's name, then what happened and
// when, without the name again ("Never confirmed, removed · 04:00").
type pairAlert struct {
	Who   string
	Facts string
	At    time.Time
}

// softwareName is another tool's self-declared software id as a name: its
// first letter upper case ("atlas" is "Atlas"); the page escapes it.
func softwareName(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// shortAuthority is a window's address without the default port of its
// scheme: "https://queue-goblin.invented.lan:443" is "https://queue-goblin.invented.lan".
func shortAuthority(a string) string {
	u, err := url.Parse(a)
	if err != nil || u.Host == "" || u.Path != "" {
		return a
	}
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		return strings.TrimSuffix(a, ":"+u.Port())
	}
	return a
}

// pairNeedsOf groups pairing's alerts as one item (roadmap 1.8 rule 8).
func pairNeedsOf(needs []SuiteNeed) *pairNeeds {
	if len(needs) == 0 {
		return nil
	}
	n := &pairNeeds{}
	for _, e := range needs {
		what := strings.TrimSuffix(strings.TrimSpace(e.Text), ".")
		if rest, ok := strings.CutPrefix(what, e.Who+" "); ok && e.Who != "" {
			what = rest
		}
		if r, size := utf8.DecodeRuneInString(what); size > 0 {
			what = string(unicode.ToUpper(r)) + what[size:]
		}
		who := e.Who
		if who == "" {
			who = "Pairing"
		}
		n.Alerts = append(n.Alerts, pairAlert{Who: who, Facts: what, At: e.At})
	}
	n.Upto = strconv.FormatInt(needs[0].At.UnixNano(), 10)
	n.Title = fmt.Sprintf("%d pairing alerts this week", len(n.Alerts))
	n.Facts = "Newest: " + n.Alerts[0].Who
	return n
}

// pairCell is one pairing on Paired tools.
type pairCell struct {
	provider.PairView
	Word, Class string // the state's word and chip class; "" while active
}

// pairStates are the words and classes of each pair state but active:
// one word each, so a name keeps its room on a phone. Unconfirmed is
// "awaiting first use" (3.7): the other tool has not called yet.
var pairStates = map[string][2]string{
	"awaiting": {"Unconfirmed", "info"},
	"frozen":   {"Frozen", "fail"},
	"dormant":  {"Dormant", "unknown"},
	"replaced": {"Replaced", "unknown"},
	"re-pair":  {"Re-pair", "warn"},
	"revoked":  {"Revoked", "unknown"},
}

func (s *Server) pairedData(wrong string) pairedView {
	v := pairedView{Off: s.deps.SuiteOff, Wrong: wrong}
	p := s.deps.Suite
	if p == nil {
		if v.Off == "" {
			v.Off = "Pairing is off."
		}
		// H14: alerts the journal kept from before (pairing on then)
		// still show here with Dismiss, as on the Overview, so none is
		// stuck there unseen for 7 days.
		if s.deps.SuiteLog != nil {
			v.Needs = pairNeedsOf(s.deps.SuiteLog.Needs())
		}
		return v
	}
	v.Off = ""
	if s.deps.SuiteLog != nil {
		v.Needs = pairNeedsOf(s.deps.SuiteLog.Needs())
		v.Activity = pairActivityOf(s.deps.SuiteLog.Records(pairingActivityShown))
	}
	for _, pv := range p.Pairs() {
		c := pairCell{PairView: pv}
		if st, ok := pairStates[pv.State]; ok {
			c.Word, c.Class = st[0], st[1]
		}
		if pv.State == "revoked" || pv.State == "replaced" {
			v.Ended = append(v.Ended, c)
		} else {
			v.Pairs = append(v.Pairs, c)
			v.Leads = v.Leads || c.Class != ""
		}
	}
	if v.Leads {
		for i := range v.Pairs {
			if v.Pairs[i].Class == "" {
				v.Pairs[i].Class = "ok" // a check where the list mixes states
			}
		}
	}
	for _, pe := range p.Pending() {
		if pe.Outcome == "pending" {
			v.Waiting++
		}
	}
	_, v.Window = p.Window()
	return v
}

func (s *Server) pairedPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.renderPaired(w, r, v, http.StatusOK, "", "")
}

func (s *Server) renderPaired(w http.ResponseWriter, r *http.Request, v viewer, status int, msg, wrong string) {
	s.render(w, r, "paired", status, page{Title: "Paired tools", Nav: "paired", CSRF: v.sess.CSRF, Error: msg, Data: s.pairedData(wrong)})
}

// pairedWrite is a Paired tools form: pairing on, the password, then do;
// a refusal redraws the page with its banner, success goes back to it
// with the flash done gives.
func (s *Server) pairedWrite(w http.ResponseWriter, r *http.Request, v viewer, wrong string, do func(p *provider.Provider) (string, error)) {
	if !s.suiteOn(w, r) {
		return
	}
	s.pairedConfirm(w, r, v, wrong, do)
}

// pairedConfirm is pairedWrite past its pairing-on check: the password,
// then do (its provider nil when pairing is off).
func (s *Server) pairedConfirm(w http.ResponseWriter, r *http.Request, v viewer, wrong string, do func(p *provider.Provider) (string, error)) {
	fail := func(status int, msg string) {
		mark := ""
		if status == http.StatusUnauthorized {
			mark = wrong
		}
		s.renderPaired(w, r, v, status, msg, mark)
	}
	if pairingTooLongForm(r) {
		fail(http.StatusBadRequest, pairingTooLong)
		return
	}
	if !s.confirmPassword(w, r, v, pairingPassword, fail) {
		return
	}
	done, err := do(s.deps.Suite)
	if err != nil {
		s.deps.Logf("warn", "a pairing change from %s was refused: %s", s.clientAddr(r), redact.Error(err))
		fail(pairingRefusal(err))
		return
	}
	s.flashes.add(v.key(), action.BannerOK, done)
	http.Redirect(w, r, "/paired", http.StatusSeeOther)
}

func (s *Server) pairedRevokePost(w http.ResponseWriter, r *http.Request, v viewer) {
	pair := r.PostFormValue("pair")
	s.pairedWrite(w, r, v, pairMark+pair, func(p *provider.Provider) (string, error) {
		name := pairName(p, pair)
		if err := p.Revoke(pair); err != nil {
			return "", err
		}
		s.deps.Logf("info", "a pairing was revoked from %s", s.clientAddr(r))
		return "Revoked " + name + ". Remove Queue Goblin on " + name + " too.", nil
	})
}

// pairedResumePost resumes a dormant pairing (6.4). It gives access back,
// so it is refused under lockdown before the password is asked, like
// opening a window and Allow.
func (s *Server) pairedResumePost(w http.ResponseWriter, r *http.Request, v viewer) {
	if !s.suiteOn(w, r) {
		return
	}
	if s.cfg.Lockdown {
		s.renderPaired(w, r, v, http.StatusForbidden, pairingLocked, "")
		return
	}
	pair := r.PostFormValue("pair")
	s.pairedWrite(w, r, v, pairMark+pair, func(p *provider.Provider) (string, error) {
		if err := p.Resume(pair); err != nil {
			return "", err
		}
		return "Resumed " + pairName(p, pair) + ".", nil
	})
}

func (s *Server) pairedDisconnectPost(w http.ResponseWriter, r *http.Request, v viewer) {
	if !s.suiteOn(w, r) {
		return
	}
	if r.PostFormValue("confirm") != "1" {
		s.renderPaired(w, r, v, http.StatusBadRequest, pairingConfirm, "")
		return
	}
	s.pairedWrite(w, r, v, "all", func(p *provider.Provider) (string, error) {
		if err := p.DisconnectAll(); err != nil {
			return "", err
		}
		s.deps.Logf("warn", "Disconnect all: every pairing ended and Queue Goblin's pairing key was replaced, from %s", s.clientAddr(r))
		return "Every pairing ended and Queue Goblin's pairing key was replaced. Remove Queue Goblin on each tool too.", nil
	})
}

// pairMark starts the wrong-password mark of a pairing's form, so no pair
// ID typed in a form can be another form's mark ("all", "dismiss").
const pairMark = "pair:"

// pairName is a pairing's name for a flash, or "the tool".
func pairName(p *provider.Provider, pair string) string {
	for _, pv := range p.Pairs() {
		if pv.PairID == pair {
			return pv.Name
		}
	}
	return "the tool"
}

// --- the Allow screen -------------------------------------------------------

// pairingView is the Allow screen: a window to open, the open window, the
// requests waiting for Allow.
type pairingView struct {
	Off       string      // why pairing is off; "" when it is on
	Secure    bool        // this page came over HTTPS: the window and Allow can be used
	Code      hidden.Text // the code, only in the answer to the POST that opened the window
	CodeUntil time.Time
	Window    *provider.WindowView
	Address   string   // the address the other tool will use, prefilled
	Addresses []string // QUEUE_GOBLIN_ALLOWED_HOSTS, when set
	Waiting   []pendingCell
	Done      []pendingCell // allowed, denied or cancelled, until their time ends
	Never     []string      // what a paired tool never sees
	Wrong     string        // the request whose password or words were wrong
	WrongWhat string        // "password" or "words"
}

// pendingCell is one request.
type pendingCell struct {
	provider.PendingView
	ID       string // the fingerprint without its spaces, for the forms
	OnlyFrom string // the only-from field's prefill: the source when it is an address, else ""
}

// pairingNever is what a paired tool never sees from Queue Goblin, whatever it
// is granted (pairing 3.7, 8). It words the never_returns tokens of every
// bundle this version offers (homelab/1 vocab/views.json: graph's
// title-kind, download-kind and keys; events' titles, release-names,
// paths, indexers and free-text).
var pairingNever = []string{"App keys and passwords", "Queue Goblin's own password and master key",
	"Media and release titles, downloads and file paths", "Indexers and trackers: their names, sites and addresses",
	"Free text: problems are sent as fixed codes only"}

func (s *Server) pairingData(r *http.Request, shown *provider.Opened, wrong, what string) pairingView {
	v := pairingView{Off: s.deps.SuiteOff, Never: pairingNever, Wrong: wrong, WrongWhat: what}
	p := s.deps.Suite
	if p == nil {
		if v.Off == "" {
			v.Off = "Pairing is off."
		}
		return v
	}
	v.Off = ""
	v.Secure = p.SecureUI(r)
	if wv, ok := p.Window(); ok {
		v.Window = &wv
	}
	if shown != nil {
		v.Code, v.CodeUntil = hidden.New(shown.Code.Text()), shown.Expires
	}
	v.Addresses = p.Addresses()
	if a, err := p.DefaultAddress(r); err == nil {
		v.Address = a
	}
	for _, pe := range p.Pending() {
		c := pendingCell{PendingView: pe, ID: strings.ReplaceAll(pe.Fingerprint, " ", "")}
		if _, err := netip.ParseAddr(pe.Source); err == nil {
			c.OnlyFrom = pe.Source // never the via-proxy sentence (section 5)
		}
		if pe.Outcome == "pending" {
			v.Waiting = append(v.Waiting, c)
		} else {
			v.Done = append(v.Done, c)
		}
	}
	return v
}

func (s *Server) pairingPage(w http.ResponseWriter, r *http.Request, v viewer) {
	s.renderPairing(w, r, v, http.StatusOK, "", nil, "", "")
}

func (s *Server) renderPairing(w http.ResponseWriter, r *http.Request, v viewer, status int, msg string, shown *provider.Opened, wrong, what string) {
	s.render(w, r, "pairing", status, page{Title: "Pair a tool", Nav: "paired", CSRF: v.sess.CSRF, Error: msg,
		Data: s.pairingData(r, shown, wrong, what)})
}

// pairingWrite is an Allow-screen form: pairing on; for opening a window
// and Allow (ui), no lockdown and HTTPS; then the password; then do. A
// refusal redraws the page with its banner; success goes back to it with
// the flash done gives.
func (s *Server) pairingWrite(w http.ResponseWriter, r *http.Request, v viewer, ui bool, id string, do func(p *provider.Provider) (string, error)) {
	if !s.suiteOn(w, r) {
		return
	}
	fail := func(status int, msg string) {
		what := ""
		if status == http.StatusUnauthorized {
			what = "password"
		}
		s.renderPairing(w, r, v, status, msg, nil, id, what)
	}
	if ui {
		switch {
		case s.cfg.Lockdown:
			fail(http.StatusForbidden, pairingLocked)
			return
		case !s.deps.Suite.SecureUI(r):
			fail(http.StatusForbidden, pairingNeedsTLS)
			return
		}
	}
	if pairingTooLongForm(r) {
		fail(http.StatusBadRequest, pairingTooLong)
		return
	}
	if !s.confirmPassword(w, r, v, pairingPassword, fail) {
		return
	}
	done, err := do(s.deps.Suite)
	if err != nil {
		s.deps.Logf("warn", "a pairing change from %s was refused: %s", s.clientAddr(r), redact.Error(err))
		status, text := pairingRefusal(err)
		what := ""
		if errors.Is(err, provider.ErrWrongWords) {
			what = "words"
		}
		s.renderPairing(w, r, v, status, text, nil, id, what)
		return
	}
	s.flashes.add(v.key(), action.BannerOK, done)
	http.Redirect(w, r, "/pairing", http.StatusSeeOther)
}

// pairingOpenPost opens the window. Its answer is the only place the code
// is ever shown (pairing 1): this page, drawn for this POST, no-store like
// every answer (secure). Nothing logs it, and the provider erases its own
// copy when the window ends.
func (s *Server) pairingOpenPost(w http.ResponseWriter, r *http.Request, v viewer) {
	if !s.suiteOn(w, r) {
		return
	}
	fail := func(status int, msg string) {
		what := ""
		if status == http.StatusUnauthorized {
			what = "password"
		}
		s.renderPairing(w, r, v, status, msg, nil, "open", what)
	}
	switch {
	case s.cfg.Lockdown:
		fail(http.StatusForbidden, pairingLocked)
		return
	case !s.deps.Suite.SecureUI(r):
		fail(http.StatusForbidden, pairingNeedsTLS)
		return
	case pairingTooLongForm(r):
		fail(http.StatusBadRequest, pairingTooLong)
		return
	}
	if !s.confirmPassword(w, r, v, pairingPassword, fail) {
		return
	}
	o, err := s.deps.Suite.OpenWindowUI(r, provider.OpenRequest{Address: strings.TrimSpace(r.PostFormValue("address")),
		OnlyFrom: strings.TrimSpace(r.PostFormValue("only_from"))})
	if err != nil {
		s.deps.Logf("warn", "a pairing window from %s was refused: %s", s.clientAddr(r), redact.Error(err))
		fail(pairingRefusal(err))
		return
	}
	defer o.Code.Erase()
	s.deps.Logf("info", "a pairing window for %s was opened from %s, until %s", o.Authority, s.clientAddr(r), o.Expires.UTC().Format(time.RFC3339))
	s.renderPairing(w, r, v, http.StatusOK, "", &o, "", "")
}

func (s *Server) pairingClosePost(w http.ResponseWriter, r *http.Request, v viewer) {
	s.pairingWrite(w, r, v, false, "close", func(p *provider.Provider) (string, error) {
		p.CloseWindow()
		return "Window closed. Its code no longer works.", nil
	})
}

// pairingDenyPost denies a request: its own form with its own password
// (marked "deny:" and the ID), never a button of the Allow form, so the
// browser never sends it with the password left empty.
func (s *Server) pairingDenyPost(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PostFormValue("id")
	s.pairingWrite(w, r, v, false, "deny:"+id, func(p *provider.Provider) (string, error) {
		if err := p.Deny(id); err != nil {
			return "", err
		}
		return "Denied.", nil
	})
}

// pairingAllowPost is Allow (3.7): the password, then the consumer's three
// words as typed (a hidden.Text, never kept or shown), the ticked bundles,
// the requested list the form showed (6.4, 12.4.5: Allow approves only
// that list), the replace-or-second choice and the optional address list.
func (s *Server) pairingAllowPost(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PostFormValue("id")
	s.pairingWrite(w, r, v, true, id, func(p *provider.Provider) (string, error) {
		req := provider.AllowRequest{ID: id, Words: hidden.New(r.PostFormValue("words")), Bundles: r.PostForm["bundle"], Shown: r.PostForm["shown"], Via: provider.ViaUI}
		switch r.PostFormValue("choice") {
		case "replace":
			req.Choice = provider.ChoiceReplace
		case "second":
			req.Choice = provider.ChoiceSecond
		}
		if r.PostFormValue("only") == "1" {
			req.OnlyFrom = []string{strings.TrimSpace(r.PostFormValue("only_from"))}
		}
		pv, err := p.Allow(req)
		if err != nil {
			return "", err
		}
		s.deps.Logf("info", "a pairing was allowed from %s", s.clientAddr(r))
		return fmt.Sprintf("Paired with %s. It must confirm on its side within 30 min.", pv.Name), nil
	})
}

// --- Needs you ---------------------------------------------------------------

// pairingHref is where pairing's Needs-you item links.
const pairingHref = "/paired"

// suiteAttention is pairing's Needs-you item for the Overview and the
// badges (accessAttention): the newest alert of the last 7 days, with how
// many there were.
func (s *Server) suiteAttention() []Attention {
	if s.deps.SuiteLog == nil {
		return nil
	}
	needs := s.deps.SuiteLog.Needs()
	if len(needs) == 0 {
		return nil
	}
	text := needs[0].Text
	if len(needs) > 1 {
		text = fmt.Sprintf("%d pairing alerts this week. Newest: %s", len(needs), needs[0].Text)
	}
	return []Attention{{Status: "warn", Who: "Pairing", Text: text, Href: pairingHref, Area: pairingArea, Key: "suite:needs"}}
}

// pairingArea is the Overview group of pairing's alerts; its badge is on
// the Paired tools tab (areaPage).
const pairingArea = "Pairing"

// envAttention is accessAttention without pairing's alerts: Account lists
// only the access settings set in the environment.
func (s *Server) envAttention() []Attention {
	var out []Attention
	for _, a := range s.accessAttention() {
		if a.Area != pairingArea {
			out = append(out, a)
		}
	}
	return out
}
