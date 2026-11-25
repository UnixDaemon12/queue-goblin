package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/dl"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// loadDownloadClients builds a reader for each download client that has a
// URL set:
//
//	QUEUE_GOBLIN_SABNZBD_URL,      QUEUE_GOBLIN_SABNZBD_API_KEY       (or _API_KEY_FILE)
//	QUEUE_GOBLIN_NZBGET_URL,       QUEUE_GOBLIN_NZBGET_USER,       QUEUE_GOBLIN_NZBGET_PASSWORD       (or _PASSWORD_FILE)
//	QUEUE_GOBLIN_QBITTORRENT_URL,  QUEUE_GOBLIN_QBITTORRENT_USER,  QUEUE_GOBLIN_QBITTORRENT_PASSWORD  (or _PASSWORD_FILE)
//	QUEUE_GOBLIN_TRANSMISSION_URL, QUEUE_GOBLIN_TRANSMISSION_USER, QUEUE_GOBLIN_TRANSMISSION_PASSWORD (or _PASSWORD_FILE)
//	QUEUE_GOBLIN_DELUGE_URL,                                 QUEUE_GOBLIN_DELUGE_PASSWORD       (or _PASSWORD_FILE)
//
// Deluge's web UI has a password and no user name.
func loadDownloadClients(getenv func(string) string) ([]*dl.Client, error) {
	var out []*dl.Client
	for _, k := range dl.Kinds {
		prefix := "QUEUE_GOBLIN_" + strings.ToUpper(string(k))
		rawURL := getenv(prefix + "_URL")
		if rawURL == "" {
			continue
		}
		cfg := dl.Config{Kind: k, URL: rawURL}
		if k != dl.Deluge {
			cfg.User = getenv(prefix + "_USER")
		}
		var v string
		var err error
		if k == dl.SABnzbd {
			v, err = secret(getenv, prefix+"_API_KEY")
			cfg.APIKey = hidden.New(v)
		} else {
			v, err = secret(getenv, prefix+"_PASSWORD")
			cfg.Password = hidden.New(v)
		}
		if err != nil {
			return nil, err
		}
		c, err := dl.New(cfg)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// readDownloads reads every download client directly, then checks each
// app's download set-up against what the clients said. down names the
// apps that are set up but not reachable in this look ("radarr"): they
// count as not read, so a client only they use is never taken for a
// standby.
func readDownloads(ctx context.Context, apps []*arr.Client, down map[string]bool, clients []*dl.Client, docker bool) paths.Report {
	direct := make([]paths.Direct, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := c.Read(ctx)
			host := ""
			if u, perr := url.Parse(c.URL()); perr == nil {
				host = strings.ToLower(u.Hostname())
			}
			direct[i] = paths.Direct{Kind: c.Kind(), Host: host, Status: st, Err: err}
			if docker {
				direct[i].Endpoint = c.URL()
			}
		}()
	}
	wg.Wait()
	return paths.Check(ctx, appBackends(apps, down), direct)
}

// appBackends are the apps the download check reads, and the ones that are
// down, which count as not read.
func appBackends(apps []*arr.Client, down map[string]bool) []paths.Backend {
	backends := make([]paths.Backend, 0, len(apps)+len(down))
	for _, a := range apps {
		if a.Flavor() != arr.Prowlarr {
			backends = append(backends, a)
		}
	}
	for _, f := range []arr.Flavor{arr.Sonarr, arr.Radarr} {
		if down[string(f)] {
			backends = append(backends, unreachable(f))
		}
	}
	return backends
}

// unreachable is an app that could not be reached in this look: every read
// fails, without asking it.
type unreachable arr.Flavor

func (u unreachable) err() error {
	return fmt.Errorf("%s: download set-up not read because the service is not reachable (see Links)", string(u))
}
func (u unreachable) Flavor() arr.Flavor { return arr.Flavor(u) }
func (u unreachable) DownloadClients(context.Context) ([]arr.DownloadClient, error) {
	return nil, u.err()
}
func (u unreachable) PathMappings(context.Context) ([]arr.PathMapping, error) { return nil, u.err() }
func (u unreachable) Hardlinks(context.Context) (bool, error)                 { return false, u.err() }
func (u unreachable) DiskSpace(context.Context) ([]arr.Disk, error)           { return nil, u.err() }
func (u unreachable) RootFolders(context.Context) ([]arr.RootFolder, error)   { return nil, u.err() }
func (u unreachable) Health(context.Context) ([]arr.HealthIssue, error)       { return nil, u.err() }
func (u unreachable) FolderExists(context.Context, string) (bool, error)      { return false, u.err() }

func runDownloads(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin downloads", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin downloads [-json]")
		return 2
	}
	apps, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	clients, err := loadDownloadClients(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(apps) == 0 && len(clients) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: nothing configured; set QUEUE_GOBLIN_SONARR_URL/QUEUE_GOBLIN_RADARR_URL and, to read clients directly, QUEUE_GOBLIN_SABNZBD_URL, QUEUE_GOBLIN_NZBGET_URL, QUEUE_GOBLIN_QBITTORRENT_URL, QUEUE_GOBLIN_TRANSMISSION_URL or QUEUE_GOBLIN_DELUGE_URL")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rep := readDownloads(ctx, apps, nil, clients, false)
	if *asJSON {
		if !writeJSON(stdout, stderr, rep) {
			return 1
		}
	} else {
		renderDownloads(stdout, rep)
	}
	switch {
	case rep.Worst() == paths.Fail:
		return exitLinksFail
	case len(rep.Errors) > 0 || rep.Worst() == paths.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderDownloads(w io.Writer, r paths.Report) {
	c := trace.Clean
	if len(r.Clients) > 0 {
		fmt.Fprintln(w, "Download clients")
		for _, x := range r.Clients {
			fmt.Fprintf(w, "  %-4s %s\n", strings.ToUpper(x.Status), strings.TrimSpace(x.Name+" "+c(x.Version)))
			fmt.Fprintf(w, "       %s\n", c(x.Summary))
		}
	}
	fmt.Fprintln(w, "Download folders")
	if len(r.Rows) == 0 {
		fmt.Fprintln(w, "  no download clients reported")
	}
	for _, x := range r.Rows {
		fmt.Fprintf(w, "  %-4s %s and %s\n", strings.ToUpper(x.Status), x.Service, c(x.Client))
		fmt.Fprintf(w, "       %s\n", c(x.Summary))
		if x.Fix != "" {
			fmt.Fprintf(w, "       Fix: %s\n", c(x.Fix))
		}
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "error: %s\n", c(e))
	}
}
