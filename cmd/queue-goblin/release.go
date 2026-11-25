package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

const (
	exitWouldGrab    = 0
	exitWouldNotGrab = 3
)

func profileBackends(getenv func(string) string) ([]profile.Backend, error) {
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		return nil, err
	}
	out := make([]profile.Backend, 0, len(clients))
	for _, c := range clients {
		out = append(out, c)
	}
	return out, nil
}

func writeJSON(stdout, stderr io.Writer, v any) bool {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintln(stderr, "queue-goblin: cannot write JSON")
		return false
	}
	return true
}

// runRelease is the profile dry run: what would Sonarr or Radarr do with
// this release name?
func runRelease(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	app := fs.String("app", "", "ask only sonarr or radarr")
	prof := fs.String("profile", "", "judge against this quality profile instead of the item's own")
	sizeText := fs.String("size", "", "the release's size, like 4.2GB or 4.2GiB, to check the size limits")
	proto := fs.String("protocol", "", "usenet or torrent, to check the delay profile exactly")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if f := flagAfterArgs(args, fs.Args()); f != "" {
		fmt.Fprintf(stderr, "queue-goblin: put %s before the release name\n", trace.Clean(f))
		return 2
	}
	name := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if name == "" {
		fmt.Fprintln(stderr, "usage: queue-goblin release [-json] [-app sonarr|radarr] [-profile NAME] [-size 4.2GB] [-protocol usenet|torrent] <release name>")
		return 2
	}
	*app = strings.ToLower(strings.TrimSpace(*app))
	if *app != "" && *app != string(arr.Sonarr) && *app != string(arr.Radarr) {
		fmt.Fprintln(stderr, "queue-goblin: -app must be sonarr or radarr")
		return 2
	}
	size, err := profile.ParseSize(*sizeText)
	if err != nil {
		printError(stderr, err)
		return 2
	}
	if *proto != "" && *proto != profile.Usenet && *proto != profile.Torrent {
		fmt.Fprintln(stderr, "queue-goblin: -protocol must be usenet or torrent")
		return 2
	}
	if err := arr.CheckRelease(name); err != nil {
		printError(stderr, err)
		return 2
	}
	backends, err := profileBackends(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(backends) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no services configured; set QUEUE_GOBLIN_SONARR_URL/QUEUE_GOBLIN_SONARR_API_KEY and/or the RADARR equivalents")
		return 1
	}
	if *app != "" && !hasFlavor(backends, arr.Flavor(*app)) {
		up := strings.ToUpper(*app)
		fmt.Fprintf(stderr, "queue-goblin: %s is not configured; set QUEUE_GOBLIN_%s_URL and QUEUE_GOBLIN_%s_API_KEY (or _FILE)\n", *app, up, up)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out := profile.Run(ctx, backends, profile.Request{Release: name, App: *app, Profile: *prof, Size: size, Protocol: *proto})
	if *asJSON {
		if !writeJSON(stdout, stderr, out) {
			return 1
		}
	} else {
		renderRelease(stdout, out)
	}
	for _, v := range out.Verdicts {
		if v.Decision == profile.Grab || v.Decision == profile.Upgrade {
			return exitWouldGrab
		}
	}
	return exitWouldNotGrab
}

func hasFlavor(backends []profile.Backend, f arr.Flavor) bool {
	for _, b := range backends {
		if b.Flavor() == f {
			return true
		}
	}
	return false
}

var decisionWord = map[profile.Decision]string{
	profile.Grab: "WOULD GRAB", profile.Upgrade: "WOULD UPGRADE", profile.Reject: "WOULD NOT GRAB", profile.Unknown: "CANNOT TELL",
}

var checkWord = map[string]string{profile.Pass: "ok", profile.Fail: "NO", profile.Note: "note", profile.Skip: "?"}

func renderRelease(w io.Writer, out profile.Outcome) {
	for _, v := range out.Verdicts {
		fmt.Fprintf(w, "%s  %s\n", decisionWord[v.Decision], trace.Clean(v.Release))
		fmt.Fprintf(w, "  %s\n", trace.Clean(v.Summary))
		head := "  " + v.Service
		if v.Profile != "" {
			head += ", profile " + trace.Clean(v.Profile)
			if v.WhatIf {
				head += " (what-if)"
			}
		}
		fmt.Fprintf(w, "%s; quality %s, score %d\n", head, trace.Clean(v.Quality), v.Score)
		if len(v.Parts) > 0 {
			var parts []string
			for _, p := range v.Parts {
				parts = append(parts, fmt.Sprintf("%s %+d", trace.Clean(p.Name), p.Score))
			}
			fmt.Fprintf(w, "  formats: %s\n", strings.Join(parts, ", "))
		}
		for _, c := range v.Checks {
			fmt.Fprintf(w, "    %-4s %-14s %s\n", checkWord[c.Status], trace.Clean(c.Name), trace.Clean(c.Detail))
		}
		fmt.Fprintf(w, "  %s\n\n", v.NotChecked)
	}
	for _, e := range out.Errors {
		fmt.Fprintln(w, "note:", trace.Clean(e))
	}
}

// runProfiles is the profile check: settings that can never work.
func runProfiles(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin profiles", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin profiles [-json]")
		return 2
	}
	backends, err := profileBackends(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(backends) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no services configured; set QUEUE_GOBLIN_SONARR_URL/QUEUE_GOBLIN_SONARR_API_KEY and/or the RADARR equivalents")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out := profile.Run(ctx, backends, profile.Request{})
	if *asJSON {
		if !writeJSON(stdout, stderr, out) {
			return 1
		}
	} else {
		renderProfiles(stdout, out)
	}
	switch {
	case profile.Worst(out.Findings) == profile.Fail:
		return exitLinksFail
	case len(out.Errors) > 0 || profile.Worst(out.Findings) == profile.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderProfiles(w io.Writer, out profile.Outcome) {
	var names []string
	for _, p := range out.Profiles {
		names = append(names, p.Service+": "+trace.Clean(p.Name))
	}
	fmt.Fprintf(w, "Checked %d profile(s): %s\n", len(out.Profiles), strings.Join(names, "; "))
	if len(out.Findings) == 0 {
		fmt.Fprintln(w, "No problems found.")
	}
	for _, f := range out.Findings {
		where := f.Service
		if f.Profile != "" {
			where += ", " + trace.Clean(f.Profile)
		}
		fmt.Fprintf(w, "%-4s %s: %s\n", strings.ToUpper(f.Status), where, trace.Clean(f.Summary))
	}
	for _, e := range out.Errors {
		fmt.Fprintln(w, "note:", trace.Clean(e))
	}
}
