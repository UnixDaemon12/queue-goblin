package server

// Fix-it actions, the server's side (the actions design, S5 to S14, S20,
// S22 to S25; docs/actions.md): the one route POST /actions with its two
// steps, the handler order with the commit step, the confirmation and
// refusal page (web/action.html), the single-use tickets, the one-shot
// flashes, the per-session wrong-password counter every password form
// shares, and what the pages show about the buttons. The backend
// (cmd/queue-goblin) owns every app call, behind action.Backend; the server
// never imports a writer.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/auth"
)

// The fixed texts of POST /actions (S8). None holds a secret, an app
// message, a title or a download id.
const (
	actionNotFormText = "That form is not one Queue Goblin made. Reload the page."
	actionLockedText  = "Fix-it buttons are locked (QUEUE_GOBLIN_UI_LOCKDOWN). Nothing was sent."
	actionHTTPSText   = "Fix-it buttons need HTTPS. Nothing was sent."
	// actionHTTPSHowTo is the S20 how-to, in httpsNeeded's words.
	actionHTTPSHowTo   = "Put Queue Goblin behind your proxy with TLS, or give it a certificate (QUEUE_GOBLIN_TLS_CERT_FILE). See Account › Connection."
	actionExpiredText  = "This confirmation has expired. Nothing was sent. Start again from the page."
	actionRunningText  = "This action is already running. Nothing more was sent."
	actionGoneText     = "That item is no longer listed. Reload the page. Nothing was sent."
	actionBusyText     = "Queue Goblin is busy with another live check. Try again in a few seconds. Nothing was sent."
	actionFailedText   = "Queue Goblin could not finish this action. Nothing was sent."
	actionAlreadyDone  = "Already done: "  // the replay of a run that was done
	actionTriedAlready = "Tried already: " // the replay of any other run
	actionDoneTail     = "This page updates after the next check."
	actionNothingSent  = " Nothing was sent."
	actionPageTitle    = "Fix-it action"
	actionNothingYet   = "Nothing has been sent yet. Reloading this page only looks again."
	actionSignedOutHdr = "Signed out"

	// The password forms' texts (S25), shared by Settings, the password
	// change and fix-it actions (which add actionNothingSent).
	pwWrongText  = "Your Queue Goblin password is not right."
	pwBusyText   = "Another password check is running. Try again in a few seconds."
	pwFullText   = "Queue Goblin cannot check a password right now: too many sessions ended in the last few minutes. Try again in 10 min."
	signedOutMsg = "Your Queue Goblin password was wrong 3 times, so Queue Goblin signed you out. Sign in again."

	// The two security events (S19): fixed keys, fixed texts with the
	// client's address and nothing else.
	keyActionRefused = "security:action-refused"
	keySessionEnded  = "security:session-ended"

	// What the pages say about the buttons (S3, spec 3.0).
	fixitLockedLine = "Fix-it buttons are locked by QUEUE_GOBLIN_UI_LOCKDOWN."
	fixitHTTPSLine  = "Fix-it buttons need HTTPS: put Queue Goblin behind your proxy with TLS, or give it a certificate (QUEUE_GOBLIN_TLS_CERT_FILE). See Account › Connection."
)

// Deadlines of the two steps (spec 3.0): under the refresh limit and the
// server's 90 s write timeout.
const (
	previewLimit = 30 * time.Second
	runLimit     = 45 * time.Second
)

// ActionGate is what an actions backend may also implement (S23, display):
// the version gate's one line for an app whose version gets no fix-it
// buttons, such as "Queue Goblin's fix-it buttons support Sonarr 4; this Sonarr
// reports 5.0.0.2941.", or "" when its version passes or Queue Goblin does not
// read that app. The pages that hold the app's buttons show the line in
// their place (fixitView.Gate).
type ActionGate interface {
	GateLine(snap *Snapshot, app action.App) string
}

// ActionNotes is what an actions backend may also implement: a short note
// for an app whose version gets fix-it buttons only by an opt-in, such as
// the prerelease opt-in (QUEUE_GOBLIN_ACTIONS_PRERELEASE), or "" for none. The
// pages that hold the app's buttons show it (fixitView.Note).
type ActionNotes interface {
	GateNote(snap *Snapshot, app action.App) string
}

// ActionRefusals is what an actions backend may also implement (S16): the
// server reports there each run refused after its ticket was found, so the
// action log's refused file (actions-refused.jsonl) records it: a wrong
// password (S8 step 9), and a run Run refused while the ticket was not
// used (steps 11 and 12: the live state changed, a limit at the
// reservation). The earlier steps (a form error, a gone target, an
// unknown ticket, an early limit) are never reported. The hook gets the
// ticket store, the posted ticket and the session's key, because the
// record is written only when that session holds that ticket live for t
// (audit.Log.Refused looks it up itself); by names the session by its
// label only; why is fixed text.
type ActionRefusals interface {
	RefusedRun(tickets *action.TicketStore, token, session string, t action.Target, by action.Caller, why *action.Refusal)
}

// initActions makes the fix-it state New needs: the wrong-password counter
// and the flash store always, the tickets and the limits while actions are
// on (a verb set and a backend). It also hooks the session store, so a
// session that ends takes its counter, tickets and flashes with it.
func (s *Server) initActions() error {
	s.strikes = newStrikeGate(func() time.Time { return s.deps.Now() })
	s.flashes = newFlashStore(func() time.Time { return s.deps.Now() })
	s.tickets, s.limits = nil, nil
	if s.actionsOn() {
		t, err := action.NewTicketStore(func() time.Time { return s.deps.Now() })
		if err != nil {
			return err
		}
		s.tickets, s.limits = t, s.deps.ActionLimits
		if s.limits == nil {
			if s.limits, err = action.NewLimiter(action.DefaultSearchBudget, func() time.Time { return s.deps.Now() }); err != nil {
				return err
			}
		}
	}
	s.sessions.Ended = s.sessionEnded
	return nil
}

// actionsOn reports whether QUEUE_GOBLIN_ACTIONS switches a verb on and a
// backend is there (the lockdown stub counts as there).
func (s *Server) actionsOn() bool { return !s.cfg.Actions.Empty() && s.deps.Actions != nil }

// plainHTTP reports a request over plain HTTP from another machine: the
// predicate behind the "Not secure" chip (page.Insecure) and S20.
func (s *Server) plainHTTP(r *http.Request) bool { return !s.secureScheme(r) && !s.local(r) }

// --- sessions --------------------------------------------------------------

// sessionKey names a session in what the server keeps for it (the S25
// counter, tickets, flashes): a digest of its CSRF token, which is made
// once per session and never changes. It is neither the cookie nor the
// token, and cannot be turned back into either.
func sessionKey(csrf string) string {
	if csrf == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("gluarr session key\x00" + csrf))
	return hex.EncodeToString(sum[:])
}

// key is the viewer's session key.
func (v viewer) key() string { return sessionKey(v.sess.CSRF) }

// sessionEnded is the session store's Ended hook: a session that ends, for
// whatever reason (sign-out, a password change, the idle or absolute
// limit, eviction past the cap, S25), is marked ended in the strike
// counter, so a request that passed the guard before cannot guess again,
// and its tickets (S9) and flashes (S10) go at once.
func (s *Server) sessionEnded(sess auth.Session) {
	k := sessionKey(sess.CSRF)
	if k == "" {
		return
	}
	s.strikes.forget(k)
	s.tickets.DropSession(k)
	s.flashes.drop(k)
}

// --- the wrong-password counter (S25) ----------------------------------

// strikeGate is the S25 wrong-password counter (action.Strikes) with the
// server's own count of each session's checks in flight. The count tells
// Begin's refusals apart: a session that has not ended and has no check
// in flight is refused only because the counter's store is full, and gets
// its own answer, never "another password check is running". It never
// prints the session keys it holds.
type strikeGate struct {
	strikes  *action.Strikes
	mu       sync.Mutex
	inflight map[string]int
}

func newStrikeGate(now func() time.Time) *strikeGate {
	st, err := action.NewStrikes(now)
	if err != nil {
		panic("server: the strike counter needs a clock") // only a nil clock fails, and none is given
	}
	return &strikeGate{strikes: st, inflight: map[string]int{}}
}

// String hides the session keys.
func (g *strikeGate) String() string { return "server strikes" }

// GoString gives the same as String.
func (g *strikeGate) GoString() string { return g.String() }

// Format gives the same as String for every verb and flag.
func (g *strikeGate) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, g.String()) }

// LogValue gives the same as String in log/slog.
func (g *strikeGate) LogValue() slog.Value { return slog.StringValue(g.String()) }

// slotWhy is why begin gave no slot.
type slotWhy uint8

const (
	slotOK      slotWhy = iota
	slotBusy            // another check of this session is in flight
	slotFull            // the counter's store is full
	slotGuessed         // the session ended by three wrong passwords
	slotGone            // the session ended otherwise (signed out, password changed)
)

// begin takes a strike slot for one check in session key.
func (g *strikeGate) begin(key string) (*pwSlot, slotWhy) {
	if key == "" {
		return nil, slotGone
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if k, ok := g.strikes.Begin(key); ok {
		g.inflight[key]++
		return &pwSlot{g: g, k: k, key: action.Hide(key)}, slotOK
	}
	switch {
	case g.strikes.EndedByWrongPasswords(key):
		return nil, slotGuessed
	case g.strikes.Ended(key):
		return nil, slotGone
	case g.inflight[key] > 0:
		return nil, slotBusy
	}
	return nil, slotFull
}

// forget marks session key as ended.
func (g *strikeGate) forget(key string) { g.strikes.Forget(key) }

// pwSlot is one check holding a strike slot; one of succeed, fail or
// cancel resolves it. It never prints its session's key.
type pwSlot struct {
	g    *strikeGate
	k    *action.Strike
	key  action.Secret
	done bool
}

// String hides the session's key.
func (p *pwSlot) String() string { return "server password check" }

// GoString gives the same as String.
func (p *pwSlot) GoString() string { return p.String() }

// Format gives the same as String for every verb and flag.
func (p *pwSlot) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, p.String()) }

// LogValue gives the same as String in log/slog.
func (p *pwSlot) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p *pwSlot) settle(f func() bool) bool {
	p.g.mu.Lock()
	defer p.g.mu.Unlock()
	if p.done {
		return false
	}
	p.done = true
	k := p.key.Value()
	if p.g.inflight[k]--; p.g.inflight[k] <= 0 {
		delete(p.g.inflight, k)
	}
	return f()
}

func (p *pwSlot) succeed() { p.settle(func() bool { p.k.Succeed(); return false }) }

// fail reports whether this was the session's third wrong password.
func (p *pwSlot) fail() bool { return p.settle(p.k.Fail) }

func (p *pwSlot) cancel() { p.settle(func() bool { p.k.Cancel(); return false }) }

// pwForm is a form that checks the Queue Goblin password inside a session.
type pwForm struct {
	// what names it in the wrong-password log line: "a settings change
	// from 192.0.2.10 had the wrong password".
	what string
	// action: a fix-it action. Its texts end "Nothing was sent.", its
	// sign-in limit text says signing in is paused too, and each wrong
	// password is a security event (S19).
	action bool
}

// actionPassword is the fix-it actions' password check.
var actionPassword = pwForm{what: "a fix-it action", action: true}

// tail ends a text the form's way.
func (f pwForm) tail(text string) string {
	if f.action {
		return text + actionNothingSent
	}
	return text
}

// pwAnswer is how a password check inside a session ended.
type pwAnswer uint8

const (
	pwRight   pwAnswer = iota
	pwWrong            // 401
	pwBusy             // 429, Retry-After 5: another check of this session is in flight
	pwFull             // 503, Retry-After 600: the counter's store is full
	pwLimited          // 429: the shared sign-in limit, with its wait
	pwEnded            // the session's third wrong password: it is gone now
	pwGuessed          // the session had already ended by its third wrong password; nothing was checked
	pwGone             // the session had already ended otherwise
)

// checkPassword checks typed against the admin password for form f inside
// session v (S25, S8 step 9): the session's strike slot first, then the
// shared sign-in limit for the client's address, then the slow check. A
// right password resets the session's count; the third wrong one, from any
// mix of password forms, ends the session (its tickets and flashes too),
// logs at warn and records security:session-ended. wait is the sign-in
// limit's, for pwLimited; h is the hash a right password matched, so a
// caller that goes on to change it compares with that one, never a newer.
func (s *Server) checkPassword(r *http.Request, v viewer, typed string, f pwForm) (ans pwAnswer, wait time.Duration, h auth.Hash) {
	who := s.clientAddr(r).Unmap().WithZone("") // a zone can come from X-Forwarded-For
	slot, why := s.strikes.begin(v.key())
	switch why {
	case slotBusy:
		return pwBusy, 0, h
	case slotFull:
		s.deps.Logf("warn", "a password check from %s was refused: the wrong-password counter is full of sessions that ended in the last few minutes", who)
		return pwFull, 0, h
	case slotGuessed:
		return pwGuessed, 0, h
	case slotGone:
		return pwGone, 0, h
	}
	if ok, wait := s.throttle.Begin(s.clientAddr(r)); !ok {
		slot.cancel()
		return pwLimited, wait, h
	}
	if s.beforeCheck != nil {
		s.beforeCheck()
	}
	h, _ = s.currentHash()
	if !h.Verify(typed) {
		s.deps.Logf("warn", "%s from %s had the wrong password", f.what, who)
		if f.action {
			s.securityEvent(keyActionRefused, fmt.Sprintf("A fix-it action was refused: wrong Queue Goblin password, from %s.", who))
		}
		if slot.fail() {
			s.sessions.Delete(v.cookie()) // its tickets and flashes go too (sessionEnded)
			s.deps.Logf("warn", "Queue Goblin signed a session out after %d wrong passwords, from %s", action.MaxStrikes, who)
			s.securityEvent(keySessionEnded, fmt.Sprintf("Queue Goblin signed a session out after %d wrong passwords, from %s.", action.MaxStrikes, who))
			return pwEnded, 0, auth.Hash{}
		}
		return pwWrong, 0, auth.Hash{}
	}
	slot.succeed()
	s.throttle.Succeed(s.clientAddr(r))
	return pwRight, 0, h
}

// securityEvent records one of the two security events, when a recorder
// is wired.
func (s *Server) securityEvent(key, text string) {
	if s.deps.SecurityEvent != nil {
		s.deps.SecurityEvent(key, text)
	}
}

// pwAnswered answers a password check that was not right and reports
// whether it was: through fail on the form's own page (wrong is the form's
// wrong-password text), with the signed-out page after the session's third
// wrong password, or as a form without a session when it had ended.
func (s *Server) pwAnswered(w http.ResponseWriter, r *http.Request, ans pwAnswer, wait time.Duration, f pwForm, wrong string, fail func(int, string)) bool {
	switch ans {
	case pwRight:
		return true
	case pwWrong:
		fail(http.StatusUnauthorized, wrong)
	case pwBusy:
		w.Header().Set("Retry-After", "5")
		fail(http.StatusTooManyRequests, f.tail(pwBusyText))
	case pwFull:
		w.Header().Set("Retry-After", "600")
		fail(http.StatusServiceUnavailable, f.tail(pwFullText))
	case pwLimited:
		if f.action {
			w.Header().Set("Retry-After", retryAfter(wait))
			fail(http.StatusTooManyRequests, "Too many wrong passwords. Try again in "+waitText(wait)+"."+actionNothingSent+" Signing in is paused for the same time.")
		} else {
			fail(http.StatusTooManyRequests, signInLimited(w, wait))
		}
	case pwEnded, pwGuessed:
		s.signedOut(w, r)
	default:
		http.Error(w, refusedSignIn, http.StatusUnauthorized)
	}
	return false
}

// confirmPassword checks the admin password typed with a change (the
// password field), as checkPassword does, and answers itself when it is
// not right (pwAnswered). It reports whether the password was right.
func (s *Server) confirmPassword(w http.ResponseWriter, r *http.Request, v viewer, f pwForm, fail func(int, string)) bool {
	ans, wait, _ := s.checkPassword(r, v, r.PostFormValue("password"), f)
	return s.pwAnswered(w, r, ans, wait, f, pwWrongText, fail)
}

// signedOut answers a session's third wrong password (S25): 401, the
// sentence, a way to sign in, and the cookie cleared. The page is drawn as
// a public one: the session is gone.
func (s *Server) signedOut(w http.ResponseWriter, r *http.Request) {
	s.setSessionCookie(w, r, "", -1)
	s.render(w, r, "action", http.StatusUnauthorized, page{Title: actionSignedOutHdr, Error: signedOutMsg, Data: actionView{SignIn: true}})
}

// --- the flash store (S10) -------------------------------------------------

// Flash limits (S10).
const (
	flashLife         = 5 * time.Minute
	flashesPerSession = 4
	flashSessions     = 256 // sessions are fewer (auth keeps 64); ended ones are dropped
	flashMaxText      = 600
)

// flashNote is one outcome waiting for its session's next page.
type flashNote struct {
	kind action.Banner
	text string
	at   time.Time
}

// flashStore holds the one-shot flashes: per session, at most 4 (the
// newest), each for 5 minutes, in memory only. The next page drawn for
// the session shows them once. Outcomes reach the page this way, never in
// a query a link could forge. It never prints what it holds.
type flashStore struct {
	mu  sync.Mutex
	now func() time.Time
	by  map[string][]flashNote
}

func newFlashStore(now func() time.Time) *flashStore {
	return &flashStore{now: now, by: map[string][]flashNote{}}
}

// String hides what the store holds.
func (f *flashStore) String() string { return "server flashes" }

// GoString gives the same as String.
func (f *flashStore) GoString() string { return f.String() }

// Format gives the same as String for every verb and flag.
func (f *flashStore) Format(st fmt.State, _ rune) { _, _ = io.WriteString(st, f.String()) }

// LogValue gives the same as String in log/slog.
func (f *flashStore) LogValue() slog.Value { return slog.StringValue(f.String()) }

// add keeps text for session key's next page, in the banner kind picks.
func (f *flashStore) add(key string, kind action.Banner, text string) {
	text = cleanFlash(text)
	if key == "" || text == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.sweepLocked(now)
	if _, ok := f.by[key]; !ok && len(f.by) >= flashSessions {
		oldest, at := "", time.Time{}
		for k, ns := range f.by {
			if last := ns[len(ns)-1].at; oldest == "" || last.Before(at) {
				oldest, at = k, last
			}
		}
		delete(f.by, oldest)
	}
	ns := append(f.by[key], flashNote{kind: kind, text: text, at: now})
	if len(ns) > flashesPerSession {
		ns = slices.Clone(ns[len(ns)-flashesPerSession:])
	}
	f.by[key] = ns
}

// take gives session key's live flashes, oldest first, and forgets them.
func (f *flashStore) take(key string) []flashNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	ns := f.by[key]
	delete(f.by, key)
	now := f.now()
	return slices.DeleteFunc(ns, func(n flashNote) bool { return !now.Before(n.at.Add(flashLife)) })
}

// drop forgets session key's flashes: the session ended.
func (f *flashStore) drop(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.by, key)
}

func (f *flashStore) sessions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.by)
}

func (f *flashStore) sweepLocked(now time.Time) {
	for k, ns := range f.by {
		if ns = slices.DeleteFunc(ns, func(n flashNote) bool { return !now.Before(n.at.Add(flashLife)) }); len(ns) == 0 {
			delete(f.by, k)
		} else {
			f.by[k] = ns
		}
	}
}

// cleanFlash keeps a flash on one line: control characters become spaces,
// runs of space shrink, and it is clipped. The backend builds flashes from
// constants, names and cleaned app messages (S10, S17); this keeps a page
// whole whatever it is given.
func cleanFlash(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if utf8.RuneCountInString(s) > flashMaxText {
		s = string([]rune(s)[:flashMaxText-1]) + "…"
	}
	return s
}

// flashesFor moves session key's flashes into p's banners, each kind's
// texts joined in order.
func (s *Server) flashesFor(p *page) {
	for _, n := range s.flashes.take(sessionKey(p.CSRF)) {
		slot := &p.Flash
		switch n.kind {
		case action.BannerWarn:
			slot = &p.FlashWarn
		case action.BannerFail:
			slot = &p.Error
		}
		if *slot != "" {
			*slot += " "
		}
		*slot += n.text
	}
}

// flashResult keeps a run's outcome for the session's next page (S10):
// the result's banner, its text (a refusal's message), a done flash ending
// with actionDoneTail. again marks the replay of a used ticket: "Already
// done: " before a done result, "Tried already: " before any other.
func (s *Server) flashResult(key string, res action.Result, again bool) {
	kind, text := res.Banner(), res.Text
	switch {
	case res.Refusal != nil:
		kind, text = action.BannerFail, res.Refusal.Message(waitText)
	case text == "":
		text = map[action.Banner]string{action.BannerOK: "Done.", action.BannerWarn: "No answer in time: it may or may not have happened.",
			action.BannerFail: "The app refused it."}[kind]
	}
	if kind == action.BannerOK && !strings.HasSuffix(strings.TrimSpace(text), actionDoneTail) {
		text = strings.TrimSpace(text) + " " + actionDoneTail
	}
	switch {
	case !again:
	case kind == action.BannerOK:
		text = actionAlreadyDone + text
	default: // refused, failed, unknown or not yet confirmed: never "done"
		text = actionTriedAlready + text
	}
	s.flashes.add(key, kind, text)
}

// --- POST /actions ---------------------------------------------------------

// withActions is S8 step 2: a form whose do field is not exactly one verb
// that QUEUE_GOBLIN_ACTIONS switches on, or with no backend, gets the plain 404
// an unknown path gets, so the route says nothing about the switch.
func (s *Server) withActions(next func(http.ResponseWriter, *http.Request, viewer, action.Verb)) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		_ = r.ParseForm() // guard already read it, under the 16 KiB cap
		verb, ok := action.VerbOf(r.PostForm)
		if !ok || !s.cfg.Actions.Has(verb) || !s.actionsOn() || s.tickets == nil || s.limits == nil {
			http.NotFound(w, r)
			return
		}
		next(w, r, v, verb)
	}
}

// actionsPost is POST /actions behind guard (S8 step 1: origin, session,
// CSRF) and withActions (step 2). It runs steps 3 to 14 in order; the
// first that fails answers, and nothing after it runs. Refusals before the
// write render action.html; a finished run answers 303 to the page the
// form came from, with a one-shot flash.
func (s *Server) actionsPost(w http.ResponseWriter, r *http.Request, v viewer, verb action.Verb) {
	from := postedFrom(r)
	refuse := func(status int, msg, help string) { s.actionRefused(w, r, v, from, status, msg, help) }
	// 3. Lockdown.
	if s.cfg.Lockdown {
		refuse(http.StatusForbidden, actionLockedText, "")
		return
	}
	// 4. Transport (S20).
	if s.plainHTTP(r) {
		refuse(http.StatusForbidden, actionHTTPSText, actionHTTPSHowTo)
		return
	}
	// 5. Fields (S7).
	form, err := action.ParseForm(r.PostForm)
	if err != nil || form.Target.Do != verb {
		s.deps.Logf("debug", "fix-it form refused: %v", err)
		refuse(http.StatusBadRequest, actionNotFormText, "")
		return
	}
	from = form.From
	key := v.key()
	token := form.Ticket.Value()

	// 6. The ticket (run).
	var plan action.Plan
	if form.Step == action.StepRun {
		lk := s.tickets.Look(token, key, form.Target)
		switch lk.State {
		case action.TicketLive:
			plan = lk.Plan
		case action.TicketDone:
			s.flashResult(key, lk.Result, true)
			http.Redirect(w, r, string(from), http.StatusSeeOther)
			return
		case action.TicketRunning:
			refuse(http.StatusConflict, actionRunningText, "")
			return
		default:
			s.deps.Logf("debug", "fix-it run refused: no live ticket for this session and target")
			refuse(http.StatusConflict, actionExpiredText, "")
			return
		}
		if plan.NeedsCheck != form.Checked {
			s.deps.Logf("debug", "fix-it run refused: the confirming box does not match the plan")
			refuse(http.StatusBadRequest, actionNotFormText, "")
			return
		}
	}

	// 7. The target is offered in the latest look.
	var snap *Snapshot
	if s.deps.Refresher != nil {
		snap = s.deps.Refresher.Latest()
	}
	offered, ok := s.deps.Actions.Offers(snap).Find(form.Target)
	if !ok {
		s.deps.Logf("debug", "fix-it form refused: %s %s %s is not offered", form.Target.Do, form.Target.App, form.Target.What)
		refuse(http.StatusConflict, actionGoneText, "")
		return
	}

	// 8. The early limit check: nothing is reserved.
	if form.Step == action.StepPreview {
		if ref := s.limits.AllowPreview(key); ref != nil {
			s.deps.Logf("debug", "fix-it preview refused: the preview limit")
			s.actionRefusal(w, r, v, from, ref)
			return
		}
	} else if ref := s.limits.Check(plan.Need()); ref != nil {
		s.deps.Logf("debug", "fix-it run refused: a limit, before the password")
		s.actionRefusal(w, r, v, from, ref)
		return
	}

	// 9. The password (run).
	if form.Step == action.StepRun {
		ans, wait, _ := s.checkPassword(r, v, r.PostFormValue("password"), actionPassword)
		// Only a password that was checked and wrong is reported, while the
		// session still holds the ticket: the third wrong one (pwEnded) has
		// already ended the session and dropped its tickets, so nothing
		// could be recorded (its security event says it), and a session
		// that had already ended (pwGuessed) checked nothing.
		if rec, ok := s.deps.Actions.(ActionRefusals); ok && ans == pwWrong {
			rec.RefusedRun(s.tickets, token, key, form.Target, s.caller(r, v, form.From), action.Refuse(http.StatusUnauthorized, pwWrongText))
		}
		again := func(status int, msg string) { s.actionConfirm(w, r, v, form, plan, token, status, msg) }
		if !s.pwAnswered(w, r, ans, wait, actionPassword, pwWrongText, func(status int, msg string) {
			if ans == pwWrong || ans == pwBusy {
				again(status, msg) // the ticket stays live: the same page, to try again
				return
			}
			refuse(status, msg, "")
		}) {
			return
		}
	}

	// 10. One live call at a time.
	select {
	case s.traceSem <- struct{}{}:
		defer func() { <-s.traceSem }()
	default:
		w.Header().Set("Retry-After", "5")
		if form.Step == action.StepRun {
			s.actionConfirm(w, r, v, form, plan, token, http.StatusTooManyRequests, actionBusyText)
		} else {
			refuse(http.StatusTooManyRequests, actionBusyText, "")
		}
		return
	}

	if form.Step == action.StepPreview {
		s.actionPreview(w, r, v, form, offered)
		return
	}
	s.actionRun(w, r, v, form, plan)
}

// actionPreview is step 11 of a preview: the backend reads the target live
// and builds its plan, and the confirmation page holds it with a new
// ticket.
func (s *Server) actionPreview(w http.ResponseWriter, r *http.Request, v viewer, form action.Form, offered action.Target) {
	ctx, cancel := context.WithTimeout(r.Context(), previewLimit)
	defer cancel()
	plan, ref := s.deps.Actions.Preview(ctx, offered)
	if ref != nil {
		s.actionRefusal(w, r, v, form.From, ref)
		return
	}
	if !plan.Target.SameTuple(offered) {
		s.deps.Logf("error", "a fix-it preview of %s on %s answered with a plan for another target", offered.Do, offered.App)
		s.actionRefused(w, r, v, form.From, http.StatusInternalServerError, actionFailedText, "")
		return
	}
	plan.Target = offered
	tok, err := s.tickets.Issue(v.key(), plan)
	if err != nil {
		s.deps.Logf("error", "a fix-it ticket could not be made")
		s.actionRefused(w, r, v, form.From, http.StatusInternalServerError, actionFailedText, "")
		return
	}
	s.actionConfirm(w, r, v, form, plan, tok, http.StatusOK, "")
}

// actionRun is steps 11 to 14 of a run: the backend revalidates, calls the
// commit (step 12: the limits reserved in one step, then the ticket used
// up), writes its started record, sends, and the outcome goes to the
// page the form came from as a flash. Not cancelled when the browser
// leaves: a write cut short would have an unknown outcome.
func (s *Server) actionRun(w http.ResponseWriter, r *http.Request, v viewer, form action.Form, plan action.Plan) {
	key, token := v.key(), form.Ticket.Value()
	var mu sync.Mutex
	committed, taken := false, false
	commit := func() (*action.Reservation, *action.Refusal) {
		mu.Lock()
		defer mu.Unlock()
		if committed {
			return nil, action.Refuse(http.StatusInternalServerError, actionFailedText)
		}
		committed = true
		res, ref := s.limits.Reserve(plan.Need())
		if ref != nil {
			return nil, ref
		}
		switch s.tickets.Take(token, key) {
		case action.TicketLive:
			taken = true
			return res, nil
		case action.TicketRunning, action.TicketDone:
			res.Release()
			return nil, action.Refuse(http.StatusConflict, actionRunningText)
		}
		res.Release()
		return nil, action.Refuse(http.StatusConflict, actionExpiredText)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), runLimit)
	defer cancel()
	res := s.deps.Actions.Run(ctx, plan, s.caller(r, v, form.From), commit)
	mu.Lock()
	used := taken
	mu.Unlock()
	if used {
		s.tickets.Finish(token, key, res)
	} else if rec, ok := s.deps.Actions.(ActionRefusals); ok && res.Refusal != nil {
		// Steps 11 and 12: refused with the ticket still live (S16).
		rec.RefusedRun(s.tickets, token, key, form.Target, s.caller(r, v, form.From), res.Refusal)
	}
	switch {
	case res.Refusal != nil || res.Outcome == action.Refused || res.Outcome == "":
		ref := res.Refusal
		if ref == nil {
			ref = action.Refuse(http.StatusInternalServerError, actionFailedText)
		}
		s.actionRefusal(w, r, v, form.From, ref)
		return
	case !used:
		// A backend that reports an outcome without its commit: never
		// counted as done.
		s.deps.Logf("error", "a fix-it backend answered %s without its commit step", res.Outcome)
		s.actionRefused(w, r, v, form.From, http.StatusInternalServerError, actionFailedText, "")
		return
	}
	s.flashResult(key, res, false)
	http.Redirect(w, r, string(form.From), http.StatusSeeOther)
}

// caller names who sent a run, for the records (S16, S18): the session's
// label, never its key or cookie, and the client's address.
func (s *Server) caller(r *http.Request, v viewer, from action.From) action.Caller {
	return action.Caller{Session: action.SessionLabel(v.key()), Addr: s.clientAddr(r).Unmap().WithZone(""), From: from}
}

// postedFrom is the page a refused form came from, when its one from field
// names one of the pages that hold fix-it forms; "" otherwise.
func postedFrom(r *http.Request) action.From {
	if vs := r.PostForm["from"]; len(vs) == 1 {
		if f, ok := action.ParseFrom(vs[0]); ok {
			return f
		}
	}
	return ""
}

// fromPages names each page a fix-it form can come from, and its Nav.
var fromPages = map[action.From][2]string{
	action.FromStuck:    {"Stuck", "stuck"},
	action.FromLibrary:  {"Library", "library"},
	action.FromRequests: {"Requests", "requests"},
}

// actionView is action.html's data: a confirmation page (Plan set), a
// refusal (a banner, its sentence and a way back) or the signed-out page.
// It prints as its name only: the ticket goes into the confirmation form
// and nowhere else.
type actionView struct {
	From     action.From
	Plan     *action.Plan
	Target   action.Target
	Ticket   action.Secret // the confirmation form's ticket (S9)
	Searches string        // "Searches left this hour: 17 of 20." when the plan searches
	Help     string        // a line under a refusal's banner (the HTTPS how-to)
	SignIn   bool          // the signed-out page: a link to sign in
	Wrong    bool          // the password just typed was wrong: the field says so (C16)
}

// String gives "server.actionView".
func (d actionView) String() string { return "server.actionView" }

// GoString gives the same as String.
func (d actionView) GoString() string { return d.String() }

// Format gives the same as String for every verb and flag.
func (d actionView) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, d.String()) }

// LogValue gives the same as String in log/slog.
func (d actionView) LogValue() slog.Value { return slog.StringValue(d.String()) }

// Back is the way back: the page the form came from, or the Overview.
func (d actionView) Back() string {
	if _, ok := fromPages[d.From]; ok {
		return string(d.From)
	}
	return "/"
}

// BackName names Back.
func (d actionView) BackName() string {
	if p, ok := fromPages[d.From]; ok {
		return p[0]
	}
	return "Overview"
}

// AppName is the plan's app, as people write it.
func (d actionView) AppName() string {
	if d.Plan == nil {
		return ""
	}
	return d.Plan.Target.App.Name()
}

// HasItem reports whether the target takes an item (every kind but
// imports).
func (d actionView) HasItem() bool { return d.Target.What != action.WhatImports }

// Danger reports a plan with something that cannot be undone: its button
// is the danger one (C17).
func (d actionView) Danger() bool { return d.Plan != nil && len(d.Plan.Undo) > 0 }

// navOf is the Nav a fix-it page is drawn under: the place of the page it
// came from.
func navOf(from action.From) string {
	if p, ok := fromPages[from]; ok {
		return p[1]
	}
	return ""
}

// actionConfirm draws the confirmation page for plan, holding ticket.
func (s *Server) actionConfirm(w http.ResponseWriter, r *http.Request, v viewer, form action.Form, plan action.Plan, ticket string, status int, msg string) {
	d := actionView{From: form.From, Plan: &plan, Target: plan.Target, Ticket: action.Hide(ticket), Wrong: msg == pwWrongText}
	if plan.Weight > 0 {
		d.Searches = fmt.Sprintf("Searches left this hour: %d of %d.", s.limits.SearchesLeft(), s.limits.Budget())
	}
	s.render(w, r, "action", status, page{Title: actionPageTitle, Nav: navOf(form.From), CSRF: v.sess.CSRF, Error: msg, Data: d})
}

// actionRefused draws a refusal: the banner, one line of help at most, and
// the way back to the page the form came from.
func (s *Server) actionRefused(w http.ResponseWriter, r *http.Request, v viewer, from action.From, status int, msg, help string) {
	s.render(w, r, "action", status, page{Title: actionPageTitle, Nav: navOf(from), CSRF: v.sess.CSRF, Error: msg,
		Data: actionView{From: from, Help: help}})
}

// actionRefusal draws a refusal a limit or the backend gave: its status
// (a server error for one outside 400 to 599), Retry-After in whole
// seconds rounded up when it carries a wait, and its message with the wait
// in relative words (S14).
func (s *Server) actionRefusal(w http.ResponseWriter, r *http.Request, v viewer, from action.From, ref *action.Refusal) {
	status := ref.Status
	if status < 400 || status > 599 {
		status = http.StatusInternalServerError
	}
	switch {
	case ref.Wait > 0:
		w.Header().Set("Retry-After", retryAfter(ref.Wait))
	case status == http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "60") // a 429 always says when to try again
	}
	s.actionRefused(w, r, v, from, status, ref.Message(waitText), "")
}

// --- what the pages show (S3, S22, S23 display) ---------------------------

// fixitView is what a page needs to show fix-it buttons, from the template
// func fixit: whether they are on, the one line that replaces them when
// they cannot work here, and per target whether it is offered, the
// version gate's line and the recent action that replaces its button.
type fixitView struct {
	s    *Server
	snap *Snapshot
	// On: QUEUE_GOBLIN_ACTIONS switches a verb on and a backend is there.
	On bool
	// Verbs is the verbs that are on, for the standing line.
	Verbs []action.Verb
	// Blocked is the one line a page shows instead of every form when the
	// buttons cannot work here: under QUEUE_GOBLIN_UI_LOCKDOWN, or over plain
	// HTTP from another machine (spec 3.0). "" when they can, or are off.
	Blocked string

	once   sync.Once
	offers action.Offers
}

// fixit builds p's view.
func (s *Server) fixit(p page) *fixitView {
	v := &fixitView{s: s, snap: p.Snapshot, On: s.actionsOn()}
	if !v.On {
		return v
	}
	v.Verbs = s.cfg.Actions.List()
	switch {
	case s.cfg.Lockdown:
		v.Blocked = fixitLockedLine
	case p.Insecure:
		v.Blocked = fixitHTTPSLine
	}
	return v
}

// CanAct reports whether forms may show here.
func (v *fixitView) CanAct() bool { return v.On && v.Blocked == "" }

// Plain is a verb's plain name, for the standing line's tags.
func (v *fixitView) Plain(verb action.Verb) string { return verb.Plain() }

// Gate is the version gate's line for app (S23), "" when it passes or the
// backend does not say.
func (v *fixitView) Gate(app string) string {
	a, ok := action.ParseApp(app)
	g, isGate := v.s.deps.Actions.(ActionGate)
	if !v.On || !ok || !isGate {
		return ""
	}
	return g.GateLine(v.snap, a)
}

// Note is the backend's opt-in note for app (ActionNotes), "" when it has
// none, the backend does not say, or the buttons cannot work here.
func (v *fixitView) Note(app string) string {
	a, ok := action.ParseApp(app)
	n, isNotes := v.s.deps.Actions.(ActionNotes)
	if !v.CanAct() || !ok || !isNotes {
		return ""
	}
	return n.GateNote(v.snap, a)
}

// Offered reports whether the target tuple is offered in this look: the
// only tuples a form may name (S8 step 7). Never while the buttons cannot
// work here.
func (v *fixitView) Offered(do, app, what string, item, season, req int) bool {
	if !v.CanAct() {
		return false
	}
	verb, ok1 := action.ParseVerb(do)
	a, ok2 := action.ParseApp(app)
	if !ok1 || !ok2 || !v.s.cfg.Actions.Has(verb) {
		return false
	}
	_, found := v.offeredTargets().Find(action.Target{Do: verb, App: a, What: action.What(what), Item: item, Season: season, Req: req})
	return found
}

func (v *fixitView) offeredTargets() action.Offers {
	v.once.Do(func() { v.offers = v.s.deps.Actions.Offers(v.snap) })
	return v.offers
}

// recentWords say what the latest action on an item did, by its verb
// (S22); a removal adds that the list updates after the next look.
var recentWords = map[action.Verb][2]string{
	action.Queue:    {"Removal requested", ". This list updates after the next check."},
	action.Search:   {"Searched", "."},
	action.Import:   {"Re-checked", "."},
	action.Requests: {"Sent to Seerr again", "."},
}

// Recent is the recent action that replaces an item's button until the
// next look (S22), from the limits' 15-minute memory: "Searched 2 min
// ago." "" when Queue Goblin did not act on it in the last 15 minutes. kind is
// the item's kind: episode, movie, series, queue or request.
func (v *fixitView) Recent(app, kind string, id int) string {
	a, ok := action.ParseApp(app)
	if !v.On || !ok || v.s.limits == nil {
		return ""
	}
	switch k := action.ItemKind(kind); k {
	case action.Episode, action.Movie, action.Series, action.QueueEntry, action.Request:
		t, found := v.s.limits.Recent(action.ItemKey{App: a, Kind: k, ID: id})
		w, known := recentWords[t.Verb]
		if !found || !known {
			return ""
		}
		when := "just now"
		if t.Ago >= time.Minute {
			when = ago(t.Ago) + " ago"
		}
		return w[0] + " " + when + w[1]
	}
	return ""
}

// fixitAttention is the Overview's counted warning while the buttons are
// switched on but cannot work (S3, Q17): under lockdown, or over plain
// HTTP from another machine. None otherwise.
func (s *Server) fixitAttention(p page) []Attention {
	switch v := s.fixit(p); {
	case !v.On:
		return nil
	case s.cfg.Lockdown:
		return []Attention{actionsLockedAttention()}
	case p.Insecure:
		return []Attention{actionsHTTPSAttention()}
	}
	return nil
}

// actionFuncs are the template funcs for fix-it actions: "fixit" (a
// page's fixitView), "fixitOn" (the footer's and the leads' switch: on and
// not locked), "overviewFor" and "accessFor" (the Overview's lists with
// the counted fix-it warning, which depends on the request).
func actionFuncs(s *Server) template.FuncMap {
	return template.FuncMap{
		"fixit":   s.fixit,
		"fixitOn": func() bool { return s.actionsOn() && !s.cfg.Lockdown },
		"overviewFor": func(sn *Snapshot, p page) Overview {
			var since map[string]time.Time
			if s.deps.Journal != nil {
				since = s.deps.Journal.Since()
			}
			return sn.Overview(s.deps.Now(), since, append(s.accessAttention(), s.fixitAttention(p)...)...)
		},
		"accessFor": func(p page) []Attention { return append(s.accessAttention(), s.fixitAttention(p)...) },
	}
}

func init() { registerView("fix-it actions (actions.go)", actionFuncs) }
