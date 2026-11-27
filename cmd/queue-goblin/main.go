// Command queue-goblin links the *arr apps together and explains where things are
// stuck. It is one binary with subcommands:
//
//	queue-goblin trace [-json] <title...>
//	queue-goblin links [-json] [-v] [-since 24h]
//	queue-goblin stuck [-json]
//	queue-goblin indexers [-json] [-days 7]
//	queue-goblin release [-json] [-app sonarr|radarr] [-profile P] <release name>
//	queue-goblin profiles [-json]
//	queue-goblin library [-json] [-days 7]
//	queue-goblin downloads [-json]
//	queue-goblin requests [-json]
//	queue-goblin setup [-json] [-all]
//	queue-goblin apps [-json]
//	queue-goblin hosts [-json]
//	queue-goblin notify-test
//	queue-goblin digest
//	queue-goblin serve
//	queue-goblin passwd
//	queue-goblin setup-code
//	queue-goblin pairs <command>
//	queue-goblin healthcheck
//	queue-goblin version
//
// Configuration comes from the environment, never from flags, so API keys do
// not appear in process listings:
//
//	QUEUE_GOBLIN_SONARR_URL,   QUEUE_GOBLIN_SONARR_API_KEY   (or QUEUE_GOBLIN_SONARR_API_KEY_FILE)
//	QUEUE_GOBLIN_RADARR_URL,   QUEUE_GOBLIN_RADARR_API_KEY   (or QUEUE_GOBLIN_RADARR_API_KEY_FILE)
//	QUEUE_GOBLIN_PROWLARR_URL, QUEUE_GOBLIN_PROWLARR_API_KEY (or QUEUE_GOBLIN_PROWLARR_API_KEY_FILE)
//
// and the other QUEUE_GOBLIN_* settings in the README.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

const usage = `usage: queue-goblin <command> [flags] [args]

commands:
  trace [-json] <title...>           explain where a title is stuck and why
  links [-json] [-v] [-since 24h]    check every connection between the apps,
                                     in both directions, layer by layer
  stuck [-json]                      every download that needs attention,
                                     grouped by cause, with shared patterns
  indexers [-json] [-days 7]         scoreboard: which indexers deliver, fail,
                                     or are slow (needs Prowlarr)
  release [-json] [-app sonarr|radarr] [-profile P] <release name>
                                     dry run: would Sonarr or Radarr grab this
                                     release, and why (exit 0 yes, 3 no)
  profiles [-json]                   check quality profiles for settings that
                                     can never work
  library [-json] [-days 7]          storage under the root folders, folders
                                     the apps do not know, missing and
                                     below-cutoff counts, what airs soon
  downloads [-json]                  download clients' health, and whether
                                     Sonarr and Radarr can see (and hardlink)
                                     what each client finishes
  requests [-json]                   each Seerr request from approval to the
                                     screen, and Plex's, Jellyfin's or Emby's
                                     scan, counts and connections from the apps
  setup [-json] [-all]               how Sonarr, Radarr and Prowlarr are
                                     configured, against what works and the
                                     TRaSH Guides
  apps [-json]                       supporting apps (Bazarr, Lidarr, Jackett,
                                     FlareSolverr, Gluetun, Autobrr, Tautulli,
                                     Unpackerr, Tdarr, Maintainerr,
                                     Cleanuparr): up, and still connected
  hosts [-json]                      whether each app's Proxmox VM or LXC, or
                                     Docker container, is running
  notify-test                        send one test alert (QUEUE_GOBLIN_NOTIFY_* settings)
  digest                             print this week's digest (the full text);
                                     sends and writes nothing
  serve                              web UI, /metrics and /healthz
                                     (QUEUE_GOBLIN_LISTEN, default 127.0.0.1:8484)
  demo [-listen 127.0.0.1:8485]      try the web UI on invented data: this
                                     machine only, no apps, changes off
  passwd                             set the web UI admin password
  setup-code                         print the running server's one-time
                                     setup code (as Queue Goblin's user or root)
  pairs <command>                    pair the suite's other tools over the
                                     admin socket (as Queue Goblin's user; Linux)
  healthcheck                        ask the running server's /healthz (for
                                     container health checks)
  version                            print Queue Goblin's version (and its commit, when the build had one)
  help                               show this message
`

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	// Settings from before the rename (rename_compat.go): a conflict stops
	// every command before it reads anything; the old names still work.
	getenv, relied, err := startEnv(getenv, environ())
	if err != nil {
		printError(stderr, err)
		return 1
	}
	notice := renameNotice(relied)
	if notice != "" && args[0] != "serve" {
		fmt.Fprintln(stderr, "queue-goblin: notice:", notice)
	}
	// GODEBUG=http2debug makes Go's HTTP/2 code log every header sent and
	// the start of every request body (serve's error log, Go's standard
	// logger, stderr): passwords, form tokens, API keys, webhook URLs.
	// Redaction cannot spot them all (form fields called new or confirm,
	// URL-encoded values), so no command runs with it. Go turns it on for
	// "http2debug=1" or "=2" anywhere in GODEBUG; any mention is refused.
	if strings.Contains(getenv("GODEBUG"), "http2debug") {
		fmt.Fprintln(stderr, "queue-goblin: GODEBUG has http2debug, which makes Go log passwords, keys and tokens. Remove http2debug from GODEBUG and start Queue Goblin again.")
		return 1
	}
	if appCommands[args[0]] {
		// One secret never serves two roles (see keyRoles): every secret
		// is checked before the command builds or calls anything, and the
		// command uses the very values checked.
		reads := newSecretReads(getenv, cliRoles(getenv))
		if err := reads.preload(); err != nil {
			printError(stderr, err)
			return 1
		}
		getenv = reads.get
	}
	switch args[0] {
	case "trace":
		return runTrace(args[1:], getenv, stdout, stderr)
	case "links":
		return runLinks(args[1:], getenv, stdout, stderr, probe.New())
	case "stuck":
		return runStuck(args[1:], getenv, stdout, stderr)
	case "indexers":
		return runIndexers(args[1:], getenv, stdout, stderr)
	case "release":
		return runRelease(args[1:], getenv, stdout, stderr)
	case "profiles":
		return runProfiles(args[1:], getenv, stdout, stderr)
	case "requests":
		return runRequests(args[1:], getenv, stdout, stderr)
	case "notify-test":
		return runNotifyTest(args[1:], getenv, stdout, stderr)
	case "digest":
		return runDigest(args[1:], getenv, stdout, stderr)
	case "downloads":
		return runDownloads(args[1:], getenv, stdout, stderr)
	case "setup":
		return runSetup(args[1:], getenv, stdout, stderr)
	case "apps":
		return runApps(args[1:], getenv, stdout, stderr)
	case "hosts":
		return runHosts(args[1:], getenv, stdout, stderr)
	case "library":
		return runLibrary(args[1:], getenv, stdout, stderr)
	case "serve":
		return runServeNotice(args[1:], getenv, stdout, stderr, notice)
	case "demo":
		return runDemo(args[1:], stdout, stderr)
	case "passwd":
		return runPasswd(args[1:], getenv, os.Stdin, stdout, stderr)
	case "setup-code":
		return runSetupCode(args[1:], getenv, stdout, stderr)
	case "pairs": // s1-wiring: pair_cli.go
		return runPairs(args[1:], getenv, stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version)
		if c := buildCommit(); c != "" {
			fmt.Fprintln(stdout, "commit "+c)
		}
		return 0
	case "healthcheck":
		return runHealthcheck(getenv, stdout, stderr)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "queue-goblin: unknown command %q\n%s", trace.Clean(args[0]), usage)
	return 2
}

// appCommands are the commands that read the apps' settings.
var appCommands = map[string]bool{
	"trace": true, "links": true, "stuck": true, "indexers": true, "release": true, "profiles": true,
	"requests": true, "notify-test": true, "downloads": true, "setup": true, "apps": true, "hosts": true,
	"library": true, "digest": true,
}

func runTrace(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin trace", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if f := flagAfterArgs(args, fs.Args()); f != "" {
		fmt.Fprintf(stderr, "queue-goblin: put %s before the title (or put -- before a title that starts with -)\n", trace.Clean(f))
		return 2
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fmt.Fprintln(stderr, "usage: queue-goblin trace [-json] <title...>")
		return 2
	}

	backends, err := loadBackends(getenv)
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
	out := trace.Run(ctx, backends, query, time.Now())
	code := 0
	if searchIncomplete(out) {
		code = exitLinksWarn
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(stderr, "queue-goblin: cannot write JSON")
			return 1
		}
		return code
	}
	render(stdout, query, out, len(backends))
	return code
}

// searchIncomplete reports that nothing was found while at least one
// service could not be searched, so the title may well exist: unknown, not
// "no match". With no match, every error is a failed search, because the
// other reads only happen for a match.
func searchIncomplete(out trace.Outcome) bool {
	return len(out.Reports) == 0 && len(out.Errors) > 0
}

func loadBackends(getenv func(string) string) ([]trace.Backend, error) {
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		return nil, err
	}
	backends := make([]trace.Backend, 0, len(clients))
	for _, c := range clients {
		backends = append(backends, c)
	}
	return backends, nil
}

// printError writes err to stderr as one "queue-goblin: ..." line, with its
// secrets removed (redact.Error): what a command prints can end up in a log.
func printError(stderr io.Writer, err error) {
	fmt.Fprintln(stderr, "queue-goblin:", redact.Error(err))
}

// loadClients builds a client for each flavor that has a URL or key set.
func loadClients(getenv func(string) string, flavors ...arr.Flavor) ([]*arr.Client, error) {
	var out []*arr.Client
	for _, f := range flavors {
		prefix := "QUEUE_GOBLIN_" + strings.ToUpper(string(f))
		rawURL := getenv(prefix + "_URL")
		key, err := secret(getenv, prefix+"_API_KEY")
		if err != nil {
			return nil, err
		}
		if rawURL == "" && key == "" {
			continue
		}
		c, err := arr.New(f, rawURL, key)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// flagAfterArgs returns the first word left after the flags that looks like
// a flag ("queue-goblin trace show -json"), unless "--" ended the flags. The flag
// package stops at the first word that is not a flag, so such a word would
// silently become part of the title.
func flagAfterArgs(args, rest []string) string {
	if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
		return ""
	}
	for _, a := range rest {
		if len(a) > 1 && a[0] == '-' {
			return a
		}
	}
	return ""
}

// maxSecretFile is the most a key or password file may hold. Keys and
// tokens are short; a mistake such as /dev/zero must not fill memory.
const maxSecretFile = 8 << 10

// warnf prints a configuration warning, such as a key file other users can
// read. While queue-goblin serve runs it is a log line at warn, so it follows
// QUEUE_GOBLIN_LOG_LEVEL and goes where the log goes (serveLog); the other
// commands print it on stderr. Tests replace it.
var warnf = func(format string, args ...any) {
	if logf := serveLog.Load(); logf != nil {
		(*logf)("warn", format, args...)
		return
	}
	fmt.Fprintf(os.Stderr, "queue-goblin: warning: "+format+"\n", args...)
}

// serveLog is queue-goblin serve's log while it runs (see runServeNotice), else nil.
var serveLog atomic.Pointer[func(level, format string, args ...any)]

var warnedFiles sync.Map // key files already warned about

// afterKeyFileStat, set by tests only, runs in secret between its look at
// a *_FILE path and the open, where a file swapped in would land.
var afterKeyFileStat func(path string)

// credentialPath resolves a key file named without a folder (sonarr_key)
// in systemd's credentials folder ($CREDENTIALS_DIRECTORY), where the
// Linux service's encrypted credentials are decrypted for it alone. A path
// with a folder must be a full one: a relative path would be read from
// wherever Queue Goblin runs, and a key pasted into the setting that holds a /
// would be taken for one (and, for the master key, made into a file).
func credentialPath(getenv func(string) string, name, path string) (string, error) {
	if strings.ContainsRune(path, '/') {
		if !strings.HasPrefix(path, "/") && !filepath.IsAbs(path) {
			// The value is never quoted back: it may be a pasted key.
			return "", fmt.Errorf("%s_FILE names a file by a relative path. Give the key file's full path, from /; the setting holds a path, never the key itself", name)
		}
		return path, nil
	}
	dir := getenv("CREDENTIALS_DIRECTORY")
	if dir == "" || path == "." || path == ".." {
		// The value is never quoted back: a key pasted where its file's
		// name belongs would otherwise reach the log.
		return "", fmt.Errorf("%s_FILE names a file without a folder, and there is no systemd credentials folder. Give the key file's full path; the setting holds a path, never the key itself", name)
	}
	return filepath.Join(dir, path), nil
}

// secret reads NAME, or the file named by NAME_FILE (Docker and Kubernetes
// secrets). The file must be a regular file, or a symlink to one, of at most
// 8 KiB; a byte order mark and the space around the value are dropped. A
// value with a line break inside is refused. A file other users can read is
// still used, with one warning. The file is opened without waiting, so a
// named pipe there is refused rather than waited on.
func secret(getenv func(string) string, name string) (string, error) {
	v, _, warn, err := secretFile(getenv, name)
	if warn != nil {
		warn()
	}
	return v, err
}

// secretFile is secret that also returns the file the value came from, as
// it was opened (its FileInfo from the open file, for os.SameFile), or nil
// when the value was set directly, and leaves the warning about a file
// other users can read to its caller (warn, nil for none). A NAME_FILE
// that secretReads answered with readFailed gives that reason as the error.
func secretFile(getenv func(string) string, name string) (string, fs.FileInfo, func(), error) {
	path := getenv(name + "_FILE")
	if reason, ok := strings.CutPrefix(path, readFailed); ok {
		return "", nil, nil, errors.New(reason)
	}
	if path == "" {
		v := getenv(name)
		if strings.ContainsAny(v, "\r\n") {
			return "", nil, nil, fmt.Errorf("%s holds a line break; it must be one line", name)
		}
		return v, nil, nil, nil
	}
	path, err := credentialPath(getenv, name, path)
	if err != nil {
		return "", nil, nil, err
	}
	st, err := os.Stat(path) // follows symlinks, as Kubernetes and systemd do
	if err != nil {
		return "", nil, nil, fmt.Errorf("cannot read %s_FILE", name)
	}
	if !st.Mode().IsRegular() {
		return "", nil, nil, fmt.Errorf("%s_FILE is not a regular file", name)
	}
	if afterKeyFileStat != nil {
		afterKeyFileStat(path)
	}
	// The open file is what counts from here: a named pipe swapped in
	// since the look above is refused, never waited on.
	b, st, err := readRegular(path, maxSecretFile)
	switch {
	case errors.Is(err, errNotRegular):
		return "", nil, nil, fmt.Errorf("%s_FILE is not a regular file", name)
	case errors.Is(err, errTooLarge):
		return "", nil, nil, fmt.Errorf("%s_FILE is larger than 8 KiB; it should hold one key", name)
	case err != nil:
		return "", nil, nil, fmt.Errorf("cannot read %s_FILE", name)
	}
	// Readable by everyone, or by a group that is not Queue Goblin's own (the
	// Linux install gives the files to root and Queue Goblin's group).
	perm := st.Mode().Perm()
	groupRead := perm&0o040 != 0
	if gid, ok := fileGroup(st); ok && gid == os.Getgid() {
		groupRead = false
	}
	// systemd decrypts credentials into a folder only this service can
	// open (0440 root with an ACL for the service), so its modes say nothing.
	if dir := getenv("CREDENTIALS_DIRECTORY"); dir != "" && strings.HasPrefix(path, filepath.Clean(dir)+string(filepath.Separator)) {
		perm, groupRead = 0, false
	}
	var warn func()
	if perm&0o004 != 0 || groupRead {
		warn = func() {
			if _, seen := warnedFiles.LoadOrStore(name+"\x00"+path, true); !seen {
				warnf("other users can read %s_FILE (mode %04o); make it readable by Queue Goblin only, for example with chmod 0400", name, perm)
			}
		}
	}
	v := strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff"))
	if strings.ContainsAny(v, "\r\n") {
		return "", nil, warn, fmt.Errorf("%s_FILE holds more than one line; it must hold one value", name)
	}
	return v, st, warn, nil
}

// render prints the trace; services is how many services were searched.
func render(w io.Writer, query string, out trace.Outcome, services int) {
	c := trace.Clean
	switch {
	case searchIncomplete(out) && len(out.Errors) >= services:
		fmt.Fprintf(w, "The search for %q failed: no configured service could be read.\n", c(query))
	case searchIncomplete(out):
		fmt.Fprintf(w, "No match for %q on the services that could be read; the others could not be searched.\n", c(query))
	case len(out.Reports) == 0:
		fmt.Fprintf(w, "No match for %q on any configured service.\n", c(query))
	}
	for _, r := range out.Reports {
		fmt.Fprintf(w, "\n%s  [%s]  %d/%d files\n", c(trace.DisplayTitle(r.Item)), r.Service, r.Item.Have, r.Item.Total)
		if p, ok := trace.Primary(r.Verdicts); ok {
			fmt.Fprintf(w, "  Bottom line: %s\n", c(p.Summary))
		}
		for _, v := range r.Verdicts {
			fmt.Fprintf(w, "  [%-4s] %-9s %s\n", v.Severity, v.Stage, c(v.Summary))
			for _, e := range v.Evidence {
				fmt.Fprintf(w, "           - %s\n", c(e))
			}
		}
		if len(r.History) > 0 {
			fmt.Fprintln(w, "  Recent history:")
			for _, h := range r.History {
				fmt.Fprintf(w, "    %s  %-24s %s\n", h.Date.Local().Format("2006-01-02 15:04"), c(h.Type), c(h.SourceTitle))
			}
		}
	}
	for _, e := range out.Errors {
		fmt.Fprintf(w, "\nWarning: %s\n", c(e))
	}
}
