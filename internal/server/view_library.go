package server

import (
	"fmt"
	"html/template"
	"slices"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/forecast"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
)

// The Library page (roadmap 2.4): what library.html shows, worked out once
// per view so the template only lays it out. Storage is a card per disk,
// worst first, with a forecast chip in the forecast's colour and the calm
// disks folded once there are many; Coming up's At risk lines are one link
// cell per cause; the media server's checks are cells with chips; Worth
// knowing holds what no card says.

func init() {
	registerView("library", func(s *Server) template.FuncMap {
		c := &pageNeeds{}
		return template.FuncMap{"libraryView": func(p page) libPage {
			v := libraryViewOf(p.Snapshot)
			if len(p.snoozed) == 0 {
				return v
			}
			raw, visible := c.get(s, p)
			for _, a := range raw {
				if _, hidden := p.snoozed[a.Key]; hidden && areaPage[a.Area] == "library" {
					v.snoozedSummary(placeCounts(visible, p.Snapshot)["library"])
					break
				}
			}
			return v
		}, "libRows": libRows}
	})
}

// libTitles are the apps' names as the page shows them, so each Coming up
// row names its app without making a new string (the page's allocation
// budget).
var libTitles = map[string]string{"sonarr": "Sonarr", "radarr": "Radarr"}

// libApp is an app's name for the page: "sonarr" is "Sonarr".
func libApp(s string) string {
	if t, ok := libTitles[s]; ok {
		return t
	}
	return title(s)
}

// libRow is one row of a Coming up day: an item, and the apps that list
// it the same way, "Sonarr, Sonarr-4k" (roadmap 1.8 rule 8: group
// repeats; two instances of one app list every episode twice).
type libRow struct {
	library.Item
	Apps string
}

// libRows groups a day's items into rows: the same title, episode or kind
// and time, with the same state (file, monitored, risk, when Radarr looks
// for it), is one row naming each app; anything that differs is a row of
// its own, so the app at risk is always named. Rows keep the items' order.
func libRows(items []library.Item) []libRow {
	rows := make([]libRow, 0, len(items))
next:
	for _, it := range items {
		for i := range rows {
			if r := &rows[i]; sameRow(r.Item, it) {
				r.Apps += ", " + libApp(it.Service)
				continue next
			}
		}
		rows = append(rows, libRow{Item: it, Apps: libApp(it.Service)})
	}
	return rows
}

// sameRow reports whether two apps list an item the same way.
func sameRow(a, b library.Item) bool {
	return a.Title == b.Title && a.Episode == b.Episode && a.Kind == b.Kind && a.When.Equal(b.When) && a.HasFile == b.HasFile &&
		a.Monitored == b.Monitored && a.Risk == b.Risk && a.LooksFrom.Equal(b.LooksFrom) && a.NoDate == b.NoDate
}

// libChip is a chip with its own words: "Full in about 5 days", "2 at risk".
type libChip struct{ Class, Text string }

// libPage is the Library page's view of a snapshot.
type libPage struct {
	// Chips and Facts are the page's summary line, ten words at most.
	Chips  []libChip
	Facts  string
	Errors []readError
	// Volumes are the disk cards shown open, worst first; Fine the calm
	// ones folded under "Fine · n" (fineFoldAt); Disks counts them all.
	Volumes []volumeCard
	Fine    []volumeCard
	// Same are the disks folded because sameFoldAt or more share their
	// forecast: the first of them stays in Volumes, the rest fold under
	// "Also full in about 5 days · n" (page rule 8).
	Same   []sameForecast
	Disks  int
	Causes []causeCell
	Media  *mediaView
	// Known is Worth knowing: the findings no card shows (a volume nearly
	// full and a root folder out of reach are on their Storage card), and
	// KnownWorst their worst status when it needs someone (not ok or a note).
	Known      []library.Finding
	KnownWorst string
}

// sameForecast is one fold of disks that share a forecast.
type sameForecast struct {
	Label string // "Also full in about 5 days"
	Cards []volumeCard
}

// volumeCard is one disk: one volume, or the volumes of two apps that sit
// on the same disk (sameDisk).
type volumeCard struct {
	Title string
	// Class is the worst of the space left, the forecast and a root folder
	// out of reach (ok, warn or fail); the row's shape and the meter take
	// its colour.
	Class string
	Meter bool
	Used  float64
	Facts string
	// Chip is empty before the first forecast (the facts say when).
	Chip    libChip
	Folders []volumeFolder
	// Open: a root folder on it cannot be reached, so the card fails, says
	// "Not reachable" and its list starts open.
	Open bool
	// full: the space status when the space left is the worry (the
	// summary's "nearly full"); soon: the forecast's class when it is
	// amber or red and not the worry. A folder out of reach changes
	// neither: they are other problems, with other fixes.
	full, soon string
}

// volumeFolder is a root folder on a card. SameAs names the card's disk
// when the folder came from another app's volume at another path.
type volumeFolder struct {
	library.Folder
	SameAs string
}

// causeCell is one line of Coming up's At risk block.
type causeCell struct{ Class, Title, Facts, Href string }

// readError is one read that failed: the app, what it could not read, and
// the error itself (shown folded).
type readError struct{ Title, Sub, Detail string }

// mediaView is the media server with one cell per check.
type mediaView struct {
	*journey.Server
	Checks []libCheck
}

// libCheck is one of the media server's checks as a cell: a chip when it
// is not fine, its why (if any) in the cell's closed fold.
type libCheck struct{ Status, Title, Facts, Why string }

// nearlyFull is the chip of a volume whose space left is the worry.
const nearlyFull = "Nearly full"

// summaryWords caps the page's summary line (C2: ten words at most).
const summaryWords = 10

// fineFoldAt is how many disks it takes for the calm ones to fold (roadmap
// 1.8 rule 1); with fewer, every card shows.
const fineFoldAt = 4

// sameFoldAt is how many disks that need attention for the same forecast
// it takes for all but the first to fold.
const sameFoldAt = 3

// foldSameForecast keeps the first card of each forecast that sameFoldAt
// or more open cards share, and folds the rest; a card that fails for a
// folder out of reach, or has no forecast, stays open.
func foldSameForecast(cards []volumeCard) ([]volumeCard, []sameForecast) {
	n := map[string]int{}
	for _, c := range cards {
		if c.Chip.Text != "" && c.Class == c.Chip.Class && !c.Open {
			n[c.Class+"\x00"+c.Chip.Text]++
		}
	}
	var open []volumeCard
	var same []sameForecast
	at := map[string]int{}
	for _, c := range cards {
		k := c.Class + "\x00" + c.Chip.Text
		if c.Chip.Text == "" || c.Class != c.Chip.Class || c.Open || n[k] < sameFoldAt {
			open = append(open, c)
			continue
		}
		i, ok := at[k]
		if !ok {
			at[k] = len(same)
			same = append(same, sameForecast{Label: "Also " + strings.ToLower(c.Chip.Text[:1]) + c.Chip.Text[1:]})
			open = append(open, c)
			continue
		}
		same[i].Cards = append(same[i].Cards, c)
	}
	return open, same
}

// libraryViewOf is the page's view; zero without a library.
func libraryViewOf(sn *Snapshot) libPage {
	var p libPage
	if sn == nil || sn.Library == nil {
		return p
	}
	lib := sn.Library
	cards := volumeCards(lib.Storage, sn.ForecastFor)
	p.Disks, p.Volumes = len(cards), cards
	if len(cards) >= fineFoldAt {
		p.Volumes = nil
		for _, c := range cards {
			if c.Class == "ok" {
				p.Fine = append(p.Fine, c)
			} else {
				p.Volumes = append(p.Volumes, c)
			}
		}
	}
	p.Volumes, p.Same = foldSameForecast(p.Volumes)
	for _, f := range lib.Findings {
		if strings.HasPrefix(f.Key, "storage:") || strings.HasPrefix(f.Key, "rootfolder:") {
			continue
		}
		p.Known = append(p.Known, f)
		if c := pillClass(f.Status); c != "ok" && c != "info" { // a note needs no one: no chip
			p.KnownWorst = worseOf(p.KnownWorst, c)
		}
	}
	for _, e := range lib.Errors {
		p.Errors = append(p.Errors, readErrorOf(e))
	}
	view := lib.View()
	for _, c := range view.Causes {
		p.Causes = append(p.Causes, causeOf(c))
	}
	if sn.Requests != nil && sn.Requests.Server != nil {
		p.Media = mediaOf(sn.Requests.Server)
	}

	// The summary: what needs a person, worst first, then the tightest free
	// space, while it fits in ten words.
	unreachable, atRisk := 0, 0
	for _, st := range lib.Storage {
		for _, f := range st.Folders {
			if !f.Accessible {
				unreachable++
			}
		}
	}
	// A card counts once: nearly full when the space left is its worry,
	// else filling soon when its forecast is amber or red.
	full, fullClass, soon, soonClass := 0, "", 0, ""
	for _, v := range cards {
		switch {
		case v.full != "":
			full++
			fullClass = worseOf(fullClass, v.full)
		case v.soon != "":
			soon++
			soonClass = worseOf(soonClass, v.soon)
		}
	}
	for _, it := range view.Items {
		if it.Risk == library.RiskGrab || it.Risk == library.RiskDownload || it.Risk == library.RiskImport {
			atRisk++
		}
	}
	var chips []libChip
	if unreachable > 0 {
		chips = append(chips, libChip{"fail", library.Plural(unreachable, "folder unreachable", "folders unreachable")})
	}
	if full > 0 {
		chips = append(chips, libChip{fullClass, fmt.Sprintf("%d nearly full", full)})
	}
	if soon > 0 {
		chips = append(chips, libChip{soonClass, fmt.Sprintf("%d fill soon", soon)})
	}
	// The chips are what the Library badge counts (placeCounts); items at risk and a calendar not
	// read, which no badge counts, are facts, without a colour.
	var facts []string
	if atRisk > 0 {
		facts = append(facts, fmt.Sprintf("%d at risk", atRisk))
	}
	if n := len(p.Errors); n > 0 {
		facts = append(facts, fmt.Sprintf("%d not read", n))
	}
	if f := lib.FreeLabel(); f != "" {
		facts = append(facts, f)
	}
	stable(chips)
	words := 0
	for _, c := range chips {
		if n := len(strings.Fields(c.Text)); words+n <= summaryWords {
			p.Chips = append(p.Chips, c)
			words += n
		}
	}
	var shown []string
	for _, f := range facts {
		if n := len(strings.Fields(f)); words+n <= summaryWords {
			shown = append(shown, f)
			words += n
		}
	}
	p.Facts = strings.Join(shown, " · ")
	return p
}

// snoozedSummary uses the badge count when a hidden issue changes the header.
// Storage measurements and the diagnostic rows still use the real snapshot.
func (p *libPage) snoozedSummary(c placeCount) {
	p.Chips = nil
	if c.Fail > 0 {
		p.Chips = append(p.Chips, libChip{"fail", fmt.Sprintf("%d failing", c.Fail)})
	}
	if c.Warn > 0 {
		p.Chips = append(p.Chips, libChip{"warn", library.Plural(c.Warn, "needs attention", "need attention")})
	}
	if c.Unknown > 0 {
		p.Chips = append(p.Chips, libChip{"unknown", fmt.Sprintf("%d unknown", c.Unknown)})
	}
}

// stable sorts chips worst first, keeping the order of equals.
func stable(chips []libChip) {
	for i := 1; i < len(chips); i++ {
		for j := i; j > 0 && libRank(chips[j].Class) > libRank(chips[j-1].Class); j-- {
			chips[j], chips[j-1] = chips[j-1], chips[j]
		}
	}
}

// statusRank orders the status words: fail, warn, unknown, info, ok.
func libRank(s string) int {
	switch s {
	case "fail":
		return 4
	case "warn":
		return 3
	case "unknown":
		return 2
	case "info":
		return 1
	}
	return 0
}

// worseOf is the worse of two status words ("" counts as ok).
func worseOf(a, b string) string {
	if libRank(b) > libRank(a) {
		return b
	}
	return a
}

// sameDiskSlack is how far apart two reads of one disk's free space may
// be: the apps are read at slightly different moments while downloads
// write.
const sameDiskSlack = 1e9

// sameDisk reports whether two volumes are one disk seen by two apps: the
// same size to the byte, free space within sameDiskSlack, and paths under
// the same top folder (or drive, or share). Queue Goblin cannot see a device id,
// so this is a judgment: the same disk at unrelated paths (Docker's /tv and
// /movies) stays two cards, and two disks of one size, under one top
// folder, with nearly the same free space, would show as one.
func sameDisk(a, b library.Storage) bool {
	gap := a.Free - b.Free
	if gap < 0 {
		gap = -gap
	}
	return a.Total > 0 && a.Total == b.Total && gap <= sameDiskSlack && diskTop(a.Mount) == diskTop(b.Mount)
}

// diskTop is a path's top folder: "/data" for /data/media/tv, "d:" for
// D:\TV, "//nas/media" for a share, "/" for the root. Under /mnt, /media
// and /srv, which hold one mount per disk (/mnt/disk1, /media/usb), it is
// the folder below them.
func diskTop(p string) string {
	if len(p) >= 2 && p[1] == ':' {
		return strings.ToLower(p[:2])
	}
	q := strings.ReplaceAll(p, `\`, "/")
	if rest, ok := strings.CutPrefix(q, "//"); ok {
		parts := strings.SplitN(rest, "/", 3)
		return strings.ToLower("//" + strings.Join(parts[:min(2, len(parts))], "/"))
	}
	first, rest, _ := strings.Cut(strings.TrimPrefix(q, "/"), "/")
	if first == "mnt" || first == "media" || first == "srv" {
		second, _, _ := strings.Cut(rest, "/")
		return "/" + first + "/" + second
	}
	return "/" + first
}

// volumeCards lays the volumes out as cards, one per disk, worst first
// (roadmap 1.1), equals in the order they were first seen.
func volumeCards(vols []library.Storage, fc func(library.Storage) forecast.Result) []volumeCard {
	var groups [][]library.Storage
	for _, st := range vols {
		placed := false
		for i := range groups {
			if sameDisk(groups[i][0], st) {
				groups[i] = append(groups[i], st)
				placed = true
				break
			}
		}
		if !placed {
			groups = append(groups, []library.Storage{st})
		}
	}
	cards := make([]volumeCard, 0, len(groups))
	for _, g := range groups {
		cards = append(cards, volumeOf(g, fc))
	}
	slices.SortStableFunc(cards, func(a, b volumeCard) int { return libRank(b.Class) - libRank(a.Class) })
	return cards
}

// volumeOf is one disk's card: the first volume's numbers, the worse space
// status and the more urgent forecast of them all; a root folder out of
// reach fails the card, whatever the rest says.
func volumeOf(g []library.Storage, fc func(library.Storage) forecast.Result) volumeCard {
	first := g[0]
	space, f := "", fc(first)
	for i, st := range g {
		if st.Status == library.Warn || st.Status == library.Fail {
			space = worseOf(space, st.Status)
		}
		if i > 0 {
			if h := fc(st); moreUrgent(h, f) {
				f = h
			}
		}
	}
	fcls := forecastClass(f)
	card := volumeCard{Title: first.Mount, Class: "ok"}
	if f.Known {
		card.Chip = libChip{fcls, forecastText(f)}
	}
	if fcls == "warn" || fcls == "fail" {
		card.Class, card.soon = fcls, fcls
	}
	card.Class = worseOf(card.Class, space)
	spaceChip := libRank(space) > libRank(fcls)
	if spaceChip {
		card.Chip, card.full, card.soon = libChip{space, nearlyFull}, space, ""
	}
	if first.Total > 0 {
		card.Meter, card.Used = true, first.Used
		card.Facts = fmt.Sprintf("%s free of %s · %.0f%% free", library.Size(first.Free), library.Size(first.Total), 100*float64(first.Free)/float64(first.Total))
	} else {
		card.Facts = library.Size(first.Free) + " free · size not reported"
	}
	for i, st := range g {
		for _, fo := range st.Folders {
			vf := volumeFolder{Folder: fo}
			if i > 0 && !library.Under(fo.Path, first.Mount) {
				vf.SameAs = first.Mount
			}
			card.Open = card.Open || !fo.Accessible
			card.Folders = append(card.Folders, vf)
		}
	}
	// A folder out of reach: nothing can be imported there, so the card
	// fails and its chip says why; the forecast moves to the facts.
	moved := spaceChip
	if card.Open {
		moved = moved || card.Chip.Text != ""
		card.Class, card.Chip = "fail", libChip{"fail", "Not reachable"}
	}
	switch {
	case !f.Known:
		card.Facts += " · forecast after a day"
	case f.Filling && moved:
		card.Facts += " · " + strings.ToLower(forecastText(f)[:1]) + forecastText(f)[1:] // "full in about 5 days"
	case f.Filling:
		card.Facts += " · " + library.Size(f.PerDay) + " a day"
	}
	card.Facts = factsJoin(strings.Split(card.Facts, " · "))
	return card
}

// forecastRank orders forecasts: failing, then warning, then known.
func forecastRank(f forecast.Result) int {
	switch forecastClass(f) {
	case "fail":
		return 3
	case "warn":
		return 2
	case "ok":
		return 1
	}
	return 0
}

// moreUrgent reports whether forecast a is more urgent than b.
func moreUrgent(a, b forecast.Result) bool {
	if ra, rb := forecastRank(a), forecastRank(b); ra != rb {
		return ra > rb
	}
	if a.Filling != b.Filling {
		return a.Filling
	}
	return a.Filling && a.DaysLeft < b.DaysLeft
}

// forecastClass is a forecast's colour: its level (which carries the
// store's margins against flapping), else red under forecast.FailDays and
// amber under forecast.WarnDays for a forecast made without levels, a calm
// ok otherwise, unknown before there is one.
func forecastClass(f forecast.Result) string {
	switch {
	case !f.Known:
		return "unknown"
	case f.Level == "fail" || f.Level == "warn":
		return f.Level
	case !f.Filling:
		return "ok"
	case f.DaysLeft < forecast.FailDays:
		return "fail"
	case f.DaysLeft < forecast.WarnDays:
		return "warn"
	}
	return "ok"
}

// forecastText is the forecast chip's words.
func forecastText(f forecast.Result) string {
	switch {
	case !f.Known:
		return "No forecast yet"
	case !f.Filling:
		return "Steady"
	case f.DaysLeft < 1:
		return "Full within a day"
	}
	return "Full in about " + DaysText(f.DaysLeft)
}

// riskWords say what a cause stops, for its facts line.
var riskWords = map[library.Risk]string{
	library.RiskGrab:     "won't be grabbed",
	library.RiskDownload: "won't be downloaded",
	library.RiskImport:   "won't be imported",
	library.RiskUnknown:  "cannot tell",
}

// causeOf tightens a cause line (spec 4.2 allows it) into a cell: its
// subject as the title, then "count · what · page". The library words
// every cause as "subject: count noun ..." ("Queue Goblin cannot tell for 3
// films: it could not read ..." puts the subject last); a line worded any
// other way keeps its words as the title and its count.
func causeOf(c library.Cause) causeCell {
	text := strings.TrimSuffix(strings.TrimSpace(c.Text), ".")
	cell := causeCell{Class: chipOf(c.Status).Class, Href: c.Href, Title: text}
	var facts []string
	if head, tail, ok := strings.Cut(text, ": "); ok {
		cell.Title = head
		if rest, tell := strings.CutPrefix(head, "Queue Goblin cannot tell"); tell {
			cell.Title = upperFirst(strings.TrimPrefix(tail, "it "))
			tail = strings.TrimSpace(strings.TrimPrefix(rest, " for"))
		}
		if f := strings.Fields(tail); len(f) >= 2 && strings.Trim(f[0], "0123456789") == "" {
			facts = append(facts, f[0]+" "+f[1])
		}
	}
	if len(facts) == 0 && c.Count > 0 {
		facts = append(facts, library.Plural(c.Count, "item", "items"))
	}
	if w := riskWords[c.Risk]; w != "" {
		facts = append(facts, w)
	}
	if c.Page != "" {
		facts = append(facts, c.Page)
	}
	cell.Facts = strings.Join(facts, " · ")
	return cell
}

// readErrorOf splits a library read error ("sonarr: could not read the
// calendar: <error>") into the app, what failed and the error. Anything
// else is its own title.
func readErrorOf(e string) readError {
	svc, rest, ok := strings.Cut(e, ": ")
	if !ok || svc == "" || strings.ContainsAny(svc, " \t") {
		return readError{Title: upperFirst(e)}
	}
	what, detail, _ := strings.Cut(rest, ": ")
	return readError{Title: title(svc), Sub: upperFirst(what), Detail: detail}
}

// connectWords say whether an app tells the media server when it imports,
// by the status of its connection check.
var connectWords = map[string]string{"ok": "updates on import", "warn": "not told on import", "info": "told in part", "unknown": "not read"}

// checkTitleWords is how long the server's own words may be to stand as
// a cell's title; longer, they fold under a short title.
const checkTitleWords = 12

// mediaOf is the media server's checks as cells: its own checks that no
// app cell shows, then a cell per app in the order the server report
// lists them, its connection first (a phone's two-line clamp keeps the
// start), then its counts beside the server's. A server Queue Goblin cannot
// read is one failing cell.
func mediaOf(srv *journey.Server) *mediaView {
	m := &mediaView{Server: srv}
	if !srv.Up {
		m.Checks = []libCheck{{Status: "fail", Title: "Queue Goblin cannot read " + srv.Name, Why: srv.Summary}}
		return m
	}
	if own := ownCheck(srv); own != nil {
		m.Checks = append(m.Checks, *own)
	}
	at := map[string]int{}
	cell := func(app string) *libCheck {
		i, ok := at[app]
		if !ok {
			i = len(m.Checks)
			at[app] = i
			m.Checks = append(m.Checks, libCheck{Title: title(app), Status: "ok"})
		}
		return &m.Checks[i]
	}
	conn, counts := map[string]string{}, map[string]string{}
	for _, c := range srv.Compare {
		cell(c.App)
		counts[c.App] = fmt.Sprintf("%s %s · %s shows %s", num(c.InApp), c.What, srv.Name, num(c.Server))
	}
	for _, c := range srv.Connects {
		a := cell(c.App)
		a.Status = pillClass(c.Status)
		conn[c.App] = connectWords[a.Status]
		if a.Status != "ok" {
			a.Why = c.Text
		}
	}
	for app, i := range at {
		var facts []string
		for _, f := range []string{conn[app], counts[app]} {
			if f != "" {
				facts = append(facts, f)
			}
		}
		m.Checks[i].Facts = strings.Join(facts, " · ")
	}
	return m
}

// ownCheck is the server's own checks (its scan, its folders, its counts)
// as one cell: what its summary says besides the apps' connections, which
// their cells show. Its status is the server's when no connection carries
// that, else the scan's or a note. Short words are the title; long ones
// fold under the scan's title when the scan is the worry, else a plain one.
// (internal/journey has no list of the server's checks yet, so this reads
// its summary, which it builds by joining them.)
func ownCheck(srv *journey.Server) *libCheck {
	status := pillClass(srv.Status)
	if status == "ok" {
		return nil
	}
	rest, apps := srv.Summary, ""
	for _, c := range srv.Connects {
		if cs := pillClass(c.Status); cs != "ok" {
			rest = strings.Replace(rest, c.Text, "", 1)
			apps = worseOf(apps, cs)
		}
	}
	rest = strings.Join(strings.Fields(rest), " ")
	if rest == "" {
		return nil
	}
	scan, scanTitle := "", ""
	switch {
	case srv.Scan.Running:
		scan, scanTitle = "info", "Scanning now"
	case srv.Scan.Never:
		scan, scanTitle = "info", "Library never scanned"
	case srv.Scan.Result == "Failed":
		scan, scanTitle = "warn", "Last library scan failed"
	case srv.Scan.Result == "Cancelled" || srv.Scan.Result == "Aborted":
		scan, scanTitle = "info", "Last library scan "+strings.ToLower(srv.Scan.Result)
	}
	if libRank(apps) >= libRank(status) {
		status = worseOf("info", scan)
	}
	c := &libCheck{Status: status}
	short := strings.TrimSuffix(rest, ".")
	switch {
	case len(strings.Fields(short)) <= checkTitleWords && !strings.Contains(short, ". "):
		c.Title = short
	case scan != "" && scan == status:
		c.Title, c.Why = scanTitle, rest
	default:
		c.Title, c.Why = srv.Name+"'s own checks", rest
	}
	return c
}
