package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/dl"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// loadApps reads the supporting apps' settings:
//
//	QUEUE_GOBLIN_<APP>_URL and QUEUE_GOBLIN_<APP>_API_KEY (or _FILE)
//
// for BAZARR, LIDARR, JACKETT, FLARESOLVERR, GLUETUN, AUTOBRR, TAUTULLI,
// UNPACKERR, TDARR, MAINTAINERR and CLEANUPARR (FlareSolverr and Cleanuparr
// take no key; Tdarr's is needed only with its logins on; Maintainerr's is
// optional, since no release checks it yet, and goes as X-Api-Key when
// set), plus QUEUE_GOBLIN_GLUETUN_CLIENT, the torrent client that runs behind
// Gluetun, and, only when a login sits in front of Maintainerr (it has none
// of its own),
//
//	QUEUE_GOBLIN_MAINTAINERR_USER and QUEUE_GOBLIN_MAINTAINERR_PASSWORD (or _FILE)
//
// sent as HTTP Basic auth, over https only.
func loadApps(getenv func(string) string) ([]*apps.Client, error) {
	switch getenv("QUEUE_GOBLIN_GLUETUN_CLIENT") {
	case "", "qbittorrent", "transmission", "deluge":
	default:
		return nil, fmt.Errorf("QUEUE_GOBLIN_GLUETUN_CLIENT must be qbittorrent, transmission or deluge")
	}
	var out []*apps.Client
	for _, k := range apps.Kinds {
		prefix := "QUEUE_GOBLIN_" + strings.ToUpper(string(k))
		u := getenv(prefix + "_URL")
		if u == "" {
			continue
		}
		key, err := secret(getenv, prefix+"_API_KEY")
		if err != nil {
			return nil, err
		}
		var login apps.Login
		if k == apps.Maintainerr {
			login.User = getenv(prefix + "_USER")
			pass, err := secret(getenv, prefix+"_PASSWORD")
			if err != nil {
				return nil, err
			}
			login.Password = hidden.New(pass)
		}
		c, err := apps.NewWithLogin(k, u, key, login)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func runApps(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin apps", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin apps [-json]")
		return 2
	}
	clients, err := loadApps(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(clients) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no supporting apps configured; set QUEUE_GOBLIN_<APP>_URL for any of BAZARR, LIDARR, JACKETT, FLARESOLVERR, GLUETUN, AUTOBRR, TAUTULLI, UNPACKERR, TDARR, MAINTAINERR or CLEANUPARR (see README)")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out := apps.ReadAll(ctx, clients)
	if err := crossCheckApps(ctx, getenv, out); err != nil {
		printError(stderr, err)
		return 1
	}
	if *asJSON {
		if !writeJSON(stdout, stderr, out) {
			return 1
		}
	} else {
		renderApps(stdout, out)
	}
	worst := apps.OK
	for _, s := range out {
		if s.Status == apps.Fail {
			worst = apps.Fail
		} else if (s.Status == apps.Warn || s.Status == apps.Unknown) && worst != apps.Fail {
			worst = apps.Warn
		}
	}
	switch worst {
	case apps.Fail:
		return exitLinksFail
	case apps.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

// crossCheckApps compares the apps that only mean something next to
// others: Gluetun's forwarded port with the torrent clients, and Jackett's
// indexers with Sonarr's and Radarr's. It reads those others only when
// such an app is configured.
func crossCheckApps(ctx context.Context, getenv func(string) string, out []apps.Status) error {
	has := map[apps.Kind]bool{}
	for _, s := range out {
		has[s.Kind] = true
	}
	if !has[apps.Gluetun] && !has[apps.Jackett] {
		return nil
	}
	arrs, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		return err
	}
	if has[apps.Gluetun] {
		dls, err := loadDownloadClients(getenv)
		if err != nil {
			return err
		}
		rep := readDownloads(ctx, arrs, nil, dls, false)
		apps.CheckVPN(out, vpnPeers(rep), getenv("QUEUE_GOBLIN_GLUETUN_CLIENT"))
	}
	if has[apps.Jackett] {
		refs, known := jackettRefs(ctx, arrs, nil)
		apps.CheckJackett(out, refs, known)
	}
	return nil
}

// vpnPeers are the torrent clients Queue Goblin reads itself, for the Gluetun
// check.
func vpnPeers(rep paths.Report) []apps.Peer {
	var out []apps.Peer
	for _, c := range rep.Clients {
		switch dl.Kind(c.Kind) {
		case dl.QBittorrent, dl.Transmission, dl.Deluge:
			out = append(out, apps.Peer{Kind: c.Kind, Name: c.Name, Up: c.Up, Standby: c.Standby,
				Port: c.ListenPort, Firewalled: c.Firewalled})
		}
	}
	return out
}

// jackettRefs lists Sonarr's and Radarr's indexers for the Jackett check.
// known is false when one of them could not be read, or is down (not in
// arrs): a missing app's indexers must not look like none at all.
func jackettRefs(ctx context.Context, arrs []*arr.Client, down map[string]bool) ([]apps.IndexerRef, bool) {
	if len(down) > 0 {
		return nil, false
	}
	var refs []apps.IndexerRef
	for _, a := range arrs {
		ixs, err := a.Indexers(ctx)
		if err != nil {
			return nil, false
		}
		name := strings.ToUpper(string(a.Flavor())[:1]) + string(a.Flavor())[1:]
		for _, ix := range ixs {
			refs = append(refs, apps.IndexerRef{App: name, Name: ix.Name, BaseURL: ix.BaseURL, Enabled: ix.Enabled})
		}
	}
	return refs, len(arrs) > 0
}

func renderApps(w io.Writer, out []apps.Status) {
	c := trace.Clean
	for _, s := range out {
		fmt.Fprintf(w, "%-4s %s\n", strings.ToUpper(s.Status), c(s.Summary))
		for _, f := range s.Facts {
			fmt.Fprintf(w, "     %s: %s\n", c(f.Label), c(f.Value))
		}
	}
}
