package server

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// orbitSource is the "Show in Orbit" block on the Settings page: what to
// type into an Orbit prometheus source that reads /metrics (docs/orbit.md).
// It says whether a read token is set, never the token or any part of it.
type orbitSource struct {
	APIURL     string // Orbit's apiUrl; "" when no usable address is known
	FromPublic bool   // APIURL is QUEUE_GOBLIN_PUBLIC_URL, not the address in use
	PlainHTTP  bool   // APIURL is http://: the token would cross the network unencrypted
	Loopback   bool   // Orbit refuses loopback addresses
	TokenSet   bool
	Alerts     bool   // Queue Goblin sends its own alerts now
	Mappings   string // JSON for the source's metrics field
	// The label IDs /metrics shows now and the names they stand for, for
	// the signed-in admin only (labelIDs); none with full labels.
	LabelsFull bool
	Looked     bool // a look has finished, so LabelIDs is complete
	LabelIDs   []labelID
}

// orbitMapping is one entry of an Orbit source's metrics field.
type orbitMapping struct {
	Key    string            `json:"key"`
	Label  string            `json:"label"`
	Path   string            `json:"path"`
	Labels map[string]string `json:"labels,omitempty"`
	Unit   string            `json:"unit,omitempty"`
}

func (s *Server) orbitSource(r *http.Request, st SettingsState, snap *Snapshot) orbitSource {
	notify := st.Apps["notify"]
	o := orbitSource{TokenSet: s.cfg.ReadToken.Value() != "", Alerts: notify.SecretSet["QUEUE_GOBLIN_NOTIFY_URL"],
		Mappings: orbitMappings(snap), LabelsFull: s.cfg.MetricLabels.Full, Looked: snap != nil,
		LabelIDs: labelIDs(snap, s.cfg.MetricLabels, s.deps.Now())}
	u, ok := orbitBase(notify.Values["QUEUE_GOBLIN_PUBLIC_URL"])
	o.FromPublic = ok
	if !ok {
		if u, ok = s.addressInUse(r); !ok {
			return o
		}
	}
	o.APIURL, o.PlainHTTP = u.String(), u.Scheme == "http"
	host := strings.ToLower(u.Hostname())
	a, err := netip.ParseAddr(host)
	o.Loopback = host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		err == nil && (a.IsLoopback() || a.IsUnspecified())
	return o
}

// orbitBase is an http(s) address as Orbit's apiUrl takes it: no user,
// query or fragment, and no trailing slash.
func orbitBase(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return nil, false
	}
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), ""
	return u, true
}

// addressInUse is the scheme and host the admin reached Queue Goblin with; a
// trusted proxy that rewrites Host passes the browser's in X-Forwarded-Host.
func (s *Server) addressInUse(r *http.Request) (*url.URL, bool) {
	host := r.Host
	if fh, ok := s.forwardedHost(r); ok {
		host = fh
	}
	scheme := "http"
	if s.secureScheme(r) {
		scheme = "https"
	}
	u, ok := orbitBase(scheme + "://" + host)
	if !ok || u.Host != host || u.Path != "" {
		return nil, false
	}
	return u, true
}

// orbitMappings is the metrics field for the source, one mapping per line:
// the tool-wide status, active snoozes, stuck downloads, the age of the last check, and
// each app's reachability (Sonarr as the example until a check has run).
func orbitMappings(snap *Snapshot) string {
	ms := []orbitMapping{
		{Key: "status", Label: "Queue Goblin status", Path: "queue_goblin_overall_status"},
		{Key: "snoozed", Label: "Snoozed problems", Path: "queue_goblin_snoozed"},
		{Key: "stuck", Label: "Stuck downloads", Path: "queue_goblin_stuck_total"},
		{Key: "check_age", Label: "Last check age", Path: "queue_goblin_snapshot_age_seconds", Unit: "s"},
	}
	var names []string
	if snap != nil {
		for _, svc := range snap.Services {
			names = append(names, svc.Name)
		}
	}
	if len(names) == 0 {
		names = []string{"sonarr"}
	}
	seen := map[string]bool{}
	for _, n := range names {
		key := orbitKey(n) + "_up"
		if seen[key] {
			continue
		}
		seen[key] = true
		ms = append(ms, orbitMapping{Key: key, Label: upperFirst(n) + " up", Path: "queue_goblin_service_up",
			Labels: map[string]string{"service": n}})
	}
	lines := make([]string, len(ms))
	for i, m := range ms {
		b, _ := json.Marshal(m)
		lines[i] = "  " + string(b)
	}
	return "[\n" + strings.Join(lines, ",\n") + "\n]"
}

// orbitKey keeps only what Orbit allows in a mapping key.
func orbitKey(name string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_.:/-", r)) {
			return unicode.ToLower(r)
		}
		return '_'
	}, name)
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
