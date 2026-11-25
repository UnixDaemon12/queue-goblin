package server

import (
	"bytes"
	"io"
	"net/http"
	"strings"
)

// Session cookies from before the rename to Queue Goblin (1.0). A browser
// signed in under the old name keeps its session: currentSession reads the
// old cookie when the new one is absent, and requireSession moves it to
// the new name on that response. Planned for removal in 1.2.
const (
	oldSessionCookie       = "gluarr_session"
	oldSessionCookieSecure = "__Host-gluarr"
)

// oldCookieName is the old session cookie's name for r's scheme. Over
// HTTPS only the __Host- name is read, as for the new cookie.
func (s *Server) oldCookieName(r *http.Request) string {
	if s.secureScheme(r) {
		return oldSessionCookieSecure
	}
	return oldSessionCookie
}

// clearOldCookie tells the browser to drop the old session cookie.
func (s *Server) clearOldCookie(w http.ResponseWriter, r *http.Request) {
	// Secure follows the scheme, as for the session cookie.
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{Name: s.oldCookieName(r), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.secureScheme(r), SameSite: http.SameSiteStrictMode})
}

// moveOldCookie gives a session read from the old cookie the new name, for
// the rest of its life (what is left of its absolute lifetime, never the
// whole of it again), and drops the old cookie.
func (s *Server) moveOldCookie(w http.ResponseWriter, r *http.Request, v viewer) {
	left := s.sessions.Absolute - s.sessions.Now().Sub(v.sess.Created)
	s.setSessionCookie(w, r, v.cookie(), max(1, int(left.Seconds())))
	s.clearOldCookie(w, r)
}

// dropSetCookies removes the Set-Cookie lines already queued for names, so
// a later line for the same cookie is the only one the browser sees.
func dropSetCookies(w http.ResponseWriter, names ...string) {
	h := w.Header()
	kept := h.Values("Set-Cookie")[:0:0]
	for _, line := range h.Values("Set-Cookie") {
		name, _, _ := strings.Cut(line, "=")
		drop := false
		for _, n := range names {
			drop = drop || name == n
		}
		if !drop {
			kept = append(kept, line)
		}
	}
	h.Del("Set-Cookie")
	for _, line := range kept {
		h.Add("Set-Cookie", line)
	}
}

// Metric names from before the rename. /metrics gives every queue_goblin_*
// series from writeMetrics again as gluarr_*, with the same labels and
// values, until 1.2 (the queue_goblin_go_* runtime gauges are new and have
// no old name), so rules, panels and Uptime Goblin cards that read the old
// names keep their readings through the upgrade (an absent series never
// fires an alert).
const (
	newMetricPrefix = "queue_goblin_"
	oldMetricPrefix = "gluarr_"
)

// writeMetricsBothNames is writeMetrics, then the same under the old names,
// then the runtime gauges (metrics_runtime.go), the snoozes gauge and the
// app call counters (metrics_calls.go) under the new names only. When the
// old names go in 1.2, those stay on /metrics: a test fails without them.
func (s *Server) writeMetricsBothNames(w io.Writer, snap *Snapshot) {
	var b bytes.Buffer
	writeMetrics(&b, snap, s.cfg.Version, s.deps.Now(), s.cfg.MetricLabels, s.started)
	_, _ = w.Write(b.Bytes())
	writeOldMetricNames(w, b.Bytes())
	writeRuntimeMetrics(w, readRuntimeStats()) // metrics_runtime.go: new names only
	s.writeSnoozeMetrics(w)
	writeAppCallMetrics(w, snap) // metrics_calls.go: new names only
}

// writeOldMetricNames writes metrics, the queue_goblin_* text format
// writeMetrics wrote, again under the old names: each family whole, its
// HELP saying it is deprecated and naming its new name.
func writeOldMetricNames(w io.Writer, metrics []byte) {
	var b bytes.Buffer
	for line := range bytes.Lines(metrics) {
		switch {
		case bytes.HasPrefix(line, []byte("# HELP "+newMetricPrefix)):
			rest := line[len("# HELP "+newMetricPrefix):]
			name, text, _ := bytes.Cut(rest, []byte(" "))
			b.WriteString("# HELP " + oldMetricPrefix)
			b.Write(name)
			b.WriteString(" Deprecated: renamed to " + newMetricPrefix)
			b.Write(name)
			b.WriteString("; this name goes in 1.2. ")
			b.Write(text)
		case bytes.HasPrefix(line, []byte("# TYPE "+newMetricPrefix)):
			b.WriteString("# TYPE " + oldMetricPrefix)
			b.Write(line[len("# TYPE "+newMetricPrefix):])
		case bytes.HasPrefix(line, []byte(newMetricPrefix)):
			b.WriteString(oldMetricPrefix)
			b.Write(line[len(newMetricPrefix):])
		}
	}
	_, _ = w.Write(b.Bytes())
}

// Settings from before the rename, for the support bundle's settings_set.
// The start reads an unset QUEUE_GOBLIN_X under its old name GLUARR_X
// (cmd/queue-goblin/rename_compat.go), so the bundle counts it under the
// new name too. Planned for removal in 1.2.
const (
	newEnvPrefix = "QUEUE_GOBLIN_"
	oldEnvPrefix = "GLUARR_"
)

// renameEnviron gives environ (NAME=value pairs) with each GLUARR_X named
// QUEUE_GOBLIN_X; every other pair is kept as it is.
func renameEnviron(environ []string) []string {
	out := make([]string, len(environ))
	for i, kv := range environ {
		if rest, ok := strings.CutPrefix(kv, oldEnvPrefix); ok && !strings.HasPrefix(rest, "=") && rest != "" {
			kv = newEnvPrefix + rest
		}
		out[i] = kv
	}
	return out
}
