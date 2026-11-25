package apps

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Bazarr: /api/system/status (versions only), /api/system/health and
// /api/badges (wanted counts and the live Sonarr/Radarr connections).
// The update check and the backup list read /api/system/releases,
// /api/system/tasks and /api/system/backups (updates.go). Never
// /api/system/settings (it returns every key and password Bazarr holds),
// /api/system/account, logs or notifications, and never anything that
// creates, restores, deletes or downloads a backup (each path is on the
// tested read list).
func (c *Client) bazarr(ctx context.Context, s *Status) error {
	var st struct {
		Data struct {
			Version string `json:"bazarr_version"`
			Sonarr  string `json:"sonarr_version"`
			Radarr  string `json:"radarr_version"`
		} `json:"data"`
	}
	if err := c.w.get(ctx, "/api/system/status", nil, &st); err != nil {
		return err
	}
	s.Version = clip(st.Data.Version, 40)
	var health struct {
		Data []struct {
			Object string `json:"object"`
			Issue  string `json:"issue"`
		} `json:"data"`
	}
	if err := c.w.get(ctx, "/api/system/health", nil, &health); err != nil {
		s.couldNot("Bazarr's health checks", err)
	} else {
		for i, h := range health.Data {
			if i == 10 {
				break
			}
			s.note(Warn, fmt.Sprintf("Bazarr reports a problem with %s: %s.", clip(h.Object, 200), strings.TrimSuffix(clip(h.Issue, 300), ".")))
		}
	}
	var b struct {
		Episodes  int     `json:"episodes"`
		Movies    int     `json:"movies"`
		Providers int     `json:"providers"`
		SonarrSR  *string `json:"sonarr_signalr"`
		RadarrSR  *string `json:"radarr_signalr"`
	}
	if err := c.w.get(ctx, "/api/badges", nil, &b); err != nil {
		return err
	}
	s.Facts = append(s.Facts, Fact{"Wanted subtitles", fmt.Sprintf("%s, %s", plural(b.Episodes, "episode", "episodes"), plural(b.Movies, "movie", "movies"))})
	for _, l := range []struct {
		app, version string
		live         *string
	}{{"Sonarr", st.Data.Sonarr, b.SonarrSR}, {"Radarr", st.Data.Radarr, b.RadarrSR}} {
		if l.version == "" {
			continue // not set up in Bazarr
		}
		s.Facts = append(s.Facts, Fact{l.app, clip(l.version, 40)})
		// Bazarr says "LIVE" for a live connection; anything else (it may
		// send "" or another word) is not live. A Bazarr that does not
		// send the field at all says nothing either way.
		if l.live != nil && !strings.EqualFold(strings.TrimSpace(*l.live), "LIVE") {
			s.note(Warn, fmt.Sprintf("Bazarr has lost its live connection to %s, so it does not hear about new %s until it reconnects or syncs on its schedule.", l.app,
				map[string]string{"Sonarr": "episodes", "Radarr": "movies"}[l.app]))
		}
	}
	if b.Providers > 0 {
		s.note(Info, fmt.Sprintf("Bazarr is holding back %s for a while after errors, so fewer subtitles are found until they recover.", plural(b.Providers, "subtitle provider", "subtitle providers")))
	}
	return nil
}

// Lidarr: /api/v1/system/status, /health, /queue/status, the missing count
// and root folders; the update check and the backup list (updates.go) read
// /update, /system/task and /system/backup. Never /api/v1/config/host (keys
// and passwords), /notification, logs, or a backup file.
func (c *Client) lidarr(ctx context.Context, s *Status) error {
	var st struct {
		Version string `json:"version"`
	}
	if err := c.w.get(ctx, "/api/v1/system/status", nil, &st); err != nil {
		return err
	}
	s.Version = clip(st.Version, 40)
	var health []struct {
		Source  string `json:"source"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if err := c.w.get(ctx, "/api/v1/health", nil, &health); err != nil {
		s.couldNot("Lidarr's health checks", err)
	} else {
		for i, h := range health {
			if i == 10 {
				break
			}
			level := Info
			switch strings.ToLower(h.Type) {
			case "error":
				level = Fail
			case "warning":
				level = Warn
			}
			s.note(level, "Lidarr: "+strings.TrimSuffix(clip(h.Message, 300), ".")+".")
		}
	}
	var q struct {
		Total    int  `json:"totalCount"`
		Errors   bool `json:"errors"`
		Warnings bool `json:"warnings"`
	}
	if err := c.w.get(ctx, "/api/v1/queue/status", nil, &q); err != nil {
		s.couldNot("Lidarr's queue", err)
	} else {
		s.Facts = append(s.Facts, Fact{"Queue", plural(q.Total, "download", "downloads")})
		if q.Errors {
			s.note(Warn, "Lidarr's queue has downloads in an error state.")
		}
	}
	var missing struct {
		Total int `json:"totalRecords"`
	}
	if err := c.w.get(ctx, "/api/v1/wanted/missing", url.Values{"page": {"1"}, "pageSize": {"1"}}, &missing); err != nil {
		s.couldNot("Lidarr's missing albums", err)
	} else {
		s.Facts = append(s.Facts, Fact{"Missing", plural(missing.Total, "album", "albums")})
	}
	var roots []struct {
		Path       string `json:"path"`
		Accessible bool   `json:"accessible"`
	}
	if err := c.w.get(ctx, "/api/v1/rootfolder", nil, &roots); err != nil {
		s.couldNot("Lidarr's root folders", err)
	} else {
		for _, r := range roots {
			if !r.Accessible {
				s.note(Fail, fmt.Sprintf("Lidarr cannot reach its root folder %s, so nothing can be imported there.", clip(r.Path, 300)))
			}
		}
	}
	return nil
}

// FlareSolverr: GET / (its greeting and version). No key; it has none.
// Never POST /v1, which would make it fetch a page.
func (c *Client) flaresolverr(ctx context.Context, s *Status) error {
	var st struct {
		Msg     string `json:"msg"`
		Version string `json:"version"`
	}
	if err := c.w.get(ctx, "/", nil, &st); err != nil {
		return err
	}
	s.Version = clip(st.Version, 40)
	if !strings.Contains(strings.ToLower(st.Msg), "ready") {
		s.note(Warn, "FlareSolverr answers but does not say it is ready: "+clip(st.Msg, 200)+".")
	}
	return nil
}

// Autobrr: /api/healthz/readiness, /api/config (version only) and /api/irc
// (each network's name and connection state only: the invite command,
// account and nick are not decoded). Never /api/keys, /api/downloaders,
// /api/notification, /api/proxy, /api/logs, or the network restart call.
func (c *Client) autobrr(ctx context.Context, s *Status) error {
	var ready string
	if err := c.w.get(ctx, "/api/healthz/readiness", nil, &ready); err != nil {
		return err
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if err := c.w.get(ctx, "/api/config", nil, &cfg); err == nil {
		s.Version = clip(cfg.Version, 40)
	}
	var nets []struct {
		Name      string `json:"name"`
		Enabled   bool   `json:"enabled"`
		Healthy   bool   `json:"healthy"`
		Connected bool   `json:"connected"`
	}
	if err := c.w.get(ctx, "/api/irc", nil, &nets); err != nil {
		return err
	}
	on, up := 0, 0
	var down []string
	for _, n := range nets {
		if !n.Enabled {
			continue
		}
		on++
		if n.Connected && n.Healthy {
			up++
		} else {
			down = append(down, clip(n.Name, 100))
		}
	}
	s.Facts = append(s.Facts, Fact{"IRC networks", fmt.Sprintf("%d of %d connected", up, on)})
	if len(down) > 0 {
		sort.Strings(down)
		s.note(Warn, fmt.Sprintf("Autobrr is not connected to %s, so it misses those announces.", strings.Join(down, ", ")))
	}
	return nil
}

// Tautulli: cmd=server_status (is it connected to Plex),
// cmd=get_tautulli_info (the version only) and, when Tautulli has not said,
// cmd=get_server_info (the Plex server's name and version only; its address
// and identifier are not decoded); the update check sends update_check
// (updates.go). Every command goes through tautulliCmd, which refuses any
// other: never update, restart, get_activity, history, users, logs,
// settings or anything about people and addresses.
func (c *Client) tautulli(ctx context.Context, s *Status) error {
	var st struct {
		Response struct {
			Result string `json:"result"`
			Data   struct {
				Connected *bool `json:"connected"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := c.tautulliCmd(ctx, "server_status", &st); err != nil {
		return err
	}
	if st.Response.Result != "success" {
		return fmt.Errorf("%s: GET /api/v2: the API key was refused or the call failed", s.Name)
	}
	var info struct {
		Response struct {
			Data struct {
				Version string `json:"tautulli_version"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := c.tautulliCmd(ctx, "get_tautulli_info", &info); err == nil {
		s.Version = clip(info.Response.Data.Version, 40)
	}
	switch conn := st.Response.Data.Connected; {
	case conn != nil && !*conn:
		s.note(Warn, "Tautulli is not connected to Plex, so it records nothing.")
	case conn != nil:
		s.Facts = append(s.Facts, Fact{"Plex", "connected"})
	default:
		// Tautulli answers null before it has a Plex server to watch.
		var pms struct {
			Response struct {
				Data struct {
					Name string `json:"pms_name"`
				} `json:"data"`
			} `json:"response"`
		}
		switch err := c.tautulliCmd(ctx, "get_server_info", &pms); {
		case err != nil:
			s.note(Info, "Tautulli has not said whether it is connected to Plex.")
		case strings.TrimSpace(pms.Response.Data.Name) == "":
			s.note(Warn, "Tautulli has no Plex server set up, so it records nothing.")
		default:
			s.note(Info, "Tautulli has not said whether it is connected to Plex yet.")
		}
	}
	return nil
}

// fetchCount is one app's queue reads in Unpackerr's counters (since
// Unpackerr started), and Queue Goblin's verdict from them.
type fetchCount struct {
	total, errors float64
	failing       bool
}

// Unpackerr: /metrics with a key whose role is limited to reading metrics.
// Never /debug, /ws or the file browser.
func (c *Client) unpackerr(ctx context.Context, s *Status) error {
	var text string
	if err := c.w.get(ctx, "/metrics", nil, &text); err != nil {
		return err
	}
	m := parseMetrics(text)
	g := map[string]float64{}
	now := map[string]fetchCount{}
	for _, x := range m {
		switch x.name {
		case "unpackerr_gauges":
			g[x.labels["name"]] = x.value
		case "unpackerr_app_queue_fetch_total":
			f := now[x.labels["app"]]
			f.total += x.value
			now[x.labels["app"]] = f
		case "unpackerr_app_queue_fetch_errors_total":
			f := now[x.labels["app"]]
			f.errors += x.value
			now[x.labels["app"]] = f
		}
	}
	if len(m) == 0 {
		return fmt.Errorf("%s: GET /metrics: no Unpackerr metrics in the answer (turn metrics on in its webserver settings)", s.Name)
	}
	s.Facts = append(s.Facts, Fact{"Extracting", fmt.Sprintf("%.0f, %.0f waiting", g["extracting"], g["waiting"]+g["queued"])})
	if g["failed"] > 0 {
		s.note(Warn, fmt.Sprintf("Unpackerr has %s that failed to extract.", plural(int(g["failed"]), "download", "downloads")))
	}
	c.mu.Lock()
	for app, f := range now {
		f.failing = queueFailing(c.prev[app], f, c.prev != nil)
		now[app] = f
	}
	c.prev = now
	c.mu.Unlock()
	var apps []string
	for app := range now {
		apps = append(apps, app)
	}
	sort.Strings(apps)
	for _, app := range apps {
		if now[app].failing {
			s.note(Warn, fmt.Sprintf("Unpackerr cannot read %s's queue, so it does not extract that app's downloads.", clip(app, 40)))
		}
	}
	return nil
}

// queueFailing judges one app's queue reads. The counters run from
// Unpackerr's start, so a link that broke after some good reads would
// never look broken in them; Queue Goblin compares the reads since its last
// check instead. With no earlier check (or after Unpackerr restarted),
// it can only say whether every read so far failed. With no new reads
// since the last check, the last verdict stands.
func queueFailing(prev, now fetchCount, havePrev bool) bool {
	if !havePrev || now.total < prev.total || now.errors < prev.errors {
		return now.errors > 0 && now.errors >= now.total
	}
	total, errs := now.total-prev.total, now.errors-prev.errors
	if total == 0 && errs == 0 {
		return prev.failing
	}
	// Whether failed reads count in the total or not, a failing link has
	// at least as many failures as reads.
	return errs > 0 && errs >= total
}

// Maintainerr: /api/app/status (version, update available). Cleanuparr:
// /health. Both answer without a key; never their settings, which hold the
// media server's and the apps' keys.
func (c *Client) liveness(ctx context.Context, s *Status) error {
	if c.kind == Cleanuparr {
		var raw string
		return c.w.get(ctx, "/health", nil, &raw)
	}
	var st struct {
		Version         string `json:"version"`
		UpdateAvailable *bool  `json:"updateAvailable"`
	}
	if err := c.w.get(ctx, "/api/app/status", nil, &st); err != nil {
		return err
	}
	s.Version = clip(st.Version, 40)
	// The Updates and backups panel reads it from here (UpdateWaiting), so
	// Maintainerr is never asked a second time; missing is unknown.
	s.updateWaiting = st.UpdateAvailable
	if st.UpdateAvailable != nil && *st.UpdateAvailable {
		s.Facts = append(s.Facts, Fact{"Update", "available"})
	}
	return nil
}

type metric struct {
	name   string
	labels map[string]string
	value  float64
}

// parseMetrics reads Prometheus text lines (name{a="b"} value), at most
// 10,000 of them; comments and anything it cannot read are skipped.
func parseMetrics(text string) []metric {
	var out []metric
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() && len(out) < 10000 {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest := line, ""
		labels := map[string]string{}
		if i := strings.IndexByte(line, '{'); i > 0 {
			j := strings.LastIndexByte(line, '}')
			if j < i {
				continue
			}
			name, rest = line[:i], strings.TrimSpace(line[j+1:])
			for _, kv := range splitLabels(line[i+1 : j]) {
				if k, v, ok := strings.Cut(kv, "="); ok {
					labels[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
				}
			}
		} else if k, v, ok := strings.Cut(line, " "); ok {
			name, rest = k, strings.TrimSpace(v)
		}
		if f := strings.Fields(rest); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				out = append(out, metric{name: name, labels: labels, value: v})
			}
		}
	}
	return out
}

// splitLabels splits a="b",c="d,e" on the commas outside quotes.
func splitLabels(s string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\\' && i+1 < len(s):
			b.WriteByte(ch)
			i++
			b.WriteByte(s[i])
			continue
		case ch == '"':
			quoted = !quoted
		case ch == ',' && !quoted:
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteByte(ch)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}
