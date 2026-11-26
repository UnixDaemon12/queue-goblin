package server

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The History page (roadmap 2.12): what broke, recovered and changed, a
// section per day, newest first. Five or more events of one kind in the
// same minute (a restart) are one fold cell; the flips of one subject in a
// day are one cell with its path; a page holds 50 cells, the newest page
// the last 7 days, and "Older" leads further back. The filter shows All
// (the default: a change is often why something broke), Problems or
// Changes. feat/settings-history adds a Settings filter later.

// History filters (?show=).
const (
	histAll      = "all"
	histProblems = "problems"
	histChanges  = "changes"
)

const (
	// histPageSize is how many cells one page of History shows.
	histPageSize = 50
	// histBurstMin is how many events of one kind in one minute make a burst.
	histBurstMin = 5
	// histBurstItems is how many subjects a burst's fold names.
	histBurstItems = 20
	// histWindow is how far back the newest page goes.
	histWindow = 7 * 24 * time.Hour
	// histTitleWords is how many words a cell's title shows (roadmap 2.12),
	// histCellWords title and facts line together; a longer text is cut
	// and shown whole in the cell's fold.
	histTitleWords = 10
	histCellWords  = 18
	// histPathSteps is how many states a flip's path names in full.
	histPathSteps = 4
	// histBeforeDigits bounds ?before= (Unix seconds), histSkipDigits
	// ?skip= (cells of one second; a second holds at most 28: four of
	// each of the seven kinds, a fifth makes a burst).
	histBeforeDigits = 12
	histSkipDigits   = 3
	// histPageBytes bounds a page's cells and day sections by their
	// weight, an upper bound on their HTML, so a page stays under roadmap
	// 3.2's 30 KB with the shell around it whatever the journal holds (both
	// are tested). What a cell
	// shows is bounded too: a title at histTitleChars, a fold's whole text
	// at histLongChars (the journal's own cap; a file read back from disk
	// may hold longer), a burst's subject at histItemChars, a link at
	// histHrefChars (Queue Goblin's own are far shorter).
	histPageBytes  = 22 << 10
	histTitleChars = 72
	histLongChars  = 500
	histItemChars  = 120
	histHrefChars  = 200
	// histPlainMarkup and histFoldMarkup are the most markup a cell takes
	// around its texts (about 300 and 480 bytes), histDayBytes a day's
	// section around its cells (about 170).
	histPlainMarkup = 340
	histFoldMarkup  = 520
	histDayBytes    = 200
)

// histQuery is what a History request asks for: a filter, and the page of
// cells before a second (Unix time), 0 for the newest page. Skip is how
// many of the cells just below Before the newer page showed: the cells of
// one second that fill more than a page are split across pages.
type histQuery struct {
	Show   string
	Before int64
	Skip   int
}

// historyRefused is the banner for a query Queue Goblin did not make.
const historyRefused = "That History link is not one Queue Goblin makes. Here are the newest entries."

// parseHistoryQuery reads ?show=, ?before= and ?skip=. ok is false when
// any is not one Queue Goblin makes (a filter it does not have, a cursor that is
// not one positive whole number, a skip without a cursor, a key given
// twice): the page then shows the newest page of everything, and never
// echoes what was sent.
func parseHistoryQuery(q url.Values) (histQuery, bool) {
	hq := histQuery{Show: histAll}
	if vs, has := q["show"]; has {
		if len(vs) != 1 || (vs[0] != histAll && vs[0] != histProblems && vs[0] != histChanges) {
			return histQuery{Show: histAll}, false
		}
		hq.Show = vs[0]
	}
	if vs, has := q["before"]; has {
		if len(vs) != 1 || vs[0] == "" || len(vs[0]) > histBeforeDigits || strings.Trim(vs[0], "0123456789") != "" {
			return histQuery{Show: histAll}, false
		}
		n, err := strconv.ParseInt(vs[0], 10, 64)
		if err != nil || n <= 0 {
			return histQuery{Show: histAll}, false
		}
		hq.Before = n
	}
	if vs, has := q["skip"]; has {
		if hq.Before == 0 || len(vs) != 1 || vs[0] == "" || len(vs[0]) > histSkipDigits || strings.Trim(vs[0], "0123456789") != "" {
			return histQuery{Show: histAll}, false
		}
		n, err := strconv.Atoi(vs[0])
		if err != nil || n <= 0 {
			return histQuery{Show: histAll}, false
		}
		hq.Skip = n
	}
	return hq, true
}

// historyCell is one cell of History: one event, a burst or a flip.
type historyCell struct {
	Time  time.Time // its newest event's
	Clock string    // that time, "14:05"
	// Status is the cell's status class (ok, info, warn, fail, unknown);
	// Word the chip's or tag's word.
	Status, Word string
	Change       bool   // a change or a fix-it action: a tag, not a chip
	Text         string // the subject, cleaned and cut to histCellWords
	Long         string // the whole text, when Text is cut
	Href         string // a page of Queue Goblin's, or ""
	Path         string // a flip's states, oldest first
	Items        []string
	More         int // a burst's subjects beyond Items
	N            int // events in the cell
	Initial      bool
}

// HistoryDay is one day of History, newest first.
type HistoryDay struct {
	Label string
	Cells []historyCell
}

// histFilter is one link of the filter.
type histFilter struct {
	Label, Href string
	On          bool
}

// historyView is one page of History.
type historyView struct {
	Show    string
	Filters []histFilter
	Days    []HistoryDay
	Cells   int
	// Older is the query of the next page back, "" when there is none;
	// Newer links back to the newest page, on older pages only.
	Older, Newer string
	Since        string // "Last 7 days", or "Before Thu 14:05"
	Empty        bool   // the journal has no events at all
}

// OlderHref is the Older link.
func (v historyView) OlderHref() string { return "/history?" + v.Older }

// historyPageOf is one page of History from the journal's events (newest
// first, as Journal.Recent gives them).
func historyPageOf(events []journal.Event, q histQuery, now time.Time) historyView {
	v := historyView{Show: q.Show, Empty: len(events) == 0, Since: "Last 7 days"}
	for _, f := range []histFilter{{"All", "/history", false}, {"Problems", "/history?show=" + histProblems, false}, {"Changes", "/history?show=" + histChanges, false}} {
		f.On = strings.EqualFold(f.Label, q.Show)
		v.Filters = append(v.Filters, f)
	}
	es, plans := historyPlans(events, q.Show)
	sec := func(i int) int64 { return es[plans[i].order].Time.Unix() }
	cutoff, start := now.Add(-histWindow).Unix(), 0
	if q.Before > 0 {
		cutoff = 0 // historyPlans keeps only times after 1970
		start = sort.Search(len(plans), func(i int) bool { return sec(i) < q.Before })
		for first, k := start, 0; k < q.Skip && start < len(plans) && sec(start) == sec(first); k++ {
			start++
		}
		v.Since = "Before " + words.When(time.Unix(q.Before, 0), now)
		v.Newer = "/history"
		if q.Show != histAll {
			v.Newer += "?show=" + q.Show
		}
	}
	var cells []historyCell
	size, day := 0, 0
	for n := start; n < len(plans) && len(cells) < histPageSize && sec(n) >= cutoff; n++ {
		c := plans[n].cell(es)
		w := c.weight()
		if y, m, d := c.Time.Local().Date(); y*10000+int(m)*100+d != day {
			day, w = y*10000+int(m)*100+d, w+histDayBytes
		}
		if size += w; len(cells) > 0 && size > histPageBytes {
			break
		}
		cells = append(cells, c)
	}
	n, skip := start+len(cells), 0
	// The cells of one second stay on one page when they can: the next
	// page starts below a second. When they fill a page alone, the next
	// page starts after the ones shown (?skip=).
	if len(cells) > 0 && n < len(plans) && sec(n) == sec(n-1) {
		m := n
		for m > start && sec(m-1) == sec(n) {
			m--
		}
		if m > start {
			cells, n = cells[:m-start], m
		} else {
			skip = n - sort.Search(len(plans), func(i int) bool { return sec(i) <= sec(n) })
		}
	}
	if n < len(plans) {
		next := cutoff // nothing in the last 7 days: the page before them
		switch {
		case skip > 0:
			next = sec(n) + 1
		case len(cells) > 0:
			next = sec(n - 1)
		}
		o := url.Values{"before": {strconv.FormatInt(next, 10)}}
		if skip > 0 {
			o.Set("skip", strconv.Itoa(skip))
		}
		if q.Show != histAll {
			o.Set("show", q.Show)
		}
		v.Older = o.Encode()
	}
	v.Cells = len(cells)
	v.Days = daysOf(cells, now)
	return v
}

// weight is an upper bound on a cell's HTML in bytes: its markup at the
// most it takes, and each text at the most it grows once escaped (a link
// is percent-encoded and escaped, five bytes a byte at most).
func (c historyCell) weight() int {
	n := histPlainMarkup
	if len(c.Items) > 0 || c.Long != "" {
		n = histFoldMarkup
	}
	n += escLen(c.Text) + escLen(c.Long) + escLen(c.Path) + escLen(c.Clock) + 5*len(c.Href)
	for _, it := range c.Items {
		n += escLen(it) + len("<li></li>")
	}
	return n
}

// escLen is s's length once html/template escapes it as text: & ' " +
// become five bytes, < > four, a NUL three (U+FFFD).
func escLen(s string) int {
	n := len(s)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&', '\'', '"', '+':
			n += 4
		case '<', '>':
			n += 3
		case 0:
			n += 2
		}
	}
	return n
}

// daysOf groups cells (newest first) by local day.
func daysOf(cells []historyCell, now time.Time) []HistoryDay {
	out := []HistoryDay{}
	today := now.Local().Format(time.DateOnly)
	yesterday := now.Local().AddDate(0, 0, -1).Format(time.DateOnly) // not -24h: days are 23 or 25 hours at DST changes
	for _, c := range cells {
		t := c.Time.Local()
		label := t.Format("Monday 2 January")
		if t.Year() != now.Local().Year() {
			label = t.Format("Monday 2 January 2006")
		}
		switch t.Format(time.DateOnly) {
		case today:
			label = "Today"
		case yesterday:
			label = "Yesterday"
		}
		if len(out) == 0 || out[len(out)-1].Label != label {
			out = append(out, HistoryDay{Label: label})
		}
		out[len(out)-1].Cells = append(out[len(out)-1].Cells, c)
	}
	return out
}

// histClass is an event's kind, for bursts: a burst is one kind.
type histClass int

const (
	clsStarted histClass = iota // a problem began
	clsFound                    // a problem found on Queue Goblin's first look
	clsCleared                  // a problem ended
	clsWorse                    // a problem got worse (Needs attention to Failing)
	clsBetter                   // a problem eased, still not fine
	clsChange                   // a version or setting changed
	clsAction                   // a fix-it action, or a refused password
)

// burstText is a burst's title.
var burstText = map[histClass]string{
	clsStarted: "%d problems started", clsFound: "%d problems found on the first look", clsCleared: "%d problems cleared",
	clsWorse: "%d problems got worse", clsBetter: "%d problems got better", clsChange: "%d changes", clsAction: "%d fix-it events",
}

// toStatus is the status an event moved to.
func toStatus(e journal.Event) string {
	if e.To != "" && e.Kind == journal.KindStatus {
		return e.To
	}
	return e.Status
}

func classOf(e journal.Event) histClass {
	switch {
	case actionEvent(e):
		return clsAction
	case e.Kind == journal.KindChange:
		return clsChange
	case toStatus(e) == journal.OK:
		return clsCleared
	case e.Initial:
		return clsFound
	case e.From == "" || e.From == journal.OK:
		return clsStarted
	case journal.Rank(toStatus(e)) > journal.Rank(e.From):
		return clsWorse
	}
	return clsBetter
}

// histProblem reports whether an event is a problem's (what broke,
// recovered or was refused) rather than a change (versions, settings and
// fix-it actions).
func histProblem(e journal.Event) bool {
	if actionEvent(e) {
		return strings.HasPrefix(e.Key, "security:")
	}
	return e.Kind != journal.KindChange
}

// histPlan is a cell before its text is made: its place and its events.
// Its time is its newest event's, es[order].Time. Only the cells a page
// shows are made (cell), so a full journal costs a page little more than
// a short one; a plan is kept small, as a page plans every event the
// journal keeps (H21: journal.MaxKept).
type histPlan struct {
	order int       // the newest event's place (a single event's own), to break ties in time
	group []int     // a burst's or a flip's events, newest first
	cls   histClass // a burst's kind
	flip  bool
}

// cell makes the plan's cell.
func (p histPlan) cell(es []*journal.Event) historyCell {
	switch {
	case p.flip:
		return flipCell(es, p.group)
	case p.group != nil:
		return burstCell(es, p.group, p.cls)
	}
	return singleCell(*es[p.order])
}

// historyPlans plans the cells of the events show keeps, newest first,
// and gives the events they index. The planner borrows the caller's immutable
// snapshot for this synchronous projection, and sorts only its own pointers.
func historyPlans(events []journal.Event, show string) ([]*journal.Event, []histPlan) {
	es := make([]*journal.Event, 0, len(events))
	for i := range events {
		e := &events[i]
		// A time at or before 1970 is a clock's error, and no page cursor
		// (?before=, a positive second) could reach it.
		if e.Time.Unix() > 0 && (show == histAll || (show == histProblems) == histProblem(*e)) {
			es = append(es, e)
		}
	}
	// Newest first by time: the journal keeps the order of its looks, and
	// a clock set back can break that.
	sort.SliceStable(es, func(i, j int) bool { return es[i].Time.After(es[j].Time) })
	used := make([]bool, len(es))
	plans := make([]histPlan, 0, len(es)) // at most one plan an event: no regrowth

	// Bursts: the events of one minute are next to each other.
	for lo := 0; lo < len(es); {
		minute := es[lo].Time.Truncate(time.Minute)
		hi := lo + 1
		for hi < len(es) && es[hi].Time.Truncate(time.Minute).Equal(minute) {
			hi++
		}
		if hi-lo >= histBurstMin {
			var by [clsAction + 1][]int
			for i := lo; i < hi; i++ {
				c := classOf(*es[i])
				by[c] = append(by[c], i)
			}
			for c, g := range by {
				if len(g) >= histBurstMin {
					plans = append(plans, histPlan{order: g[0], group: g, cls: histClass(c)})
					for _, j := range g {
						used[j] = true
					}
				}
			}
		}
		lo = hi
	}

	type flipKey struct {
		day int
		key string
	}
	dayOf := func(t time.Time) int { y, m, d := t.Local().Date(); return y*10000 + int(m)*100 + d }
	flips := map[flipKey][]int{}
	flippable := func(i int) bool { return !used[i] && es[i].Kind == journal.KindStatus && !actionEvent(*es[i]) }
	for i := range es {
		if flippable(i) {
			k := flipKey{dayOf(es[i].Time), es[i].Key}
			flips[k] = append(flips[k], i)
		}
	}
	for i := range es {
		if used[i] {
			continue
		}
		if flippable(i) {
			if g := flips[flipKey{dayOf(es[i].Time), es[i].Key}]; len(g) > 1 {
				if g[0] == i {
					plans = append(plans, histPlan{order: i, group: g, flip: true})
				}
				continue
			}
		}
		plans = append(plans, histPlan{order: i})
	}
	sort.SliceStable(plans, func(i, j int) bool {
		if a, b := es[plans[i].order].Time, es[plans[j].order].Time; !a.Equal(b) {
			return a.After(b)
		}
		return plans[i].order < plans[j].order
	})
	return es, plans
}

// newCell is a cell at e's time, of the status st.
func newCell(e journal.Event, st string, change bool) historyCell {
	c := historyCell{Time: e.Time, Clock: e.Time.Local().Format("15:04"), Status: st, Change: change, Href: historyHref(e.Href), N: 1}
	switch {
	case st == journal.OK:
		c.Word = "Recovered"
	case change && strings.HasPrefix(e.Key, journal.PairingPrefix):
		c.Word = "Pairing" // a pairing audit record (lane P7)
	case change && actionEvent(e):
		c.Word = "Fix-it"
	case change:
		c.Word = "Change"
	default:
		c.Word = statusLabel(st)
	}
	return c
}

func singleCell(e journal.Event) historyCell {
	cls := classOf(e)
	change := cls == clsChange || (cls == clsAction && e.Status != journal.Warn && e.Status != journal.Fail)
	c := newCell(e, pillClass(e.Status), change)
	c.Initial = e.Initial
	c.setText(historyText(e.Text), 1+boolWords(c.Initial, 2))
	return c
}

// burstCell is the events g of one kind in one minute: how many and what,
// its subjects named in its fold.
func burstCell(es []*journal.Event, g []int, cls histClass) historyCell {
	newest := es[g[0]]
	st := journal.OK
	switch cls {
	case clsChange:
		st = journal.Info
	case clsCleared:
	default:
		st = journal.Info
		for _, j := range g {
			if s := pillClass(toStatus(*es[j])); journal.Rank(s) > journal.Rank(st) {
				st = s
			}
		}
	}
	c := newCell(*newest, st, cls == clsChange || (cls == clsAction && st == journal.Info))
	c.Href, c.N = "", len(g)
	c.Text = fmt.Sprintf(burstText[cls], len(g))
	href, same := historyHref(newest.Href), true
	var subjects []string
	for _, j := range g {
		sub, _ := cutText(subject(es[j].Text), histItemChars)
		subjects = append(subjects, sub)
		same = same && historyHref(es[j].Href) == href
	}
	sort.Strings(subjects)
	if len(subjects) > histBurstItems {
		c.More, subjects = len(subjects)-histBurstItems, subjects[:histBurstItems]
	}
	c.Items = subjects
	if same {
		c.Href = href
	}
	return c
}

// flipCell is one subject's events in a day (newest first): one cell at
// its latest time and status, its path from the first state to the last.
func flipCell(es []*journal.Event, g []int) historyCell {
	latest := es[g[0]]
	c := newCell(*latest, pillClass(toStatus(*latest)), false)
	c.N = len(g)
	var steps []string
	for k := len(g) - 1; k >= 0; k-- {
		e := es[g[k]]
		w := statusLabel(toStatus(*e))
		if toStatus(*e) == journal.OK {
			w = "Recovered"
		}
		steps = append(steps, e.Time.Local().Format("15:04")+" "+w)
	}
	// The facts line is the path, its middle counted when long; a phone
	// may clamp it to two lines, so the fold lists the steps, the newest 20.
	path := steps
	if len(steps) > histPathSteps {
		path = []string{steps[0], fmt.Sprintf("%d more", len(steps)-3), steps[len(steps)-2], steps[len(steps)-1]}
	}
	c.Path, c.Items = strings.Join(path, " → "), steps
	if k := len(steps) - histBurstItems; k > 0 {
		c.Items = append([]string{fmt.Sprintf("%d earlier", k)}, steps[k:]...)
	}
	text := ""
	for _, j := range g { // the latest wording of the problem itself
		if text = subject(es[j].Text); !strings.HasPrefix(es[j].Text, "Resolved: ") {
			break
		}
	}
	c.setText(text, len(strings.Fields(c.Path)))
	return c
}

// setText sets the cell's title: the whole text when it fits beside the
// facts line, else its first words, with the whole text in the fold.
func (c *historyCell) setText(text string, factWords int) {
	limit := min(histTitleWords, max(histCellWords-factWords, 6))
	short, cut := text, false
	if ws := strings.Fields(text); len(ws) > limit {
		short, cut = strings.TrimRight(strings.Join(ws[:limit-1], " "), ",;:"), true
	}
	if s, more := cutText(short, histTitleChars); more {
		short, cut = strings.TrimSuffix(s, "…"), true
	}
	if !cut {
		c.Text = text
		return
	}
	c.Text = short + "…"
	c.Long, _ = cutText(text, histLongChars)
}

// cutText is s cut to at most n bytes, at a space when one is near, with
// "…"; more reports whether it was cut.
func cutText(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	cut := s[:n]
	for cut != "" && !utf8.ValidString(cut) { // not inside a character
		cut = cut[:len(cut)-1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…", true
}

// boolWords is n when b, else 0.
func boolWords(b bool, n int) int {
	if b {
		return n
	}
	return 0
}

// subject is an event's text without "Resolved: ", cleaned.
func subject(text string) string {
	return historyText(strings.TrimPrefix(text, "Resolved: "))
}

// historyText is an event's text as History shows it: cleaned of control
// characters, with Go's network error text in a few words. Journals
// written before those messages were put in words still hold it
// ("…: dial tcp: lookup seerr on 127.0.0.11:53: no such host.").
func historyText(text string) string {
	cut := -1
	for _, m := range []string{"dial tcp", "dial udp", "lookup ", `Get "`, `Post "`, "GET /", "POST /", "read tcp", "write tcp", "x509:", "tls:", "i/o timeout", "context deadline exceeded"} {
		if i := strings.Index(text, m); i >= 0 && (cut < 0 || i < cut) {
			cut = i
		}
	}
	if cut >= 0 {
		if head := strings.LastIndex(text[:cut], ": "); head > 0 {
			text = text[:head] + ": " + words.Reason(errors.New(text[head+2:])) + "."
		}
	}
	return trace.Clean(text)
}

// historyHref is a link to a page of Queue Goblin's own, or "": the journal file
// is read back from disk, so a link to anywhere else is never followed.
func historyHref(h string) string {
	if len(h) > histHrefChars || !strings.HasPrefix(h, "/") || strings.HasPrefix(h, "//") || strings.ContainsAny(h, `\:`) {
		return ""
	}
	return h
}
