package supportreport

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The support bundle: a small JSON file an admin can attach to an issue.
// It is built only from the fields below, each a fixed word, a number, a
// boolean, or a version string that survives a strict character check.
// Hosts, addresses, URLs, ports, keys, passwords, tokens, user names, file
// paths, titles, release, indexer and tracker names, request user names
// and snooze reasons have no field to go in: callers hand over kinds,
// counts and booleans, and anything else is dropped here.

// BundleFormat is the bundle's own format number.
const BundleFormat = 1

// MaxBundleBytes bounds a rendered bundle. A bundle that would be larger
// is refused rather than cut, so a reader never gets half a file.
const MaxBundleBytes = 16 << 10

// The bundle's kinds beyond the connection preview's four. They start at
// kindLimit, so the preview's Render still refuses them.
const (
	Prowlarr Kind = iota + kindLimit
	SABnzbd
	Transmission
	Deluge
	Seerr
	Plex
	Jellyfin
	Emby
	Bazarr
	Lidarr
	FlareSolverr
	Autobrr
	Tautulli
	Unpackerr
	Maintainerr
	Cleanuparr
	Gluetun
	Jackett
	Tdarr
	bundleKindLimit
)

// kindWords is every kind's word, in bundle order.
var kindWords = [bundleKindLimit]string{
	Sonarr: "sonarr", Radarr: "radarr", QBittorrent: "qbittorrent", NZBGet: "nzbget",
	Prowlarr: "prowlarr", SABnzbd: "sabnzbd", Transmission: "transmission", Deluge: "deluge",
	Seerr: "seerr", Plex: "plex", Jellyfin: "jellyfin", Emby: "emby", Bazarr: "bazarr",
	Lidarr: "lidarr", FlareSolverr: "flaresolverr", Autobrr: "autobrr", Tautulli: "tautulli",
	Unpackerr: "unpackerr", Maintainerr: "maintainerr", Cleanuparr: "cleanuparr",
	Gluetun: "gluetun", Jackett: "jackett", Tdarr: "tdarr",
}

// KindOf is the kind whose word is exactly w; ok is false for any other
// text, so a configured name never becomes a kind.
func KindOf(w string) (Kind, bool) {
	for k := Sonarr; k < bundleKindLimit; k++ {
		if kindWords[k] == w {
			return k, true
		}
	}
	return 0, false
}

// App is one configured app kind as the latest look saw it. Version is
// the version the app reported, cut to its release numbers by
// cleanVersion; one that does not parse is reported as unknown.
type App struct {
	Kind    Kind
	Check   ConnectionCheck
	Version string
}

// Statuses counts findings by status word: ok, info, warn, fail and
// unknown. Any other word counts as unknown.
type Statuses struct {
	OK      int `json:"ok"`
	Info    int `json:"info"`
	Warn    int `json:"warn"`
	Fail    int `json:"fail"`
	Unknown int `json:"unknown"`
}

// Add counts one finding of status word w.
func (s *Statuses) Add(w string) {
	switch w {
	case "ok":
		s.OK++
	case "info":
		s.Info++
	case "warn":
		s.Warn++
	case "fail":
		s.Fail++
	default:
		s.Unknown++
	}
}

// Findings counts each area's findings by status.
type Findings struct {
	Links     Statuses `json:"links"`
	Stuck     Statuses `json:"stuck"`
	Downloads Statuses `json:"downloads"`
	Setup     Statuses `json:"setup"`
	Library   Statuses `json:"library"`
	Requests  Statuses `json:"requests"`
	Indexers  Statuses `json:"indexers"`
	Apps      Statuses `json:"apps"`
}

// Runtime is the Go runtime's gauges, as on /metrics.
type Runtime struct {
	HeapInuseBytes   uint64 `json:"heap_inuse_bytes"`
	MemoryLimitBytes int64  `json:"memory_limit_bytes"`
	Goroutines       uint64 `json:"goroutines"`
}

// Scan is the latest look's timing.
type Scan struct {
	Done       bool  `json:"done"`
	Fresh      bool  `json:"fresh"`
	DurationMs int64 `json:"duration_ms"`
	AgeSeconds int64 `json:"age_seconds"`
}

// BundleInput is everything a bundle may say. Strings other than the
// version fields are never copied: kinds and codes are looked up in fixed
// lists, and settings are only looked up by name.
type BundleInput struct {
	Version, Commit, GoVersion, OS, Arch string
	Container                            bool
	// Demo says the bundle is from `queue-goblin demo`: invented data,
	// not an install.
	Demo       bool
	Uptime     time.Duration
	DataFormat int
	Apps       []App
	// AppsWithheld says the caller left out every app and finding (a
	// look too large to project), so a reader can tell it from nothing
	// set up.
	AppsWithheld bool
	Findings     Findings
	// ErrorCodes counts the latest look's warn and fail links by their
	// error code; codes outside ErrorCodeWords are dropped.
	ErrorCodes map[string]int
	// Changes24h counts the journal's events of the last 24 hours by
	// status.
	Changes24h Statuses
	Scan       Scan
	Runtime    Runtime
	// SettingSet reports whether a setting is set; it is asked only for
	// SettingNames.
	SettingSet func(name string) bool
}

// ErrorCodeWords are the error codes a bundle may name: the link
// classifier's kinds (internal/links/classify.go).
var ErrorCodeWords = []string{
	"bad_key", "bad_response", "cdn_origin_down", "conflict", "dns", "duplicate_indexer",
	"forbidden", "not_found", "other", "rate_limited", "refused", "server_error",
	"timeout", "tls", "unreachable",
}

// SettingNames are the settings a bundle says are set or not: Queue
// Goblin's own server settings (the file forms of the read token, master
// key and TLS files among them), each app's URL setting, and GOMEMLIMIT.
// Never their values. App credentials (and their _FILE forms) are left
// out: an app's _URL and its connection check already say it is set up.
var SettingNames = func() []string {
	own := []string{
		"LISTEN", "DATA_DIR", "TLS_CERT_FILE", "TLS_KEY_FILE", "TRUSTED_PROXIES", "ALLOW_HTTP",
		"UI_LOCKDOWN", "READ_TOKEN", "READ_TOKEN_FILE", "READ_TOKEN_SCOPE", "MASTER_KEY_FILE",
		"LOG_LEVEL", "REFRESH", "METRICS_LABELS", "ACTIONS", "ACTIONS_SEARCH_BUDGET", "ACTIONS_PRERELEASE",
		"JOURNAL_CONFIRM", "DIGEST", "UPCOMING_DAYS", "NOTIFY_KIND", "NOTIFY_MIN", "NOTIFY_CHANGES",
		"NOTIFY_BRIEF", "NOTIFY_MAX_PER_HOUR", "PUBLIC_URL", "ALLOWED_HOSTS", "IMAGE_DEFAULTS",
	}
	apps := []string{
		"SONARR", "RADARR", "PROWLARR", "SABNZBD", "NZBGET", "QBITTORRENT", "TRANSMISSION",
		"DELUGE", "SEERR", "PLEX", "JELLYFIN", "EMBY", "BAZARR", "LIDARR", "JACKETT",
		"FLARESOLVERR", "GLUETUN", "AUTOBRR", "TAUTULLI", "UNPACKERR", "TDARR", "MAINTAINERR",
		"CLEANUPARR", "PROXMOX", "DOCKER", "NOTIFY",
	}
	var out []string
	for _, n := range own {
		out = append(out, "QUEUE_GOBLIN_"+n)
	}
	for _, a := range apps {
		out = append(out, "QUEUE_GOBLIN_"+a+"_URL")
	}
	out = append(out, "GOMEMLIMIT")
	slices.Sort(out)
	return out
}()

// settingKnown is SettingNames as a set.
var settingKnown = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range SettingNames {
		m[n] = true
	}
	return m
}()

// EnvSet reports, for each of SettingNames, whether environ (NAME=value
// pairs, as os.Environ gives) sets it to something non-empty. Names from
// before the rename are the caller's to map first. Only names are kept;
// no value leaves this function.
func EnvSet(environ []string) func(name string) bool {
	set := map[string]bool{}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || value == "" {
			continue
		}
		if settingKnown[name] {
			set[name] = true
		}
	}
	return func(name string) bool { return set[name] }
}

type bundleApp struct {
	Kind            string `json:"kind"`
	Version         string `json:"version"`
	ConnectionCheck string `json:"connection_check"`
}

type bundleBuild struct {
	Version    string `json:"version"`
	Commit     string `json:"commit"`
	GoVersion  string `json:"go_version"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Container  bool   `json:"container"`
	DataFormat int    `json:"data_format"`
}

type bundle struct {
	Bundle        int             `json:"bundle"`
	Demo          bool            `json:"demo"`
	QueueGoblin   bundleBuild     `json:"queue_goblin"`
	UptimeSeconds int64           `json:"uptime_seconds"`
	Apps          []bundleApp     `json:"apps"`
	AppsRepeated  int             `json:"apps_repeated_kinds"`
	AppsWithheld  bool            `json:"apps_withheld"`
	Findings      Findings        `json:"findings"`
	ErrorCodes    map[string]int  `json:"recent_error_codes"`
	Changes24h    Statuses        `json:"changes_24h"`
	Scan          Scan            `json:"scan"`
	Runtime       Runtime         `json:"runtime"`
	Settings      map[string]bool `json:"settings_set"`
}

var errBundle = errors.New("support bundle unavailable")

// RenderBundle returns the bundle as indented JSON. At most one app per
// kind is reported: a kind given twice reports unknown for both its
// version and its check, and counts in apps_repeated_kinds. It refuses an unknown kind or check, and a bundle
// over MaxBundleBytes.
func RenderBundle(in BundleInput) ([]byte, error) {
	if len(in.Apps) > 4*int(bundleKindLimit) {
		return nil, errBundle
	}
	var seen [bundleKindLimit]int
	var apps [bundleKindLimit]App
	for _, a := range in.Apps {
		if a.Kind < Sonarr || a.Kind >= bundleKindLimit || a.Check >= connectionCheckLimit {
			return nil, errBundle
		}
		seen[a.Kind]++
		apps[a.Kind] = a
	}
	checks := [connectionCheckLimit]string{Unknown: "unknown", Passed: "passed", Failed: "failed"}
	b := bundle{
		Bundle: BundleFormat,
		Demo:   in.Demo,
		QueueGoblin: bundleBuild{
			Version: cleanWord(in.Version, 64), Commit: cleanCommit(in.Commit),
			GoVersion: cleanWord(in.GoVersion, 32), OS: cleanWord(in.OS, 16), Arch: cleanWord(in.Arch, 16),
			Container: in.Container, DataFormat: max(in.DataFormat, 0),
		},
		UptimeSeconds: max(int64(in.Uptime/time.Second), 0),
		Apps:          []bundleApp{},
		AppsWithheld:  in.AppsWithheld,
		Findings:      in.Findings,
		ErrorCodes:    map[string]int{},
		Changes24h:    in.Changes24h,
		Scan:          in.Scan,
		Runtime:       in.Runtime,
		Settings:      map[string]bool{},
	}
	b.Scan.DurationMs, b.Scan.AgeSeconds = max(b.Scan.DurationMs, 0), max(b.Scan.AgeSeconds, 0)
	for k := Sonarr; k < bundleKindLimit; k++ {
		switch seen[k] {
		case 0:
			continue
		case 1:
			b.Apps = append(b.Apps, bundleApp{Kind: kindWords[k], Version: cleanVersion(apps[k].Version), ConnectionCheck: checks[apps[k].Check]})
		default:
			b.AppsRepeated++
			b.Apps = append(b.Apps, bundleApp{Kind: kindWords[k], Version: "unknown", ConnectionCheck: "unknown"})
		}
	}
	for _, code := range ErrorCodeWords {
		b.ErrorCodes[code] = max(in.ErrorCodes[code], 0)
	}
	for _, name := range SettingNames {
		b.Settings[name] = in.SettingSet != nil && in.SettingSet(name)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(true)
	enc.SetIndent("", "  ")
	if err := enc.Encode(b); err != nil {
		return nil, errBundle
	}
	if buf.Len() > MaxBundleBytes {
		return nil, errBundle
	}
	return buf.Bytes(), nil
}

// BundleKeys is every key path a bundle has: "a.b" for nested objects,
// "a[].b" for an array's objects. Tests hold it to the rendered output.
func BundleKeys() []string {
	keys := []string{"bundle", "demo", "uptime_seconds", "apps", "apps_repeated_kinds", "apps_withheld", "apps[].kind", "apps[].version", "apps[].connection_check",
		"findings", "recent_error_codes", "changes_24h", "scan", "runtime", "settings_set", "queue_goblin",
		"scan.done", "scan.fresh", "scan.duration_ms", "scan.age_seconds",
		"runtime.heap_inuse_bytes", "runtime.memory_limit_bytes", "runtime.goroutines"}
	for _, f := range []string{"version", "commit", "go_version", "os", "arch", "container", "data_format"} {
		keys = append(keys, "queue_goblin."+f)
	}
	statuses := []string{"ok", "info", "warn", "fail", "unknown"}
	for _, area := range []string{"links", "stuck", "downloads", "setup", "library", "requests", "indexers", "apps"} {
		keys = append(keys, "findings."+area)
		for _, s := range statuses {
			keys = append(keys, "findings."+area+"."+s)
		}
	}
	for _, s := range statuses {
		keys = append(keys, "changes_24h."+s)
	}
	for _, c := range ErrorCodeWords {
		keys = append(keys, "recent_error_codes."+c)
	}
	for _, n := range SettingNames {
		keys = append(keys, "settings_set."+n)
	}
	slices.Sort(keys)
	return keys
}

// cleanVersion reports a version as at most major.minor.patch: an
// optional leading v, then 1 to 6 dot-separated numbers of 1 to 6 digits
// with no leading zero, then nothing or a build suffix that starts with
// one of "-+ (~_" (dropped, as is every number after the third). When
// the first four numbers read as an IPv4 address (Emby's 4.8.10.0 alike)
// only two are kept, so no whole address passes. Anything else, and any
// input over 128 bytes, is "unknown". A bundle says which release an app
// runs, never its build hash.
func cleanVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	if len(v) > 128 {
		return "unknown"
	}
	end := strings.IndexFunc(v, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	core := v
	if end >= 0 {
		core = v[:end]
		if !strings.ContainsRune("-+ (~_", rune(v[end])) {
			return "unknown"
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) > 6 {
		return "unknown"
	}
	byteSized := len(parts) >= 4
	for i, p := range parts {
		if p == "" || len(p) > 6 || (p[0] == '0' && len(p) > 1) {
			return "unknown"
		}
		if n, err := strconv.Atoi(p); i < 4 && (err != nil || n > 255) {
			byteSized = false
		}
	}
	switch {
	case byteSized:
		parts = parts[:2]
	case len(parts) > 3:
		parts = parts[:3]
	}
	return strings.Join(parts, ".")
}

// cleanWord keeps a build word (letters, digits, dot, dash, plus,
// underscore) of at most n bytes; anything else is "unknown".
func cleanWord(w string, n int) string {
	if w == "" || len(w) > n {
		return "unknown"
	}
	for _, r := range w {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune(".-+_", r):
		default:
			return "unknown"
		}
	}
	return w
}

// cleanCommit keeps a lowercase hex commit id of 7 to 64 characters;
// anything else is "unknown".
func cleanCommit(c string) string {
	if len(c) < 7 || len(c) > 64 {
		return "unknown"
	}
	for _, r := range c {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "unknown"
		}
	}
	return c
}

// errorCodeKnown is ErrorCodeWords as a set.
var errorCodeKnown = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range ErrorCodeWords {
		m[c] = true
	}
	return m
}()

// ErrorCode reports whether c is one of ErrorCodeWords.
func ErrorCode(c string) bool { return errorCodeKnown[c] }
