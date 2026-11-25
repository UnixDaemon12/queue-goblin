package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// tautulliCmd sends one Tautulli command, refusing any command but these
// four before a request is built. Tautulli changes state through GET
// commands too: never update or restart, and nothing about people,
// history or addresses. The check is a switch on fixed words, so the read
// scan renders every command it can send.
func (c *Client) tautulliCmd(ctx context.Context, cmd string, out any) error {
	switch cmd {
	case "server_status", "get_tautulli_info", "get_server_info", "update_check":
	default:
		return fmt.Errorf("%s: Queue Goblin never sends the command %q", c.w.name, cmd)
	}
	limit := maxBody
	if cmd == "update_check" {
		limit = updates.MaxBody
	}
	q := url.Values{}
	q.Set("cmd", cmd)
	return c.w.getLimit(ctx, "/api/v2", q, out, limit)
}

// HasUpdateCheck reports whether Queue Goblin asks the app an update check of its
// own: Bazarr's release list, Lidarr's /update and Tautulli's update_check.
// Maintainerr's comes with the status read every look makes
// (Status.UpdateWaiting); the others show "not available from this app".
func HasUpdateCheck(k Kind) bool {
	switch k {
	case Bazarr, Lidarr, Tautulli:
		return true
	}
	return false
}

// HasUpdateHow reports whether Queue Goblin reads how the app is updated, apart
// from its update check: Lidarr's /system/status, which needs no internet.
func HasUpdateHow(k Kind) bool { return k == Lidarr }

// HasBackups reports whether Queue Goblin reads the app's backup list: Bazarr's
// and Lidarr's.
func HasBackups(k Kind) bool { return k == Bazarr || k == Lidarr }

// UpdateWaiting is what the app's own status read said about a newer
// release (Maintainerr's updateAvailable): nil when it gave no answer.
func (s Status) UpdateWaiting() *bool { return s.updateWaiting }

// URL is the configured address, which keys what Queue Goblin keeps between
// looks (it never contains credentials).
func (c *Client) URL() string { return c.w.base.String() }

// UpdateCheck asks the app whether a newer release is waiting; running is
// the version it reported in its last read. Lidarr and Tautulli ask the
// internet each time (callers ask at most every 12 hours); Bazarr reads its
// own cache file. How is never set here: Lidarr's comes from UpdateHow.
func (c *Client) UpdateCheck(ctx context.Context, running string) (updates.Check, updates.How, error) {
	switch c.kind {
	case Bazarr:
		return c.bazarrUpdate(ctx, running)
	case Lidarr:
		return c.lidarrUpdate(ctx, running)
	case Tautulli:
		return c.tautulliUpdate(ctx, running)
	}
	return updates.Check{}, updates.How{}, fmt.Errorf("%s: Queue Goblin reads no update check from it", c.w.name)
}

// Backups reads the app's backup list and schedule: Lidarr's are the *arr
// ones, Bazarr's its own.
func (c *Client) Backups(ctx context.Context) (updates.Listing, error) {
	switch c.kind {
	case Bazarr:
		return c.bazarrBackups(ctx)
	case Lidarr:
		return c.lidarrBackups(ctx)
	}
	return updates.Listing{}, fmt.Errorf("%s: Queue Goblin reads no backup list from it", c.w.name)
}

// Bazarr: /api/system/releases, from Bazarr's own cache file (no call to
// the internet). Only each release's name, prerelease and current are
// decoded, never its notes (body). An update is waiting when entry 0 is not
// current and newer than the running version; an empty list (no cache
// file yet) is unknown.
func (c *Client) bazarrUpdate(ctx context.Context, running string) (updates.Check, updates.How, error) {
	var raw struct {
		Data []struct {
			Name       string `json:"name"`
			Prerelease bool   `json:"prerelease"`
			Current    bool   `json:"current"`
		} `json:"data"`
	}
	if err := c.w.getLimit(ctx, "/api/system/releases", nil, &raw, updates.MaxBody); err != nil {
		return updates.Check{}, updates.How{}, err
	}
	check := updates.Check{Running: running}
	if len(raw.Data) == 0 {
		return check, updates.How{}, nil
	}
	first := raw.Data[0]
	check.Newest = clip(strings.TrimPrefix(first.Name, "v"), 40)
	if first.Current {
		check.Waiting = new(bool)
		return check, updates.How{}, nil
	}
	if newer, ok := updates.Newer(first.Name, running); ok {
		check.Waiting = &newer
	}
	return check, updates.How{}, nil
}

// Bazarr: /api/system/tasks for the backup job's schedule (its job_id and
// interval only), then /api/system/backups for each file's name, size words
// and day. GET only: POST, PATCH and DELETE there create, restore and
// delete backups.
func (c *Client) bazarrBackups(ctx context.Context) (updates.Listing, error) {
	var tasks struct {
		Data []struct {
			JobID    string `json:"job_id"`
			Interval string `json:"interval"`
		} `json:"data"`
	}
	if err := c.w.getLimit(ctx, "/api/system/tasks", nil, &tasks, updates.MaxBody); err != nil {
		return updates.Listing{}, err
	}
	l := updates.Listing{Bazarr: true}
	for _, t := range tasks.Data {
		if t.JobID == "backup" {
			l.Schedule = updates.ParseSchedule(clip(t.Interval, 80))
		}
	}
	var files struct {
		Data []struct {
			Filename string `json:"filename"`
			Size     string `json:"size"`
			Date     string `json:"date"`
		} `json:"data"`
	}
	if err := c.w.getLimit(ctx, "/api/system/backups", nil, &files, updates.MaxBody); err != nil {
		return updates.Listing{}, err
	}
	for _, f := range files.Data {
		l.List = append(l.List, updates.Backup{Name: clip(f.Filename, 200), SizeText: clip(f.Size, 20), Time: bazarrDay(f.Date), DayOnly: true})
	}
	l.List = updates.Newest(l.List)
	return l, nil
}

// bazarrDay reads Bazarr's backup date ("Nov 12 2026", the day only, in
// its host's time), as midnight here; zero when it does not read.
func bazarrDay(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"Jan 02 2006", "Jan 2 2006"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

// Lidarr: /api/v1/update, entry 0's named fields; the app asks the
// internet each time.
func (c *Client) lidarrUpdate(ctx context.Context, running string) (updates.Check, updates.How, error) {
	var text string
	if err := c.w.getLimit(ctx, "/api/v1/update", nil, &text, updates.MaxBody); err != nil {
		return updates.Check{}, updates.How{}, err
	}
	rel, ok, err := updates.DecodeRelease([]byte(text))
	if err != nil {
		return updates.Check{}, updates.How{}, fmt.Errorf("%s: GET /api/v1/update: answer is not the expected JSON", c.w.name)
	}
	check := updates.Check{Running: running}
	if ok {
		check.Waiting, check.Newest = &rel.Installable, rel.Version
	}
	return check, updates.How{}, nil
}

// UpdateHow reads how Lidarr is updated from its /api/v1/system/status,
// which needs no internet, so callers read it with the hourly local reads
// (spec 4.1), as for Sonarr, Radarr and Prowlarr.
func (c *Client) UpdateHow(ctx context.Context) (updates.How, error) {
	if c.kind != Lidarr {
		return updates.How{}, fmt.Errorf("%s: Queue Goblin reads how it is updated only with its update check", c.w.name)
	}
	var status string
	if err := c.w.getLimit(ctx, "/api/v1/system/status", nil, &status, updates.MaxBody); err != nil {
		return updates.How{}, err
	}
	how, err := updates.DecodeHow([]byte(status))
	if err != nil {
		return updates.How{}, fmt.Errorf("%s: GET /api/v1/system/status: answer is not the expected JSON", c.w.name)
	}
	return how, nil
}

// Lidarr: /api/v1/system/task (the Backup task) and /api/v1/system/backup
// (never a file's path, which downloads the zip).
func (c *Client) lidarrBackups(ctx context.Context) (updates.Listing, error) {
	var text string
	if err := c.w.getLimit(ctx, "/api/v1/system/task", nil, &text, updates.MaxBody); err != nil {
		return updates.Listing{}, err
	}
	task, err := updates.DecodeBackupTask([]byte(text))
	if err != nil {
		return updates.Listing{}, fmt.Errorf("%s: GET /api/v1/system/task: answer is not the expected JSON", c.w.name)
	}
	if err := c.w.getLimit(ctx, "/api/v1/system/backup", nil, &text, updates.MaxBody); err != nil {
		return updates.Listing{}, err
	}
	list, err := updates.DecodeBackups([]byte(text))
	if err != nil {
		return updates.Listing{}, fmt.Errorf("%s: GET /api/v1/system/backup: answer is not the expected JSON", c.w.name)
	}
	return updates.Listing{List: list, Task: task}, nil
}

// Tautulli: cmd=update_check, which asks GitHub each time. result and
// update only: null, a missing update or a result other than success is
// unknown. false is said as Tautulli's report, because Tautulli also says
// false when it cannot reach GitHub.
func (c *Client) tautulliUpdate(ctx context.Context, running string) (updates.Check, updates.How, error) {
	var raw struct {
		Response struct {
			Result string          `json:"result"`
			Data   json.RawMessage `json:"data"`
		} `json:"response"`
	}
	if err := c.tautulliCmd(ctx, "update_check", &raw); err != nil {
		return updates.Check{}, updates.How{}, err
	}
	check := updates.Check{Running: running, AsReported: "Tautulli"}
	if raw.Response.Result != "success" {
		return check, updates.How{}, nil
	}
	var data struct {
		Update *bool `json:"update"`
	}
	if json.Unmarshal(raw.Response.Data, &data) == nil {
		check.Waiting = data.Update
	}
	return check, updates.How{}, nil
}
