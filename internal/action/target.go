package action

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
)

// App is an app a fix-it action may change. Queue Goblin reads one of each and
// writes only to those (section 1); Prowlarr, Lidarr, download clients and
// every other app get no write.
type App string

// The apps.
const (
	Sonarr App = "sonarr"
	Radarr App = "radarr"
	Seerr  App = "seerr"
)

var appNames = map[App]string{Sonarr: "Sonarr", Radarr: "Radarr", Seerr: "Seerr"}

// Name is the app's display name, for example "Sonarr"; "" for no app.
func (a App) Name() string { return appNames[a] }

// ParseApp gives the app for its exact form word.
func ParseApp(s string) (App, bool) {
	if a := App(s); appNames[a] != "" {
		return a, true
	}
	return "", false
}

// What is a target's kind, the form's what field.
type What string

// The target kinds and the verb each belongs to.
const (
	WhatQueue   What = "queue"   // queue: one stuck download, by a queue id
	WhatImports What = "imports" // import: every finished download of one app
	WhatEpisode What = "episode" // search: one Sonarr episode
	WhatMovie   What = "movie"   // search: one Radarr movie
	WhatSeason  What = "season"  // search: a season's missing episodes, from Requests
	WhatRequest What = "request" // requests: one failed Seerr request
)

// fits says, per verb, which kinds of target it takes and on which app.
var fits = map[Verb]map[What][]App{
	Queue:    {WhatQueue: {Sonarr, Radarr}},
	Import:   {WhatImports: {Sonarr, Radarr}},
	Search:   {WhatEpisode: {Sonarr}, WhatMovie: {Radarr}, WhatSeason: {Sonarr}},
	Requests: {WhatRequest: {Seerr}},
}

// From is the page a form came from. The 303 after an action and the
// "Back" and "Cancel" links go only there.
type From string

// The pages that will hold fix-it forms (no page holds one yet).
const (
	FromStuck    From = "/stuck"
	FromLibrary  From = "/library"
	FromRequests From = "/requests"
)

// fromFor is which pages hold each kind of target's forms: episodes only
// on the Library, seasons only on Requests, movies on both (3.1 to 3.5).
var fromFor = map[What][]From{
	WhatQueue:   {FromStuck},
	WhatImports: {FromStuck},
	WhatEpisode: {FromLibrary},
	WhatMovie:   {FromLibrary, FromRequests},
	WhatSeason:  {FromRequests},
	WhatRequest: {FromRequests},
}

// ParseFrom gives the page for its exact path.
func ParseFrom(s string) (From, bool) {
	switch f := From(s); f {
	case FromStuck, FromLibrary, FromRequests:
		return f, true
	}
	return "", false
}

// Step is which of the two steps a post is (S6).
type Step string

// The steps.
const (
	// StepPreview re-reads the target live and shows the plan; no password.
	StepPreview Step = "preview"
	// StepRun sends the plan's one call, with a ticket and the password.
	StepRun Step = "run"
)

// WantedKind is trusted Library-list provenance, never a posted form value.
// Unknown is not authorization: a Library search must match one known kind.
type WantedKind uint8

const (
	WantedUnknown WantedKind = iota
	WantedMissing
	WantedCutoff
)

// Valid reports whether this is a known Library search classification.
func (k WantedKind) Valid() bool { return k == WantedMissing || k == WantedCutoff }

// Target is what a fix-it form points at: the target tuple (Do, App, What,
// Item, Season, Req) the server compares whole (S7), plus the external id
// the matched offer carries. It never holds a URL, a path, a title, a
// download id or a call: the server builds those itself.
type Target struct {
	Do   Verb
	App  App
	What What
	// Item is the app's id: a queue id, an episode id, a movie id, a
	// Sonarr series id (season targets) or a Seerr request id; 0 for
	// imports.
	Item int
	// Season is the season number of a season target, 1 to 999; else 0.
	Season int
	// Req is the Seerr request id a Requests-page search belongs to; else 0.
	Req int
	// ExternalID is the id the app item must carry for a target that comes
	// from a Seerr request (S27): the tmdbId for Radarr, the tvdbId for
	// Sonarr; 0 otherwise. Only an offer sets it (Offers.Find), never a
	// form, and it is not part of the tuple.
	ExternalID int
	// Wanted is supplied only by the matched Library offer, not by the form.
	// It is not part of SameTuple; Offers.Find replaces untrusted metadata.
	Wanted WantedKind `json:"-"`
}

// SameTuple reports whether t and o are the same target tuple: every form
// field, never one alone, and not ExternalID.
func (t Target) SameTuple(o Target) bool {
	return t.Do == o.Do && t.App == o.App && t.What == o.What && t.Item == o.Item &&
		t.Season == o.Season && t.Req == o.Req
}

// Offers is what a backend offers in one snapshot (Backend.Offers).
type Offers struct {
	// Targets are the targets that get a form, for the enabled verbs.
	Targets []Target
}

// Find gives the offered target with the same tuple as posted, with the
// offer's own ExternalID (S8 step 7). A tuple that matches no offer as a
// whole is not offered, even when its item is.
func (o Offers) Find(posted Target) (Target, bool) {
	for _, t := range o.Targets {
		if t.SameTuple(posted) {
			return t, true
		}
	}
	return Target{}, false
}

// Form is a fix-it post that passed every field rule of S7. The password
// is not in it: only the server's password check reads that field.
type Form struct {
	Step   Step
	Target Target
	From   From
	// Ticket is the run's ticket (43 characters of base64url); "" on a
	// preview. It is a Secret: it never prints, in an unexported field of
	// another struct too, and never marshals. Ticket.Value gives it to the
	// ticket store.
	Ticket Secret `json:"-"`
	// Checked is true when a run posted checked=1, the box some plans
	// require (Plan.NeedsCheck).
	Checked bool
}

// String names the form by its step, target tuple and page, never its
// ticket, so a form printed by mistake shows no secret.
func (f Form) String() string {
	t := f.Target
	return fmt.Sprintf("action form: %s %s on %s %s %d season %d req %d from %s",
		f.Step, t.Do, t.App, t.What, t.Item, t.Season, t.Req, f.From)
}

// GoString hides the ticket from %#v too.
func (f Form) GoString() string { return f.String() }

// Format prints String for every verb, the numeric and pointer verbs
// included, for which fmt would otherwise print the fields, the ticket
// among them.
func (f Form) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, f.String()) }

// LogValue prints String in log/slog.
func (f Form) LogValue() slog.Value { return slog.StringValue(f.String()) }

// ErrForm is the error ParseForm gives for every form Queue Goblin did not make.
// The server answers it with 400 "That form is not one Queue Goblin made. Reload
// the page."
var ErrForm = errors.New("that form is not one Queue Goblin made")

// formError names the field that broke a rule, for a debug log line. It
// never holds a value.
type formError struct{ field, rule string }

func (e formError) Error() string { return "action form: " + e.field + " " + e.rule }
func (e formError) Unwrap() error { return ErrForm }

// formFields are the fields ParseForm knows. Each may appear at most once;
// any other field is ignored.
var formFields = []string{"csrf", "step", "do", "app", "what", "item", "season", "req", "from", "ticket", "checked", "password"}

// ParseForm reads a fix-it post (S7). form must be the request's PostForm,
// read under the 16 KiB body cap, so a field in the URL query is never
// seen. Every known field appears at most once; step, do, app, what and
// from come from fixed lists and must fit each other; item, season and req
// are plain decimals in range, present exactly when the target kind needs
// them; a run needs a well-formed ticket, and checked is absent or exactly
// "1". Unknown fields are ignored. csrf (checked by the guard) and password
// (checked by the password check) are only counted here. Any problem gives
// an error that wraps ErrForm, names the field only and never holds a
// value, with a zero Form.
func ParseForm(form url.Values) (Form, error) {
	f, err := parseForm(form)
	if err != nil {
		return Form{}, err
	}
	return f, nil
}

func parseForm(form url.Values) (Form, error) {
	for _, name := range formFields {
		if len(form[name]) > 1 {
			return Form{}, formError{name, "is repeated"}
		}
	}
	has := func(name string) bool { return len(form[name]) == 1 }
	get := func(name string) string {
		if has(name) {
			return form[name][0]
		}
		return ""
	}

	var f Form
	switch s := Step(get("step")); s {
	case StepPreview, StepRun:
		f.Step = s
	default:
		return Form{}, formError{"step", "is not preview or run"}
	}
	v, ok := ParseVerb(get("do"))
	if !ok {
		return Form{}, formError{"do", "is not a verb"}
	}
	app, ok := ParseApp(get("app"))
	if !ok {
		return Form{}, formError{"app", "is not an app actions can change"}
	}
	what := What(get("what"))
	if !fitsTarget(v, what, app) {
		return Form{}, formError{"what", "does not fit do and app"}
	}
	from, ok := ParseFrom(get("from"))
	if !ok || !fromFits(what, from) {
		return Form{}, formError{"from", "is not a page this target's forms are on"}
	}
	t := Target{Do: v, App: app, What: what}

	switch {
	case what == WhatImports && has("item"):
		return Form{}, formError{"item", "is not taken by this target"}
	case what != WhatImports:
		n, ok := ParseID(get("item"))
		if !has("item") || !ok {
			return Form{}, formError{"item", "is not an id from 1 to 2147483647"}
		}
		t.Item = n
	}

	switch {
	case what == WhatSeason:
		n, ok := parseSeason(get("season"))
		if !has("season") || !ok {
			return Form{}, formError{"season", "is not a season from 1 to 999"}
		}
		t.Season = n
	case has("season"):
		return Form{}, formError{"season", "is not taken by this target"}
	}

	switch {
	case v == Search && from == FromRequests:
		n, ok := ParseID(get("req"))
		if !has("req") || !ok {
			return Form{}, formError{"req", "is not an id from 1 to 2147483647"}
		}
		t.Req = n
	case has("req"):
		return Form{}, formError{"req", "is not taken by this target"}
	}
	f.Target, f.From = t, from

	if f.Step == StepPreview {
		if has("ticket") || has("checked") {
			return Form{}, formError{"ticket or checked", "is not taken by a preview"}
		}
		return f, nil
	}
	if !has("ticket") || !validTicket(get("ticket")) {
		return Form{}, formError{"ticket", "is not a ticket"}
	}
	f.Ticket = Hide(get("ticket"))
	if has("checked") {
		if get("checked") != "1" {
			return Form{}, formError{"checked", "is not 1"}
		}
		f.Checked = true
	}
	return f, nil
}

// VerbOf gives the verb of a post for S8 step 2, before any other field is
// read: exactly one do field holding a verb word.
func VerbOf(form url.Values) (Verb, bool) {
	if len(form["do"]) != 1 {
		return "", false
	}
	return ParseVerb(form["do"][0])
}

func fitsTarget(v Verb, what What, app App) bool {
	for _, a := range fits[v][what] {
		if a == app {
			return true
		}
	}
	return false
}

func fromFits(what What, from From) bool {
	for _, f := range fromFor[what] {
		if f == from {
			return true
		}
	}
	return false
}

// ParseID reads an app id as Queue Goblin's forms write it: a decimal from 1 to
// 2147483647, without sign, blank or leading zero, at most 10 digits.
func ParseID(s string) (int, bool) {
	return parseDecimal(s, 10, 1<<31-1)
}

// parseSeason reads a season number from 1 to 999. Season 0 (specials) is
// refused (3.2).
func parseSeason(s string) (int, bool) { return parseDecimal(s, 3, 999) }

func parseDecimal(s string, digits, maxN int) (int, bool) {
	if s == "" || len(s) > digits || s[0] == '0' {
		return 0, false
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxN {
		return 0, false
	}
	return n, true
}

// ticketBytes is the random part of a ticket (S9).
const ticketBytes = 32

// ticketLen is a ticket's length: 32 bytes in unpadded base64url.
const ticketLen = 43

// validTicket reports whether s has a ticket's shape: 43 characters of
// canonical, unpadded base64url holding 32 bytes.
func validTicket(s string) bool {
	if len(s) != ticketLen {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == ticketBytes
}
