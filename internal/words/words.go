// Package words turns what Queue Goblin reads into the short, plain words its
// pages show: app names in their own case, times, spans, Servarr health
// checks, history events and network errors. It never decides a status,
// a key or a label: those stay as they are wherever they are made.
package words

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// apps are the applications Queue Goblin knows, by lower-case name, written as
// their makers write them.
var apps = map[string]string{
	"sonarr": "Sonarr", "radarr": "Radarr", "prowlarr": "Prowlarr", "lidarr": "Lidarr", "readarr": "Readarr",
	"whisparr": "Whisparr", "bazarr": "Bazarr", "gluarr": "Queue Goblin",
	"qbittorrent": "qBittorrent", "deluge": "Deluge", "transmission": "Transmission", "sabnzbd": "SABnzbd",
	"nzbget": "NZBGet", "rtorrent": "rTorrent", "rutorrent": "ruTorrent", "utorrent": "uTorrent",
	"aria2": "Aria2", "flood": "Flood", "vuze": "Vuze",
	"jellyfin": "Jellyfin", "plex": "Plex", "emby": "Emby",
	"seerr": "Seerr", "overseerr": "Overseerr", "jellyseerr": "Jellyseerr",
	"flaresolverr": "FlareSolverr", "jackett": "Jackett", "tdarr": "Tdarr", "gluetun": "Gluetun",
	"maintainerr": "Maintainerr", "tautulli": "Tautulli", "autoscan": "Autoscan", "unpackerr": "Unpackerr",
	"recyclarr": "Recyclarr",
}

// App is an application's name as its makers write it: "qbittorrent" is
// "qBittorrent", "sabnzbd" is "SABnzbd". A host named after an app, with
// or without a port ("deluge:8112"), takes the app's name too. Any other
// name is returned as it is.
func App(name string) string {
	if n, ok := apps[strings.ToLower(name)]; ok {
		return n
	}
	if host, port, ok := strings.Cut(name, ":"); ok && port != "" && strings.Trim(port, "0123456789") == "" {
		if n, ok := apps[strings.ToLower(host)]; ok {
			return n + ":" + port
		}
	}
	return name
}

// acronyms keep their capitals inside a phrase.
var acronyms = map[string]string{"rss": "RSS", "api": "API", "ssl": "SSL", "tls": "TLS", "url": "URL", "dns": "DNS", "vpn": "VPN", "id": "ID"}

var camelRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// phrase writes camelCase parts as words: the first capitalised, the rest
// lower case, acronyms and app names as they are written.
func phrase(s string) string {
	parts := splitCamel(s)
	for i, p := range parts {
		lp := strings.ToLower(p)
		switch {
		case acronyms[lp] != "":
			parts[i] = acronyms[lp]
		case apps[lp] != "":
			parts[i] = apps[lp]
		case i == 0:
			parts[i] = strings.ToUpper(lp[:1]) + lp[1:]
		default:
			parts[i] = lp
		}
	}
	return strings.Join(parts, " ")
}

// splitCamel cuts "downloadClientRSSFeed" into download, Client, RSS, Feed.
func splitCamel(s string) []string {
	r := []rune(s)
	var out []string
	start := 0
	for i := 1; i < len(r); i++ {
		lowerBefore := unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1])
		acronymEnd := unicode.IsUpper(r[i-1]) && i+1 < len(r) && unicode.IsLower(r[i+1])
		if unicode.IsUpper(r[i]) && (lowerBefore || acronymEnd) {
			out = append(out, string(r[start:i]))
			start = i
		}
	}
	return append(out, string(r[start:]))
}

// Check is a Servarr health check's source in plain words:
// "RemotePathMappingCheck" is "Remote path mapping". A source that is not
// written that way is returned as it is.
func Check(source string) string {
	s := strings.TrimSpace(source)
	if s == "" {
		return "Health check"
	}
	base, ok := strings.CutSuffix(s, "Check")
	if !ok || base == "" || !camelRE.MatchString(base) {
		return s
	}
	return phrase(base)
}

// Camel is a camelCase value from an app ("downloadFailed") in plain
// words ("Download failed"). Anything else is returned as it is.
func Camel(s string) string {
	if !camelRE.MatchString(s) {
		return s
	}
	return phrase(s)
}

// When is a time as the pages show it: "14:05" on the same day, "Thu 14:05"
// within six days either way, "2 Nov" in the same year, else "2 Nov 2025".
// Times are local, as everywhere on the pages. The zero time is "".
func When(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, now = t.Local(), now.Local()
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	d := now.Sub(t)
	if d < 0 {
		d = -d
	}
	switch {
	case ty == ny && tm == nm && td == nd:
		return t.Format("15:04")
	case d < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	case ty == ny:
		return t.Format("2 Jan")
	}
	return t.Format("2 Jan 2006")
}

// Date is a date sent as "2026-11-10" as the pages show it: "10 Nov 2026".
// Anything else is returned as it is.
func Date(s string) string {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return s
	}
	return t.Format("2 Jan 2006")
}

// SyncLevel is Prowlarr's sync level for an app as its settings page names
// it: "addOnly" is "Add and Remove Only".
func SyncLevel(v string) string {
	switch v {
	case "fullSync":
		return "Full Sync"
	case "addOnly":
		return "Add and Remove Only"
	case "disabled":
		return "Disabled"
	}
	return Camel(v)
}

// Span is a duration as the pages show it: "under a minute", "5 min",
// "17 h" (up to two days), then "3 days".
func Span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

var (
	httpRE = regexp.MustCompile(`\bHTTP (\d{3})\b`)
	eofRE  = regexp.MustCompile(`\beof\b`)
)

// Reason is an error Queue Goblin got itself in a few plain words, to follow
// "could not read Sonarr": "name not found", "connection refused", "timed
// out", "API key rejected (HTTP 401)". The text is redacted first, so the
// words never carry a secret; wording it does not know falls back to the
// innermost part of the (redacted) text.
func Reason(err error) string {
	if err == nil {
		return ""
	}
	t := redact.Error(err)
	l := strings.ToLower(t)
	if m := httpRE.FindStringSubmatch(t); m != nil {
		code, _ := strconv.Atoi(m[1])
		switch {
		case code == 401:
			return "API key rejected (HTTP 401)"
		case code == 403:
			return "access refused (HTTP 403)"
		case code == 404:
			return "not found (HTTP 404)"
		case code == 429:
			return "too many requests (HTTP 429)"
		case code >= 500:
			return fmt.Sprintf("server error (HTTP %d)", code)
		}
		return "HTTP " + m[1]
	}
	switch {
	case containsAny(l, "no such host", "name or service not known", "nodename nor servname", "temporary failure in name resolution",
		"server misbehaving", "no address associated", "name does not resolve", "name has no usable address", "non-recoverable failure in name resolution"):
		return "name not found"
	case containsAny(l, "connection refused", "actively refused"):
		return "connection refused"
	case containsAny(l, "no route to host", "network is unreachable", "host is down"):
		return "no route to the host"
	case containsAny(l, "timeout", "timed out", "deadline exceeded"):
		return "timed out"
	case containsAny(l, "x509:", "certificate"):
		return "certificate not trusted"
	case strings.Contains(l, "tls:"):
		return "secure connection failed"
	case containsAny(l, "connection reset", "broken pipe", "server closed") || eofRE.MatchString(l):
		return "the connection was dropped"
	case strings.Contains(l, "not the expected json"):
		return "an answer Queue Goblin cannot read"
	case strings.Contains(l, "response larger than"):
		return "the answer was too large"
	case strings.Contains(l, "context canceled"):
		return "stopped"
	}
	if i := strings.LastIndex(t, ": "); i >= 0 && strings.TrimSpace(t[i+2:]) != "" {
		return strings.TrimSpace(t[i+2:])
	}
	return strings.TrimSpace(t)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

var (
	hexHashRE    = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
	base32HashRE = regexp.MustCompile(`^[A-Z2-7]{32}$`)
)

// Hash reports whether s is a torrent's info hash (40 or 64 hex digits, or
// 32 base32 characters with a digit in them) rather than a name: download
// clients show the hash until they know the name.
func Hash(s string) bool {
	s = strings.TrimSpace(s)
	return hexHashRE.MatchString(s) || (base32HashRE.MatchString(s) && strings.ContainsAny(s, "234567"))
}
