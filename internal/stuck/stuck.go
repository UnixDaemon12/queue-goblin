// Package stuck lists every download that needs attention across all the
// *arr apps at once, grouped by cause. On top of the per-item diagnosis from
// package trace it adds two things a single app cannot see:
//
//   - patterns: several downloads blocked the same way from the same indexer,
//     release group or client, which points at one shared cause;
//   - wrong releases: a release whose name does not look like the item it was
//     grabbed for (for example a different film grabbed as an upgrade).
//
// Everything here is a pure function of the queues, so it is tested with
// fixtures.
package stuck

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// Item is one stuck download.
type Item struct {
	Service  string         `json:"service"`
	Entry    arr.QueueEntry `json:"entry"`
	Verdict  trace.Verdict  `json:"verdict"`
	Upgrade  bool           `json:"upgrade"`
	Mismatch string         `json:"mismatch,omitempty"`
}

// Label is how the item is named in a list: title, year, episode, upgrade.
func (it Item) Label() string {
	t := trace.DisplayTitle(arr.Item{Title: it.Entry.ItemTitle, Year: it.Entry.ItemYear})
	if t == "" {
		t = it.Entry.Title
	}
	if it.Entry.Episode != "" {
		t += " " + it.Entry.Episode
	}
	if it.Upgrade {
		t += " (upgrade)"
	}
	return t
}

// Group is every stuck item with the same diagnosis.
type Group struct {
	Code     string         `json:"code"`
	Title    string         `json:"title"`
	Severity trace.Severity `json:"severity"`
	Items    []Item         `json:"items"`
	Patterns []string       `json:"patterns,omitempty"`
	Hint     string         `json:"hint,omitempty"`
}

// Report is the whole picture.
type Report struct {
	Total      int            `json:"total"`
	PerService map[string]int `json:"perService"`
	Groups     []Group        `json:"groups"`
	Errors     []string       `json:"errors,omitempty"`
}

// Queue is one service's queue as read (Err set when it could not be read).
type Queue struct {
	Service string
	Entries []arr.QueueEntry
	Err     error
}

// Baseline is how often each indexer supplies grabs at all, so a group
// that "all came from indexer X" can be weighed against X simply being busy.
// Share keys are indexer names, lower-case, without " (Prowlarr)".
type Baseline struct {
	Share map[string]float64
	Days  int
}

// Build groups every entry whose diagnosis is a warning or failure.
func Build(queues []Queue) Report { return BuildWith(queues, Baseline{}) }

// BuildWith is Build with a grab baseline for the indexer patterns.
func BuildWith(queues []Queue, base Baseline) Report {
	rep := Report{PerService: map[string]int{}}
	byCode := map[string]*Group{}
	var order []string
	for _, q := range queues {
		if q.Err != nil {
			rep.Errors = append(rep.Errors, redact.Error(q.Err))
			continue
		}
		for _, e := range q.Entries {
			v := trace.QueueVerdict(e)
			if v.Severity != trace.SevWarn && v.Severity != trace.SevFail {
				continue
			}
			it := Item{Service: q.Service, Entry: e, Verdict: v, Upgrade: e.HasFile != nil && *e.HasFile}
			it.Mismatch = Mismatch(e.ItemTitle, e.Title)
			g, ok := byCode[v.Code]
			if !ok {
				g = &Group{Code: v.Code, Title: groupTitle(v), Severity: v.Severity, Hint: groupHint(v.Code)}
				byCode[v.Code] = g
				order = append(order, v.Code)
			}
			if v.Severity == trace.SevFail {
				g.Severity = trace.SevFail
			}
			g.Items = append(g.Items, it)
			rep.Total++
			rep.PerService[q.Service]++
		}
	}
	for _, code := range order {
		g := byCode[code]
		g.Patterns = patterns(*g, base)
		rep.Groups = append(rep.Groups, *g)
	}
	sort.SliceStable(rep.Groups, func(i, j int) bool {
		if rank(rep.Groups[i].Severity) != rank(rep.Groups[j].Severity) {
			return rank(rep.Groups[i].Severity) > rank(rep.Groups[j].Severity)
		}
		return len(rep.Groups[i].Items) > len(rep.Groups[j].Items)
	})
	return rep
}

func rank(s trace.Severity) int {
	if s == trace.SevFail {
		return 2
	}
	if s == trace.SevWarn {
		return 1
	}
	return 0
}

// shortTitles name each cause in a few words; the full explanation is in the
// group's hint and each item's verdict.
var shortTitles = map[string]string{
	"import_sample":               "Blocked as a sample",
	"import_manual_required":      "Needs a manual import: the name does not match",
	"import_no_files":             "No importable files found",
	"import_permissions":          "Import blocked by permissions",
	"import_disk_space":           "Not enough disk space to import",
	"import_not_upgrade":          "Not an upgrade over the existing file",
	"import_unmatched":            "Could not be matched to the item",
	"import_blocked":              "Import blocked",
	"download_failed":             "Download failed",
	"download_stalled":            "Download stalled",
	"download_paused":             "Download paused",
	"download_warning":            "Download problem",
	"download_client_unavailable": "Download client unreachable",
}

// groupTitle is the short title for the cause, or a cleaned-up summary for
// causes without one.
func groupTitle(v trace.Verdict) string {
	if t, ok := shortTitles[v.Code]; ok {
		return t
	}
	s := v.Summary
	if i := strings.Index(s, ": "); i >= 0 && strings.Contains(s[:i], "import is blocked") {
		s = "Import blocked: " + s[i+2:]
	} else if strings.HasPrefix(s, "An upgrade download") {
		s = "The download" + strings.TrimPrefix(s, "An upgrade download")
	}
	return strings.TrimSuffix(s, ".")
}

func groupHint(code string) string {
	switch code {
	case "import_sample":
		return "The app found only a file it considers a sample. Look at what is actually in the completed download folder."
	case "import_manual_required":
		return "Open the item's queue entry in the app and check the release really is this title before using Manual Import. If it is not, remove it and add it to the blocklist."
	case "import_no_files":
		return "The app cannot see the files where the download client put them: compare the client's completed folder with the app's Remote Path Mappings and the folder as seen from the app's own machine or container."
	case "import_permissions":
		return "The app's user cannot read the download or write to the library folder: check ownership and permissions on both, and that the share is mounted."
	case "import_disk_space":
		return "Free space on the library disk, or point the root folder at a disk with room."
	case "import_not_upgrade":
		return "The existing file already meets the profile; the app will not replace it. Remove the queue entry if this is expected."
	case "import_unmatched":
		return "The release could not be matched to this item: check the release name, or use Manual Import and choose the item."
	case "download_failed", "download_failed_history":
		return "Check the download client's history for the reason (missing articles, failed repair, unpack error). The app will search for another release if it is set to."
	case "download_stalled":
		return "No connections or progress: for usenet, check the server connections; for torrents, the release may have no seeders."
	case "download_paused":
		return "Resume the download in the client, or check why it paused (low disk space often pauses the queue)."
	case "download_client_unavailable":
		return "The app cannot reach the download client. Check that the client is running, then the link from the app to it."
	}
	return ""
}

var (
	groupRE = regexp.MustCompile(`-([A-Za-z0-9]+)(?:\.[a-z0-9]{2,4})?$`)
	// notGroupRE is the end of a source, quality or codec tag (WEB-DL,
	// DVD-Rip, WEB-HD), never a group: a release without a group ends in one.
	notGroupRE = regexp.MustCompile(`(?i)^(dl|hd|rip|web|webdl|webrip|hdrip|bdrip|brrip|dvdrip|bluray|hdtv|remux|uhd|x264|x265|h264|h265|hevc|avc|\d{3,4}p)$`)
)

// releaseGroup is the "-GROUP" suffix of a scene-style release name, or ""
// when there is none.
func releaseGroup(release string) string {
	if m := groupRE.FindStringSubmatch(strings.TrimSpace(release)); m != nil && !notGroupRE.MatchString(m[1]) {
		return m[1]
	}
	return ""
}

// patterns names what most items in a group share. Two or more items with
// the same indexer, release group or client blocked the same way usually have
// one cause, and that is worth saying once.
func patterns(g Group, base Baseline) []string {
	if len(g.Items) < 2 {
		return nil
	}
	type shared struct {
		n    int
		text string
	}
	var found []shared
	// context weighs an indexer pattern against how busy that indexer is.
	context := func(what, value string) string {
		if what != "indexer" || base.Share == nil {
			return ""
		}
		s, ok := base.Share[strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "(Prowlarr)")))]
		if !ok {
			return ""
		}
		note := fmt.Sprintf(", which supplied %.0f%% of all grabs in the last %d days", s*100, base.Days)
		if s >= 0.5 {
			note += ", so this alone proves little"
		}
		return note
	}
	// Values are compared case-insensitively (Sonarr says "NZBGet", Radarr
	// "NzbGet") and shown as first seen.
	count := func(value func(Item) string, what string) {
		n := map[string]int{}
		shown := map[string]string{}
		var order []string
		for _, it := range g.Items {
			v := value(it)
			if v == "" {
				continue
			}
			k := strings.ToLower(v)
			if n[k] == 0 {
				shown[k] = v
				order = append(order, k)
			}
			n[k]++
		}
		for _, k := range order {
			if c := n[k]; c >= 2 {
				share := fmt.Sprintf("%d of %d", c, len(g.Items))
				if c == len(g.Items) {
					share = fmt.Sprintf("all %d", c)
				}
				found = append(found, shared{c, fmt.Sprintf("%s came from %s %s%s", share, what, shown[k], context(what, shown[k]))})
			}
		}
	}
	count(func(it Item) string { return it.Entry.Indexer }, "indexer")
	count(func(it Item) string { return it.Entry.Client }, "download client")
	count(func(it Item) string { return releaseGroup(it.Entry.Title) }, "release group")
	sort.SliceStable(found, func(i, j int) bool { return found[i].n > found[j].n })
	var out []string
	for _, f := range found {
		out = append(out, f.text)
	}
	if span := addedSpan(g.Items); span > 0 && len(out) > 0 {
		out = append(out, fmt.Sprintf("all added within %s", roundSpan(span)))
	}
	if len(out) > 0 && g.Code == "import_sample" {
		out = append(out, "several different releases all arriving as samples usually means only the sample reached the download folder (an incomplete or removed post); this is a likely cause, not a certainty")
	}
	return out
}

func addedSpan(items []Item) time.Duration {
	var first, last time.Time
	for _, it := range items {
		t := it.Entry.Added
		if t.IsZero() {
			return 0
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
	}
	return last.Sub(first)
}

func roundSpan(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes())+1)
	}
	return fmt.Sprintf("%d hours", int(d.Hours())+1)
}

var (
	nonWord   = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	marks     = regexp.MustCompile(`\p{M}+`) // combining accents, as in a decomposed "é"
	cutToken  = regexp.MustCompile(`^(19|20)\d\d$|^s\d{1,2}e\d{1,3}$|^s\d{1,2}$|^\d{3,4}p$|^(complete|multi|web|webrip|webdl|bluray|hdtv|uhd|remux)$`)
	stopWords = map[string]bool{"the": true, "a": true, "an": true, "of": true, "and": true, "in": true, "on": true, "at": true, "to": true, "for": true}
)

// foldAccents writes common Latin letters without their accents, as release
// names usually do: "Château" and "Chateau" are one word.
var foldAccents = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ā", "a", "ă", "a", "ą", "a", "æ", "ae",
	"ç", "c", "ć", "c", "č", "c", "ď", "d", "đ", "d", "ð", "d",
	"è", "e", "é", "e", "ê", "e", "ë", "e", "ē", "e", "ė", "e", "ę", "e", "ě", "e",
	"ğ", "g", "ì", "i", "í", "i", "î", "i", "ï", "i", "ī", "i", "į", "i", "ı", "i",
	"ł", "l", "ľ", "l", "ñ", "n", "ń", "n", "ň", "n",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "ō", "o", "ő", "o", "œ", "oe",
	"ř", "r", "ś", "s", "š", "s", "ş", "s", "ß", "ss", "ť", "t", "ţ", "t", "þ", "th",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ū", "u", "ů", "u", "ű", "u", "ų", "u",
	"ý", "y", "ÿ", "y", "ź", "z", "ż", "z", "ž", "z",
)

// words splits a title or release name into lower-case words, keeping
// letters of every script and folding common Latin accents.
func words(s string) []string {
	s = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(s, "'", ""), "’", ""))
	s = strings.ReplaceAll(s, "&", " and ")
	s = foldAccents.Replace(marks.ReplaceAllString(s, ""))
	return strings.Fields(nonWord.ReplaceAllString(s, " "))
}

// Mismatch reports when a release name does not look like the item's title:
// at least half of the title's significant words are missing from the part
// of the release name before its year, episode or quality tag. A year or tag
// that is itself one of the title's words ("Class of 1999", "The Web ..."),
// or that is followed by more title words, does not end that part. It
// returns "" when they match or when there is too little to compare.
// Alternate and foreign titles can trip it, so callers present it as
// "possible".
func Mismatch(itemTitle, release string) string {
	if strings.TrimSpace(itemTitle) == "" || strings.TrimSpace(release) == "" {
		return ""
	}
	titleWords := words(itemTitle)
	inTitle := map[string]bool{}
	for _, w := range titleWords {
		inTitle[w] = true
	}
	// moreTitle reports whether the next word that is not a stop word is
	// one of the title's words.
	moreTitle := func(rest []string) bool {
		for _, w := range rest {
			if !stopWords[w] {
				return inTitle[w]
			}
		}
		return false
	}
	have := map[string]bool{}
	rw := words(release)
	for i, w := range rw {
		if cutToken.MatchString(w) && !inTitle[w] && !moreTitle(rw[i+1:]) {
			break
		}
		have[w] = true
	}
	if len(have) == 0 {
		return ""
	}
	var want, missing []string
	for _, w := range titleWords {
		if stopWords[w] || cutToken.MatchString(w) {
			continue
		}
		want = append(want, w)
		if !have[w] {
			missing = append(missing, w)
		}
	}
	if len(want) == 0 || len(missing) == 0 || len(missing)*2 < len(want) {
		return ""
	}
	return fmt.Sprintf("the release name does not look like %q (missing %s)", itemTitle, quoteAll(missing))
}

func quoteAll(ws []string) string {
	q := make([]string, len(ws))
	for i, w := range ws {
		q[i] = fmt.Sprintf("%q", w)
	}
	return strings.Join(q, ", ")
}
