// Package profile answers "what would Sonarr or Radarr do with this
// release?" and checks quality profiles for settings that can never work.
//
// The applications parse the release name themselves (their parse call:
// quality, custom formats, score, the library item it matches). Queue Goblin then
// applies a model of their decision rules to that reading and to the
// existing file. The model covers the rules that most often surprise
// people; the application always has the final say, and anything not
// modelled is listed as not checked.
package profile

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// Decision is what the application would do with the release.
type Decision string

const (
	Grab    Decision = "grab"    // it would download it; nothing is on disk yet
	Upgrade Decision = "upgrade" // it would download it to replace a file
	Reject  Decision = "reject"  // it would not download it on its own
	Unknown Decision = "unknown" // Queue Goblin cannot tell
)

// Check statuses use the words the rest of Queue Goblin uses, so the web UI's
// pills apply unchanged.
const (
	Pass = "ok"
	Fail = "fail"
	Note = "info"
	Skip = "unknown"
)

// Check is one rule applied to the release.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Part is one custom format's contribution to the score.
type Part struct {
	Name  string `json:"name"`
	Score int    `json:"score"`
}

// Verdict is the answer for one application.
type Verdict struct {
	Service    string   `json:"service"`
	Release    string   `json:"release"`
	Item       string   `json:"item,omitempty"`
	Profile    string   `json:"profile,omitempty"`
	WhatIf     bool     `json:"whatIf,omitempty"` // a profile chosen by the user, not the item's own
	Decision   Decision `json:"decision"`
	Summary    string   `json:"summary"`
	Quality    string   `json:"quality"`
	Score      int      `json:"score"`
	Parts      []Part   `json:"parts,omitempty"`
	Checks     []Check  `json:"checks"`
	NotChecked string   `json:"notChecked"`
}

// Input is everything one verdict is built from.
type Input struct {
	Service string
	Parsed  arr.Parsed
	// Profile is the profile to judge against: the item's own, or one the
	// user named (WhatIf). Nil when the item's profile was not found.
	Profile *arr.QualityProfile
	WhatIf  bool
	// Files holds the existing files by id. A missing entry means the file
	// could not be read.
	Files map[int]arr.MediaFile
	// FileGroups holds each existing file's release group by file id, as
	// the app recorded it ("" for none). A missing entry means it was not
	// read, so a repack of that file is not judged.
	FileGroups map[int]string
	// Queue is the application's download queue (nil when not read).
	Queue []arr.QueueEntry
	// Rules holds the release profiles, size limits, blocklist and delay
	// profiles, and the size and protocol the user gave.
	Rules Rules
}

// notChecked lists the rules the model leaves out, for each application.
func notChecked(service string) string {
	s := "Not checked: indexer settings and flags, because a release name does not say which indexer it came from; " +
		"custom formats that test size or indexer flags, which the parse call does not know; " +
		"the global maximum size; free disk space; propers found by RSS for a file older than 7 days, which the app skips"
	switch service {
	case "sonarr":
		s += "; the size of specials"
	case "radarr":
		s += "; the movie's minimum availability (Radarr does not grab a movie on its own before it reaches it)"
	}
	return s + "."
}

func appName(service string) string {
	if service == "" {
		return "The application"
	}
	return strings.ToUpper(service[:1]) + service[1:]
}

func qualityName(q arr.QualityModel) string {
	n := q.Quality.Name
	if n == "" {
		n = "Unknown"
	}
	switch {
	case q.Revision.Version > 1 && q.Revision.IsRepack:
		n += " (repack)"
	case q.Revision.Version > 1:
		n += " (proper)"
	}
	return n
}

func names(ls []arr.Language) string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Name)
	}
	if len(out) == 0 {
		return "no language"
	}
	return strings.Join(out, ", ")
}

// Evaluate applies the decision rules to one parsed release.
func Evaluate(in Input) Verdict { return EvaluateContext(context.Background(), in) }

// EvaluateContext is Evaluate that stops applying release-profile terms
// once ctx is done; the terms left are reported as not checked.
func EvaluateContext(ctx context.Context, in Input) Verdict {
	p := in.Parsed
	app := appName(in.Service)
	v := Verdict{Service: in.Service, Release: p.Release, Quality: qualityName(p.Quality), NotChecked: notChecked(in.Service), WhatIf: in.WhatIf}
	add := func(name, status, format string, args ...any) {
		v.Checks = append(v.Checks, Check{Name: name, Status: status, Detail: fmt.Sprintf(format, args...)})
	}
	if !p.Matched {
		read := p.NameTitle
		if p.NameYear > 0 {
			read = fmt.Sprintf("%s (%d)", read, p.NameYear)
		}
		if p.NameSeason >= 0 && len(p.NameEpisodes) > 0 {
			read += fmt.Sprintf(" S%02dE%02d", p.NameSeason, p.NameEpisodes[0])
		}
		if strings.TrimSpace(read) == "" {
			read = "nothing recognisable"
		}
		add("Library match", Fail, "%s reads the name as %q, which matches nothing in your library.", app, read)
		v.Decision = Reject
		v.Summary = fmt.Sprintf("%s would not grab it. It matches nothing in your library.", app)
		return v
	}
	v.Item = itemLabel(p)
	add("Library match", Pass, "Matches %s.", v.Item)
	if in.Profile == nil {
		add("Profile", Skip, "Profile %d was not found.", p.ProfileID)
		v.Decision, v.Summary = Unknown, "Queue Goblin cannot tell. The item's quality profile was not found."
		return v
	}
	prof := *in.Profile
	v.Profile = prof.Name

	// The application's own score is for the item's own profile. For a
	// what-if profile, or when it disagrees with the sum, use the sum.
	sum := prof.ScoreOf(p.Formats)
	v.Score = sum
	if !in.WhatIf && sum != p.Score {
		v.Score = p.Score
		add("Score", Note, "%s scored it %d; adding up the profile's format scores gives %d. Using %s's figure.", app, p.Score, sum, app)
	}
	for _, f := range p.Formats {
		v.Parts = append(v.Parts, Part{Name: f.Name, Score: prof.FormatScore(f.ID)})
	}
	sort.SliceStable(v.Parts, func(i, j int) bool { return v.Parts[i].Score > v.Parts[j].Score })

	rejected := false
	reject := func(name, format string, args ...any) {
		add(name, Fail, format, args...)
		if !rejected {
			rejected = true
			v.Decision = Reject
			v.Summary = fmt.Sprintf("%s would not grab it. %s", app, fmt.Sprintf(format, args...))
		}
	}

	if !p.ItemMonitored {
		reject("Monitored", "%s is not monitored, so it is only grabbed by hand.", v.Item)
	}

	rank, allowed, found := prof.Rank(p.Quality.Quality.ID)
	switch {
	case !found:
		reject("Quality", "The profile %q does not list %s at all.", prof.Name, v.Quality)
	case !allowed:
		reject("Quality", "%s is not allowed in the profile %q.", v.Quality, prof.Name)
	default:
		add("Quality", Pass, "%s is allowed in the profile %q.", v.Quality, prof.Name)
	}

	if v.Score < prof.MinFormatScore {
		reject("Minimum score", "The custom format score %d is below the profile's minimum of %d.", v.Score, prof.MinFormatScore)
	} else {
		add("Minimum score", Pass, "The custom format score %d meets the minimum of %d.", v.Score, prof.MinFormatScore)
	}

	// unsure collects why a rule could not be decided; with any, the answer
	// is "cannot tell", never a plain grab.
	var unsure []string
	languageCheck(p, prof, add, reject)
	queueCheck(in, app, add, reject)
	if why := blocklistCheck(in, app, add); why != "" {
		unsure = append(unsure, why)
	}
	releaseCheck(ctx, in, add, reject)
	if why := sizeCheck(in, prof, add, reject); why != "" {
		unsure = append(unsure, why)
	}

	if rejected {
		return v
	}
	cutoffRank, cutoffName, _ := prof.CutoffRank()
	files := fileTargets(in.Service, p)
	if len(files) == 0 {
		reject("Episodes", "The name matches %s, but no episode in the library fits it.", v.Item)
		return v
	}
	decision, upgradeWhy, unknownWhy := Grab, "", ""
	for _, t := range files {
		d, status, detail := judgeFile(t, p, prof, rank, cutoffRank, cutoffName, v.Score, in.Files, in.FileGroups, in.WhatIf)
		add(t.label, status, "%s", detail)
		switch {
		case d == Reject && !rejected:
			rejected = true
			v.Decision = Reject
			v.Summary = fmt.Sprintf("%s would not grab it. %s", app, detail)
		case d == Unknown && decision != Unknown:
			decision, unknownWhy = Unknown, detail
		case d == Upgrade && decision == Grab:
			decision, upgradeWhy = Upgrade, detail
		}
	}
	if rejected {
		return v
	}
	v.Decision = decision
	if decision == Grab || decision == Upgrade {
		delayCheck(in, prof, v.Score, app, add, reject)
		if v.Decision == Reject {
			return v
		}
		if len(unsure) > 0 {
			v.Decision = Unknown
			v.Summary = "Queue Goblin cannot tell. " + unsure[0]
			return v
		}
	}
	switch decision {
	case Grab:
		v.Summary = fmt.Sprintf("%s would grab it. %s is allowed and the score %d meets the minimum of %d.", app, v.Quality, v.Score, prof.MinFormatScore)
	case Upgrade:
		v.Summary = fmt.Sprintf("%s would grab it as an upgrade. %s", app, upgradeWhy)
	default:
		v.Summary = "Queue Goblin cannot tell. " + unknownWhy
	}
	return v
}

func itemLabel(p arr.Parsed) string {
	l := p.ItemTitle
	if p.ItemYear > 0 && !strings.Contains(l, fmt.Sprintf("(%d)", p.ItemYear)) {
		l = fmt.Sprintf("%s (%d)", l, p.ItemYear)
	}
	switch n := len(p.Episodes); {
	case n == 1:
		l += fmt.Sprintf(" S%02dE%02d", p.Episodes[0].Season, p.Episodes[0].Number)
	case n > 1:
		l += fmt.Sprintf(" (%d episodes)", n)
	}
	return l
}

type fileTarget struct {
	label     string
	monitored bool
	fileID    int // 0: no file yet
}

func fileTargets(service string, p arr.Parsed) []fileTarget {
	if service != "sonarr" {
		return []fileTarget{{label: "Existing file", monitored: true, fileID: p.MovieFileID}}
	}
	out := make([]fileTarget, 0, len(p.Episodes))
	for _, e := range p.Episodes {
		id := 0
		if e.HasFile {
			id = e.FileID
			if id == 0 {
				id = -1 // a file the response did not identify; reads as unreadable
			}
		}
		out = append(out, fileTarget{label: fmt.Sprintf("S%02dE%02d", e.Season, e.Number), monitored: e.Monitored, fileID: id})
	}
	return out
}

// queueCheck looks for downloads already queued for the same item. The
// exact release already queued is never grabbed again; a different one is
// only replaced by a better release, which Queue Goblin notes but does not judge.
func queueCheck(in Input, app string, add func(string, string, string, ...any), reject func(string, string, ...any)) {
	p := in.Parsed
	if in.Queue == nil {
		return
	}
	eps := map[string]bool{}
	for _, e := range p.Episodes {
		eps[fmt.Sprintf("S%02dE%02d", e.Season, e.Number)] = true
	}
	for _, q := range in.Queue {
		if !strings.EqualFold(strings.TrimSpace(q.ItemTitle), strings.TrimSpace(p.ItemTitle)) ||
			(q.ItemYear > 0 && p.ItemYear > 0 && q.ItemYear != p.ItemYear) ||
			(len(eps) > 0 && !eps[q.Episode]) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(q.Title), strings.TrimSpace(p.Release)) {
			reject("Queue", "This exact release is already in the download queue.")
			return
		}
		what := "This item"
		if q.Episode != "" {
			what = q.Episode
		}
		add("Queue", Note, "%s already has a different download queued (%s); %s only replaces it with a better release.", what, q.Title, app)
		return
	}
	add("Queue", Pass, "Nothing for this is in the download queue.")
}

func languageCheck(p arr.Parsed, prof arr.QualityProfile, add func(string, string, string, ...any), reject func(string, string, ...any)) {
	want := prof.Language
	if want == nil {
		return // Sonarr 4 and later handle language through custom formats
	}
	switch want.ID {
	case -1: // Any
		add("Language", Pass, "The profile accepts any language.")
		return
	case -2: // Original
		if p.OriginalLanguage == nil {
			add("Language", Skip, "The profile wants the original language, which was not reported.")
			return
		}
		want = p.OriginalLanguage
	}
	unknown := len(p.Languages) == 0
	for _, l := range p.Languages {
		if l.ID == want.ID {
			add("Language", Pass, "The release is %s; the profile wants %s.", names(p.Languages), want.Name)
			return
		}
		if l.ID == 0 {
			unknown = true
		}
	}
	if unknown {
		add("Language", Skip, "The release name has no language Queue Goblin can read; the profile wants %s.", want.Name)
		return
	}
	reject("Language", "The release is %s, but the profile wants %s.", names(p.Languages), want.Name)
}

// judgeFile models Sonarr's and Radarr's upgrade rules for one target
// (an episode, or the movie), in their order: upgrades allowed, cutoff met,
// better quality, worse quality, the revision (a proper or repack), and
// finally a better custom format score by at least the profile's minimum
// step.
func judgeFile(t fileTarget, p arr.Parsed, prof arr.QualityProfile, newRank, cutoffRank int, cutoffName string, newScore int, files map[int]arr.MediaFile, groups map[int]string, whatIf bool) (Decision, string, string) {
	if !t.monitored {
		return Reject, Fail, "The episode is not monitored, so it is only grabbed by hand."
	}
	if t.fileID == 0 {
		return Grab, Pass, "No file yet, so this would be the first download."
	}
	f, ok := files[t.fileID]
	if !ok {
		return Unknown, Skip, "The existing file could not be read."
	}
	have := qualityName(f.Quality)
	curScore := prof.ScoreOf(f.CustomFormats)
	if f.CustomFormatScore != nil && !whatIf {
		curScore = *f.CustomFormatScore
	}
	if !prof.UpgradeAllowed {
		return Reject, Fail, fmt.Sprintf("Upgrades are turned off in the profile %q, and you already have %s.", prof.Name, have)
	}
	curRank, _, _ := prof.Rank(f.Quality.Quality.ID)
	revision := p.Quality.Revision.Compare(f.Quality.Revision)
	// A newer revision of the very same quality gets past the cutoff.
	newer := f.Quality.Quality.ID == p.Quality.Quality.ID && revision > 0

	qualityMet := curRank >= cutoffRank && cutoffRank >= 0
	if f.QualityCutoffNotMet != nil && !whatIf {
		qualityMet = !*f.QualityCutoffNotMet
	}
	if qualityMet && !newer && curScore >= prof.CutoffFormatScore {
		return Reject, Fail, fmt.Sprintf("Your file (%s, score %d) already meets the cutoff: %s with a score of at least %d.", have, curScore, cutoffName, prof.CutoffFormatScore)
	}
	// The revision counts for qualities that rank the same (one group), and
	// for a better quality once the cutoff is met.
	switch {
	case newRank > curRank && !qualityMet:
		return Upgrade, Pass, fmt.Sprintf("%s beats your %s.", qualityName(p.Quality), have)
	case newRank < curRank:
		return Reject, Fail, fmt.Sprintf("Your %s is already better than %s.", have, qualityName(p.Quality))
	case revision > 0:
		if newer && p.Quality.Revision.IsRepack {
			if d, status, detail := repackCheck(t.fileID, p, have, groups); d != Upgrade {
				return d, status, detail
			}
		}
		if newer {
			return Upgrade, Pass, fmt.Sprintf("A proper or repack of your %s (when propers are preferred, the default).", have)
		}
		return Upgrade, Pass, fmt.Sprintf("A newer revision than your %s (when propers are preferred, the default).", have)
	case revision < 0:
		return Reject, Fail, fmt.Sprintf("Your %s is a newer revision than this release.", have)
	case newRank > curRank:
		return Reject, Fail, fmt.Sprintf("Your %s already meets the quality cutoff (%s), so better quality alone is not an upgrade.", have, cutoffName)
	case curScore >= prof.CutoffFormatScore:
		return Reject, Fail, fmt.Sprintf("Same quality as your %s, and your file's score %d already meets the score cutoff of %d.", have, curScore, prof.CutoffFormatScore)
	case newScore <= curScore:
		return Reject, Fail, fmt.Sprintf("Same quality as your %s, and its score %d is not higher than your file's %d.", have, newScore, curScore)
	case newScore < curScore+prof.MinUpgradeFormatScore:
		return Reject, Fail, fmt.Sprintf("Same quality as your %s; its score %d beats your file's %d, but by less than the profile's minimum step of %d.", have, newScore, curScore, prof.MinUpgradeFormatScore)
	}
	return Upgrade, Pass, fmt.Sprintf("Same quality as your %s, with a better score (%d over %d).", have, newScore, curScore)
}

// repackCheck applies the apps' repack rule: a repack replaces a file only
// when both come from the same release group. It returns Upgrade when the
// rule lets the repack through.
func repackCheck(fileID int, p arr.Parsed, have string, groups map[int]string) (Decision, string, string) {
	fileGroup, read := groups[fileID]
	fileGroup, newGroup := strings.TrimSpace(fileGroup), strings.TrimSpace(p.Group)
	switch {
	case !read:
		return Unknown, Skip, fmt.Sprintf("A repack of your %s. The app takes a repack only from your file's release group, which Queue Goblin did not read.", have)
	case fileGroup == "":
		return Reject, Fail, fmt.Sprintf("Your %s has no release group, so the app does not take a repack for it.", have)
	case newGroup == "":
		return Reject, Fail, "This repack has no release group the app can read, so the app does not take it."
	case !strings.EqualFold(fileGroup, newGroup):
		return Reject, Fail, fmt.Sprintf("A repack from %s, but your %s is from %s. The app takes a repack only from the same group.", newGroup, have, fileGroup)
	}
	return Upgrade, Pass, ""
}
