package homelab

import "regexp"

// The rev-1 vocabularies (vocab/ of the vector set). Maps keyed by writer
// strings are Go maps, so "constructor" or "__proto__" read as unknown.

// Status is a status or severity: ok < info < unknown < warn < fail.
type Status uint8

// The statuses, best first; the value is the metric value.
const (
	StatusOK Status = iota
	StatusInfo
	StatusUnknown
	StatusWarn
	StatusFail
)

var statusNames = [...]string{"ok", "info", "unknown", "warn", "fail"}

// String gives the vocabulary name.
func (s Status) String() string {
	if int(s) < len(statusNames) {
		return statusNames[s]
	}
	return "unknown"
}

// ReadStatus reads a status; any other value reads unknown (known false).
func ReadStatus(s string) (Status, bool) {
	for i, n := range statusNames {
		if n == s {
			return Status(i), true
		}
	}
	return StatusUnknown, false
}

// StatusFromMetric gives the status of a metric value 0 to 4.
func StatusFromMetric(m uint64) (Status, bool) {
	if m > uint64(StatusFail) {
		return StatusUnknown, false
	}
	return Status(m), true
}

// Worst gives the worse of two statuses.
func Worst(a, b Status) Status {
	if a > b {
		return a
	}
	return b
}

// Effective gives a status as read: a stale status is at least unknown.
func Effective(s Status, stale bool) Status {
	if stale && s < StatusUnknown {
		return StatusUnknown
	}
	return s
}

// KindDenied reports the kinds denied for ever (title, download).
func KindDenied(k string) bool { return k == "title" || k == "download" }

// The rev-1 kinds with their attribute keys.
var kindAttrs = map[string][]string{
	"host":      {"form", "os", "run"},
	"container": {"image", "run"},
	"service":   {"app", "instance", "port", "proto"},
	"share":     {"proto"},
	"storage":   {"fill_pct", "form", "health"},
	"network":   {"cidr", "form", "vlan"},
	"device":    {"form"},
	"route":     {"port", "scheme"},
}

// KnownKind reports a rev-1 kind.
func KnownKind(k string) bool { _, ok := kindAttrs[k]; return ok }

// The rev-1 relations and their default needs ("" carries no need).
var relNeed = map[string]string{
	"runs-on":       "hard",
	"stored-on":     "hard",
	"depends-on":    "soft",
	"served-by":     "hard",
	"proxies-to":    "hard",
	"connected-via": "",
	"member-of":     "",
}

// KnownRel reports a rev-1 relation.
func KnownRel(r string) bool { _, ok := relNeed[r]; return ok }

var confidenceRank = map[string]int{"inferred": 0, "declared": 1, "observed": 2}

// KnownConfidence reports a rev-1 confidence.
func KnownConfidence(c string) bool { _, ok := confidenceRank[c]; return ok }

var needs = map[string]bool{"hard": true, "soft": true}

var eventTypes = map[string]bool{"problem": true, "change": true, "source": true, "security": true}
var eventStates = map[string]bool{"open": true, "resolved": true, "once": true}

// The code families.
var codeFamilies = map[string]bool{
	"connectivity": true, "auth": true, "storage": true, "capacity": true, "stuck": true, "stale": true,
	"config": true, "inventory": true, "link": true, "conflict": true, "decision": true, "source": true,
}

// The event count keys a reader displays.
var countKeys = map[string]bool{"items": true, "retries": true}

// The apps (vocab/apps.json); "other" is a value too.
var apps = map[string]bool{
	"atlas": true, "autobrr": true, "autoscan": true, "bazarr": true, "cleanuparr": true, "deluge": true,
	"emby": true, "flaresolverr": true, "gluetun": true, "jackett": true, "jellyfin": true,
	"jellyseerr": true, "lidarr": true, "maintainerr": true, "nzbget": true, "orbit": true,
	"overseerr": true, "plex": true, "prowlarr": true, "qbittorrent": true, "radarr": true,
	"readarr": true, "sabnzbd": true, "seerr": true, "sonarr": true, "tautulli": true, "tdarr": true,
	"transmission": true, "unpackerr": true, "other": true,
	// This tool's own rev-1 name, which the vocabulary lists.
	WireName: true,
}

// ReadApp reads an app value: a listed app, else "other" (known false).
func ReadApp(a string) (string, bool) {
	if apps[a] {
		return a, true
	}
	return "other", false
}

var dirs = map[string]bool{"needs": true, "needed-by": true}
var modes = map[string]bool{"stop": true, "cutoff": true}
var runs = map[string]bool{"running": true, "stopped": true, "paused": true, "unknown": true}
var hostForms = map[string]bool{"physical": true, "vm": true, "lxc": true, "other": true}
var storageForms = map[string]bool{"pool": true, "dataset": true, "pve-storage": true, "disk": true, "volume": true, "other": true}
var effects = map[string]bool{"stop": true, "cutoff": true, "degrade": true, "unknown": true}
var firms = map[string]bool{"stop": true, "cutoff": true, "degrade": true}

// Grammars, matched against the whole string.
var (
	reName     = regexp.MustCompile(`\A[a-z0-9-]{1,32}\z`)
	reContract = regexp.MustCompile(`\Ahomelab/[1-9][0-9]*\z`)
	reToken    = regexp.MustCompile(`\A[A-Za-z0-9_-]{1,64}\z`)
	reScope    = regexp.MustCompile(`\A[a-z0-9.-]{1,64}\z`)
	reCode     = regexp.MustCompile(`\A[a-z0-9-]{1,24}(\.[a-z0-9-]{1,24}){1,2}\z`)
	reCountKey = regexp.MustCompile(`\A[a-z][a-z0-9_]{0,31}\z`)
	reAttrKey  = regexp.MustCompile(`\A[a-z][a-z0-9_]{0,31}\z`)
)

// CodeFamily gives a code's family when the code is in the grammar and its
// family is known, else "unknown".
func CodeFamily(code string) string {
	if !reCode.MatchString(code) {
		return "unknown"
	}
	for i := 0; i < len(code); i++ {
		if code[i] == '.' {
			if codeFamilies[code[:i]] {
				return code[:i]
			}
			break
		}
	}
	return "unknown"
}

// Limits are a reader's caps; DefaultLimits gives the documented values.
type Limits struct {
	MaxBytes     int // summed over one attempt; 0 means the view's default
	MaxPageBytes int
	MaxEntities  int
	MaxEdges     int
	MaxItems     int
	MaxEvents    int
}

// The caps.
const (
	MaxPageBytes = 1048538
	MaxClaims    = 16
	MaxAttrs     = 32
	MaxEvidence  = 16
	MaxCounts    = 8
	MaxStorage   = 16
	MaxValueRune = 128
	MaxValueByte = 512
	GoneMaxBytes = 1024
	DescMaxBytes = 4096
)

// ViewBytes gives a view's summed byte cap.
func ViewBytes(view string) int {
	switch view {
	case "graph":
		return 4194304
	case "card":
		return 65536
	}
	return 262144
}

// DefaultLimits gives the documented caps for a view.
func DefaultLimits(view string) Limits {
	return Limits{MaxBytes: ViewBytes(view), MaxPageBytes: MaxPageBytes, MaxEntities: 10000, MaxEdges: 50000, MaxItems: 2000, MaxEvents: 500}
}

// NeverReturns lists, per view this tool serves or reads, what its bundle
// never returns (vocab/views.json).
var NeverReturns = map[string][]string{
	"graph":     {"title-kind", "download-kind", "keys"},
	"events":    {"titles", "release-names", "paths", "indexers", "free-text"},
	"placement": {"names", "addresses", "macs", "vlans", "ancestors-beyond-host-and-pool", "full-graph"},
}
