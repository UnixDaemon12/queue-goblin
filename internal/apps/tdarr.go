package apps

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// tdarrStats is the one database read Queue Goblin sends Tdarr: its statistics
// document. Tdarr's database call takes its operation in the body and can
// also read and write its users and API keys, so the body is one constant,
// never built from input, and the apps' read list holds it in full.
const tdarrStats = `{"data":{"collection":"StatisticsJSONDB","docID":"statistics","mode":"getById"}}`

// Tdarr: GET /api/v2/status (no key: the version), GET /api/v2/get-nodes
// (each node's running workers only) and the statistics read
// above (its table counts: Tdarr's Transcode and Health Check tables).
// A Tdarr API key can do anything Tdarr can, so these three are all Queue Goblin
// sends; never another database read (users, API keys, settings, files),
// logs, backups, or anything that changes Tdarr.
func (c *Client) tdarr(ctx context.Context, s *Status) error {
	var st struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := c.w.get(ctx, "/api/v2/status", nil, &st); err != nil {
		return err
	}
	s.Version = clip(st.Version, 40)
	if st.Status != "" && st.Status != "good" {
		s.note(Warn, fmt.Sprintf("Tdarr reports its status as %q.", clip(st.Status, 40)))
	}
	var nodes map[string]struct {
		Workers map[string]any `json:"workers"`
	}
	if err := c.w.get(ctx, "/api/v2/get-nodes", nil, &nodes); err != nil {
		if code := statusCode(err); code == http.StatusUnauthorized || code == http.StatusForbidden {
			return fmt.Errorf("%s: it asks for an API key (create one under Tools > API Keys and give it to Queue Goblin)", s.Name)
		}
		return err
	}
	working := 0
	for _, n := range nodes {
		working += len(n.Workers)
	}
	s.Facts = append(s.Facts, Fact{"Nodes", fmt.Sprintf("%d connected, %d working", len(nodes), working)})
	if len(nodes) == 0 {
		s.note(Warn, "No Tdarr node is connected, so nothing is transcoded or health-checked.")
	}
	// The table numbers are Tdarr's own (its dashboard: 1 transcode queue,
	// 3 transcode errors, 4 health-check queue, 6 health-check errors).
	var stats struct {
		Files         int `json:"totalFileCount"`
		TranscodeWait int `json:"table1Count"`
		TranscodeErr  int `json:"table3Count"`
		HealthWait    int `json:"table4Count"`
		HealthErr     int `json:"table6Count"`
	}
	if err := c.w.post(ctx, "/api/v2/cruddb", tdarrStats, &stats); err != nil {
		s.note(Info, "Queue Goblin could not read Tdarr's statistics: "+strings.TrimPrefix(redact.Error(err), s.Name+": ")+".")
		return nil
	}
	s.Facts = append(s.Facts, Fact{"Files", strconv.Itoa(stats.Files)},
		Fact{"Waiting", fmt.Sprintf("%d to transcode, %d to health-check", stats.TranscodeWait, stats.HealthWait)})
	if stats.HealthErr > 0 {
		s.note(Warn, fmt.Sprintf("Tdarr's health check failed or was cancelled on %s; a file that fails may be damaged, and Sonarr or Radarr can replace it (Tdarr's Health Check: Error/Cancelled list).",
			plural(stats.HealthErr, "file", "files")))
	}
	if stats.TranscodeErr > 0 {
		s.note(Info, fmt.Sprintf("Tdarr's transcode failed or was cancelled on %s (its Transcode: Error/Cancelled list).", plural(stats.TranscodeErr, "file", "files")))
	}
	return nil
}
