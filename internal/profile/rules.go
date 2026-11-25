package profile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
)

// Rules is what the release, size, blocklist and delay checks need beyond
// the profile. Each part has its own error; a part that could not be read is
// reported as not checked, never as passed.
type Rules struct {
	Size     int64  // bytes, 0 when not given
	Protocol string // "usenet", "torrent" or "" when not given

	SizeLimits map[int]arr.SizeLimit
	SizeErr    error
	Releases   []arr.ReleaseProfile
	ReleaseErr error
	Delays     []arr.DelayProfile
	DelayErr   error

	BlockRead   bool // the blocklist was asked
	Blocklisted bool
	BlockDate   string
	BlockErr    error
}

// Protocols Queue Goblin understands.
const (
	Usenet  = "usenet"
	Torrent = "torrent"
)

// ErrBadSize is returned for a size Queue Goblin cannot read.
var ErrBadSize = errors.New("a size is a number with an optional unit: 4.2 GB, 4.2 GiB, 700 MB or bytes")

var sizeRe = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGT]I?B|B)?\s*$`)

// ParseSize reads a release size as people copy it from an indexer: "4.2
// GB" (decimal), "4.2 GiB" (binary) or plain bytes. At most 1 PB.
func ParseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	m := sizeRe.FindStringSubmatch(strings.ToUpper(s))
	if m == nil {
		return 0, ErrBadSize
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, ErrBadSize
	}
	mult := map[string]float64{"": 1, "B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
		"KIB": 1 << 10, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40}[m[2]]
	b := v * mult
	if b < 1 || b > 1e15 {
		return 0, ErrBadSize
	}
	return int64(math.Round(b)), nil
}

func tagsMatch(profile, item []int) bool {
	if len(profile) == 0 {
		return true
	}
	for _, a := range profile {
		for _, b := range item {
			if a == b {
				return true
			}
		}
	}
	return false
}

// maxTerm bounds a release-profile term Queue Goblin will evaluate.
const maxTerm = 500

// Term limits for one dry run: terms past them are not checked.
const (
	maxProfileTerms = 1000 // per release profile
	maxTotalTerms   = 2000 // across all of them
)

var (
	perlRe = regexp.MustCompile(`^/(.*)/([a-z]*)$`)
	// posixClassRe is a class such as [[:alpha:]]: Go reads it, .NET does
	// not. ungreedyRe is Go's U flag, which .NET does not have.
	posixClassRe = regexp.MustCompile(`\[:\^?[A-Za-z]+:\]`)
	ungreedyRe   = regexp.MustCompile(`\(\?[A-Za-z-]*U`)
)

// term is a release-profile term ready to apply.
type term struct {
	re    *regexp.Regexp // nil for a plain term
	plain string         // a plain term, lower case
	bad   bool           // cannot be evaluated
	// ascii is set when the expression uses \b, \w, \d or \s (or their
	// opposites). .NET, the apps' engine, applies them to all of Unicode,
	// Go to ASCII only, so they agree only on an ASCII name.
	ascii bool
}

// compileTerm reads a term the way the apps do: /regex/i is a regular
// expression (i for any case), anything else must appear somewhere in the
// name, in any case. A term is bad when it cannot be evaluated faithfully:
// a flag other than i, an empty pattern (//), an expression Go cannot
// compile, or syntax Go reads differently from .NET (\Q…\E, \x{…}, \p and
// \P classes, [[:alpha:]] classes, the U flag). Queue Goblin cannot tell how the
// app treats those, so they are not checked rather than guessed.
func compileTerm(t string) term {
	if len(t) > maxTerm {
		return term{bad: true}
	}
	m := perlRe.FindStringSubmatch(t)
	if m == nil {
		return term{plain: strings.ToLower(t)}
	}
	expr := m[1]
	if expr == "" || strings.Trim(m[2], "i") != "" {
		return term{bad: true}
	}
	differs, ascii := regexSyntax(expr)
	if differs {
		return term{bad: true}
	}
	if m[2] != "" {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return term{bad: true}
	}
	return term{re: re, ascii: ascii}
}

// regexSyntax reports whether expr uses syntax Go and .NET read
// differently, and whether it uses the classes that agree only on ASCII.
func regexSyntax(expr string) (differs, ascii bool) {
	differs = posixClassRe.MatchString(expr) || ungreedyRe.MatchString(expr)
	for i := 0; i+1 < len(expr); i++ {
		if expr[i] != '\\' {
			continue
		}
		i++
		switch expr[i] {
		case 'Q', 'p', 'P':
			differs = true
		case 'x':
			differs = differs || (i+1 < len(expr) && expr[i+1] == '{')
		case 'b', 'B', 'w', 'W', 'd', 'D', 's', 'S':
			ascii = true
		}
	}
	return differs, ascii
}

// matches applies the term to a release name. ok is false when it cannot be
// evaluated for this name.
func (t term) matches(release string) (match, ok bool) {
	switch {
	case t.bad:
		return false, false
	case t.re == nil:
		return strings.Contains(strings.ToLower(release), t.plain), true
	case t.ascii && !isASCII(release):
		return false, false
	}
	return t.re.MatchString(release), true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// termMatches applies one release-profile term to a release name; ok is
// false when it cannot be evaluated (see compileTerm).
func termMatches(t, release string) (match, ok bool) {
	return compileTerm(t).matches(release)
}

// termChecker applies the terms of one dry run: each distinct term is
// compiled once, at most maxTotalTerms are applied, and none once ctx is
// done.
type termChecker struct {
	ctx     context.Context
	release string
	seen    map[string]term
	left    int
}

// apply applies one term. stop is true, and the term is not applied, when
// the run's limit is reached or ctx is done.
func (c *termChecker) apply(t string) (match, ok, stop bool) {
	if c.left <= 0 || c.ctx.Err() != nil {
		return false, false, true
	}
	c.left--
	ct, hit := c.seen[t]
	if !hit {
		ct = compileTerm(t)
		c.seen[t] = ct
	}
	match, ok = ct.matches(c.release)
	return match, ok, false
}

func profileLabel(rp arr.ReleaseProfile) string {
	if rp.Name != "" {
		return fmt.Sprintf("Release profile %q", rp.Name)
	}
	return fmt.Sprintf("Release profile %d", rp.ID)
}

// releaseCheck applies the release profiles' required and ignored terms.
func releaseCheck(ctx context.Context, in Input, add func(string, string, string, ...any), reject func(string, string, ...any)) {
	r := in.Rules
	if r.ReleaseErr != nil {
		add("Release profiles", Skip, "The release profiles could not be read, so their terms were not checked.")
		return
	}
	tc := &termChecker{ctx: ctx, release: in.Parsed.Release, seen: map[string]term{}, left: maxTotalTerms}
	applied := 0
	for _, rp := range r.Releases {
		if !rp.Enabled || !tagsMatch(rp.Tags, in.Parsed.ItemTags) {
			continue
		}
		applied++
		label := profileLabel(rp)
		used := 0
		apply := func(t string) (match, ok, stop bool) {
			if used >= maxProfileTerms {
				return false, false, true
			}
			used++
			return tc.apply(t)
		}
		// unchecked: a term could not be read or was not reached, so the
		// profile is never reported as passed; a matching ignored term
		// still rejects.
		problem, unchecked, stopped := "", false, false
		if len(rp.Required) > 0 {
			hit, unreadable := false, false
			for _, t := range rp.Required {
				m, ok, stop := apply(t)
				if stop {
					stopped = true
					break
				}
				unreadable = unreadable || !ok
				if hit = m; hit {
					break
				}
			}
			switch {
			case !hit && stopped:
				unchecked = true
			case !hit && unreadable:
				add("Release profile", Skip, "%s: Queue Goblin cannot read one of its required terms, so it cannot tell whether the name has one.", label)
				unchecked = true
			case !hit:
				problem = fmt.Sprintf("%s requires one of %s, and the name has none.", label, quoteList(rp.Required))
			}
		}
		if problem == "" && !stopped {
			for _, t := range rp.Ignored {
				m, ok, stop := apply(t)
				if stop {
					stopped, unchecked = true, true
					break
				}
				if !ok {
					add("Release profile", Skip, "%s: Queue Goblin cannot read the ignored term %q.", label, t)
					unchecked = true
					continue
				}
				if m {
					problem = fmt.Sprintf("%s ignores names containing %q.", label, t)
					break
				}
			}
		}
		if stopped && problem == "" {
			if ctx.Err() != nil {
				add("Release profile", Skip, "%s: the dry run was stopped before all its terms were checked.", label)
			} else {
				add("Release profile", Skip, "%s: not all its terms were checked. Queue Goblin checks at most %d per profile and %d in all.", label, maxProfileTerms, maxTotalTerms)
			}
		}
		switch {
		case problem != "" && rp.IndexerID != 0:
			add("Release profile", Note, "%s It applies only to releases from one indexer (id %d); a name does not say which indexer it came from.", problem, rp.IndexerID)
		case problem != "":
			reject("Release profile", "%s", problem)
		case unchecked:
			// the not-checked lines above already say why
		default:
			add("Release profile", Pass, "%s: the name passes its terms.", label)
		}
	}
	if applied == 0 {
		add("Release profiles", Pass, "No release profile applies to %s.", itemLabel(in.Parsed))
	}
}

func quoteList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = strconv.Quote(s)
	}
	if len(q) > 6 {
		return strings.Join(q[:6], ", ") + fmt.Sprintf(" and %d more", len(q)-6)
	}
	return strings.Join(q, ", ")
}

// sizeCheck compares a given size with the quality's limits for the
// runtime: megabytes per minute times minutes (per episode, times the
// episodes in the release). It returns why the answer cannot be told, or
// "": a size was given and limits were found, but the item has no runtime,
// or Sonarr may double the maximum for this episode.
func sizeCheck(in Input, prof arr.QualityProfile, add func(string, string, string, ...any), reject func(string, string, ...any)) (unsure string) {
	r, p := in.Rules, in.Parsed
	if r.Size <= 0 {
		add("Size", Skip, "No size given, so it was not checked against the size limits.")
		return ""
	}
	if in.Service == "sonarr" && special(p) {
		add("Size", Skip, "Not checked for specials.")
		return ""
	}
	qid := p.Quality.Quality.ID
	lim, ok := prof.SizeFor(qid)
	if !ok {
		switch {
		case r.SizeErr != nil:
			add("Size", Skip, "The size limits could not be read.")
			return ""
		case r.SizeLimits == nil:
			add("Size", Skip, "No size limits were read.")
			return ""
		}
		lim, ok = r.SizeLimits[qid]
		if !ok {
			add("Size", Skip, "There are no size limits for %s.", qualityName(p.Quality))
			return ""
		}
	}
	app := appName(in.Service)
	if p.Runtime <= 0 {
		add("Size", Skip, "%s has no runtime, and Queue Goblin cannot tell how %s judges a release's size without one, so the size was not checked.", itemLabel(p), app)
		return fmt.Sprintf("%s has no runtime, so it is not known whether %s accepts a release of this size.", itemLabel(p), app)
	}
	episodes := 1
	if in.Service == "sonarr" && len(p.Episodes) > 1 {
		episodes = len(p.Episodes)
	}
	minutes := float64(p.Runtime * episodes)
	min := int64(lim.Min * (1 << 20) * minutes)
	max := int64(lim.Max * (1 << 20) * minutes)
	span := fmt.Sprintf("%d minutes", int(minutes))
	if episodes > 1 {
		span = fmt.Sprintf("%d episodes of %d minutes", episodes, p.Runtime)
	}
	// Sonarr doubles the maximum for a single episode that is the first of
	// its season, or the last of a season of 10 or more, in a standard
	// series. Queue Goblin knows neither the season's episodes nor the series
	// type, so a size in that band is not judged.
	double := in.Service == "sonarr" && len(p.Episodes) == 1
	switch {
	case lim.Min <= 0 && lim.Max <= 0:
		add("Size", Pass, "There are no size limits for %s.", qualityName(p.Quality))
	case r.Size < min:
		reject("Size", "%s is below the minimum of %s for %s over %s.", library.Size(r.Size), library.Size(min), qualityName(p.Quality), span)
	case lim.Max > 0 && r.Size > max && double && r.Size <= 2*max:
		add("Size", Skip, "%s is above the maximum of %s for %s over %s, but within twice that. Sonarr allows twice the maximum for some first and last episodes of a season. Queue Goblin cannot tell whether this is one.",
			library.Size(r.Size), library.Size(max), qualityName(p.Quality), span)
		return fmt.Sprintf("%s may allow twice the maximum size for this episode.", app)
	case lim.Max > 0 && r.Size > max:
		reject("Size", "%s is above the maximum of %s for %s over %s.", library.Size(r.Size), library.Size(max), qualityName(p.Quality), span)
	case lim.Max > 0:
		add("Size", Pass, "%s is within %s to %s for %s over %s.", library.Size(r.Size), library.Size(min), library.Size(max), qualityName(p.Quality), span)
	default:
		add("Size", Pass, "%s is above the minimum of %s for %s over %s, with no maximum.", library.Size(r.Size), library.Size(min), qualityName(p.Quality), span)
	}
	return ""
}

// special reports whether the release covers a special (season 0).
func special(p arr.Parsed) bool {
	for _, e := range p.Episodes {
		if e.Season == 0 {
			return true
		}
	}
	return false
}

// blocklistCheck notes a release with this name on the blocklist. The apps
// block only the same upload (a torrent's hash, or an NZB's publish date
// and indexer), which a name cannot show, so it returns why the answer
// cannot be told, or "".
func blocklistCheck(in Input, app string, add func(string, string, string, ...any)) (unsure string) {
	r := in.Rules
	switch {
	case r.BlockErr != nil:
		add("Blocklist", Skip, "The blocklist could not be read.")
	case !r.BlockRead:
	case r.Blocklisted:
		when := ""
		if len(r.BlockDate) >= 10 {
			when = " (added " + r.BlockDate[:10] + ")"
		}
		add("Blocklist", Skip, "A release with this name is on %s's blocklist%s. %s blocks only the same upload. A name cannot show whether this is it.", app, when, app)
		return fmt.Sprintf("A release with this name is on %s's blocklist.", app)
	default:
		add("Blocklist", Pass, "It is not on the blocklist for %s.", itemLabel(in.Parsed))
	}
	return ""
}

// delayCheck finds the delay profile that applies and says what it means:
// a protocol switched off rejects; a delay only postpones the grab.
func delayCheck(in Input, prof arr.QualityProfile, score int, app string, add func(string, string, string, ...any), reject func(string, string, ...any)) {
	r := in.Rules
	if r.DelayErr != nil {
		add("Delay profile", Skip, "The delay profiles could not be read.")
		return
	}
	ds := append([]arr.DelayProfile(nil), r.Delays...)
	sort.SliceStable(ds, func(i, j int) bool { return ds[i].Order < ds[j].Order })
	var d *arr.DelayProfile
	for i := range ds {
		if len(ds[i].Tags) > 0 && tagsMatch(ds[i].Tags, in.Parsed.ItemTags) {
			d = &ds[i]
			break
		}
	}
	if d == nil {
		for i := range ds {
			if len(ds[i].Tags) == 0 {
				d = &ds[i]
				break
			}
		}
	}
	if d == nil {
		add("Delay profile", Skip, "No delay profile applies.")
		return
	}
	protocols := []string{Usenet, Torrent}
	if r.Protocol != "" {
		protocols = []string{r.Protocol}
	}
	var notes []string
	for _, proto := range protocols {
		on, delay := d.EnableUsenet, d.UsenetDelay
		if proto == Torrent {
			on, delay = d.EnableTorrent, d.TorrentDelay
		}
		switch {
		case !on && r.Protocol != "":
			reject("Delay profile", "%s releases are switched off in the delay profile that applies.", title(proto))
			return
		case !on:
			notes = append(notes, fmt.Sprintf("%s releases are switched off", title(proto)))
		case delay > 0:
			// The apps skip the wait only for a release on the profile's
			// preferred protocol.
			why := ""
			top := d.BypassIfHighestQuality && topQuality(prof, in.Parsed.Quality.Quality.ID)
			high := d.BypassIfAboveScore && score >= d.MinimumScore
			preferred := strings.EqualFold(proto, d.PreferredProtocol)
			switch {
			case top && preferred:
				why = ", but this is the profile's top quality, so it skips the wait"
			case high && preferred:
				why = fmt.Sprintf(", but its score %d reaches %d, so it skips the wait", score, d.MinimumScore)
			case (top || high) && d.PreferredProtocol != "":
				why = fmt.Sprintf(" (skipping the wait applies only to %s releases, the preferred protocol)", strings.ToLower(d.PreferredProtocol))
			}
			notes = append(notes, fmt.Sprintf("a %s release waits %s%s", proto, minutes(delay), why))
		default:
			notes = append(notes, fmt.Sprintf("a %s release is grabbed without waiting", proto))
		}
	}
	add("Delay profile", Note, "%s: %s.", app, strings.Join(notes, "; "))
}

func topQuality(prof arr.QualityProfile, id int) bool {
	rank, allowed, found := prof.Rank(id)
	if !found || !allowed {
		return false
	}
	best := -1
	var walk func(items []arr.ProfileItem)
	walk = func(items []arr.ProfileItem) {
		for _, it := range items {
			if it.Quality != nil {
				if r, a, f := prof.Rank(it.Quality.ID); f && a && r > best {
					best = r
				}
			}
			walk(it.Items)
		}
	}
	walk(prof.Items)
	return rank == best
}

func minutes(m int) string {
	if m%60 == 0 && m >= 60 {
		return library.Plural(m/60, "hour", "hours")
	}
	return library.Plural(m, "minute", "minutes")
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
