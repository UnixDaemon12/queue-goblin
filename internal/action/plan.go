package action

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

// Call is the exact write a plan sends: method, path, query and body,
// never the host or the key. The confirmation page shows it (Q12), and the
// action log records it.
type Call struct {
	Method string // http.MethodDelete or http.MethodPost
	Path   string // for example /api/v3/queue/381932952
	Query  string // exactly as the writer sends it, from its constant; "" for none
	Body   string // the JSON body; "" for none
}

// String is the call as the confirmation page shows it:
// "DELETE /api/v3/queue/1?removeFromClient=true&...".
func (c Call) String() string {
	s := c.Method + " " + c.Path
	if c.Query != "" {
		s += "?" + c.Query
	}
	if c.Body != "" {
		s += " " + c.Body
	}
	return s
}

// Fact is one live state a plan relies on, or one live id it acts on (a
// queue id, a download id, a tracked state, a download setting, an app
// version), by a name the backend chooses. A run re-derives the facts from
// its own live reads and compares them whole with the plan's (SameFacts,
// S8 step 11). A fact may hold a download id or an output path, so it
// lives in memory only, and its value is a Secret: it never prints, in an
// unexported field of another struct too, and never marshals. Make one
// with Fact{Name: "download", Value: Hide(id)}.
type Fact struct {
	Name  string `json:"-"`
	Value Secret `json:"-"`
}

// String hides the value, so a fact printed by mistake shows no live id.
func (f Fact) String() string { return "fact " + f.Name }

// GoString hides the value from %#v too.
func (f Fact) GoString() string { return f.String() }

// Format prints String for every verb, the numeric and pointer verbs
// included, for which fmt would otherwise print the fields.
func (f Fact) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, f.String()) }

// LogValue prints String in log/slog.
func (f Fact) LogValue() slog.Value { return slog.StringValue(f.String()) }

// SameFacts reports whether two fact lists hold the same facts, in any
// order, each as many times.
func SameFacts(a, b []Fact) bool {
	if len(a) != len(b) {
		return false
	}
	by := func(x, y Fact) int {
		return cmp.Or(cmp.Compare(x.Name, y.Name), cmp.Compare(x.Value.Value(), y.Value.Value()))
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, by)
	slices.SortFunc(b, by)
	return slices.EqualFunc(a, b, func(x, y Fact) bool { return by(x, y) == 0 })
}

// Plan is what a preview found and what a run may send: the one call, what
// it does, and every state it relies on. A backend builds it from the
// snapshot and live GET reads; the ticket store keeps it, in memory only,
// until the run. No field reaches the snapshot, the API or a record
// (json:"-"), and a plan never prints its contents.
type Plan struct {
	// Target is the offered target, with its ExternalID.
	Target Target `json:"-"`
	// Generation is the services generation the plan was built under; a
	// run under another is refused (S21).
	Generation uint64 `json:"-"`
	// Version is the app version read live at preview; the run re-reads
	// it and refuses a change (S23).
	Version string `json:"-"`
	// Heading is the confirmation page's title, for example "Remove this
	// download and blocklist it".
	Heading string `json:"-"`
	// Item names what the action acts on, from the snapshot or, for
	// Requests targets, the live app read (never Seerr's title): control
	// characters removed, at most 200 characters.
	Item string `json:"-"`
	// Effects say what will happen, in plain words, in order.
	Effects []string `json:"-"`
	// Undo says what cannot be undone.
	Undo []string `json:"-"`
	// Warnings are shown above the password field: the S13 search
	// warnings and app messages, cleaned and clipped (S17), which never
	// reach a record.
	Warnings []string `json:"-"`
	// Call is the one write the run sends.
	Call Call `json:"-"`
	// Weight is the search weight the run spends (S12), 0 to MaxPerClick.
	Weight int `json:"-"`
	// Items are the app item ids the run acts on and may search: refused
	// while any is in the 15-minute memory, and remembered once the run
	// reserves its limits (S12).
	Items []ItemKey `json:"-"`
	// Also are ids remembered once the run reserves, but never checked:
	// action 1's queue ids, since a removal is never refused for the
	// 15-minute rule (3.1).
	Also []ItemKey `json:"-"`
	// Pre are the live states and ids the plan relies on; the run's
	// revalidation must find the same (SameFacts).
	Pre []Fact `json:"-"`
	// NeedsCheck means the run requires checked=1 (finished downloads,
	// 3.1); a run without it is refused with 400.
	NeedsCheck bool `json:"-"`
	// CheckLabel is the checkbox's words when NeedsCheck.
	CheckLabel string `json:"-"`
	// RunLabel is the run button's label, for example "Remove and
	// blocklist".
	RunLabel string `json:"-"`
}

// String names the plan by its target only, so a plan printed by mistake
// shows no live id or app message.
func (p Plan) String() string {
	return fmt.Sprintf("action plan: %s on %s %s %d", p.Target.Do, p.Target.App, p.Target.What, p.Target.Item)
}

// GoString hides the plan from %#v too.
func (p Plan) GoString() string { return p.String() }

// Format prints String for every verb (see Fact.Format).
func (p Plan) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, p.String()) }

// LogValue prints String in log/slog.
func (p Plan) LogValue() slog.Value { return slog.StringValue(p.String()) }

// Clone gives a copy that shares no slice with p.
func (p Plan) Clone() Plan {
	p.Effects = slices.Clone(p.Effects)
	p.Undo = slices.Clone(p.Undo)
	p.Warnings = slices.Clone(p.Warnings)
	p.Items = slices.Clone(p.Items)
	p.Also = slices.Clone(p.Also)
	p.Pre = slices.Clone(p.Pre)
	return p
}

// Need is what the plan asks of the limits (Limiter.Check, Reserve).
func (p Plan) Need() Need {
	return Need{Verb: p.Target.Do, App: p.Target.App, Weight: p.Weight,
		Items: slices.Clone(p.Items), Also: slices.Clone(p.Also)}
}

// Outcome is how a run ended, as the action log records it (S16).
type Outcome string

// The outcomes.
const (
	// Done: the app did it (or accepted it; see Result.Pending).
	Done Outcome = "done"
	// Failed: the app refused it or answered with an error.
	Failed Outcome = "failed"
	// Unknown: no answer in time; the app may or may not have done it.
	Unknown Outcome = "unknown"
	// Refused: Queue Goblin refused it and sent nothing.
	Refused Outcome = "refused"
)

// Banner is the kind of banner a result shows (S10), as the page's CSS
// class: "banner ok", "banner fail", "banner warn".
type Banner string

// The banners.
const (
	BannerOK   Banner = "ok"   // role=status (.Flash)
	BannerFail Banner = "fail" // role=alert (.Error)
	BannerWarn Banner = "warn" // role=status (.FlashWarn)
)

// Result is how a run ended: what the flash says and the action log
// records. Text may hold a cleaned, clipped app message (S17) for the
// admin's own flash, so a result never prints it and never marshals.
type Result struct {
	Outcome Outcome `json:"-"`
	// Pending means done, but the app has not finished or confirmed it
	// yet (a command still running, a Seerr request taken but not yet
	// added): a warn banner, and a follow-up says more.
	Pending bool `json:"-"`
	// Text is the flash, built from constants, names matched against the
	// snapshot or read live, and cleaned app messages (S10, S17). A done
	// flash ends with "This page updates after the next check."
	Text string `json:"-"`
	// Sent means the write call was made, or may have been: the
	// reservation is spent, never released.
	Sent bool `json:"-"`
	// HTTP is the app's status for the write; 0 for none.
	HTTP int `json:"-"`
	// Refusal is set when the run refused before sending (S8 steps 11 to
	// 13); the server then shows the refusal page instead of the flash.
	Refusal *Refusal `json:"-"`
}

// Banner picks the result's banner (S10): done is ok, done but not
// confirmed and unknown are warnings, everything else is a failure.
func (r Result) Banner() Banner {
	switch {
	case r.Outcome == Done && !r.Pending:
		return BannerOK
	case r.Outcome == Done, r.Outcome == Unknown:
		return BannerWarn
	}
	return BannerFail
}

// String names the outcome only, so a result printed by mistake shows no
// app message.
func (r Result) String() string {
	s := "action result: " + string(r.Outcome)
	if r.Pending {
		s += ", pending"
	}
	return s
}

// GoString hides the result from %#v too.
func (r Result) GoString() string { return r.String() }

// Format prints String for every verb (see Fact.Format).
func (r Result) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// Refusal is an answer that sends nothing: an HTTP status and fixed text.
// The text never holds a secret, an app message or a download id.
type Refusal struct {
	Status int
	// Text is the whole message when Wait is 0. With a Wait, it is the
	// sentence before the wait, and Message adds the wait and "Nothing was
	// sent."
	Text string
	// Wait is how long until a limit frees a slot; the server sends it as
	// Retry-After, in whole seconds rounded up (S14).
	Wait time.Duration
}

// Refuse makes a refusal without a wait.
func Refuse(status int, text string) *Refusal { return &Refusal{Status: status, Text: text} }

// Message is the refusal's text for the page. With a wait it adds "Try
// again in <wait>. Nothing was sent.", the wait in relative words from
// waitText (the server's own, rounded up; nil uses the same rules here).
func (r *Refusal) Message(waitText func(time.Duration) string) string {
	if r == nil {
		return ""
	}
	if r.Wait <= 0 {
		return r.Text
	}
	if waitText == nil {
		waitText = relativeWait
	}
	return r.Text + " Try again in " + waitText(r.Wait) + ". Nothing was sent."
}

// Result is the run result for a refusal: outcome refused, nothing sent.
// A nil refusal gives a 500 refusal, so a missing reason never reads as
// success.
func (r *Refusal) Result() Result {
	if r == nil {
		r = Refuse(http.StatusInternalServerError, "Queue Goblin could not finish this action. Nothing was sent.")
	}
	return Result{Outcome: Refused, Refusal: r}
}

// relativeWait is a wait in whole seconds, minutes or hours, rounded up.
func relativeWait(d time.Duration) string {
	secs := int((d + time.Second - 1) / time.Second)
	switch {
	case secs < 1:
		secs = 1
		fallthrough
	case secs < 60:
		return fmt.Sprintf("%d s", secs)
	case secs <= 3600:
		return fmt.Sprintf("%d min", (secs+59)/60)
	}
	return fmt.Sprintf("%d h", (secs+3599)/3600)
}

// Caller is who started a run and from where, for the action log, the log
// line and the journal (S16, S18, S19).
type Caller struct {
	// Session is the session's label (SessionLabel), never the cookie or
	// its digest.
	Session string
	// Addr is the client's address.
	Addr netip.Addr
	// From is the page the form came from: the 303's target and the
	// journal entry's link.
	From From
}

// SessionLabel gives the 8 hex digits that name a session in the action
// log and the log line (S16): the start of SHA-256 of "queue-goblin action
// actor", a zero byte and the session's stored digest. It tells two
// sessions apart within a run and cannot be turned back into the cookie.
func SessionLabel(sessionDigest string) string {
	sum := sha256.Sum256([]byte("gluarr action actor\x00" + sessionDigest))
	return hex.EncodeToString(sum[:4])
}

// Commit is S8 step 12, made by the server for one run and passed to
// Backend.Run: under the limiter's lock it re-checks and reserves every
// limit the plan needs, then uses up the ticket (TicketStore.Take). It
// gives the reservation, or a refusal after which nothing is held: a
// limit, or a ticket that expired or was used meanwhile (Take says which,
// so the text is "expired" or "already running" as it should be).
type Commit func() (*Reservation, *Refusal)

// Backend will run fix-it actions for the server. Nothing implements it
// yet; cmd/queue-goblin will, over its services, and the server will keep HTTP,
// sign-in, the form and the handler order, and never import a writer. S
// is the server's snapshot type. With QUEUE_GOBLIN_ACTIONS unset there will be
// no backend; under lockdown the backend will be a stub that refuses
// every call (S4).
type Backend[S any] interface {
	// Offers lists every target offered in snap for the enabled verbs:
	// the targets that get a form, and the only tuples a post may name
	// (S8 step 7). It reads nothing live.
	Offers(snap S) Offers

	// Preview re-reads t live, with GET requests only, and builds its plan
	// (S6, S8 step 11): the exact call and its consequences. t is the
	// offered target (with its ExternalID). Any refusal sends nothing.
	Preview(ctx context.Context, t Target) (Plan, *Refusal)

	// Run sends plan's one call, or nothing (S8 steps 11 to 14):
	//  1. it loads the current services, refuses a plan of another
	//     generation (S21), re-reads the version (S23) and the live state,
	//     and refuses unless the facts match the plan's (SameFacts);
	//  2. it calls commit exactly once; on a refusal it sends nothing and
	//     returns that refusal's Result;
	//  3. it writes the action log's started record; when that fails it
	//     releases the reservation, sends nothing and returns a 503
	//     refusal (S16);
	//  4. it sends the call once (a write is never retried), marks the
	//     reservation spent whatever the answer, and reads the follow-ups.
	// A refusal in steps 1 to 3 returns Result with Refusal set and Sent
	// false. by names who started it, for the records.
	Run(ctx context.Context, plan Plan, by Caller, commit Commit) Result
}
