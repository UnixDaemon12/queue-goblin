package library

import (
	"fmt"
	"hash/fnv"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// Coming up is the Library's calendar with what could stop each monitored
// item from arriving: not grabbed (no working indexer watches for it), not
// downloaded (no working download client would take it, by the apps' own
// client rule), or not imported (its folder hand-off, root folder or volume
// fails). It repeats problems Queue Goblin already tracks, so it is a view: never
// a journal key, never an alert. Every problem counts only once it is
// confirmed: it held in QUEUE_GOBLIN_JOURNAL_CONFIRM looks in a row (see Runs)
// and, where the journal tracks it, the journal confirmed its key. So one
// blip does not flag the calendar. Health checks count by source and
// level, never by their (localised) text.

// Risk is what could stop an upcoming item from arriving.
type Risk string

// The risks, most upstream first.
const (
	RiskNone     Risk = ""
	RiskGrab     Risk = "grab"
	RiskDownload Risk = "download"
	RiskImport   Risk = "import"
	RiskUnknown  Risk = "unknown"
)

// MaxComingUp bounds the items the Coming up panel lists; the rest are
// counted ("and N more").
const MaxComingUp = 500

// SoonDays is how far ahead the Overview's note about items at risk looks.
const SoonDays = 7

// Health is one health check an app reports: its source and level only,
// never its message, which is localised and can name hosts.
type Health struct {
	Source string
	Level  string // "error" or "warning", lower case
}

// Indexer is an app's indexer as the rules need it.
type Indexer struct {
	RSS              bool
	Protocol         string // usenet or torrent
	Tags             []int
	DownloadClientID int // the one client the app sends its releases to; 0 for any
	FromProwlarr     bool
	ProwlarrID       int // Prowlarr's id for it, when it points at the Prowlarr Queue Goblin reads; else 0
}

// Client is an app's download client as the rules need it.
type Client struct {
	ID       int
	Name     string
	Kind     string // the implementation in lower case: sabnzbd, qbittorrent, ...
	Protocol string
	Enable   bool
	Tags     []int
	Host     string // tells two clients of one kind apart
}

// Facts is what one app reported for the rules, in memory only. A false
// ...Read means that read failed, and the rules that need it cannot tell.
type Facts struct {
	Health       []Health
	HealthRead   bool
	Indexers     []Indexer
	IndexersRead bool
	Clients      []Client
	ClientsRead  bool
	Delay        int // Radarr's availability delay, in days
	DelayRead    bool
}

// Runs counts, look by look, how long each condition the rules use has
// held. A condition counts once it held in need looks in a row (serve
// passes QUEUE_GOBLIN_JOURNAL_CONFIRM, the journal's own count), so one blip
// never flags the calendar, also where the journal has no key for the
// condition (an app's health checks and settings) or tracks a wider
// problem under the key (SABnzbd's low disk under client:sabnzbd, where a
// rule needs SABnzbd down). A look that could not see a condition (its
// app's read failed, or the app is down) keeps its count, as the journal
// keeps a key it could not see. In memory only, never a journal key.
// Assess advances it, so Assess runs once per look.
type Runs struct {
	need int
	mu   sync.Mutex
	held map[string]int
}

// maxRuns bounds the conditions Runs remembers.
const maxRuns = 10000

// NewRuns counts conditions until they held in need looks in a row (at
// least 1).
func NewRuns(need int) *Runs {
	return &Runs{need: max(need, 1), held: map[string]int{}}
}

// look records the conditions that hold now. One not seen is forgotten,
// unless keep says this look could not see it.
func (r *Runs) look(present map[string]bool, keep func(string) bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.held {
		if !present[c] && !keep(c) {
			delete(r.held, c)
		}
	}
	for c := range present {
		if _, ok := r.held[c]; !ok && len(r.held) >= maxRuns {
			continue
		}
		if r.held[c] < r.need { // capped, so a long problem never overflows
			r.held[c]++
		}
	}
}

// holds reports whether a condition held in need looks in a row (never,
// on a nil Runs).
func (r *Runs) holds(c string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[c] >= r.need
}

// State is what the rest of the snapshot says, for Assess.
type State struct {
	Now time.Time
	// Since holds the journal keys whose problem the journal has confirmed
	// (journal.Since); a problem the journal tracks counts only when its
	// key is here.
	Since map[string]time.Time
	// Runs confirms each condition itself (see Runs); nil: none counts.
	Runs *Runs
	// Down names the apps that are set up but were not reachable.
	Down []string
	// Links is each link's status now, by its journal key
	// (link:sonarr>prowlarr, link:prowlarr>indexer:12, ...).
	Links map[string]string
	// Prowlarr is Prowlarr's indexers, by Prowlarr's id.
	Prowlarr map[int]ProwlarrRow
	// Direct is the download clients Queue Goblin reads itself, by kind.
	Direct map[string]DirectClient
	// Folders is each folder hand-off's status now, by its journal key
	// (folder:<app>:<client>).
	Folders map[string]string
	// Fills is the forecast for volumes filling within two weeks, by the
	// volume's storage key.
	Fills map[string]Fill
}

// ProwlarrRow is one of Prowlarr's indexers.
type ProwlarrRow struct {
	Name         string
	Status       string
	BackoffUntil time.Time
}

// DirectClient is a download client as Queue Goblin reads it itself.
type DirectClient struct {
	Name   string
	Up     bool
	Paused bool
	Host   string // the host Queue Goblin reads it at, lower case; "" when not known
}

// Fill is a volume's forecast.
type Fill struct {
	Key      string // the journal's key: forecast:...
	DaysLeft float64
}

// ComingUp is the Library's Coming up panel.
type ComingUp struct {
	Days  int
	Until time.Time
	// Causes is the "At risk" block: one line per shared cause.
	Causes []Cause
	// Items are the monitored items and those already downloaded, soonest
	// first; NotMonitored the rest. Together at most MaxComingUp.
	Items        []Item
	NotMonitored []Item
	More         int
	// AtRiskSoon counts the items at risk in the next SoonDays days.
	AtRiskSoon int
}

// Cause is one line of the "At risk" block.
type Cause struct {
	Risk   Risk
	Status string // warn, or unknown when Queue Goblin cannot tell
	Text   string
	Page   string // where to look, by its menu name
	Href   string
	Count  int // items it affects
}

// Item is one upcoming item and what could stop it.
type Item struct {
	Soon
	Risk Risk
	// LooksFrom is when Radarr starts looking for the movie, when that is
	// after the window; NoDate says Radarr has no date to look from yet.
	LooksFrom time.Time
	NoDate    bool
}

// Tag is the item's short risk label, or "" when there is none.
func (i Item) Tag() string {
	switch i.Risk {
	case RiskGrab:
		return "Won't be grabbed"
	case RiskDownload:
		return "Won't be downloaded"
	case RiskImport:
		return "Won't be imported"
	case RiskUnknown:
		return "Cannot tell"
	}
	return ""
}

// Pill is the status class of the item's tag.
func (i Item) Pill() string {
	if i.Risk == RiskUnknown {
		return Unknown
	}
	return Warn
}

// Unknown is the status for what Queue Goblin cannot tell.
const Unknown = "unknown"

// AtRiskSoon is how many upcoming items are at risk in the next SoonDays
// days, for the Overview's note (0 for a nil report).
func (r *Report) AtRiskSoon() int {
	if r == nil || r.ComingUp == nil {
		return 0
	}
	return r.ComingUp.AtRiskSoon
}

// View is the Coming up panel: the one Assess made, or one without risks
// for a report built elsewhere.
func (r *Report) View() *ComingUp {
	if r.ComingUp != nil {
		return r.ComingUp
	}
	return r.view(nil, nil)
}

// view lays the items out, capped at MaxComingUp, with the risks given
// (nil: none).
func (r *Report) view(items []Item, causes []Cause) *ComingUp {
	v := &ComingUp{Days: r.Days, Until: r.until, Causes: causes, Items: []Item{}, NotMonitored: []Item{}}
	if items == nil {
		for _, u := range r.Upcoming {
			items = append(items, Item{Soon: u})
		}
	}
	shown := 0
	for _, it := range items {
		if shown == MaxComingUp {
			v.More++
			continue
		}
		shown++
		if !it.Monitored && !it.HasFile {
			v.NotMonitored = append(v.NotMonitored, it)
		} else {
			v.Items = append(v.Items, it)
		}
	}
	return v
}

// HealthOf keeps the source and level of each health check.
func HealthOf(hs []arr.HealthIssue) []Health {
	out := make([]Health, 0, len(hs))
	for _, h := range hs {
		out = append(out, Health{Source: h.Source, Level: strings.ToLower(h.Type)})
	}
	return out
}

// IndexersOf keeps what the rules need of an app's indexers. An indexer
// Prowlarr syncs gets Prowlarr's id for it (the last number in its address)
// only when its address is one of prowlarrHosts, so another Prowlarr's
// numbering is never matched; the address itself is not kept.
func IndexersOf(ixs []arr.Indexer, prowlarrHosts map[string]bool) []Indexer {
	out := make([]Indexer, 0, len(ixs))
	for _, ix := range ixs {
		i := Indexer{RSS: ix.RSS, Protocol: ix.Protocol, Tags: ix.Tags, DownloadClientID: ix.DownloadClientID, FromProwlarr: ix.FromProwlarr()}
		if i.FromProwlarr && prowlarrHosts[ix.Host()] {
			i.ProwlarrID = prowlarrID(ix.BaseURL)
		}
		out = append(out, i)
	}
	return out
}

// prowlarrID is the last number in an address's path, or 0.
func prowlarrID(raw string) int {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	segs := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if n, err := strconv.Atoi(segs[len(segs)-1]); err == nil && n > 0 {
		return n
	}
	return 0
}

// ClientsOf keeps what the rules need of an app's download clients.
func ClientsOf(dcs []arr.DownloadClient) []Client {
	out := make([]Client, 0, len(dcs))
	for _, d := range dcs {
		out = append(out, Client{ID: d.ID, Name: d.Name, Kind: strings.ToLower(d.Implementation), Protocol: d.Protocol,
			Enable: d.Enable, Tags: d.Tags, Host: d.Host})
	}
	return out
}

// hit is one cause found for one item.
type hit struct {
	risk   Risk
	key    string
	page   string
	href   string
	status string
	text   func(n int) string
}

// gate says whether a condition counts: it held in enough looks in a row
// (Runs) and, when the journal tracks it, the journal confirmed one of its
// keys.
type gate struct {
	runs  *Runs
	since map[string]time.Time
}

// journal reports whether the journal confirmed any of the keys.
func (g gate) journal(keys ...string) bool {
	for _, k := range keys {
		if _, ok := g.since[k]; ok {
			return true
		}
	}
	return false
}

// held reports whether cond counts: its run is long enough and the journal
// confirmed one of keys. Only a condition the journal has no key for (an
// app's health checks and settings) passes no keys.
func (g gate) held(cond string, keys ...string) bool {
	return g.runs.holds(cond) && (len(keys) == 0 || g.journal(keys...))
}

// conditions lists what holds in this look, for Runs, and which conditions
// this look could not see (keep): an app's health while it could not be
// read, its settings while its indexers or clients could not be read, and
// everything about an app that is down. Each name is its kind and the
// journal's key, or the app and health source for what has no key.
func (r *Report) conditions(st State) (map[string]bool, func(string) bool) {
	present := map[string]bool{}
	var keep []string
	for svc, f := range r.facts {
		if f.HealthRead {
			for _, h := range f.Health {
				present["health|"+svc+"|"+h.Source] = true
				if h.Level == "error" {
					present["health|"+svc+"|"+h.Source+"|error"] = true
				}
			}
		} else {
			keep = append(keep, "health|"+svc+"|")
		}
		if f.IndexersRead && f.ClientsRead {
			present[settingsCond(svc, f)] = true
		} else {
			keep = append(keep, "settings|"+svc+"|")
		}
	}
	for _, svc := range st.Down {
		keep = append(keep, "health|"+svc+"|", "settings|"+svc+"|", "fail|link:"+svc+">", "fail|folder:"+svc+":",
			"down|rootfolder:"+svc+":", "fail|storage:"+svc+":", "fills|forecast:"+svc+":")
	}
	for k, s := range st.Links {
		if s == Fail {
			present["fail|"+k] = true
		}
	}
	for id, row := range st.Prowlarr {
		k := "prowlarr:" + strconv.Itoa(id)
		if row.Status == Fail {
			present["fail|"+k] = true
		}
		if row.BackoffUntil.After(st.Now) {
			present["backoff|"+k] = true
		}
	}
	for kind, d := range st.Direct {
		switch {
		case !d.Up:
			present["down|client:"+kind] = true
		case d.Paused:
			present["paused|client:"+kind] = true
		}
	}
	for k, s := range st.Folders {
		if s == Fail {
			present["fail|"+k] = true
		}
	}
	for _, vol := range r.Storage {
		if vol.Status == Fail {
			present["fail|"+vol.Key] = true
		}
		for _, f := range vol.Folders {
			if !f.Accessible {
				present["down|rootfolder:"+f.Service+":"+f.Path] = true
			}
		}
	}
	for _, fill := range st.Fills {
		present["fills|"+fill.Key] = true
	}
	return present, func(c string) bool {
		for _, p := range keep {
			if strings.HasPrefix(c, p) {
				return true
			}
		}
		return false
	}
}

// settingsCond names an app's indexer and client settings as this look
// read them, so a risk read from the settings alone (no indexer watches,
// none fits the tags, no client would take it) counts only once the
// settings stayed the same for enough looks, and a half-done edit does
// not flag the calendar. Only a hash of the rule fields is kept.
func settingsCond(svc string, f Facts) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%v|%v", f.Indexers, f.Clients)
	return "settings|" + svc + "|" + strconv.FormatUint(h.Sum64(), 16)
}

// Assess judges every upcoming item against the rules, using only
// confirmed problems (see Runs and State.Since), and replaces the Coming
// up panel. It advances st.Runs, so it runs once per look.
func (r *Report) Assess(st State) {
	g := gate{runs: st.Runs, since: st.Since}
	st.Runs.look(r.conditions(st))
	type tally struct {
		hit
		items map[string]bool
		order int
	}
	causes := map[string]*tally{}
	add := func(h hit, id string) {
		t, ok := causes[h.key]
		if !ok {
			t = &tally{hit: h, items: map[string]bool{}, order: len(causes)}
			causes[h.key] = t
		}
		if id != "" {
			t.items[id] = true
		}
	}
	for _, svc := range st.Down {
		name := appName(svc)
		add(hit{risk: RiskUnknown, key: "down:" + svc, page: "Links", href: "/links", status: Unknown,
			text: func(int) string { return "Queue Goblin cannot tell: " + name + " is not reachable." }}, "")
	}
	for svc := range r.calendarErr {
		name := appName(svc)
		add(hit{risk: RiskUnknown, key: "calendar:" + svc, page: "Links", href: "/links", status: Unknown,
			text: func(int) string { return "Queue Goblin cannot tell: it could not read " + name + "'s calendar." }}, "")
	}
	soon := st.Now.Add(SoonDays * 24 * time.Hour)
	atRisk := map[string]bool{}
	items := make([]Item, len(r.Upcoming))
	for i, u := range r.Upcoming {
		it := Item{Soon: u}
		f, ok := r.facts[u.Service]
		if u.HasFile || !u.Monitored || !ok {
			items[i] = it
			continue
		}
		id := u.Service + ":" + strconv.Itoa(u.ID)
		if u.ID == 0 {
			id = fmt.Sprintf("%s:row%d", u.Service, i)
		}
		date := u.When
		if u.Service == "radarr" {
			var later, unknown bool
			date, later, unknown = r.looksFrom(&it, f, st.Now)
			if unknown {
				it.Risk = RiskUnknown
				add(noDelay(u.Service), id)
			}
			if later || unknown {
				items[i] = it
				continue
			}
		}
		hits := r.judge(u, f, st, date, g)
		switch {
		case len(hits) > 0:
			it.Risk = hits[0].risk
			for _, h := range hits {
				add(h, id)
			}
			if date.Before(soon) {
				atRisk[id] = true
			}
		case !f.HealthRead || !f.IndexersRead || !f.ClientsRead:
			it.Risk = RiskUnknown
			add(unread(u.Service, f), id)
		}
		items[i] = it
	}
	list := make([]*tally, 0, len(causes))
	for _, t := range causes {
		list = append(list, t)
	}
	order := map[Risk]int{RiskGrab: 0, RiskDownload: 1, RiskImport: 2, RiskUnknown: 3}
	sort.SliceStable(list, func(i, j int) bool {
		if order[list[i].risk] != order[list[j].risk] {
			return order[list[i].risk] < order[list[j].risk]
		}
		return list[i].order < list[j].order
	})
	out := make([]Cause, 0, len(list))
	for _, t := range list {
		n := len(t.items)
		out = append(out, Cause{Risk: t.risk, Status: t.status, Text: t.text(n), Page: t.page, Href: t.href, Count: n})
	}
	v := r.view(items, out)
	v.AtRiskSoon = len(atRisk)
	r.ComingUp = v
}

// looksFrom is the date Radarr starts looking for the movie: now when it is
// available or its minimum availability is "announced" or earlier, else its
// release date (under that minimum) plus the availability delay. A date
// after the window, or none at all, is marked on the item and reported as
// later, so the item is a note rather than a risk; a date that needs the
// delay while it is unknown is reported as unknown.
func (r *Report) looksFrom(it *Item, f Facts, now time.Time) (from time.Time, later, unknown bool) {
	u := it.Upcoming
	switch u.MinimumAvailability {
	case "", "tba", "announced":
		return dateOr(u, now), false, false
	}
	if u.IsAvailable {
		return now, false, false
	}
	if u.ReleaseDate == nil {
		it.NoDate = true
		return time.Time{}, true, false
	}
	if !f.DelayRead {
		return time.Time{}, false, true
	}
	from = u.ReleaseDate.AddDate(0, 0, f.Delay)
	if from.After(r.until) {
		it.LooksFrom = from
		return from, true, false
	}
	return from, false, false
}

// noDelay is the cause for a film whose date needs Radarr's availability
// delay while it could not be read.
func noDelay(svc string) hit {
	name, one, many := appName(svc), noun(svc, false), noun(svc, true)
	return hit{risk: RiskUnknown, key: "unread:" + svc + ":delay", page: "Links", href: "/links", status: Unknown,
		text: func(n int) string {
			return fmt.Sprintf("Queue Goblin cannot tell for %s: it could not read %s's availability delay.", Plural(n, one, many), name)
		}}
}

// dateOr is the date an available movie is looked for from: now, or its
// calendar date when the minimum availability is not known.
func dateOr(u arr.Upcoming, now time.Time) time.Time {
	if u.MinimumAvailability == "" {
		return u.When
	}
	return now
}

// unread is the cause for an item whose app could not be fully read.
func unread(svc string, f Facts) hit {
	var what []string
	if !f.HealthRead {
		what = append(what, "health")
	}
	if !f.IndexersRead {
		what = append(what, "indexers")
	}
	if !f.ClientsRead {
		what = append(what, "download clients")
	}
	name, one, many := appName(svc), noun(svc, false), noun(svc, true)
	list := strings.Join(what, ", ")
	if i := strings.LastIndex(list, ", "); i >= 0 {
		list = list[:i] + " or " + list[i+2:]
	}
	return hit{risk: RiskUnknown, key: "unread:" + svc + ":" + list, page: "Links", href: "/links", status: Unknown,
		text: func(n int) string {
			return fmt.Sprintf("Queue Goblin cannot tell for %s: it could not read %s's %s.", Plural(n, one, many), name, list)
		}}
}

func noun(svc string, many bool) string {
	switch svc {
	case "sonarr":
		return map[bool]string{false: "episode", true: "episodes"}[many]
	case "radarr":
		return map[bool]string{false: "film", true: "films"}[many]
	}
	return map[bool]string{false: "item", true: "items"}[many]
}

// isAre is "1 episode is" or "2 episodes are".
func isAre(svc string, n int, extra string) string {
	s := Plural(n, noun(svc, false), noun(svc, true)) + extra
	if n == 1 {
		return s + " is"
	}
	return s + " are"
}

// judge finds every cause that could stop one monitored item, most
// upstream first. date is when the app would look for it. Every condition
// goes through g: it counts once it held in enough looks in a row, and
// once the journal confirmed its key where the journal tracks it.
func (r *Report) judge(u Soon, f Facts, st State, date time.Time, g gate) []hit {
	svc, name := u.Service, appName(u.Service)
	var hits []hit
	seen := map[string]bool{}
	add := func(h hit) {
		if !seen[h.key] {
			seen[h.key] = true
			hits = append(hits, h)
		}
	}
	grabbed := func(key, text, page, href string) hit {
		return hit{risk: RiskGrab, key: key, page: page, href: href, status: Warn, text: func(n int) string {
			return fmt.Sprintf(text, isAre(svc, n, ""))
		}}
	}
	noneWorking := hit{risk: RiskGrab, key: "grab:" + svc, page: "Indexers", href: "/indexers", status: Warn, text: func(n int) string {
		return fmt.Sprintf("%s has no working indexer for new releases: %s at risk unless fixed by then.", name, isAre(svc, n, " below"))
	}}
	// Health checks have no journal key: their own runs confirm them.
	anyLevel := func(src string) bool { return g.held("health|" + svc + "|" + src) }
	atError := func(src string) bool { return g.held("health|" + svc + "|" + src + "|error") }
	// A risk read from the settings alone counts once they stayed the same.
	settled := g.held(settingsCond(svc, f))

	// 1. Won't be grabbed. The app's own health: IndexerRssCheck at either
	// level, or S13's combined rule (either back-off check at error, or
	// both present, so both at least at warning).
	if anyLevel("IndexerRssCheck") || atError("IndexerStatusCheck") || atError("IndexerLongTermStatusCheck") ||
		(anyLevel("IndexerStatusCheck") && anyLevel("IndexerLongTermStatusCheck")) {
		add(noneWorking)
	}
	// Then each indexer that applies: RSS on, and no tags or one shared
	// with the item.
	grabKey := "link:" + svc + ">prowlarr"
	var applicable []Indexer
	if f.IndexersRead {
		rss := 0
		for _, ix := range f.Indexers {
			if !ix.RSS {
				continue
			}
			rss++
			if len(ix.Tags) == 0 || shares(ix.Tags, u.Tags) {
				applicable = append(applicable, ix)
			}
		}
		switch {
		case rss == 0:
			if settled {
				add(noneWorking)
			}
		case len(applicable) == 0:
			if settled {
				add(grabbed("tags:"+svc, "No "+name+" indexer for new releases fits their tags (check the indexers' tags): %s at risk.", "Indexers", "/indexers"))
			}
		default:
			failing, synced := 0, true
			for _, ix := range applicable {
				if indexerFails(ix, st, date, g) {
					failing++
				}
				synced = synced && ix.FromProwlarr
			}
			if failing == len(applicable) {
				if len(applicable) == rss {
					add(noneWorking)
				} else {
					add(grabbed("some:"+svc, "Every "+name+" indexer for new releases that fits their tags fails: %s at risk unless fixed.", "Indexers", "/indexers"))
				}
			}
			if synced && g.held("fail|"+grabKey, grabKey) {
				add(grabbed("prowlarr:"+svc, name+" cannot reach Prowlarr, which supplies their indexers: %s at risk unless fixed by then.", "Links", "/links"))
			}
		}
	}

	// 2. Won't be downloaded, by the apps' own client rule.
	dlKey := "link:" + svc + ">download clients"
	var counted []Client
	if f.ClientsRead && len(applicable) > 0 {
		// Every client in back-off says it all; the link failing because
		// of it would only say it again, per client.
		aside := g.held("health|"+svc+"|DownloadClientStatusCheck|error", dlKey)
		if aside {
			add(hit{risk: RiskDownload, key: "aside:" + svc, page: "Downloads", href: "/downloads", status: Warn, text: func(n int) string {
				return fmt.Sprintf("%s has set every download client aside after failures: %s at risk.", name, isAre(svc, n, ""))
			}})
		}
		protocols := map[string]bool{}
		byID := map[int]bool{}
		for _, ix := range applicable {
			if ix.Protocol != "usenet" && ix.Protocol != "torrent" {
				continue
			}
			protocols[ix.Protocol] = true
			for _, c := range clientRule(f.Clients, ix, u.Tags) {
				if !byID[c.ID] {
					byID[c.ID] = true
					counted = append(counted, c)
				}
			}
		}
		sort.Slice(counted, func(i, j int) bool { return counted[i].Name < counted[j].Name })
		linkFails := g.held("fail|"+dlKey, dlKey)
		switch {
		case len(protocols) == 0, aside:
		case len(counted) == 0:
			if settled {
				add(hit{risk: RiskDownload, key: "noclient:" + svc, page: "Downloads", href: "/downloads", status: Warn, text: func(n int) string {
					return fmt.Sprintf("No %s download client would take them (check client tags, indexer client settings): %s at risk.", name, isAre(svc, n, ""))
				}})
			}
		default:
			usable := false
			var paused []string
			for _, c := range counted {
				switch clientState(c, f.Clients, st, linkFails, g) {
				case "up":
					usable = true
				case "paused":
					paused = append(paused, st.Direct[c.Kind].Name)
				}
			}
			switch {
			case usable:
			case len(paused) > 0:
				who := strings.Join(paused, " and ")
				verb, its := "is", "its"
				if len(paused) > 1 {
					verb, its = "are", "their"
				}
				add(hit{risk: RiskDownload, key: "paused:" + svc + ":" + who, page: "Downloads", href: "/downloads", status: Warn, text: func(n int) string {
					return fmt.Sprintf("%s %s paused: %s would wait in %s paused queue.", who, verb, Plural(n, noun(svc, false), noun(svc, true)), its)
				}})
			default:
				what := "download"
				if len(protocols) == 1 {
					for p := range protocols {
						what = p
					}
				}
				add(hit{risk: RiskDownload, key: "down:" + svc + ":" + what, page: "Downloads", href: "/downloads", status: Warn, text: func(n int) string {
					return fmt.Sprintf("%s cannot reach any %s client: %s at risk.", name, what, isAre(svc, n, ""))
				}})
			}
		}
	}

	// 3. Won't be imported.
	wouldNot := func(n int) string {
		return Plural(n, noun(svc, false), noun(svc, true)) + " would download but not be imported."
	}
	if len(counted) > 0 {
		var names []string
		for _, c := range counted {
			k := "folder:" + svc + ":" + c.Name
			if !g.held("fail|"+k, k) {
				names = nil
				break
			}
			names = append(names, c.Name)
		}
		if len(names) > 0 {
			who := strings.Join(names, " and ")
			puts := "puts"
			if len(names) > 1 {
				puts = "put"
			}
			add(hit{risk: RiskImport, key: "folder:" + svc + ":" + who, page: "Downloads", href: "/downloads", status: Warn, text: func(n int) string {
				return fmt.Sprintf("%s cannot see where %s %s finished downloads: %s", name, who, puts, wouldNot(n))
			}})
		}
	}
	if folder, vol, ok := r.rootOf(svc, u.Path); ok {
		rk := "rootfolder:" + svc + ":" + folder.Path
		if g.held("down|"+rk, rk) {
			add(hit{risk: RiskImport, key: "root:" + svc + ":" + folder.Path, page: "Library", href: "/library", status: Warn, text: func(n int) string {
				return fmt.Sprintf("%s cannot reach its root folder %s: %s", name, folder.Path, wouldNot(n))
			}})
		}
		fill, filling := st.Fills[vol.Key]
		switch {
		case g.held("fail|"+vol.Key, vol.Key):
			add(hit{risk: RiskImport, key: "full:" + svc + ":" + vol.Key, page: "Library", href: "/library", status: Warn, text: func(n int) string {
				return fmt.Sprintf("%s is nearly full: %s", vol.Mount, wouldNot(n))
			}})
		case filling && g.held("fills|"+fill.Key, fill.Key) && fill.DaysLeft < date.Sub(st.Now).Hours()/24:
			add(hit{risk: RiskImport, key: "fills:" + svc + ":" + vol.Key, page: "Library", href: "/library", status: Warn, text: func(n int) string {
				return fmt.Sprintf("%s fills up before then at the current rate: %s", vol.Mount, wouldNot(n))
			}})
		}
	}
	return hits
}

// shares reports whether two tag lists have a tag in common.
func shares(a, b []int) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// indexerFails reports whether one indexer is failing for an item on date:
// its link fails, or its Prowlarr row fails or is in a back-off that ends
// after the date, each confirmed (the row under its own key, or under the
// link's when the link covers it). A hand-added indexer, or one Queue Goblin
// cannot match to Prowlarr, is not known to fail.
func indexerFails(ix Indexer, st State, date time.Time, g gate) bool {
	if !ix.FromProwlarr || ix.ProwlarrID == 0 {
		return false
	}
	id := strconv.Itoa(ix.ProwlarrID)
	lk := "link:prowlarr>indexer:" + id
	if g.held("fail|"+lk, lk) {
		return true
	}
	row, ok := st.Prowlarr[ix.ProwlarrID]
	if !ok {
		return false
	}
	keys := []string{"indexer:" + row.Name, lk}
	return g.held("fail|prowlarr:"+id, keys...) || (g.held("backoff|prowlarr:"+id, keys...) && row.BackoffUntil.After(date))
}

// clientRule is the apps' own choice of download clients for a release
// from indexer ix (DownloadClientProvider, Sonarr 4.0.20 and Radarr 6.4.4):
// the enabled clients of the indexer's protocol; of those, the ones sharing
// a tag with the item, or else only the untagged ones; and when the indexer
// names a client, only that one. An empty answer means the app would refuse.
func clientRule(clients []Client, ix Indexer, tags []int) []Client {
	var avail, tagged, untagged []Client
	for _, c := range clients {
		if c.Enable && c.Protocol == ix.Protocol {
			avail = append(avail, c)
		}
	}
	for _, c := range avail {
		switch {
		case shares(c.Tags, tags):
			tagged = append(tagged, c)
		case len(c.Tags) == 0:
			untagged = append(untagged, c)
		}
	}
	out := untagged
	if len(tagged) > 0 {
		out = tagged
	}
	if ix.DownloadClientID > 0 {
		for _, c := range out {
			if c.ID == ix.DownloadClientID {
				return []Client{c}
			}
		}
		return nil
	}
	return out
}

// clientState is "down", "paused" or "up" for one counted client. A client
// Queue Goblin reads itself is judged by that read, once confirmed: the read is
// the app's client when the app has one client of that kind, or, with
// several, the one at the host Queue Goblin reads (as the Downloads check
// matches them). Any other client is down only while the app's link to
// its download clients fails.
func clientState(c Client, all []Client, st State, linkFails bool, g gate) string {
	same := 0
	for _, o := range all {
		if o.Enable && o.Kind == c.Kind {
			same++
		}
	}
	if d, ok := st.Direct[c.Kind]; ok && (same <= 1 || (d.Host != "" && strings.EqualFold(d.Host, c.Host))) {
		k := "client:" + c.Kind
		switch {
		case g.held("down|"+k, k):
			return "down"
		case g.held("paused|"+k, k):
			return "paused"
		}
		return "up"
	}
	if linkFails {
		return "down"
	}
	return "up"
}

// rootOf finds the app's root folder an item's folder is in (the longest
// match) and the volume holding it.
func (r *Report) rootOf(svc, path string) (Folder, Storage, bool) {
	var best Folder
	var vol Storage
	found := false
	if path == "" {
		return best, vol, false
	}
	for _, st := range r.Storage {
		for _, f := range st.Folders {
			if f.Service == svc && Under(path, f.Path) && (!found || len(f.Path) > len(best.Path)) {
				best, vol, found = f, st, true
			}
		}
	}
	return best, vol, found
}

// Day is one day of the agenda.
type Day struct {
	Label string
	Items []Item
}

// Week is one closed week of the agenda, after the first seven days.
type Week struct {
	Label string
	Count int
	Days  []Day
}

// Agenda is the Coming up list by day: the next seven days open, later
// days one week at a time.
type Agenda struct {
	Open  []Day
	Weeks []Week
}

// All is every day of the agenda, open or in a week, in order.
func (a Agenda) All() []Day {
	out := append([]Day{}, a.Open...)
	for _, w := range a.Weeks {
		out = append(out, w.Days...)
	}
	return out
}

// AgendaOf groups items by local day, relative to now: Today, Tomorrow,
// then dates; from the eighth day on, by week.
func AgendaOf(items []Item, now time.Time) Agenda {
	var a Agenda
	today := civil(now.Local())
	addDay := func(days []Day, label string, it Item) []Day {
		if len(days) == 0 || days[len(days)-1].Label != label {
			days = append(days, Day{Label: label})
		}
		days[len(days)-1].Items = append(days[len(days)-1].Items, it)
		return days
	}
	weekAt := map[int]int{}
	for _, it := range items {
		at := it.When.Local()
		n := int(civil(at).Sub(today) / (24 * time.Hour)) // whole days: civil dates are all at noon UTC
		label := at.Format("Monday 2 January")
		switch n {
		case 0:
			label = "Today"
		case 1:
			label = "Tomorrow"
		}
		if n < 7 {
			a.Open = addDay(a.Open, label, it)
			continue
		}
		w := (n - 7) / 7
		i, ok := weekAt[w]
		if !ok {
			start := now.Local().AddDate(0, 0, 7+7*w)
			end := start.AddDate(0, 0, 6)
			lbl := start.Format("2 January") + " to " + end.Format("2 January")
			if start.Month() == end.Month() {
				lbl = start.Format("2") + " to " + end.Format("2 January")
			}
			i = len(a.Weeks)
			weekAt[w] = i
			a.Weeks = append(a.Weeks, Week{Label: lbl})
		}
		a.Weeks[i].Count++
		a.Weeks[i].Days = addDay(a.Weeks[i].Days, label, it)
	}
	return a
}

// civil is a local date at noon UTC, so day differences ignore DST.
func civil(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
}
