// Package digest builds Queue Goblin's weekly digest: what arrived, what failed
// and what waits on the user over one week, from Sonarr's and Radarr's
// history, Queue Goblin's journal and the latest look. It only reads. A digest
// holds names and counts, never a path, URL, key, host or download id
// (download ids count each download once and go no further).
//
// Full messages name media and problems, within limits: at most 8 lines a
// section and a body of at most 3,500 bytes. An app's reason or a
// problem's text that looks like it names a path, host or address is left
// out, and the count stays. Brief messages carry counts only.
//
// Fix-it action events (journal kind "action", the "security:" ones
// included) are never problems: they count only as actions run. No code
// writes such an event yet, since no page, route or command can run an
// action, so the "You ran" line never shows today.
package digest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
)

const (
	maxLines = 8    // per section in a full message
	maxBytes = 3500 // a full message's body (Discord is cut at 1,900 on its own)
	// UpgradeWithin: an import is an upgrade when the same item had a file
	// deleted for "Upgrade" this long before it, at most.
	UpgradeWithin = 10 * time.Minute
	// openFor: a problem waits on the user once it has been open this long.
	openFor = 24 * time.Hour

	kindAction     = "action" // fix-it action events (journal.Record)
	actionPrefix   = "action:"
	followupKey    = "action:followup"
	securityPrefix = "security:"
	// manualFail is the apps' own text for a download removed and marked
	// failed by hand (Sonarr 4 and 5, Radarr 5 and 6). A fix-it action would
	// cause it too, once one can run (none can yet).
	manualFail = "Manually marked as failed"
	// hidden stands in for a text that names a path or address.
	hidden = "A problem with details in Queue Goblin's History"
)

// needPerson are the stuck groups the stack will not fix by itself, with
// what one and several downloads in them are waiting for.
var needPerson = []struct{ code, one, many string }{
	{"import_manual_required", "download needs a manual import", "downloads need a manual import"},
	{"import_unmatched", "download could not be matched to an item", "downloads could not be matched to an item"},
	{"import_sample", "download was blocked as a sample", "downloads were blocked as samples"},
	{"import_not_upgrade", "download is not an upgrade", "downloads are not upgrades"},
	{"import_permissions", "download is blocked by permissions", "downloads are blocked by permissions"},
	{"import_no_files", "download has no files to import", "downloads have no files to import"},
	{"import_disk_space", "download lacks the disk space to import", "downloads lack the disk space to import"},
	{"download_paused", "download is paused", "downloads are paused"},
}

// Input is what one digest is made from.
type Input struct {
	// Start and End are the window, [Start, End).
	Start, End time.Time
	// Clipped says Start is when Queue Goblin's History starts, later than a
	// week before End; the digest says so.
	Clipped bool
	// Now is when the digest is made: problems open since 24 hours before
	// it wait on the user.
	Now time.Time
	// Loc names days ("fixed on Tue"); nil is UTC.
	Loc *time.Location
	// History is Sonarr's and Radarr's, one entry per app set up. With none,
	// what arrived is not known.
	History []AppHistory
	// Events is the journal, in any order.
	Events []journal.Event
	Live   Live
}

// AppHistory is one app's history for the window.
type AppHistory struct {
	App     string // "sonarr" or "radarr"
	Records []arr.WeekRecord
	Cut     bool  // there was more than Queue Goblin reads: counts are "at least"
	Err     error // could not be read; never shown, only that it failed
}

// Live is the state at send time, from the latest look.
type Live struct {
	// Stuck is the stuck report; nil when no queue was read.
	Stuck *stuck.Report
	// Pending is Seerr's requests waiting for approval; nil when unknown.
	Pending *int
	// UpdatesWaiting is how many apps have an update waiting (Updates and
	// backups); nil when unknown.
	UpdatesWaiting *int
	// AtRisk is how many upcoming items in the next 7 days are at risk
	// (Coming up); nil when unknown.
	AtRisk *int
}

// Digest is one week's summary. It is never serialised: it exists only to
// be worded (Text).
type Digest struct {
	start, end time.Time
	clipped    bool
	loc        *time.Location

	// Arrived.
	known                     bool // at least one app's history was read
	episodes, films, upgrades int
	arrivals                  []arrival
	cut, unread               []string // apps, by name

	// Failed.
	downloads          []failure
	byHand             int
	byHandApps         []string
	problems, requests []problem

	// Waiting on you.
	backups []string
	open    []problem // fixed holds when the problem started
	stuckAt []stuckLine
	pending int
	atRisk  int

	// Also.
	updates *int
	actions int
}

type arrival struct {
	title           string
	year            int
	film            bool
	one             string // S01E03, for a single episode
	count, upgrades int
}

type failure struct {
	app, title string
	year       int
	film       bool
	one        string
	count      int
	reason     string
}

type problem struct {
	text  string
	when  time.Time // fixed on (Failed), or open since (Waiting)
	fixed bool
}

type stuckLine struct {
	one, many string
	n         int
}

// Options says how to word a digest.
type Options struct {
	// Brief words counts only: no names, reasons, problem texts or link.
	Brief bool
	// Clean makes a name from the stack safe for the destination (control
	// characters, Discord's markdown); nil leaves it as it is.
	Clean func(string) string
	// Link is Queue Goblin's address, added to full messages.
	Link string
}

// HistorySince is how far back the history read goes for a window starting
// at start: a little before it, to see the file deletion that makes an
// import at the start of the window an upgrade.
func HistorySince(start time.Time) time.Time { return start.Add(-UpgradeWithin) }

// WeekBefore is the same wall-clock time seven days before t, in t's zone,
// so a week across a clock change is still a week of days.
func WeekBefore(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()-7, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

// Window is the window of a digest ending at end: since lastEnd, the end of
// the last digest, but never more than a week (the first digest, or one
// after a pause, covers the last week), and never before journalStart, when
// Queue Goblin's History starts (clipped is then true).
func Window(end, lastEnd, journalStart time.Time) (start time.Time, clipped bool) {
	start = WeekBefore(end)
	if lastEnd.After(start) && lastEnd.Before(end) {
		start = lastEnd
	}
	if journalStart.After(start) && journalStart.Before(end) {
		return journalStart, true
	}
	return start, false
}

// JournalStart is when the journal began: the time of its first look, when
// the oldest event it holds is from that look (Initial). Otherwise it is
// not known, and the result is zero.
func JournalStart(events []journal.Event) time.Time {
	var oldest journal.Event
	for _, e := range events {
		if oldest.Time.IsZero() || e.Time.Before(oldest.Time) {
			oldest = e
		}
	}
	if oldest.Initial {
		return oldest.Time
	}
	return time.Time{}
}

// Build makes the digest.
func Build(in Input) *Digest {
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	d := &Digest{start: in.Start, end: in.End, clipped: in.Clipped, loc: loc, updates: in.Live.UpdatesWaiting}
	inWindow := func(t time.Time) bool { return !t.Before(in.Start) && t.Before(in.End) }
	for _, h := range in.History {
		name := appName(h.App)
		if h.Err != nil {
			d.unread = append(d.unread, name)
			continue
		}
		d.known = true
		if h.Cut {
			d.cut = append(d.cut, name)
		}
		d.addHistory(name, h.Records, inWindow)
	}
	sort.SliceStable(d.arrivals, func(i, j int) bool {
		if d.arrivals[i].count != d.arrivals[j].count {
			return d.arrivals[i].count > d.arrivals[j].count
		}
		return d.arrivals[i].title < d.arrivals[j].title
	})
	d.addJournal(in.Events, inWindow, in.Now)
	d.addLive(in.Live)
	return d
}

func appName(app string) string {
	switch strings.ToLower(app) {
	case "sonarr":
		return "Sonarr"
	case "radarr":
		return "Radarr"
	}
	return app
}

// addHistory counts one app's arrivals and failures.
func (d *Digest) addHistory(app string, recs []arr.WeekRecord, inWindow func(time.Time) bool) {
	upgradeDeletes := map[int][]time.Time{}
	imports := map[int][]arr.WeekRecord{}
	var order []int // items in the order first imported, for stable lines
	for _, r := range recs {
		switch {
		case r.Event == arr.WeekDeleted && r.Reason == "Upgrade":
			upgradeDeletes[r.ItemID] = append(upgradeDeletes[r.ItemID], r.Date)
		case r.Event == arr.WeekImported && inWindow(r.Date):
			if imports[r.ItemID] == nil {
				order = append(order, r.ItemID)
			}
			imports[r.ItemID] = append(imports[r.ItemID], r)
		}
	}
	upgrade := func(r arr.WeekRecord) bool {
		for _, del := range upgradeDeletes[r.ItemID] {
			if !del.After(r.Date) && r.Date.Sub(del) <= UpgradeWithin {
				return true
			}
		}
		return false
	}
	// Arrived: once per item; an upgrade when every import of it this week
	// replaced a file.
	series := map[string]*arrival{}
	for _, id := range order {
		rs := imports[id]
		up := true
		for _, r := range rs {
			up = up && upgrade(r)
		}
		r := rs[0]
		if r.Movie != "" || (r.Series == "" && app == "Radarr") {
			d.films++
			a := arrival{title: orUnknown(r.Movie, "An unknown film"), year: r.Year, film: true, count: 1}
			if up {
				a.upgrades, d.upgrades = 1, d.upgrades+1
			}
			d.arrivals = append(d.arrivals, a)
			continue
		}
		d.episodes++
		title := orUnknown(r.Series, "An unknown series")
		a := series[title]
		if a == nil {
			a = &arrival{title: title}
			series[title] = a
		}
		a.count++
		a.one = fmt.Sprintf("S%02dE%02d", r.Season, r.Episode)
		if up {
			a.upgrades++
			d.upgrades++
		}
	}
	var titles []string
	for t := range series {
		titles = append(titles, t)
	}
	sort.Strings(titles)
	for _, t := range titles {
		d.arrivals = append(d.arrivals, *series[t])
	}

	// Failed: once per download, unless every item of it arrived later this
	// week (replaced), or the app's text says it was removed by hand.
	type group struct {
		recs  []arr.WeekRecord
		items map[int]bool
	}
	groups := map[string]*group{}
	var gorder []string
	for _, r := range recs {
		if r.Event != arr.WeekFailed || !inWindow(r.Date) {
			continue
		}
		k := "d:" + r.DownloadID
		if r.DownloadID == "" {
			k = fmt.Sprintf("r:%d", r.ID)
		}
		g := groups[k]
		if g == nil {
			g = &group{items: map[int]bool{}}
			groups[k] = g
			gorder = append(gorder, k)
		}
		g.recs = append(g.recs, r)
		g.items[r.ItemID] = true
	}
	for _, k := range gorder {
		g := groups[k]
		first := g.recs[0]
		byHand := false
		reason := ""
		for _, r := range g.recs {
			byHand = byHand || strings.TrimSpace(r.Message) == manualFail
			if reason == "" {
				reason = r.Message
			}
		}
		if byHand {
			d.byHand++
			if !slices.Contains(d.byHandApps, app) {
				d.byHandApps = append(d.byHandApps, app)
			}
			continue
		}
		replaced := true
		for item := range g.items {
			later := false
			for _, imp := range imports[item] {
				later = later || imp.Date.After(first.Date)
			}
			replaced = replaced && later
		}
		if replaced {
			continue
		}
		f := failure{app: app, count: len(g.items), reason: reason}
		if first.Movie != "" || (first.Series == "" && app == "Radarr") {
			f.film, f.title, f.year = true, orUnknown(first.Movie, "an unknown film"), first.Year
		} else {
			f.title = orUnknown(first.Series, "an unknown series")
			f.one = fmt.Sprintf("S%02dE%02d", first.Season, first.Episode)
		}
		d.downloads = append(d.downloads, f)
	}
}

func orUnknown(s, unknown string) string {
	if strings.TrimSpace(s) == "" {
		return unknown
	}
	return s
}

// addJournal counts the problems confirmed in the window, the problems
// still open, and the fix-it action events (no code writes one yet).
func (d *Digest) addJournal(events []journal.Event, inWindow func(time.Time) bool, now time.Time) {
	all := append([]journal.Event(nil), events...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Time.Before(all[j].Time) })
	byKey := map[string][]journal.Event{}
	var keys []string
	for _, e := range all {
		if e.Kind == kindAction {
			// Never a problem, whatever its status (S19).
			if strings.HasPrefix(e.Key, actionPrefix) && e.Key != followupKey && inWindow(e.Time) {
				d.actions++
			}
			continue
		}
		if e.Kind != journal.KindStatus || strings.HasPrefix(e.Key, securityPrefix) {
			continue
		}
		if byKey[e.Key] == nil {
			keys = append(keys, e.Key)
		}
		byKey[e.Key] = append(byKey[e.Key], e)
	}
	bad := func(st string) bool { return st == journal.Warn || st == journal.Fail }
	for _, k := range keys {
		evs := byKey[k]
		// Failed: confirmed in the window, not on the first look; fixed
		// when the key's last event in the window is back to ok.
		var p *problem
		for _, e := range evs {
			if !inWindow(e.Time) {
				continue
			}
			if p == nil && !e.Initial && e.Problem() && bad(e.To) {
				p = &problem{}
			}
			if p == nil {
				continue
			}
			if e.To == journal.OK {
				p.fixed, p.when = true, e.Time
			} else {
				p.fixed = false
				if bad(e.To) {
					p.text = e.Text
				}
			}
		}
		if p != nil {
			if strings.HasPrefix(k, "request:") {
				d.requests = append(d.requests, *p)
			} else {
				d.problems = append(d.problems, *p)
			}
		}
		// Waiting on you: open now, as warn or fail, since the start of
		// its spell (warn to fail is still the same problem).
		var last *journal.Event
		for i := range evs {
			if !evs[i].Time.After(now) {
				last = &evs[i]
			}
		}
		if last == nil || !bad(last.To) {
			continue
		}
		since := last.Time
		for i := len(evs) - 1; i >= 0; i-- {
			if evs[i].Time.After(now) {
				continue
			}
			if evs[i].To == journal.OK {
				break
			}
			since = evs[i].Time
		}
		switch {
		case strings.HasPrefix(k, "backup:"):
			d.backups = append(d.backups, last.Text)
		case strings.HasPrefix(k, "stuck:"):
			// The live stuck report says it, by group.
		case now.Sub(since) >= openFor:
			d.open = append(d.open, problem{text: last.Text, when: since})
		}
	}
}

// addLive adds what waits on the user at send time.
func (d *Digest) addLive(l Live) {
	if l.Stuck != nil {
		for _, g := range l.Stuck.Groups {
			for _, np := range needPerson {
				if g.Code == np.code && len(g.Items) > 0 {
					d.stuckAt = append(d.stuckAt, stuckLine{one: np.one, many: np.many, n: len(g.Items)})
				}
			}
		}
	}
	if l.Pending != nil && *l.Pending > 0 {
		d.pending = *l.Pending
	}
	if l.AtRisk != nil && *l.AtRisk > 0 {
		d.atRisk = *l.AtRisk
	}
}

// Counts are the headline's numbers: items arrived, failures (failed
// downloads not replaced, problems and failed requests) and how many of
// those are fixed, and the lines waiting on the user.
func (d *Digest) Counts() (arrived, failed, fixed, waiting int) {
	arrived = d.episodes + d.films
	failed = len(d.downloads) + len(d.problems) + len(d.requests)
	fixed = countFixed(d.problems) + countFixed(d.requests)
	waiting = len(d.backups) + len(d.open) + len(d.stuckAt)
	if d.pending > 0 {
		waiting++
	}
	if d.atRisk > 0 {
		waiting++
	}
	return
}

func countFixed(ps []problem) int {
	n := 0
	for _, p := range ps {
		if p.fixed {
			n++
		}
	}
	return n
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Text words the digest: a title, and a body of one line per section.
func (d *Digest) Text(o Options) (title, body string) {
	clean := o.Clean
	if clean == nil {
		clean = func(s string) string { return s }
	}
	a, f, fixed, w := d.Counts()
	var head []string
	if d.clipped {
		head = append(head, "Queue Goblin's History starts on "+d.start.In(d.loc).Format("Mon 2 Jan")+", so this covers less than a week.")
	}
	var tail []string
	if also := d.also(); also != "" {
		tail = append(tail, also)
	}
	if !o.Brief && o.Link != "" {
		tail = append(tail, o.Link)
	}
	join := func(mid []string) string {
		return strings.Join(append(append(append([]string(nil), head...), mid...), tail...), "\n")
	}
	if d.known && len(d.unread) == 0 && len(d.cut) == 0 && a == 0 && f == 0 && w == 0 && d.byHand == 0 {
		return "Queue Goblin this week: quiet", join([]string{"Nothing arrived, nothing failed, nothing waiting on you."})
	}
	arrived := fmt.Sprintf("%d arrived", a)
	switch {
	case !d.known && len(d.unread) == 0:
		arrived = "arrivals unknown"
	case len(d.cut) > 0:
		arrived = "at least " + arrived
	}
	failed := fmt.Sprintf("%d failed", f)
	if fixed > 0 {
		failed += fmt.Sprintf(" (%d fixed)", fixed)
	}
	title = fmt.Sprintf("Queue Goblin this week: %s, %s, %d waiting on you", arrived, failed, w)
	if o.Brief {
		return title, join(d.briefLines())
	}
	for _, per := range []int{maxLines, 6, 4, 3, 2, 1, 0} {
		if body = join(d.fullLines(clean, per)); len(body) <= maxBytes {
			return title, body
		}
	}
	return title, cutBytes(body, maxBytes)
}

// cutBytes cuts s to at most max bytes, on a rune boundary, ending with "…".
func cutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func (d *Digest) also() string {
	var parts []string
	if d.updates != nil && *d.updates > 0 {
		if *d.updates == 1 {
			parts = append(parts, "1 app has an update waiting.")
		} else {
			parts = append(parts, fmt.Sprintf("%d apps have an update waiting.", *d.updates))
		}
	}
	if d.actions > 0 {
		parts = append(parts, "You ran "+plural(d.actions, "fix-it action", "fix-it actions")+".")
	}
	if len(parts) == 0 {
		return ""
	}
	return "Also: " + strings.Join(parts, " ")
}

// section is "Name: item. item. And N more." with at most per items, then
// notes (never cut), or "Name: empty" with neither.
func section(name string, items []string, per int, empty string, notes ...string) string {
	var out []string
	if len(items) > per {
		out = append(out, items[:per]...)
		out = append(out, fmt.Sprintf("And %d more.", len(items)-per))
	} else {
		out = append(out, items...)
	}
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return name + ": " + empty
	}
	return name + ": " + strings.Join(out, " ")
}

func titleYear(title string, year int) string {
	if year > 0 {
		return fmt.Sprintf("%s (%d)", title, year)
	}
	return title
}

// sentence ends s with " (note)." or ".", dropping a final period first.
func sentence(s, note string) string {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".")
	if note != "" {
		return s + " (" + note + ")."
	}
	return s + "."
}

// shown is a text from the stack fit for a full message (cleaned), or the
// stand-in when it looks like it names a path, host or address.
func shown(text string, clean func(string) string) string {
	if !Plain(text) {
		return hidden
	}
	return clean(text)
}

// Plain reports whether s can go in a full digest: it names no path, host,
// address or URL. The rule, as README and SECURITY state it: Queue Goblin first
// drops invisible formatting characters (Unicode Cf) and narrow spaces, and
// reads fullwidth ASCII and the lookalikes listed in asciiLookalikes as
// ASCII. Then s is not plain when:
//   - it holds / \ @ = & [ ] < > or a backtick, anywhere;
//   - a dot sits between two letters or digits, or a colon before a digit
//     or another colon (at the very start too), or between two ASCII hex
//     digits (combining marks, and the characters the next rule counts
//     that are not letters or digits, are skipped here, so they cannot
//     split a host name);
//   - between two letters or digits of any script sits a character that
//     is not ASCII, a Latin, Greek or Cyrillic letter (not a modifier or
//     "other" letter: é and Ж are such letters, the sinological dot is
//     not), a space, a curly quote or a dash; alone, or in a run of such
//     characters that are not letters or digits (combining marks,
//     symbols, punctuation).
//
// So every combining mark between letters counts (a decomposed accent
// too), a lookalike counts between letters of any script, and a word of
// three or more letters in Chinese, Japanese or another script is not
// plain either: its letters cannot be told from lookalikes. A bare host
// name (qbit-vm) cannot be told from a word, so it passes; so does a
// letter that looks like another letter (a dotless i between letters).
func Plain(s string) bool {
	r := asciiLookalikes(s)
	if strings.ContainsAny(string(r), "/\\@[]<>=&`") {
		return false
	}
	alnum := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	// odd is a character the third rule counts: not ASCII, not a Latin,
	// Greek or Cyrillic letter, not a curly quote, a dash or a space.
	odd := func(c rune) bool {
		return c >= 0x80 && !wordLetter(c) && !wordMark(c) && !unicode.Is(unicode.Zs, c)
	}
	skip := func(c rune) bool { return odd(c) && !alnum(c) }
	// The dot and colon rules skip combining marks and the odd characters
	// that are not letters or digits, so neither can split a host name.
	flat := make([]rune, 0, len(r))
	for _, c := range r {
		if !unicode.In(c, unicode.Mn, unicode.Me) && !skip(c) {
			flat = append(flat, c)
		}
	}
	hex := func(c rune) bool { return c < 0x80 && (unicode.IsDigit(c) || strings.ContainsRune("abcdefABCDEF", c)) }
	for i := 0; i+1 < len(flat); i++ {
		switch flat[i] {
		case '.':
			if i > 0 && alnum(flat[i-1]) && alnum(flat[i+1]) {
				return false
			}
		case ':':
			if unicode.IsDigit(flat[i+1]) || flat[i+1] == ':' || (i > 0 && hex(flat[i-1]) && hex(flat[i+1])) {
				return false
			}
		}
	}
	// Any other character between two letters or digits, alone or with
	// others of its kind that are not letters or digits around it.
	for i, c := range r {
		if !odd(c) {
			continue
		}
		j, k := i, i
		for j > 0 && skip(r[j-1]) {
			j--
		}
		for k+1 < len(r) && skip(r[k+1]) {
			k++
		}
		if j > 0 && k+1 < len(r) && alnum(r[j-1]) && alnum(r[k+1]) {
			return false
		}
	}
	return true
}

// wordLetter reports whether c is a letter of the Latin, Greek or Cyrillic
// script, which sits between ASCII letters in plain words (Café, naïve)
// and looks like no part of a host, path or address. A modifier letter
// (Lm) and an "other" letter (Lo: the sinological dot, the clicks, the
// glottal stop, the ordinal indicators) are not plain word letters: some
// of them look like a dot, a bar or a mark.
func wordLetter(c rune) bool {
	return unicode.IsLetter(c) && !unicode.Is(unicode.Lm, c) && !unicode.Is(unicode.Lo, c) &&
		unicode.In(c, unicode.Latin, unicode.Greek, unicode.Cyrillic)
}

// wordMark reports whether c is a curly quote or a dash, which sits between
// letters in plain words (couldn't, re-check) and looks like no part of a
// host, path or address.
func wordMark(c rune) bool {
	return (c >= 0x2010 && c <= 0x2015) || (c >= 0x2018 && c <= 0x201f)
}

// asciiLookalikes is s as Plain judges it: invisible formatting characters
// (Cf: a zero-width space or joiner, a direction mark) and narrow spaces
// dropped, fullwidth ASCII as ASCII, and these lookalikes as ASCII: the
// ideographic, halfwidth ideographic, one dot leader and small full stops
// as a dot; the small colon and ratio as a colon; the division and
// fraction slashes as a slash; the small reverse solidus as a backslash;
// the small at sign as an at sign.
func asciiLookalikes(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, c := range s {
		switch {
		case unicode.Is(unicode.Cf, c):
			continue
		case c == 0x2006 || c == 0x2008 || c == 0x2009 || c == 0x200a || c == 0x202f: // narrow spaces: six-per-em, punctuation, thin, hair, narrow no-break
			continue
		case c >= 0xff01 && c <= 0xff5e: // fullwidth forms of ASCII
			c -= 0xfee0
		case c == 0x3002 || c == 0xff61 || c == 0x2024 || c == 0xfe52: // ideographic, halfwidth, leader and small dots
			c = '.'
		case c == 0xfe55 || c == 0x2236: // small colon, ratio
			c = ':'
		case c == 0x2215 || c == 0x2044: // division and fraction slashes
			c = '/'
		case c == 0xfe68: // small reverse solidus
			c = '\\'
		case c == 0xfe6b: // small at sign
			c = '@'
		}
		out = append(out, c)
	}
	return out
}

func (d *Digest) fullLines(clean func(string) string, per int) []string {
	day := func(t time.Time) string { return t.In(d.loc).Format("Mon 2 Jan") }

	var arrived []string
	for _, a := range d.arrivals {
		switch {
		case a.film && a.upgrades > 0:
			arrived = append(arrived, clean(titleYear(a.title, a.year))+" (upgrade).")
		case a.film:
			arrived = append(arrived, clean(titleYear(a.title, a.year))+".")
		case a.count == 1 && a.upgrades > 0:
			arrived = append(arrived, clean(a.title)+" "+a.one+" (upgrade).")
		case a.count == 1:
			arrived = append(arrived, clean(a.title)+" "+a.one+".")
		case a.upgrades > 0:
			arrived = append(arrived, fmt.Sprintf("%s: %d episodes (%s).", clean(a.title), a.count, plural(a.upgrades, "upgrade", "upgrades")))
		default:
			arrived = append(arrived, fmt.Sprintf("%s: %d episodes.", clean(a.title), a.count))
		}
	}
	var notes []string
	for _, app := range d.cut {
		notes = append(notes, app+" had more history than Queue Goblin reads, so these are at least the counts.")
	}
	for _, app := range d.unread {
		notes = append(notes, app+"'s history could not be read.")
	}
	empty := "nothing."
	if !d.known && len(d.unread) == 0 {
		empty = "unknown (no Sonarr or Radarr is set up)."
	}
	lines := []string{section("Arrived", arrived, per, empty, notes...)}

	var failed []string
	for _, f := range d.downloads {
		what := clean(titleYear(f.title, f.year))
		if !f.film && f.count == 1 {
			what = clean(f.title) + " " + f.one
		} else if !f.film {
			what = fmt.Sprintf("%s (%d episodes)", clean(f.title), f.count)
		}
		reason := ""
		if f.reason != "" && Plain(f.reason) {
			reason = clean(f.reason)
		}
		failed = append(failed, sentence(f.app+": a download of "+what+" failed", reason))
	}
	for _, p := range append(append([]problem(nil), d.problems...), d.requests...) {
		note := ""
		if p.fixed {
			note = "fixed on " + p.when.In(d.loc).Format("Mon")
		}
		failed = append(failed, sentence(shown(p.text, clean), note))
	}
	byHand := ""
	if d.byHand > 0 {
		byHand = plural(d.byHand, "download", "downloads") + " removed by hand, in " + strings.Join(d.byHandApps, " or ") + "."
	}
	lines = append(lines, section("Failed", failed, per, "nothing.", byHand))

	var waiting []string
	for _, b := range d.backups {
		waiting = append(waiting, sentence(shown(b, clean), ""))
	}
	for _, p := range d.open {
		waiting = append(waiting, sentence(shown(p.text, clean), "since "+day(p.when)))
	}
	for _, s := range d.stuckAt {
		waiting = append(waiting, plural(s.n, s.one, s.many)+".")
	}
	if d.pending > 0 {
		waiting = append(waiting, d.pendingText()+".")
	}
	if d.atRisk > 0 {
		waiting = append(waiting, d.atRiskText()+" in the next 7 days.")
	}
	return append(lines, section("Waiting on you", waiting, per, "nothing."))
}

func (d *Digest) pendingText() string {
	if d.pending == 1 {
		return "1 request waits for approval"
	}
	return fmt.Sprintf("%d requests wait for approval", d.pending)
}

func (d *Digest) atRiskText() string {
	if d.atRisk == 1 {
		return "1 upcoming item is at risk"
	}
	return fmt.Sprintf("%d upcoming items are at risk", d.atRisk)
}

// briefLines are the sections as counts: no names, reasons or texts.
func (d *Digest) briefLines() []string {
	var parts []string
	if d.episodes > 0 {
		parts = append(parts, plural(d.episodes, "episode", "episodes"))
	}
	if d.films > 0 {
		parts = append(parts, plural(d.films, "film", "films"))
	}
	arrived := "Arrived: nothing."
	switch {
	case len(parts) > 0:
		arrived = "Arrived: " + strings.Join(parts, ", ")
		if d.upgrades > 0 {
			arrived += " (" + plural(d.upgrades, "upgrade", "upgrades") + ")"
		}
		arrived += "."
	case !d.known && len(d.unread) == 0:
		arrived = "Arrived: unknown."
	}
	if len(d.cut) > 0 {
		arrived += " Some counts are at least these."
	}
	if n := len(d.unread); n == 1 {
		arrived += " 1 app's history could not be read."
	} else if n > 1 {
		arrived += fmt.Sprintf(" %d apps' history could not be read.", n)
	}

	parts = nil
	if n := len(d.downloads); n > 0 {
		parts = append(parts, plural(n, "download", "downloads"))
	}
	withFixed := func(ps []problem, one, many string) {
		if len(ps) == 0 {
			return
		}
		s := plural(len(ps), one, many)
		if fx := countFixed(ps); fx > 0 {
			s += fmt.Sprintf(" (%d fixed)", fx)
		}
		parts = append(parts, s)
	}
	withFixed(d.problems, "problem", "problems")
	withFixed(d.requests, "request", "requests")
	failed := "Failed: nothing."
	if len(parts) > 0 {
		failed = "Failed: " + strings.Join(parts, ", ") + "."
	}
	if d.byHand > 0 {
		failed += " " + plural(d.byHand, "download", "downloads") + " removed by hand."
	}

	parts = nil
	if n := len(d.backups); n == 1 {
		parts = append(parts, "1 app's backups are old")
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("%d apps' backups are old", n))
	}
	if n := len(d.open); n > 0 {
		parts = append(parts, plural(n, "problem", "problems")+" open for a day or more")
	}
	for _, s := range d.stuckAt {
		parts = append(parts, plural(s.n, s.one, s.many))
	}
	if d.pending > 0 {
		parts = append(parts, d.pendingText())
	}
	if d.atRisk > 0 {
		parts = append(parts, d.atRiskText())
	}
	waiting := "Waiting on you: nothing."
	if len(parts) > 0 {
		waiting = "Waiting on you: " + strings.Join(parts, "; ") + "."
	}
	return []string{arrived, failed, waiting}
}
