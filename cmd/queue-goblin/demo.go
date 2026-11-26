package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/UnixDaemon12/queue-goblin/internal/demo"
)

// runDemo is `queue-goblin demo`: the web UI over invented data, on this
// machine only (internal/demo). It reads no QUEUE_GOBLIN_* setting, no key
// and no data directory, and calls no app.
func runDemo(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", demo.DefaultListen, "where to listen: 127.0.0.1:PORT or [::1]:PORT only")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin demo [-listen 127.0.0.1:8485]   (the web UI over invented data; changes are off)")
		return 2
	}
	logf, err := newLogger(stderr, "warn")
	if err != nil {
		printError(stderr, err)
		return 1
	}
	// The same stop signals as serve: Ctrl-C, SIGTERM and SIGHUP (a closed
	// terminal), so the temporary folder is removed on each.
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals(signal.Ignored(syscall.SIGHUP))...)
	defer stop()
	if err := demo.Run(ctx, demo.Options{Listen: *listen, Version: version, Logf: logf}, stdout); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}
