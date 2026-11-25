// Package trace turns raw *arr state into a plain-language diagnosis of where a
// title is stuck and why. Rules are pure functions of their input so they are
// easy to test against recorded fixtures.
package trace

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// Severity ranks a verdict.
type Severity string

const (
	SevOK   Severity = "ok"
	SevInfo Severity = "info"
	SevWarn Severity = "warn"
	SevFail Severity = "fail"
)

func rank(s Severity) int {
	switch s {
	case SevFail:
		return 3
	case SevWarn:
		return 2
	case SevInfo:
		return 1
	}
	return 0
}

// Stages of the request lifecycle a verdict can refer to.
const (
	StageLibrary  = "library"
	StageSearch   = "search"
	StageDownload = "download"
	StageImport   = "import"
	StageHistory  = "history"
	StageService  = "service"
)

// Verdict is one finding with the evidence behind it.
type Verdict struct {
	Stage    string   `json:"stage"`
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence,omitempty"`
}

// Input is everything the rules look at for one item.
type Input struct {
	Flavor  arr.Flavor
	Item    arr.Item
	Queue   []arr.QueueEntry   // already filtered to Item
	History []arr.HistoryEvent // newest first
	Health  []arr.HealthIssue

	// Fail-soft flags: when data could not be fetched the rules say
	// "unknown" rather than guessing.
	QueueUnknown   bool
	HistoryUnknown bool

	// Available is Radarr's isAvailable for the movie: whether it has
	// reached its minimum availability. Nil when not known.
	Available *bool
}

// staleGrab is how long a grab may sit without an import before we flag it.
const staleGrab = 6 * time.Hour

// oldFailure is how long ago a failed download stops counting as a failure
// of now and becomes a warning.
const oldFailure = 14 * 24 * time.Hour

// Diagnose runs every rule and returns the verdicts in lifecycle order.
func Diagnose(in Input, now time.Time) []Verdict {
	var vs []Verdict
	complete := in.Item.Total > 0 && in.Item.Have >= in.Item.Total

	if in.QueueUnknown || in.HistoryUnknown {
		var missing []string
		if in.QueueUnknown {
			missing = append(missing, "queue")
		}
		if in.HistoryUnknown {
			missing = append(missing, "history")
		}
		vs = append(vs, Verdict{
			Stage: StageService, Severity: SevWarn, Code: "partial_data",
			Summary: "Could not read the " + strings.Join(missing, " and the ") + "; the diagnosis below is incomplete.",
		})
	}

	if complete && !in.QueueUnknown {
		summary := fmt.Sprintf("All %d expected files are in the library.", in.Item.Have)
		if in.Item.Have == 1 {
			summary = "The expected file is in the library."
		}
		vs = append(vs, Verdict{Stage: StageLibrary, Severity: SevOK, Code: "in_library", Summary: summary})
	}
	// Sonarr counts only monitored episodes that have aired (or have a file),
	// so 0 of 0 is a new series with nothing aired yet, or one that monitors
	// only future episodes: nothing is missing.
	if in.Item.Counted && in.Item.Total == 0 && in.Item.Monitored {
		vs = append(vs, Verdict{Stage: StageLibrary, Severity: SevInfo, Code: "nothing_expected",
			Summary: "Nothing is expected yet: no monitored episode has aired."})
	}
	if !in.Item.Monitored && !complete {
		vs = append(vs, Verdict{Stage: StageSearch, Severity: SevWarn, Code: "not_monitored",
			Summary: "This item is not monitored, so it will not be searched for or downloaded."})
	}
	for _, q := range in.Queue {
		// An upgrade replaces a file that already exists. Sonarr says so per
		// episode; for a movie it follows from the movie having its file.
		upgrade := (q.HasFile != nil && *q.HasFile) || (in.Flavor == arr.Radarr && complete)
		vs = append(vs, queueVerdict(q, upgrade))
	}
	if !in.HistoryUnknown {
		vs = append(vs, historyVerdicts(in, now, complete)...)
	}
	if v, ok := noGrabVerdict(in, complete); ok {
		vs = append(vs, v)
	}
	vs = append(vs, healthVerdicts(in.Flavor, in.Health)...)
	return vs
}

// Primary returns the most severe verdict (first wins on ties).
func Primary(vs []Verdict) (Verdict, bool) {
	if len(vs) == 0 {
		return Verdict{}, false
	}
	best := vs[0]
	for _, v := range vs[1:] {
		if rank(v.Severity) > rank(best.Severity) {
			best = v
		}
	}
	return best, true
}

func queueVerdict(q arr.QueueEntry, upgrade bool) Verdict {
	ev := queueEvidence(q)
	status := strings.ToLower(q.Status)
	ts := strings.ToLower(q.TrackedStatus)
	st := strings.ToLower(q.TrackedState)
	// Only reasons and the client's status text are classified. File and
	// release names are never inspected, and the names the applications
	// embed in their reasons are masked first: a title containing "sample"
	// or "permission" must not change the diagnosis.
	var parts []string
	for _, sm := range q.StatusMessages {
		for _, m := range sm.Messages {
			parts = append(parts, reasonText(m, q.Title, sm.File))
		}
	}
	reasons := strings.Join(parts, " | ")
	clientText := reasonText(q.ErrorMessage, q.Title)
	trackedProblem := ts == "error" || ts == "warning"
	// The client's own warning (a stalled torrent, say) can come with a
	// tracked status of "ok".
	clientWarning := status == "warning"
	importStage := status == "completed" || st == "importblocked" || st == "importfailed" || st == "importpending"
	what := "The download"
	if upgrade {
		what = "An upgrade download"
	}

	switch {
	case status == "failed" || st == "downloadfailed" || st == "failed":
		return Verdict{StageDownload, SevFail, "download_failed",
			what + " failed in " + clientName(q) + ".", ev}
	case trackedProblem && importStage:
		code, hint := classifyImport(reasons)
		if code == "import_blocked" {
			code, hint = classifyImport(clientText)
		}
		sev := SevWarn
		if ts == "error" {
			sev = SevFail
		}
		return Verdict{StageImport, sev, code,
			what + " finished but import is blocked: " + hint, ev}
	case trackedProblem || clientWarning:
		code, hint := "download_warning", "the application reports a problem with this download."
		if strings.Contains(reasons+" "+clientText, "stalled") {
			code, hint = "download_stalled", "the download is stalled (no connections or no progress)."
		}
		sev := SevWarn
		if ts == "error" {
			sev = SevFail
		}
		return Verdict{StageDownload, sev, code, "Download problem: " + hint, ev}
	case status == "downloadclientunavailable":
		return Verdict{StageDownload, SevWarn, "download_client_unavailable",
			"The application cannot reach " + clientName(q) + ", so this download's state is not known.", ev}
	case status == "paused":
		return Verdict{StageDownload, SevWarn, "download_paused",
			what + " is paused in " + clientName(q) + ".", ev}
	case status == "downloading" || status == "queued" || st == "downloading":
		return Verdict{StageDownload, SevInfo, "downloading",
			fmt.Sprintf("Downloading in %s (%s).", clientName(q), progress(q)), ev}
	case st == "importpending" || st == "importing":
		return Verdict{StageImport, SevInfo, "import_pending", "Download complete; waiting to be imported.", ev}
	}
	return Verdict{StageDownload, SevInfo, "in_queue", "In the queue: " + statusWords(q.Status) + ".", ev}
}

// statusWords is a queue entry's status, as the apps send it ("delay"),
// in words.
func statusWords(status string) string {
	switch strings.ToLower(status) {
	case "", "unknown":
		return "state not known"
	case "delay":
		return "held back by a delay profile"
	case "fallback":
		return "waiting for its download client"
	case "completed":
		return "finished"
	}
	return strings.ToLower(words.Camel(status))
}

var (
	// quotedRE is text in quotes. An opening quote follows the start, a
	// space or punctuation, and a closing one is followed by the end, a
	// space or punctuation, so "can't" opens nothing and 'Someone's Show'
	// is one name.
	quotedRE = regexp.MustCompile(`(?:^|[\s(\[:=,])(?:'.*?'|".*?"|‘.*?’|“.*?”)(?:$|[\s.,;:!?)\]])`)
	// folderNameRE and grabbedReleaseRE are the reasons that carry a folder
	// or release name, which may contain spaces.
	folderNameRE     = regexp.MustCompile(`considering the .* folder name`)
	grabbedReleaseRE = regexp.MustCompile(`grabbed release:.*`)
	// pathRE is a path (/x, \\server, C:\ or C:/ at the start of a word) up
	// to the end of its sentence or of the text: paths may contain spaces.
	pathRE = regexp.MustCompile(`(?:^|[\s(\[:=,])(?:/|\\|[a-z]:[\\/])\S.*?(?:\. |$)`)
	// dottedRE is a release-style name: words joined by dots or underscores.
	dottedRE = regexp.MustCompile(`\S*[\p{L}\p{N}][._][\p{L}\p{N}]\S*`)
)

// reasonText prepares one application reason, or the client's status text,
// for classification: lower-cased, with every part that can hold a name
// blanked out. The applications embed folder, release and file names and
// paths in their reasons; a crafted or unlucky name must not change the
// class. Masked: the entry's own release and file names (also written with
// spaces), quoted text, paths to the end of their sentence, words joined by
// dots or underscores, and the name in "considering the … folder name" and
// "grabbed release: …". An unquoted name with spaces in any other wording
// is not recognised.
func reasonText(s string, names ...string) string {
	t := strings.ToLower(s)
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		variants := []string{n}
		if i := strings.LastIndexAny(n, `/\`); i >= 0 {
			variants = append(variants, n[i+1:])
		}
		for _, v := range variants {
			t = maskWord(t, v)
			t = maskWord(t, strings.NewReplacer(".", " ", "_", " ").Replace(v))
		}
	}
	for range 2 { // a match uses up the space before the next quote
		t = quotedRE.ReplaceAllString(t, " ")
	}
	t = folderNameRE.ReplaceAllString(t, "considering the folder name")
	t = grabbedReleaseRE.ReplaceAllString(t, "grabbed release:")
	t = pathRE.ReplaceAllString(t, " ")
	return dottedRE.ReplaceAllString(t, " ")
}

// maskWord blanks every whole-word occurrence of name in t. Names shorter
// than four characters, and a name that is the whole text, are left alone.
func maskWord(t, name string) string {
	if utf8.RuneCountInString(name) < 4 || strings.TrimSpace(t) == name {
		return t
	}
	var b strings.Builder
	for {
		i := strings.Index(t, name)
		if i < 0 {
			b.WriteString(t)
			return b.String()
		}
		j := i + len(name)
		before, _ := utf8.DecodeLastRuneInString(t[:i])
		after, _ := utf8.DecodeRuneInString(t[j:])
		if (i == 0 || !isWordRune(before)) && (j == len(t) || !isWordRune(after)) {
			b.WriteString(t[:i])
			b.WriteByte(' ')
			t = t[j:]
			continue
		}
		_, n := utf8.DecodeRuneInString(t[i:])
		b.WriteString(t[:i+n])
		t = t[i+n:]
	}
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func classifyImport(text string) (code, hint string) {
	switch {
	case containsAny(text, "disk space", "not enough free space"):
		return "import_disk_space", "there is not enough free disk space at the destination."
	case containsAny(text, "permission", "access denied", "unable to access", "not accessible", "read-only"):
		return "import_permissions", "the application cannot access the download or library path (permissions or a missing mount)."
	case containsAny(text, "no files found", "no video files", "not eligible"):
		return "import_no_files", "no importable files were found in the download folder (a download-client-to-application path mapping mismatch is a common cause)."
	case containsAny(text, "manual import required", "matched to movie by id", "matched to series by id"):
		return "import_manual_required", "the release name does not match this item; it was linked only through grab history, so it needs a manual import. Check that it is the right release first."
	case strings.Contains(text, "sample"):
		return "import_sample", "the release was identified as a sample."
	case containsAny(text, "not an upgrade", "not a quality or custom format upgrade", "not a custom format upgrade", "revision upgrade"):
		return "import_not_upgrade", "the file is not an upgrade over what is already in the library."
	case containsAny(text, "unknown series", "unknown movie", "unable to parse", "was not found in the"):
		return "import_unmatched", "the release could not be matched to this item."
	}
	return "import_blocked", "see the messages below."
}

func historyVerdicts(in Input, now time.Time, complete bool) []Verdict {
	if len(in.History) == 0 {
		return nil
	}
	latest := in.History[0]
	var lastGrab, lastImport time.Time
	for _, e := range in.History {
		t := strings.ToLower(e.Type)
		if t == "grabbed" && e.Date.After(lastGrab) {
			lastGrab = e.Date
		}
		if strings.Contains(t, "imported") && e.Date.After(lastImport) {
			lastImport = e.Date
		}
	}
	ev := historyEvidence(latest)
	switch strings.ToLower(latest.Type) {
	case "downloadfailed":
		// A failure matters less once every file is in, or long after.
		sev, summary := SevFail, "The most recent download failed ("+words.When(latest.Date, now)+")."
		switch {
		case complete:
			sev, summary = SevInfo, summary+" Every expected file is in the library anyway."
		case now.Sub(latest.Date) > oldFailure:
			sev = SevWarn
		}
		return []Verdict{{StageDownload, sev, "download_failed_history", summary, ev}}
	case "downloadignored":
		return []Verdict{{StageImport, SevWarn, "download_ignored",
			"The most recent download was ignored (" + words.When(latest.Date, now) + ").", ev}}
	}
	if strings.Contains(strings.ToLower(latest.Type), "imported") {
		return []Verdict{{StageImport, SevOK, "imported",
			"Last imported " + words.When(latest.Date, now) + ".", ev}}
	}
	if !lastGrab.IsZero() && lastGrab.After(lastImport) && !in.QueueUnknown &&
		len(in.Queue) == 0 && now.Sub(lastGrab) > staleGrab {
		return []Verdict{{StageImport, SevWarn, "grabbed_not_imported",
			fmt.Sprintf("A release was grabbed %s ago but never imported, and it is no longer in the queue.",
				words.Span(now.Sub(lastGrab))), ev}}
	}
	return nil
}

func noGrabVerdict(in Input, complete bool) (Verdict, bool) {
	if complete || (in.Item.Counted && in.Item.Total == 0) || !in.Item.Monitored || in.QueueUnknown || in.HistoryUnknown || len(in.Queue) > 0 {
		return Verdict{}, false
	}
	for _, e := range in.History {
		if strings.EqualFold(e.Type, "grabbed") {
			return Verdict{}, false
		}
	}
	if in.Flavor == arr.Radarr && in.Available != nil && !*in.Available {
		return Verdict{Stage: StageSearch, Severity: SevInfo, Code: "not_available_yet",
			Summary: "Not available yet, so Radarr does not grab it on its own."}, true
	}
	v := Verdict{Stage: StageSearch, Severity: SevWarn, Code: "no_release_grabbed",
		Summary: "No release has ever been grabbed: either nothing acceptable was found, or searching is failing."}
	for _, h := range in.Health {
		if relevantHealth(h) {
			v.Evidence = append(v.Evidence, words.Check(h.Source)+": "+h.Message)
			if strings.EqualFold(h.Type, "error") {
				v.Severity = SevFail
			}
		}
	}
	return v, true
}

// healthVerdicts are the app's health checks that bear on a title: the
// check in words, never its source ("RemotePathMappingCheck"), with the
// app's own message as evidence.
func healthVerdicts(flavor arr.Flavor, issues []arr.HealthIssue) []Verdict {
	app := words.App(string(flavor))
	if app == "" {
		app = "The app"
	}
	var vs []Verdict
	for _, h := range issues {
		if !relevantHealth(h) {
			continue
		}
		sev, said := SevInfo, " has a note on "
		switch strings.ToLower(h.Type) {
		case "error":
			sev, said = SevFail, " reports a problem with "
		case "warning":
			sev, said = SevWarn, " reports a problem with "
		}
		v := Verdict{Stage: StageService, Severity: sev, Code: "service_health",
			Summary: app + said + inSentence(words.Check(h.Source)) + "."}
		if h.Message != "" {
			v.Evidence = []string{h.Message}
		}
		vs = append(vs, v)
	}
	return vs
}

// inSentence writes words for the middle of a sentence: "Remote path
// mapping" becomes "remote path mapping"; acronyms and app names keep
// their capitals.
func inSentence(s string) string {
	first, _, _ := strings.Cut(s, " ")
	low := strings.ToLower(first)
	if first == "" || words.App(low) != low || strings.ToUpper(first) == first {
		return s
	}
	return low + s[len(first):]
}

func relevantHealth(h arr.HealthIssue) bool {
	s := strings.ToLower(h.Source)
	return containsAny(s, "indexer", "downloadclient", "rootfolder", "diskspace", "remotepath", "import")
}

func clientName(q arr.QueueEntry) string {
	if q.Client != "" {
		return q.Client
	}
	return "the download client"
}

func progress(q arr.QueueEntry) string {
	if q.Size <= 0 {
		return "size unknown"
	}
	pct := (q.Size - q.SizeLeft) / q.Size * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("%.0f%% done", pct)
}

// queueEvidence is what a queue entry shows: its release name when it is
// one (a client shows a hash until it knows the name), where it comes
// from, the app's reasons and the client's own text. The raw states
// ("queued", "ok/downloading") are in the verdict's words instead, and
// empty fields are left out.
func queueEvidence(q arr.QueueEntry) []string {
	var ev []string
	if q.Title != "" && !words.Hash(q.Title) {
		ev = append(ev, "Release: "+q.Title)
	}
	if f := from(q.Client, q.Indexer); f != "" {
		ev = append(ev, f)
	}
	for _, sm := range q.StatusMessages {
		for _, m := range sm.Messages {
			if sm.File != "" {
				ev = append(ev, "Reason ("+sm.File+"): "+m)
			} else {
				ev = append(ev, "Reason: "+m)
			}
		}
	}
	if q.ErrorMessage != "" {
		ev = append(ev, "The download client says: "+q.ErrorMessage)
	}
	return ev
}

// from is "Client: Deluge · Indexer: Invented (Prowlarr)", leaving out
// what is not known; "" when neither is.
func from(client, indexer string) string {
	var parts []string
	if client != "" {
		parts = append(parts, "Client: "+client)
	}
	if indexer != "" {
		parts = append(parts, "Indexer: "+indexer)
	}
	return strings.Join(parts, " · ")
}

// QueueVerdict diagnoses one queue entry on its own, for queue-wide views.
// The entry's HasFile decides whether it is named an upgrade.
func QueueVerdict(q arr.QueueEntry) Verdict {
	return queueVerdict(q, q.HasFile != nil && *q.HasFile)
}

// QueueImportReason returns the first app message matching the verdict and
// its fixed explanation. The message needs display sanitization.
func QueueImportReason(q arr.QueueEntry, code string) (message, explanation string) {
	for _, sm := range q.StatusMessages {
		for _, message := range sm.Messages {
			if reason, hint := classifyImport(reasonText(message, q.Title, sm.File)); reason == code {
				return message, hint
			}
		}
	}
	if reason, hint := classifyImport(reasonText(q.ErrorMessage, q.Title)); reason == code {
		return q.ErrorMessage, hint
	}
	return "", ""
}

// DisplayTitle is the item's title followed by its year, unless the title
// already ends with that year (some titles include it, e.g. "Show (2026)").
func DisplayTitle(it arr.Item) string {
	if it.Year <= 0 {
		return it.Title
	}
	y := fmt.Sprintf("(%d)", it.Year)
	if strings.HasSuffix(strings.TrimSpace(it.Title), y) {
		return it.Title
	}
	return it.Title + " " + y
}

// historyEvidence backs a verdict about the newest history event, whose
// summary already says what happened and when: the release when it is a
// name, and where it came from.
func historyEvidence(e arr.HistoryEvent) []string {
	var ev []string
	if e.SourceTitle != "" && !words.Hash(e.SourceTitle) {
		ev = append(ev, "Release: "+e.SourceTitle)
	}
	if f := from(e.Client, e.Indexer); f != "" {
		ev = append(ev, f)
	}
	return ev
}

// EventWords is a history event's type, as the apps send it
// ("downloadFolderImported"), in words ("Imported"), for lists of events
// such as Trace's recent history.
func EventWords(t string) string {
	switch strings.ToLower(t) {
	case "grabbed":
		return "Grabbed"
	case "downloadfailed":
		return "Download failed"
	case "downloadignored":
		return "Ignored"
	case "downloadfolderimported", "episodefileimported", "moviefileimported", "seriesfolderimported", "moviefolderimported":
		return "Imported"
	case "episodefiledeleted", "moviefiledeleted":
		return "File deleted"
	case "episodefilerenamed", "moviefilerenamed":
		return "File renamed"
	}
	return words.Camel(t)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// Clean replaces control and invisible formatting characters in text that
// came from another service, so a hostile or garbled title cannot inject
// terminal escape sequences, reorder what is shown (bidi overrides and
// isolates) or break a line (U+2028, U+2029). The joiners U+200C and U+200D
// stay: normal Persian, Indic and emoji text uses them.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return '?'
		case r == 0x2028 || r == 0x2029:
			return '?'
		case r == 0x200c || r == 0x200d:
			return r
		case unicode.Is(unicode.Cf, r):
			return '?'
		}
		return r
	}, s)
}
