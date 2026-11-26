package vault

import (
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Apps are the setting prefixes the UI can set, one per app. PUBLIC_URL
// belongs to NOTIFY. Changing this slice changes nothing: Allowed, AppOf,
// Overlay and FromEnv use their own copy.
var Apps = []string{
	"SONARR", "RADARR", "PROWLARR", "SABNZBD", "NZBGET", "QBITTORRENT",
	"TRANSMISSION", "DELUGE", "SEERR", "PLEX", "JELLYFIN", "EMBY", "BAZARR",
	"LIDARR", "JACKETT", "FLARESOLVERR", "GLUETUN", "AUTOBRR", "TAUTULLI",
	"UNPACKERR", "TDARR", "MAINTAINERR", "CLEANUPARR", "PROXMOX", "DOCKER",
	"NOTIFY",
}

// apps is the private copy the functions below use.
var apps = slices.Clone(Apps)

// publicURL is the one setting outside the QUEUE_GOBLIN_<APP>_ pattern that
// belongs to an app (NOTIFY: the link in each alert).
const publicURL = "QUEUE_GOBLIN_PUBLIC_URL"

// maxValue is the longest value the UI may set, in bytes.
const maxValue = 4 << 10

// allowed holds every name the web UI may set.
var allowed = func() map[string]bool {
	m := map[string]bool{}
	for _, app := range apps {
		for _, s := range []string{"URL", "API_KEY", "USER", "PASSWORD", "TOKEN"} {
			m["QUEUE_GOBLIN_"+app+"_"+s] = true
		}
	}
	for _, name := range []string{
		"QUEUE_GOBLIN_GLUETUN_CLIENT", "QUEUE_GOBLIN_PROXMOX_TOKEN_ID",
		"QUEUE_GOBLIN_PROXMOX_FINGERPRINT", "QUEUE_GOBLIN_PROXMOX_GUESTS",
		"QUEUE_GOBLIN_DOCKER_PROJECT", "QUEUE_GOBLIN_DOCKER_CONTAINERS",
		"QUEUE_GOBLIN_NOTIFY_URL", "QUEUE_GOBLIN_NOTIFY_KIND", "QUEUE_GOBLIN_NOTIFY_TOKEN",
		"QUEUE_GOBLIN_NOTIFY_MIN", publicURL,
	} {
		m[name] = true
	}
	return m
}()

// envOnly are settings Allowed refuses by name, whatever the lists above
// say, so no later change to them can make one settable from the web UI.
// QUEUE_GOBLIN_METRICS_LABELS decides whether /metrics shows paths and indexer
// names. QUEUE_GOBLIN_ACTIONS, QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET and
// QUEUE_GOBLIN_ACTIONS_PRERELEASE decide whether Queue Goblin may change Sonarr,
// Radarr and Seerr at all, how many searches an hour it may start, and
// whether a lab-tested prerelease build gets buttons. Like every security setting they stay in the
// environment.
var envOnly = map[string]bool{
	"QUEUE_GOBLIN_METRICS_LABELS":        true,
	"QUEUE_GOBLIN_ACTIONS":               true,
	"QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET": true,
	"QUEUE_GOBLIN_ACTIONS_PRERELEASE":    true,
}

// Allowed reports whether the web UI may set a setting. Only app connection
// settings: for each app prefix in Apps, QUEUE_GOBLIN_<APP>_URL, _API_KEY, _USER,
// _PASSWORD and _TOKEN; plus QUEUE_GOBLIN_GLUETUN_CLIENT, QUEUE_GOBLIN_PROXMOX_TOKEN_ID,
// QUEUE_GOBLIN_PROXMOX_FINGERPRINT, QUEUE_GOBLIN_PROXMOX_GUESTS, QUEUE_GOBLIN_DOCKER_PROJECT,
// QUEUE_GOBLIN_DOCKER_CONTAINERS, QUEUE_GOBLIN_NOTIFY_URL, QUEUE_GOBLIN_NOTIFY_KIND,
// QUEUE_GOBLIN_NOTIFY_TOKEN, QUEUE_GOBLIN_NOTIFY_MIN and QUEUE_GOBLIN_PUBLIC_URL.
//
// Never any *_FILE name (that would let the UI make Queue Goblin read a file of
// its choosing), nor QUEUE_GOBLIN_LISTEN, _TLS_*, _TRUSTED_PROXIES, _ALLOW_HTTP,
// _UI_LOCKDOWN, _DATA_DIR, _READ_TOKEN, _READ_TOKEN_SCOPE (what the read
// token opens), _MASTER_KEY_FILE, _LOG_LEVEL, _REFRESH, _METRICS_LABELS,
// _ACTIONS, _ACTIONS_SEARCH_BUDGET, _ACTIONS_PRERELEASE or anything else: those decide Queue Goblin's
// own security and stay in the environment.
func Allowed(name string) bool {
	return allowed[name] && !envOnly[name] && !strings.HasSuffix(name, "_FILE")
}

// IsSecret reports whether a setting holds a secret: names ending in
// _API_KEY, _PASSWORD or _TOKEN, and exactly QUEUE_GOBLIN_PROXMOX_TOKEN,
// QUEUE_GOBLIN_NOTIFY_TOKEN and QUEUE_GOBLIN_PLEX_TOKEN. Every setting is encrypted on
// disk either way; this is for the UI, which never shows a secret back.
func IsSecret(name string) bool {
	switch name {
	case "QUEUE_GOBLIN_PROXMOX_TOKEN", "QUEUE_GOBLIN_NOTIFY_TOKEN", "QUEUE_GOBLIN_PLEX_TOKEN":
		return true
	}
	return strings.HasSuffix(name, "_API_KEY") || strings.HasSuffix(name, "_PASSWORD") ||
		strings.HasSuffix(name, "_TOKEN")
}

// AppOf returns the app a setting belongs to by its prefix:
// "QUEUE_GOBLIN_SONARR_URL" gives "SONARR" and "QUEUE_GOBLIN_PUBLIC_URL" (or
// QUEUE_GOBLIN_PUBLIC_URL_FILE) gives "NOTIFY". It gives "" for a name of no app,
// such as QUEUE_GOBLIN_LISTEN.
func AppOf(name string) string {
	if name == publicURL || strings.HasPrefix(name, publicURL+"_") {
		return "NOTIFY"
	}
	rest, ok := strings.CutPrefix(name, "QUEUE_GOBLIN_")
	if !ok {
		return ""
	}
	for _, app := range apps {
		if strings.HasPrefix(rest, app+"_") {
			return app
		}
	}
	return ""
}

// envSuffixes are the setting suffixes Queue Goblin reads for an app, each also
// probed with _FILE. Overlay can only ask getenv about names it knows, so
// this list must cover every QUEUE_GOBLIN_<APP>_ name Queue Goblin reads.
var envSuffixes = []string{
	"URL", "API_KEY", "USER", "PASSWORD", "TOKEN", "TOKEN_ID", "CLIENT",
	"FINGERPRINT", "GUESTS", "PROJECT", "CONTAINERS", "CA", "KIND", "MIN",
	"BRIEF", "CHANGES", "MAX_PER_HOUR",
}

// envSetsApp reports whether getenv has a non-empty value for any known
// setting of app, or for name itself.
func envSetsApp(getenv func(string) string, app, name string) bool {
	if name != "" && getenv(name) != "" {
		return true
	}
	if app == "NOTIFY" && (getenv(publicURL) != "" || getenv(publicURL+"_FILE") != "") {
		return true
	}
	for _, s := range envSuffixes {
		n := "QUEUE_GOBLIN_" + app + "_" + s
		if getenv(n) != "" || getenv(n+"_FILE") != "" {
			return true
		}
	}
	return false
}

// Overlay returns a getenv that answers from the environment first and
// from values second, one app at a time: when the environment sets any
// QUEUE_GOBLIN_<APP>_ variable (for example QUEUE_GOBLIN_SONARR_URL or
// QUEUE_GOBLIN_SONARR_API_KEY_FILE; for NOTIFY also QUEUE_GOBLIN_PUBLIC_URL), every
// setting of that app comes from the environment and none from values;
// otherwise from values. So a URL from the UI is never paired with a key
// from the environment, or the other way round. Names that belong to no
// app always come from the environment.
//
// A variable set to "" counts as unset. values only ever answers for names
// Allowed accepts, so a *_FILE or security setting in values is ignored.
// values is copied: later changes to the map do not show. Overlay asks
// getenv about the names Queue Goblin reads (see envSuffixes), so a variable it
// does not know does not count here; FromEnv also scans the environment.
func Overlay(getenv func(string) string, values map[string]string) func(string) string {
	vals := maps.Clone(values)
	return func(name string) string {
		app := AppOf(name)
		if app == "" || !Allowed(name) || envSetsApp(getenv, app, name) {
			return getenv(name)
		}
		return vals[name]
	}
}

// FromEnv reports which apps the environment sets (by prefix), so the UI
// can show them as read-only. environ holds variable names, or
// os.Environ()-style NAME=value pairs (only the name is used), to discover
// which QUEUE_GOBLIN_<APP>_ names exist; the known names are also asked of
// getenv. A name counts only when getenv gives it a non-empty
// value, as in Overlay. Only apps that are set appear in the map.
func FromEnv(getenv func(string) string, environ []string) map[string]bool {
	out := map[string]bool{}
	for _, app := range apps {
		if envSetsApp(getenv, app, "") {
			out[app] = true
		}
	}
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if app := AppOf(name); app != "" && getenv(name) != "" {
			out[app] = true
		}
	}
	return out
}

// checkName refuses a name the UI may not set.
func checkName(name string) error {
	if !Allowed(name) {
		return invalid(safeName(name) + " cannot be set from the web UI")
	}
	return nil
}

// checkValue refuses a value that is not plain one-line text of at most
// 4 KiB, or (for a name ending in _URL) not an http, https, unix or tcp URL.
// Its errors name the setting and never hold the value.
func checkValue(name, v string) error {
	n := safeName(name)
	switch {
	case v == "":
		return invalid(n + " is empty")
	case len(v) > maxValue:
		return invalid(n + " is longer than 4096 bytes")
	case !utf8.ValidString(v):
		return invalid(n + " is not valid UTF-8 text")
	}
	for _, r := range v {
		// Cc: C0, DEL and C1 controls; Cf: invisible format characters such
		// as bidi overrides; Zl and Zp: line and paragraph separators.
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return invalid(n + " has a control character")
		}
	}
	if strings.HasSuffix(name, "_URL") && !validURL(v) {
		return invalid(n + " must be an http, https, unix or tcp URL without a user name or password")
	}
	return nil
}

// validURL accepts http, https and tcp URLs with a host, and unix URLs with
// an absolute socket path. Credentials in a URL are refused: they belong in
// the _USER and _PASSWORD settings, which the UI never shows back.
func validURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.User != nil || u.Opaque != "" {
		return false
	}
	switch u.Scheme {
	case "http", "https", "tcp":
		return u.Hostname() != ""
	case "unix":
		return u.Host == "" && strings.HasPrefix(u.Path, "/") && u.RawQuery == "" && u.Fragment == ""
	}
	return false
}

// safeName gives name for an error message when it looks like a setting
// name, and a stand-in otherwise, so error text never echoes arbitrary input.
func safeName(name string) string {
	if name == "" || len(name) > 64 {
		return "a setting name"
	}
	for _, c := range []byte(name) {
		if !('A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_') {
			return "a setting name"
		}
	}
	return name
}
