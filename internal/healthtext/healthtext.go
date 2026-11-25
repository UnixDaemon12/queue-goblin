// Package healthtext says what the apps' own health checks mean, in a few
// plain words. Sonarr, Radarr, Prowlarr and Lidarr report checks such as
// "Download client X has enabled sorting" or "Mount containing a series
// path is mounted read-only"; a newcomer cannot tell what they mean or
// what breaks.
//
// The words come from a table keyed on the check's source (its class
// name, "MountCheck"), never on its message, so a reworded or translated
// message cannot change them. A source the table does not know shows the
// app's own words, cleaned and clipped to 12 words. Update notices fold
// into a count: the apps send "a new update is available" as a warning,
// so the update check's notices and warnings both fold, and only its
// errors (an update that cannot install) are lines. A warning or failure
// shows only once it is seen in two looks in a row, like every journal
// key, and info never alerts. A check that one of Queue Goblin's own problems
// already says alerts there, once (Line.AlertsAmong).
//
// It is pure: no calls, no clock, no files. What one look saw is passed
// to the next as Looks.
package healthtext

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Status values, as elsewhere in Queue Goblin.
const (
	Info = "info"
	Warn = "warn"
	Fail = "fail"
)

var rank = map[string]int{Info: 1, Warn: 3, Fail: 4}

// Limits.
const (
	// maxChecks bounds the lines one Build says, after folding, and so the
	// keys carried to the next look. An app lists a few dozen at most.
	maxChecks = 256
	// maxWords and maxWord bound a line in the app's own words.
	maxWords = 12
	maxWord  = 32
	// maxDetail bounds the app's own words in the fold, in runes.
	maxDetail = 300
	// maxRaw is how much of a message is read at all, in bytes.
	maxRaw = 4096
	// maxSlug bounds each part of a key.
	maxSlug = 48
)

// Check is one health check as the app reports it. The reader has usually
// redacted Message already (arr.Client.Health does); it is redacted here
// again, since this is where it turns into page text.
type Check struct {
	App     string // the app's id: "sonarr", "radarr", "prowlarr", "lidarr"
	Source  string // the check's source, its class name: "MountCheck"
	Type    string // "ok", "notice", "warning" or "error"
	Message string // the app's own words
	WikiURL string // the app's wiki link, when the reader decodes it
}

// Line is one check, said plainly.
type Line struct {
	// Key is "health:<app>:<source>", letters, digits and the app id's
	// dashes only, stable from look to look: for the journal, snoozes and
	// the two-look rule.
	Key    string `json:"key"`
	App    string `json:"app"`    // the app's id (appKey): letters, digits and dashes
	Status string `json:"status"` // fail, warn or info
	Known  bool   `json:"known"`  // the source is in the table
	// Brief is the line in words that never come from the app: the
	// table's for a known source, a fixed sentence otherwise. It is the
	// only line that may go to alerts, the journal or metrics.
	Brief string `json:"brief"`
	Fix   string `json:"fix,omitempty"`  // where to change it (table only)
	Page  string `json:"page,omitempty"` // the Queue Goblin page that owns this problem, if any
	// Text is the line for signed-in pages: Brief for a known source, the
	// app's own words cleaned and clipped to 12 words otherwise (and for
	// the few known sources whose message is the point). Detail is the
	// app's own words, cleaned, for the fold. Both can hold names, titles
	// or paths, so neither is ever in JSON.
	Text   string `json:"-"`
	Detail string `json:"-"`
	// Wiki is the app's wiki link, kept only when it is https on the
	// Servarr wiki itself.
	Wiki string `json:"-"`
	// Covers are the keys of Queue Goblin's own problems that say the same as
	// this check (see AlertsAmong). One ending in ":" or ">" covers every
	// key it starts.
	Covers []string `json:"-"`
}

// Alerts reports whether the line's level alerts: warnings and failures
// do, info never. Wire alerts through AlertsAmong, so a problem Queue Goblin
// already raises is not said twice.
func (l Line) Alerts() bool { return l.Status == Warn || l.Status == Fail }

// AlertsAmong reports whether the line alerts given raised, the keys of
// Queue Goblin's own problems raised in the same look: as Alerts, unless one of
// them says the same (Covers), so the problem has one home and alerts
// once. Page alone never silences a line: a page that links here may not
// see the problem at all (no Queue Goblin page sees a read-only mount).
func (l Line) AlertsAmong(raised []string) bool {
	if !l.Alerts() {
		return false
	}
	for _, c := range l.Covers {
		prefix := strings.HasSuffix(c, ":") || strings.HasSuffix(c, ">")
		for _, k := range raised {
			if k == c || (prefix && strings.HasPrefix(k, c)) {
				return false
			}
		}
	}
	return true
}

// Report is one look's lines.
type Report struct {
	// Lines are the checks to show, worst first: warnings and failures
	// seen in two looks in a row, and info.
	Lines []Line `json:"lines"`
	// Updates is how many apps have an update notice (the update check at
	// notice or warning level), folded into a count.
	Updates int `json:"updates"`
	// Waiting is how many warnings and failures were seen in this look
	// only; they show if the next look sees them too.
	Waiting int `json:"waiting"`
	// Dropped is how many checks were left out over the bound (after
	// folding), the mildest first.
	Dropped int `json:"dropped"`
}

// Looks carries what one look saw into the next: the problems seen in a
// row, by key. The zero value is a first look.
type Looks struct{ seen map[string]int }

// Build says each check plainly. last is what the look before saw (the
// zero Looks for the first); the Looks returned goes to the next look.
//
// Checks are read in two passes. The first only sorts them: one line per
// app and source (the worst, if an app lists one twice), update notices
// folded. Over maxChecks lines, the worst are kept, each app's worst
// before any app's next, so one noisy app cannot crowd out another's
// failure; the rest are counted in Dropped. Only the kept lines' words are
// read.
func Build(checks []Check, last Looks) (Report, Looks) {
	r := Report{Lines: []Line{}}
	next := Looks{seen: map[string]int{}}
	var ps []pending
	byKey := map[string]int{} // index in ps
	updates := map[string]bool{}
	for _, c := range checks {
		status, ok := level(c.Type)
		if !ok {
			continue
		}
		app := appKey(c.App)
		e, known := table[slug(c.Source)]
		if known && e.update && folds(c.Type) {
			updates[app] = true
			continue
		}
		key := "health:" + app + ":" + sourceKey(c.Source, known)
		if i, dup := byKey[key]; dup {
			if rank[status] > rank[ps[i].status] {
				ps[i].status, ps[i].c = status, c
			}
			continue
		}
		byKey[key] = len(ps)
		ps = append(ps, pending{key: key, app: app, status: status, c: c, e: e, known: known})
	}
	r.Updates = len(updates)
	if len(ps) > maxChecks {
		ps = worstOfEach(ps)
		r.Dropped = len(ps) - maxChecks
		ps = ps[:maxChecks]
	}
	for _, p := range ps {
		l := p.line()
		if !l.Alerts() {
			r.Lines = append(r.Lines, l)
			continue
		}
		n := min(last.seen[l.Key]+1, 2)
		next.seen[l.Key] = n
		if n < 2 {
			r.Waiting++
			continue
		}
		r.Lines = append(r.Lines, l)
	}
	sort.SliceStable(r.Lines, func(i, j int) bool {
		a, b := r.Lines[i], r.Lines[j]
		if rank[a.Status] != rank[b.Status] {
			return rank[a.Status] > rank[b.Status]
		}
		if appOrder(a.App) != appOrder(b.App) {
			return appOrder(a.App) < appOrder(b.App)
		}
		return a.Key < b.Key
	})
	return r, next
}

// pending is one check, sorted but not yet said.
type pending struct {
	key, app, status string
	c                Check
	e                entry
	known            bool
}

// worstOfEach orders ps worst first and, at each level, every app's first
// before any app's second (then in the order the apps listed them), so
// cutting the front off keeps the worst of every app.
func worstOfEach(ps []pending) []pending {
	sort.SliceStable(ps, func(i, j int) bool { return rank[ps[i].status] > rank[ps[j].status] })
	nth := make([]int, len(ps))
	count := map[string]int{}
	for i, p := range ps {
		nth[i] = count[p.app]
		count[p.app]++
	}
	idx := make([]int, len(ps))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		pa, pb := ps[idx[a]], ps[idx[b]]
		if rank[pa.status] != rank[pb.status] {
			return rank[pa.status] > rank[pb.status]
		}
		return nth[idx[a]] < nth[idx[b]]
	})
	out := make([]pending, len(ps))
	for i, k := range idx {
		out[i] = ps[k]
	}
	return out
}

// line says one sorted check.
func (p pending) line() Line {
	l := Line{Key: p.key, App: p.app, Status: p.status, Known: p.known, Wiki: wiki(p.c.WikiURL)}
	words := clean(p.c.Message)
	l.Detail = clipRunes(words, maxDetail)
	switch {
	case p.known && !p.e.own:
		l.Brief, l.Text, l.Fix, l.Page = p.e.text, p.e.text, p.e.fix, p.e.page
	case p.known:
		l.Brief, l.Text, l.Fix, l.Page = p.e.text, clipWords(words), p.e.fix, p.e.page
	default:
		l.Brief, l.Text = unknownBrief, clipWords(words)
	}
	if l.Text == "" {
		l.Text = l.Brief
	}
	covers := p.e.covers
	if p.app == "prowlarr" && p.e.prowlarrCovers != nil {
		covers = p.e.prowlarrCovers
	}
	for _, c := range covers {
		l.Covers = append(l.Covers, strings.ReplaceAll(c, "<app>", p.app))
	}
	return l
}

// level maps the app's level to a status. "ok" is not a problem. A level
// Queue Goblin does not know is not trusted to be harmless: it is a warning.
func level(t string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "ok":
		return "", false
	case "notice":
		return Info, true
	case "error":
		return Fail, true
	}
	return Warn, true
}

// folds reports whether an update check at level t is an update notice
// (notice or warning), folded into a count. Errors, and levels Queue Goblin does
// not know, stay lines.
func folds(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "notice", "warning":
		return true
	}
	return false
}

// appOrder puts the core apps first, in the order the pages use.
func appOrder(app string) int {
	switch app {
	case "sonarr":
		return 0
	case "radarr":
		return 1
	case "prowlarr":
		return 2
	case "lidarr":
		return 3
	case "bazarr":
		return 4
	}
	return 5
}

// appKey is the app's part of a key: its id in lower case when that is
// ASCII letters, digits and dashes only, so an instance id ("sonarr-4k")
// keeps its dash. Any other id keeps its letters and digits and gains a
// short hash of the whole id, so ids that differ only in other characters
// stay apart and no path or title in one reaches a key.
func appKey(id string) string {
	ok := id != "" && len(id) <= maxSlug
	for i := 0; ok && i < len(id); i++ {
		c := id[i]
		ok = c == '-' || (c >= '0' && c <= '9') || (c|0x20 >= 'a' && c|0x20 <= 'z')
	}
	if ok {
		return strings.ToLower(id)
	}
	sum := sha256.Sum256([]byte(id))
	return slug(id) + "-" + hex.EncodeToString(sum[:4])
}

// slug keeps the lower-case letters and digits of s, at most maxSlug of
// them, so a key never carries a path, a title or punctuation from the app.
func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if b.Len() >= maxSlug {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// sourceKey is the source's part of a line's key. A known source and one
// shaped like a check's class name (ASCII letters ending in "Check") keep
// their name in lower case; anything else, which could carry a path or a
// key, becomes "other" and a short hash of it, so lines stay apart without
// a word of it.
func sourceKey(src string, known bool) string {
	s := strings.TrimSpace(src)
	if known || (len(s) <= maxSlug && classShaped(s)) {
		return slug(s)
	}
	sum := sha256.Sum256([]byte(s))
	return "other" + hex.EncodeToString(sum[:4])
}

// classShaped reports whether s is ASCII letters only and ends in "check",
// in any case.
func classShaped(s string) bool {
	if !strings.HasSuffix(strings.ToLower(s), "check") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// clean makes the app's words safe to show on one line. A message is read
// up to maxRaw bytes, and a cut there drops the word it falls in. Secrets
// are masked once on the app's own spacing, so no value masking would hide
// whole is split by a space made plain below. Format characters
// (zero-width spaces, bidi overrides) and control characters other than
// spaces go next, so they cannot split a key into halves that each look
// harmless; line breaks, tabs and other spaces become single spaces; and
// then secrets are masked again, so what shows is exactly what redact
// checked. A key split by hidden characters and cut at maxRaw would leave
// a front half too short to mask: dropping the cut word drops it.
func clean(s string) string {
	if len(s) > maxRaw {
		cut := maxRaw
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		after, _ := utf8.DecodeRuneInString(s[cut:])
		s = s[:cut]
		if !unicode.IsSpace(after) {
			s = s[:max(strings.LastIndexFunc(s, unicode.IsSpace), 0)]
		}
	}
	// Mask first, on the app's own spacing: a Unicode space that the map
	// below makes plain could otherwise split a value masking hides whole
	// and leave a half too short to mask. Masking again after the map
	// catches a key split by hidden characters.
	s = redact.Text(strings.ToValidUTF8(s, " "))
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || r == utf8.RuneError:
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.Join(strings.Fields(redact.Text(s)), " ")
}

// clipWords keeps the first maxWords words of s, each at most maxWord
// runes, and says so with an ellipsis.
func clipWords(s string) string {
	words := strings.Fields(s)
	cut := len(words) > maxWords
	if cut {
		words = words[:maxWords]
	}
	for i, w := range words {
		if utf8.RuneCountInString(w) > maxWord {
			words[i] = clipRunes(w, maxWord-1)
		}
	}
	out := strings.Join(words, " ")
	if cut && !strings.HasSuffix(out, "…") {
		out += "…"
	}
	return out
}

// clipRunes keeps the first n runes of s, with an ellipsis when it cut.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

// wikiHost is the only host a wiki link may point at.
const wikiHost = "wiki.servarr.com"

// wiki returns the link when it is https on the Servarr wiki itself (no
// other host, port or user), and "" otherwise.
func wiki(raw string) string {
	if raw == "" || len(raw) > 512 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != wikiHost || u.User != nil || u.Opaque != "" {
		return ""
	}
	return u.String()
}
