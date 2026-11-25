package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/vault"
)

// settingsFile is where the settings saved in the web UI live, sealed with
// the master key, in the data directory.
const settingsFile = "settings.json"

// openVault loads the master key and the saved settings. A missing key
// file is created when its folder allows it. What goes wrong is returned
// as a problem for the Settings page, not as a reason to stop: Queue Goblin still
// runs on its environment.
func openVault(getenv func(string) string, dataDir string, logf func(string, string, ...any)) (*vault.Store, string) {
	store, problem, _ := openVaultKey(getenv, dataDir, logf)
	return store, problem
}

// openVaultKey is openVault that also returns the master key's Mark, for
// the role check (keyRoles): also when the key is refused (its file open to
// other users, or the key pasted in the setting) or the saved settings then
// do not open. It is the zero Mark when no key file was read.
func openVaultKey(getenv func(string) string, dataDir string, logf func(string, string, ...any)) (*vault.Store, string, vault.Mark) {
	path := getenv("QUEUE_GOBLIN_MASTER_KEY_FILE")
	if path == "" {
		return nil, "Queue Goblin has no master key, so it cannot keep app keys here. Set QUEUE_GOBLIN_MASTER_KEY_FILE (see docs/install.md).", vault.Mark{}
	}
	// The setting may hold the key itself, pasted where its file's path
	// belongs: such a value is refused, and no text from here on quotes
	// the path, which names the setting instead.
	if vault.IsKeyText(path) {
		return nil, "QUEUE_GOBLIN_MASTER_KEY_FILE holds a key, not a file's path. Put the key in a file, and set QUEUE_GOBLIN_MASTER_KEY_FILE to that file's full path.", vault.TextMark(path)
	}
	path, err := credentialPath(getenv, "QUEUE_GOBLIN_MASTER_KEY", path)
	if err != nil {
		return nil, err.Error() + ".", vault.Mark{}
	}
	unquoted := func(err error) string {
		msg := strings.ReplaceAll(err.Error(), "the master key file "+path, "the file QUEUE_GOBLIN_MASTER_KEY_FILE names")
		return strings.ReplaceAll(msg, path, "QUEUE_GOBLIN_MASTER_KEY_FILE's file")
	}
	// A key in systemd's credentials folder is made by the installer, never
	// here: that folder is read-only, and a new key would lose every saved
	// setting.
	inCreds := strings.HasPrefix(path, "/run/credentials/")
	if dir := getenv("CREDENTIALS_DIRECTORY"); dir != "" && strings.HasPrefix(path, filepath.Clean(dir)+"/") {
		inCreds = true
	}
	key, mk, created, err := vault.LoadKeyFile(path, !inCreds)
	if err != nil {
		logf("error", "cannot use the master key (%s)", unquoted(err))
		if inCreds {
			return nil, "systemd did not hand Queue Goblin its master key. Run the installer again (sudo ./install.sh).", mk
		}
		return nil, "Queue Goblin cannot use its master key: " + unquoted(err) + ".", mk
	}
	if created {
		logf("info", "created a new master key in the file QUEUE_GOBLIN_MASTER_KEY_FILE names; keep it apart from the data directory, and back it up")
	}
	store, err := vault.Open(filepath.Join(dataDir, settingsFile), key)
	switch {
	case errors.Is(err, vault.ErrOtherKey):
		logf("error", "%s was saved with another master key", settingsFile)
		return nil, "The saved settings were sealed with another master key. Put the original key back, or move " + settingsFile + " aside to start again.", mk
	case err != nil:
		logf("error", "saved settings: %v", err)
		return nil, "Queue Goblin cannot read its saved settings: " + err.Error() + ".", mk
	}
	return store, "", mk
}

// settingsBackend serves the Settings page. Settings from the environment
// win, one app at a time; the rest come from the sealed store. It keeps
// the names of the settings the environment sets, never their values, and
// prints only its name (String, GoString, Format, LogValue).
type settingsBackend struct {
	mu       sync.Mutex
	getenv   func(string) string // the process environment
	envNames []string            // the names the environment sets (environNames)
	store    *vault.Store        // nil when settings cannot be kept here
	problem  string
	// apply rebuilds what Queue Goblin reads from the new settings and takes a
	// fresh look; it fails, changing nothing, when they do not build.
	apply func(getenv func(string) string) error
	// roles: no app's secret may be the master key or the read token. A
	// test or save that would make one so is refused before any call.
	roles keyRoles
	// digest is the weekly digest's Settings note; nil or "" when off.
	digest func() string
	// digestNoDest reports that the digest is on with no alert destination.
	digestNoDest func() bool
}

// effective is the getenv every loader uses.
func (b *settingsBackend) effective() func(string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.effectiveLocked(nil)
}

func (b *settingsBackend) effectiveLocked(values map[string]string) func(string) string {
	if values == nil {
		values = map[string]string{}
		if b.store != nil {
			values = b.store.Values()
		}
	}
	return vault.Overlay(b.getenv, values)
}

// appPrefix is the settings prefix for an app on the Settings page.
func appPrefix(app string) string { return strings.ToUpper(app) }

func specFields(app string) []server.SettingField {
	for _, a := range server.Catalog {
		if a.ID == app {
			return a.Fields
		}
	}
	return nil
}

func (b *settingsBackend) State() server.SettingsState {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := server.SettingsState{Writable: b.store != nil, Problem: b.problem, Apps: map[string]server.AppState{}}
	if b.digest != nil {
		st.Digest = b.digest()
	}
	if b.digestNoDest != nil {
		st.DigestNoDest = st.Digest != "" && b.digestNoDest()
	}
	fromEnv := vault.FromEnv(b.getenv, b.envNames)
	saved := map[string]string{}
	if b.store != nil {
		saved = b.store.Values()
	}
	for _, spec := range server.Catalog {
		prefix := appPrefix(spec.ID)
		as := server.AppState{Values: map[string]string{}, SecretSet: map[string]bool{}}
		for _, f := range spec.Fields {
			var val string
			var set bool
			if fromEnv[prefix] {
				as.Source = "env"
				val = b.getenv(f.Name)
				set = val != "" || b.getenv(f.Name+"_FILE") != ""
			} else if v, ok := saved[f.Name]; ok {
				as.Source = "ui"
				val, set = v, true
			}
			if f.Kind == "secret" {
				as.SecretSet[f.Name] = set
			} else if val != "" {
				as.Values[f.Name] = val
			}
		}
		st.Apps[spec.ID] = as
	}
	return st
}

// mergedLocked is an app's saved settings with the typed ones on top: a
// secret not typed keeps the saved one, but only while the address (for
// Proxmox, also the pinned certificate) is the one it was saved with; one
// typed empty (the Settings page's "Forget the saved one") drops it. When
// the typed address differs, the saved secrets are left out, and retype
// says what changed if one of them was not typed again: a saved key or
// password never goes anywhere new, not even in a test (which needs no
// admin password).
func (b *settingsBackend) mergedLocked(app string, typed map[string]string) (values map[string]string, retype string) {
	saved := map[string]string{}
	if b.store != nil {
		for k, v := range b.store.Values() {
			if vault.AppOf(k) == appPrefix(app) {
				saved[k] = v
			}
		}
	}
	spec := server.AppSpec{ID: app, Fields: specFields(app)}
	moved := spec.Moved(saved, typed)
	values = map[string]string{}
	for k, v := range saved {
		if moved != "" && (vault.IsSecret(k) || isSecretSetting(spec, k)) {
			if _, ok := typed[k]; !ok {
				retype = moved
			}
			continue
		}
		values[k] = v
	}
	for k, v := range typed {
		values[k] = v
	}
	return values, retype
}

func isSecretSetting(spec server.AppSpec, name string) bool {
	for _, f := range spec.Fields {
		if f.Name == name {
			return f.Kind == "secret"
		}
	}
	return false
}

// Test reads the app once. A saved secret that would go to a new address
// is refused before any call, as Rejected: nothing is read, so the page
// says only to type it again.
func (b *settingsBackend) Test(ctx context.Context, app string, typed map[string]string) (string, error) {
	b.mu.Lock()
	values, retype := b.mergedLocked(app, typed)
	b.mu.Unlock()
	if retype != "" {
		return "", server.Rejected{Reason: server.RetypeMessage(retype)}
	}
	if reason := b.roles.refuse(app, values); reason != "" {
		return "", server.Rejected{Reason: reason}
	}
	only := func(name string) string { return values[name] }
	msg, err := testApp(ctx, app, only)
	if err != nil {
		return "", errors.New(plainError(kindTitle(app), redact.Text(err.Error())))
	}
	return msg, nil
}

// plainError says what a failed test means, in a sentence; the details
// follow in brackets.
func plainError(name, raw string) string {
	low := strings.ToLower(raw)
	var say string
	switch {
	case name == "Docker" && strings.Contains(low, "http 403"):
		// Docker has no key: a 403 comes from the socket proxy.
		say = "The socket proxy refused the call: it must allow GET /containers/json and /version."
	case name == "SABnzbd" && strings.Contains(low, "external internet access denied"):
		// SABnzbd checks the caller's address before the key (see
		// dl.sabRefusedBeforeKey): the key may well be right.
		say = "SABnzbd blocked this address before checking the key. Add Queue Goblin's address to SABnzbd Config → Special → local_ranges (or check the reverse proxy's X-Forwarded-For)."
	case name == "SABnzbd" && strings.Contains(low, "hostname verification failed"):
		say = "SABnzbd refused the host name in the address before checking the key. Add that name to SABnzbd Config → Special → host_whitelist, or use SABnzbd's IP address."
	case strings.Contains(low, "http 401"), strings.Contains(low, "http 403"), strings.Contains(low, "key was refused"),
		strings.Contains(low, "token was refused"):
		say = name + " refused the key or password."
	case strings.Contains(low, "connection refused"):
		say = "Nothing answered at that address. Check the host and port, and that " + name + " is running."
	case strings.Contains(low, "no such host"), strings.Contains(low, "does not resolve"):
		say = "That host name does not resolve from Queue Goblin."
	case strings.Contains(low, "deadline exceeded"), strings.Contains(low, "timeout"), strings.Contains(low, "timed out"):
		say = "No answer from that address in time."
	case strings.Contains(low, "x509"), strings.Contains(low, "certificate"):
		say = "Queue Goblin does not trust its HTTPS certificate."
	case strings.Contains(low, "http 404"):
		say = "That address answers, but not as " + name + ". Check the address, including any URL base."
	default:
		return raw
	}
	return say + " (" + raw + ")"
}

func (b *settingsBackend) Save(ctx context.Context, app string, typed map[string]string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.store == nil {
		return errors.New(strings.TrimSuffix(b.problem, "."))
	}
	values, retype := b.mergedLocked(app, typed)
	if retype != "" {
		return server.Rejected{Reason: server.RetypeMessage(retype)}
	}
	if reason := b.roles.refuse(app, values); reason != "" {
		return server.Rejected{Reason: reason}
	}
	set := map[string]string{}
	var remove []string
	for _, f := range specFields(app) {
		if v := values[f.Name]; v != "" {
			set[f.Name] = v
		} else if _, saved := b.store.Values()[f.Name]; saved {
			remove = append(remove, f.Name)
		}
	}
	// Build with the new settings first: what does not build is not saved.
	all := b.store.Values()
	for _, k := range remove {
		delete(all, k)
	}
	for k, v := range set {
		all[k] = v
	}
	if err := b.apply(b.effectiveLocked(all)); err != nil {
		return server.Rejected{Reason: b.notBuilt(app, all, err)}
	}
	return b.store.Apply(set, remove)
}

// notBuilt says, for the Settings page, why settings that were about to be
// saved do not build. The caller holds b.mu.
func (b *settingsBackend) notBuilt(app string, saved map[string]string, err error) string {
	if errors.Is(err, errOneMediaServer) {
		fromEnv := vault.FromEnv(b.getenv, b.envNames)
		for _, other := range []string{"jellyfin", "plex", "emby"} {
			name := "QUEUE_GOBLIN_" + appPrefix(other) + "_URL"
			switch {
			case other == app:
			case fromEnv[appPrefix(other)] && b.getenv(name) != "":
				return fmt.Sprintf("Queue Goblin watches one media server, and %s is set in Queue Goblin's environment. Remove it there first.", kindTitle(other))
			case saved[name] != "":
				return fmt.Sprintf("Queue Goblin watches one media server, and %s is already set up. Remove %s first, then save %s.",
					kindTitle(other), kindTitle(other), kindTitle(app))
			}
		}
		return "Queue Goblin watches one media server: remove the other one first."
	}
	return redact.Text(err.Error())
}

func (b *settingsBackend) Remove(ctx context.Context, app string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.store == nil {
		return errors.New(strings.TrimSuffix(b.problem, "."))
	}
	var remove []string
	all := b.store.Values()
	for k := range all {
		if vault.AppOf(k) == appPrefix(app) {
			remove = append(remove, k)
			delete(all, k)
		}
	}
	sort.Strings(remove)
	if err := b.store.Apply(nil, remove); err != nil {
		return err
	}
	return b.apply(b.effectiveLocked(all))
}

// testApp reads one app once with only its own settings and says what
// answered. It makes the same read-only calls as a check.
func testApp(ctx context.Context, app string, getenv func(string) string) (string, error) {
	switch app {
	case "sonarr", "radarr", "prowlarr":
		cs, err := loadClients(getenv, arr.Flavor(app))
		if err != nil {
			return "", err
		}
		if len(cs) == 0 {
			return "", errors.New("the address is missing")
		}
		st, err := cs[0].Status(ctx)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s answered.", orTitle(st.AppName, app), st.Version), nil
	case "sabnzbd", "nzbget", "qbittorrent", "transmission", "deluge":
		cs, err := loadDownloadClients(getenv)
		if err != nil {
			return "", err
		}
		if len(cs) == 0 {
			return "", errors.New("the address is missing")
		}
		st, err := cs[0].Read(ctx)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s answered: %d in the queue.", kindTitle(app), st.Version, st.Queued), nil
	case "seerr", "plex", "jellyfin", "emby":
		m, err := loadMedia(getenv)
		if err != nil {
			return "", err
		}
		if m.seerr != nil {
			st, err := m.seerr.Read(ctx)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Seerr %s answered: %d requests.", st.Version, st.Counts.Total), nil
		}
		if m.server != nil {
			st, err := m.server.Read(ctx)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s %s answered: %d libraries.", st.Name, st.Version, len(st.Libraries)), nil
		}
		return "", errors.New("the address is missing")
	case "proxmox", "docker":
		hc, err := loadHosts(getenv)
		if err != nil {
			return "", err
		}
		r := readHosts(ctx, hc, nil)
		if r == nil {
			return "", errors.New("the address is missing")
		}
		src, name := r.Proxmox, "Proxmox"
		if app == "docker" {
			src, name = r.Docker, "Docker"
		}
		if src == nil {
			return "", errors.New("the address is missing")
		}
		if app == "docker" {
			return dockerTested(src)
		}
		if src.Error != "" {
			return "", errors.New(src.Error)
		}
		return fmt.Sprintf("%s %s answered: %d seen.", name, src.Version, src.Seen), nil
	case "notify":
		n, err := loadNotifier(getenv)
		if err != nil {
			return "", err
		}
		if n == nil {
			return "", errors.New("the address is missing")
		}
		if err := n.Test(ctx); err != nil {
			return "", err
		}
		return "A test alert was sent to " + n.Describe() + ".", nil
	}
	cs, err := loadApps(getenv)
	if err != nil {
		return "", err
	}
	for _, c := range cs {
		if string(c.Kind()) == app {
			st := c.Read(ctx)
			if !st.Up {
				return "", errors.New(strings.TrimSuffix(st.Summary, "."))
			}
			return fmt.Sprintf("%s %s answered.", st.Name, st.Version), nil
		}
	}
	if apps.Kind(app).Title() != "" {
		return "", errors.New("the address is missing")
	}
	return "", fmt.Errorf("unknown app %q", app)
}

// dockerTested is the Settings test result for Docker: what answered, and
// what the socket proxy self-test found. It names calls and counts only,
// never a container's data (the self-test reads no answer but the first KiB
// of a 404 or 500). A self-test that did not run, or could not finish, says so: it
// is never shown as a pass.
func dockerTested(src *hosts.Source) (string, error) {
	if src.Error != "" {
		// The self-test runs only once Docker has been read.
		return "", errors.New(src.Error + "; proxy: could not tell")
	}
	found := "Docker"
	if src.Version != "" {
		found += " " + src.Version
	}
	found += fmt.Sprintf(" answered: %d seen", src.Seen)
	switch p := src.Proxy; {
	case p == nil:
		return found + "; proxy: could not tell.", nil
	case p.Status == hosts.OK:
		return found + "; proxy ok: inspect, logs, archive and export are refused.", nil
	case p.Status == hosts.Unknown:
		return found + "; proxy: could not tell. " + p.Summary, nil
	default:
		return found + ". Warning: " + p.Summary, nil
	}
}

func orTitle(name, app string) string {
	if name != "" {
		return name
	}
	return kindTitle(app)
}

func kindTitle(app string) string {
	for _, a := range server.Catalog {
		if a.ID == app {
			return a.Name
		}
	}
	return app
}

// environNames gives the names of the variables in env (as os.Environ
// writes them, NAME=value), never their values: the Settings page needs
// only which apps the environment sets.
func environNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return names
}

// String gives "settingsBackend".
func (b *settingsBackend) String() string { return "settingsBackend" }

// GoString gives the same as String.
func (b *settingsBackend) GoString() string { return b.String() }

// Format gives the same as String for every verb and flag.
func (b *settingsBackend) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, b.String()) }

// LogValue gives the same as String in log/slog.
func (b *settingsBackend) LogValue() slog.Value { return slog.StringValue(b.String()) }
