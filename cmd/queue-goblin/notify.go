package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/notify"
)

// loadNotifier reads the alert settings; nil when QUEUE_GOBLIN_NOTIFY_URL is unset.
//
//	QUEUE_GOBLIN_NOTIFY_URL          ntfy topic URL, Gotify server, Discord or JSON webhook URL
//	QUEUE_GOBLIN_NOTIFY_KIND         ntfy (default), gotify, discord, webhook
//	QUEUE_GOBLIN_NOTIFY_TOKEN(_FILE) ntfy access token or Gotify app token
//	QUEUE_GOBLIN_NOTIFY_MIN          warn (default), fail, or unknown
//	QUEUE_GOBLIN_NOTIFY_CHANGES=1    also send version and setting changes (1/true/yes/on)
//	QUEUE_GOBLIN_NOTIFY_BRIEF        1: counts only, no names, paths or links; 0: full
//	                           messages (a warning at start and on each save
//	                           when the destination is outside the LAN);
//	                           unset: brief when the destination is outside
//	                           the LAN, full on it
//	QUEUE_GOBLIN_NOTIFY_MAX_PER_HOUR default 12 (a new failure still arrives past it,
//	                           as a summary)
//	QUEUE_GOBLIN_PUBLIC_URL          Queue Goblin's own address, for a link in each alert
func loadNotifier(getenv func(string) string) (*notify.Notifier, error) {
	raw := getenv("QUEUE_GOBLIN_NOTIFY_URL")
	if raw == "" {
		return nil, nil
	}
	tok, err := secret(getenv, "QUEUE_GOBLIN_NOTIFY_TOKEN")
	if err != nil {
		return nil, err
	}
	changes, err := envBool(getenv, "QUEUE_GOBLIN_NOTIFY_CHANGES")
	if err != nil {
		return nil, err
	}
	brief, err := envBool(getenv, "QUEUE_GOBLIN_NOTIFY_BRIEF")
	if err != nil {
		return nil, err
	}
	// Unset, the destination decides (its name looked up once, on first
	// use, never here: Settings calls this while it holds its lock).
	auto := strings.TrimSpace(getenv("QUEUE_GOBLIN_NOTIFY_BRIEF")) == ""
	cfg := notify.Config{Kind: getenv("QUEUE_GOBLIN_NOTIFY_KIND"), URL: hidden.New(raw), Token: hidden.New(tok), Min: getenv("QUEUE_GOBLIN_NOTIFY_MIN"),
		Changes: changes, Brief: brief, BriefOutsideLAN: auto, Link: getenv("QUEUE_GOBLIN_PUBLIC_URL")}
	if v := getenv("QUEUE_GOBLIN_NOTIFY_MAX_PER_HOUR"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 120 {
			return nil, fmt.Errorf("QUEUE_GOBLIN_NOTIFY_MAX_PER_HOUR must be 1 to 120")
		}
		cfg.MaxPerHour = n
	}
	return notify.New(cfg)
}

// alertLine says, for the log, where alerts go, how much they say and why.
// It names the destination by kind and host only: never the path, topic or
// token.
func alertLine(n *notify.Notifier) string {
	if n == nil {
		return "alerts are off"
	}
	return "alerts go to " + n.Describe() + ": " + alertMode(n)
}

// logAlertLine logs alertLine: as a warning while full messages go to a
// destination outside the LAN (design D7: an opt-in that stays visible
// while it is on), otherwise as information. It can look the destination's
// name up, for at most 3 s: never call it while holding the settings lock.
func logAlertLine(logf func(string, string, ...any), n *notify.Notifier) {
	line := alertLine(n) // looks the name up first, when needed
	level := "info"
	if n.FullOutsideLAN() {
		level = "warn"
	}
	logf(level, "%s", line)
}

// alertMode says how much alerts say, and why.
func alertMode(n *notify.Notifier) string {
	m := n.Mode()
	switch {
	case !m.Auto && m.Brief:
		return "brief messages (counts only), as QUEUE_GOBLIN_NOTIFY_BRIEF is on"
	case !m.Auto && m.Outside:
		return "full messages, as QUEUE_GOBLIN_NOTIFY_BRIEF is off, to a destination outside the LAN (" + m.Where +
			"): names, paths and links leave the LAN. Unset QUEUE_GOBLIN_NOTIFY_BRIEF to send counts only"
	case !m.Auto:
		return "full messages, as QUEUE_GOBLIN_NOTIFY_BRIEF is off (on the LAN: " + m.Where + ")"
	case m.Brief:
		return "brief messages (counts only, no names, paths or links), because it is outside the LAN (" + m.Where +
			"); QUEUE_GOBLIN_NOTIFY_BRIEF=0 sends full ones"
	}
	return "full messages, because it is on the LAN (" + m.Where + "); QUEUE_GOBLIN_NOTIFY_BRIEF=1 sends counts only"
}

func runNotifyTest(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin notify-test   (sends one test alert with the QUEUE_GOBLIN_NOTIFY_* settings)")
		return 2
	}
	n, err := loadNotifier(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if n == nil {
		fmt.Fprintln(stderr, "queue-goblin: set QUEUE_GOBLIN_NOTIFY_URL first (see README, Alerts)")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := n.Test(ctx); err != nil {
		printError(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Test alert sent to %s.\nAlerts use %s.\n", n.Describe(), alertMode(n))
	return 0
}
