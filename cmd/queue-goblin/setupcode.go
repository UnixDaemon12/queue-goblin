package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

// setupSweepEvery is how often serve looks at the setup code while setup is
// open: a code past its 60 minutes is replaced within this time, and a
// password set with queue-goblin passwd closes setup within it. Once setup is
// over, nothing runs.
const setupSweepEvery = 10 * time.Second

// Tests only: the server's clock (nil is time.Now), the sweep's ticks, and
// the user queue-goblin setup-code runs as.
var (
	serveNow   func() time.Time
	setupTicks = func() (<-chan time.Time, func()) {
		t := time.NewTicker(setupSweepEvery)
		return t.C, t.Stop
	}
	geteuid = os.Geteuid
)

// printSetupCode prints the setup code line, whatever QUEUE_GOBLIN_LOG_LEVEL
// says, as the setup page tells people to look for it in the log (GUI
// platforms show nothing else). Not through logf, whose redaction must
// never get a chance to touch the code. Each new code prints the same line
// again, so the newest line holds the code that works.
func printSetupCode(w io.Writer, code string) {
	log.New(w, "", log.LstdFlags).Printf("%-5s No admin password yet. Open the web UI and enter this one-time setup code: %s (valid for %d minutes)",
		"info", code, int(server.SetupCodeLifetime/time.Minute))
}

// keepSetupCode runs the setup code's sweep at each tick while setup is
// open (see server.SweepSetupCode) and prints each fresh code with
// announce. It returns once setup is over, or when ctx ends.
func keepSetupCode(ctx context.Context, srv *server.Server, announce func(code string)) {
	tick, stop := setupTicks()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			fresh, open := srv.SweepSetupCode()
			if !open {
				return
			}
			if fresh != "" {
				announce(fresh)
			}
		}
	}
}

// setupCodeRE is what a setup code looks like: auth.Token's URL-safe
// base64, without padding.
var setupCodeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// runSetupCode prints the setup code that a running serve keeps in
// setup-code in its data directory (QUEUE_GOBLIN_DATA_DIR, with serve's default),
// alone on one line, for people with a terminal on the server. It runs as
// root or as the file's owner (Queue Goblin's user).
func runSetupCode(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin setup-code   (prints the setup code of the Queue Goblin that runs on QUEUE_GOBLIN_DATA_DIR; run it as Queue Goblin's user or root)")
		return 2
	}
	dir, dirNotice, err := dataDirFor(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if dirNotice != "" {
		fmt.Fprintln(stderr, "queue-goblin: notice:", dirNotice)
	}
	code, err := readSetupCode(dir)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, code)
	return 0
}

// readSetupCode reads and checks dir's setup code file. With an admin
// password file in any form, setup is over and no code is shown. The file
// must be a regular file (a link is not followed, and anything else is
// never opened), opened without waiting, of at most 256 bytes, that its
// group and other users can neither read nor write, owned by the user this
// runs as unless that is root, and holding one setup code and a line break.
// The errors never hold the file's text.
func readSetupCode(dir string) (string, error) {
	if _, err := os.Lstat(auth.HashPath(dir)); err == nil {
		return "", errors.New("setup is over: an admin password is set. Sign in with it, or run queue-goblin passwd to choose a new one")
	}
	path := server.SetupCodePath(dir)
	none := fmt.Errorf("there is no setup code in %s: Queue Goblin is not running, or its data directory is another one (set QUEUE_GOBLIN_DATA_DIR)", dir)
	denied := fmt.Errorf("cannot read %s: run this as Queue Goblin's user or as root", path)
	notCode := fmt.Errorf("%s does not hold a setup code; Queue Goblin writes one line there. Remove it and restart Queue Goblin for a new one", path)
	li, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", none
	case errors.Is(err, fs.ErrPermission):
		return "", denied
	case err != nil:
		return "", fmt.Errorf("cannot read %s", path)
	case li.Mode()&fs.ModeSymlink != 0:
		return "", fmt.Errorf("%s is a link; Queue Goblin writes a plain file there. Remove it and restart Queue Goblin for a new code", path)
	case !li.Mode().IsRegular():
		return "", notCode
	}
	b, fi, err := server.ReadSetupCodeFile(path)
	defer clear(b)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", none
	case errors.Is(err, fs.ErrPermission):
		return "", denied
	case err != nil && fi != nil:
		return "", notCode
	case err != nil:
		return "", fmt.Errorf("cannot read %s", path)
	case !os.SameFile(li, fi):
		return "", fmt.Errorf("%s changed while it was read; try again", path)
	}
	if perm := fi.Mode().Perm(); perm&0o066 != 0 {
		return "", fmt.Errorf("%s can be read or changed by other users (mode %04o), so its code may be known; Queue Goblin writes it 0600. Remove it and restart Queue Goblin for a new code", path, perm)
	}
	uid, ok := fileOwner(fi)
	if !ok {
		return "", fmt.Errorf("cannot tell who owns %s on this system; take the setup code from Queue Goblin's log", path)
	}
	if euid := geteuid(); euid != 0 && euid != uid {
		return "", fmt.Errorf("%s belongs to another user: run this as that user (Queue Goblin's) or as root", path)
	}
	code, rest, found := strings.Cut(string(b), "\n")
	if !found || rest != "" || !setupCodeRE.MatchString(code) {
		return "", notCode
	}
	return code, nil
}
