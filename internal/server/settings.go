package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
)

// SettingsBackend is how the web UI reads and changes app settings.
// cmd/queue-goblin provides it; nil hides the Settings page.
type SettingsBackend interface {
	State() SettingsState
	// Test reads the app once with these settings (a secret left empty
	// means the saved one) and says what it found.
	Test(ctx context.Context, app string, values map[string]string) (string, error)
	// Save stores the settings (encrypted) and applies them at once.
	Save(ctx context.Context, app string, values map[string]string) error
	Remove(ctx context.Context, app string) error
}

// Rejected is a Test or Save refused because of the settings themselves
// (they do not build, or a saved key would go somewhere new): the admin can
// fix it, so the page says why with a 400, not a 500. A Test refused so has
// read nothing, and Save anyway would be refused alike, so the page shows
// only the reason.
type Rejected struct{ Reason string }

func (e Rejected) Error() string { return e.Reason }

// SettingsState is what the page may show: never a secret's value.
type SettingsState struct {
	Writable bool   // settings can be saved here (a master key is loaded)
	Problem  string // why not, when they cannot
	Apps     map[string]AppState
	// Digest is the weekly digest's note (QUEUE_GOBLIN_DIGEST); "" when it is off.
	Digest string
	// DigestNoDest: the digest is on but no alert destination is set, so
	// nothing will be sent; the note shows as a warning.
	DigestNoDest bool
}

// AppState is one app's settings as the page may show them.
type AppState struct {
	Source    string            // "env" (read-only here), "ui", or "" when not set up
	Values    map[string]string // settings that are not secret
	SecretSet map[string]bool   // which secrets are saved
}

// SettingField is one input on an app's form.
type SettingField struct {
	Name        string // the setting, e.g. QUEUE_GOBLIN_SONARR_URL
	Label       string
	Kind        string // url, text, secret or select
	Placeholder string
	Options     []string
	Optional    bool
	Help        string // one or two plain sentences between the label and the input, when it needs them
	// Destination: where the app's keys and passwords go (its address, or
	// Proxmox's pinned certificate). When it changes, the saved ones, and
	// those kept from a test, stay behind and must be typed again.
	Destination bool
}

// AppSpec is one app the Settings page can set up.
type AppSpec struct {
	ID     string // lower-case, e.g. sonarr
	Name   string
	Group  string
	Where  string // where the app keeps the key or password
	Fields []SettingField
}

// Moved says what changed of where the app's keys and passwords go, from
// before to typed: "address", "certificate fingerprint", or "" when
// nothing did. A field not typed keeps its value from before. A key or
// password goes only where it was saved or tested: never somewhere new,
// not even in a test.
func (a AppSpec) Moved(before, typed map[string]string) string {
	for _, f := range a.Fields {
		if v, ok := typed[f.Name]; f.Destination && ok && v != before[f.Name] {
			if f.Kind == "url" || f.Kind == "secret" {
				return "address"
			}
			return "certificate fingerprint"
		}
	}
	return ""
}

// RetypeMessage says that the keys, tokens and passwords kept for an app
// stay behind because what changed (Moved) is a new place to send them. It
// is the one sentence for a saved secret and one kept from a test.
func RetypeMessage(moved string) string {
	return "The " + moved + " changed: type the key, token or password again. A saved one never goes anywhere new."
}

func urlField(id, example string) SettingField {
	return SettingField{Name: "QUEUE_GOBLIN_" + strings.ToUpper(id) + "_URL", Label: "Address", Kind: "url", Placeholder: example, Destination: true}
}

func keyField(id string) SettingField {
	return SettingField{Name: "QUEUE_GOBLIN_" + strings.ToUpper(id) + "_API_KEY", Label: "API key", Kind: "secret"}
}

func userField(id string, optional bool) SettingField {
	return SettingField{Name: "QUEUE_GOBLIN_" + strings.ToUpper(id) + "_USER", Label: "User name", Kind: "text", Optional: optional}
}

func passField(id string, optional bool) SettingField {
	return SettingField{Name: "QUEUE_GOBLIN_" + strings.ToUpper(id) + "_PASSWORD", Label: "Password", Kind: "secret", Optional: optional}
}

func keyed(id, name, group, where, example string) AppSpec {
	return AppSpec{ID: id, Name: name, Group: group, Where: where, Fields: []SettingField{urlField(id, example), keyField(id)}}
}

// The groups, in the order shown.
const (
	groupArr     = "Sonarr, Radarr and Prowlarr"
	groupClients = "Download clients"
	groupMedia   = "Requests and media server"
	groupApps    = "Supporting apps"
	groupHosts   = "Where apps run"
	groupAlerts  = "Alerts"
)

var settingGroups = []string{groupArr, groupClients, groupMedia, groupApps, groupHosts, groupAlerts}

// whereNoKey is the Where of an app with no key or password: its page says
// "No key needed." instead of where to find one.
const whereNoKey = "it has no key"

// Catalog is every app the Settings page can set up.
var Catalog = []AppSpec{
	keyed("sonarr", "Sonarr", groupArr, "Settings → General → API Key", "http://sonarr.lan:8989"),
	keyed("radarr", "Radarr", groupArr, "Settings → General → API Key", "http://radarr.lan:7878"),
	keyed("prowlarr", "Prowlarr", groupArr, "Settings → General → API Key", "http://prowlarr.lan:9696"),

	keyed("sabnzbd", "SABnzbd", groupClients, "Config → General → API Key", "http://sabnzbd.lan:8080"),
	{ID: "nzbget", Name: "NZBGet", Group: groupClients, Where: "Settings → Security: the restricted user is enough",
		Fields: []SettingField{urlField("nzbget", "http://nzbget.lan:6789"), userField("nzbget", false), passField("nzbget", false)}},
	{ID: "qbittorrent", Name: "qBittorrent", Group: groupClients, Where: "Tools → Options → Web UI",
		Fields: []SettingField{urlField("qbittorrent", "http://qbittorrent.lan:8080"), userField("qbittorrent", false), passField("qbittorrent", false)}},
	{ID: "transmission", Name: "Transmission", Group: groupClients, Where: "its RPC user name and password, if it has one",
		Fields: []SettingField{urlField("transmission", "http://transmission.lan:9091"), userField("transmission", true), passField("transmission", true)}},
	{ID: "deluge", Name: "Deluge", Group: groupClients, Where: "its web UI password",
		Fields: []SettingField{urlField("deluge", "http://deluge.lan:8112"), passField("deluge", false)}},

	keyed("seerr", "Seerr", groupMedia, "Settings → General → API Key (Jellyseerr and Overseerr too)", "http://seerr.lan:5055"),
	{ID: "plex", Name: "Plex", Group: groupMedia, Where: "open any item → Get Info → View XML: the X-Plex-Token in the address",
		Fields: []SettingField{urlField("plex", "http://plex.lan:32400"), {Name: "QUEUE_GOBLIN_PLEX_TOKEN", Label: "Token", Kind: "secret"}}},
	keyed("jellyfin", "Jellyfin", groupMedia, "Dashboard → API Keys → add one named queue-goblin", "http://jellyfin.lan:8096"),
	keyed("emby", "Emby", groupMedia, "its server settings → API Keys → New API Key", "http://emby.lan:8096"),

	keyed("bazarr", "Bazarr", groupApps, "Settings → General → API Key", "http://bazarr.lan:6767"),
	keyed("lidarr", "Lidarr", groupApps, "Settings → General → API Key", "http://lidarr.lan:8686"),
	keyed("jackett", "Jackett", groupApps, "the API key at the top of its dashboard", "http://jackett.lan:9117"),
	{ID: "flaresolverr", Name: "FlareSolverr", Group: groupApps, Where: whereNoKey,
		Fields: []SettingField{urlField("flaresolverr", "http://flaresolverr.lan:8191")}},
	{ID: "gluetun", Name: "Gluetun", Group: groupApps, Where: "a control-server role that may only read (see the README)",
		Fields: []SettingField{urlField("gluetun", "http://gluetun.lan:8000"), keyField("gluetun"),
			{Name: "QUEUE_GOBLIN_GLUETUN_CLIENT", Label: "Torrent client behind it", Kind: "select", Options: []string{"", "qbittorrent", "transmission", "deluge"}, Optional: true}}},
	keyed("autobrr", "Autobrr", groupApps, "Settings → API Keys", "http://autobrr.lan:7474"),
	keyed("tautulli", "Tautulli", groupApps, "Settings → Web Interface → API key", "http://tautulli.lan:8181"),
	keyed("unpackerr", "Unpackerr", groupApps, "a key whose role only reads metrics", "http://unpackerr.lan:5656"),
	{ID: "tdarr", Name: "Tdarr", Group: groupApps, Where: "Tools → API Keys (Tdarr 3)",
		Fields: []SettingField{urlField("tdarr", "http://tdarr.lan:8265"), {Name: "QUEUE_GOBLIN_TDARR_API_KEY", Label: "API key", Kind: "secret", Optional: true}}},
	{ID: "maintainerr", Name: "Maintainerr", Group: groupApps,
		Where: "Settings → API key. Maintainerr has no login of its own",
		Fields: []SettingField{urlField("maintainerr", "https://maintainerr.lan"),
			{Name: "QUEUE_GOBLIN_MAINTAINERR_API_KEY", Label: "API key", Kind: "secret", Optional: true,
				Help: "Optional until Maintainerr checks keys; sending it now keeps Queue Goblin working."},
			{Name: "QUEUE_GOBLIN_MAINTAINERR_USER", Label: "User name", Kind: "text", Optional: true,
				Help: "User name and password: only for a reverse proxy's login, over https."},
			passField("maintainerr", true)}},
	{ID: "cleanuparr", Name: "Cleanuparr", Group: groupApps, Where: whereNoKey,
		Fields: []SettingField{urlField("cleanuparr", "http://cleanuparr.lan:11011")}},

	{ID: "proxmox", Name: "Proxmox", Group: groupHosts, Where: "a token with the PVEAuditor role (see docs/install.md)",
		Fields: []SettingField{urlField("proxmox", "https://pve.lan:8006"),
			{Name: "QUEUE_GOBLIN_PROXMOX_TOKEN_ID", Label: "Token ID", Kind: "text", Placeholder: "queue-goblin@pve!queue-goblin"},
			{Name: "QUEUE_GOBLIN_PROXMOX_TOKEN", Label: "Token secret", Kind: "secret"},
			{Name: "QUEUE_GOBLIN_PROXMOX_FINGERPRINT", Label: "Certificate fingerprint (SHA-256)", Kind: "text", Placeholder: "Node → System → Certificates", Destination: true},
			{Name: "QUEUE_GOBLIN_PROXMOX_GUESTS", Label: "Map apps to guests (when names do not match)", Kind: "text", Placeholder: "sonarr=101,radarr=102", Optional: true}}},
	{ID: "docker", Name: "Docker", Group: groupHosts, Where: dockerWhere,
		Fields: []SettingField{urlField("docker", "http://socket-proxy:2375"),
			{Name: "QUEUE_GOBLIN_DOCKER_PROJECT", Label: "Only this compose project", Kind: "text", Optional: true},
			{Name: "QUEUE_GOBLIN_DOCKER_CONTAINERS", Label: "Map apps to containers (when names do not match)", Kind: "text", Placeholder: "sonarr=media-sonarr-1", Optional: true}}},

	{ID: "notify", Name: "Alerts", Group: groupAlerts, Where: "an ntfy topic, a Gotify server, a Discord webhook or any JSON webhook",
		Fields: []SettingField{
			// Kept like a key: a Discord or Slack webhook address holds its token.
			{Name: "QUEUE_GOBLIN_NOTIFY_URL", Label: "Send alerts to (an address, kept like a key)", Kind: "secret", Destination: true},
			{Name: "QUEUE_GOBLIN_NOTIFY_KIND", Label: "Kind", Kind: "select", Options: []string{"ntfy", "gotify", "discord", "webhook"}},
			{Name: "QUEUE_GOBLIN_NOTIFY_TOKEN", Label: "Token (Gotify, or a protected ntfy topic)", Kind: "secret", Optional: true},
			{Name: "QUEUE_GOBLIN_NOTIFY_MIN", Label: "Lowest problem sent", Kind: "select", Options: []string{"warn", "fail", "unknown"}, Optional: true},
			{Name: "QUEUE_GOBLIN_PUBLIC_URL", Label: "Queue Goblin's own address, for links in alerts", Kind: "url", Placeholder: "https://queue-goblin.lan", Optional: true}}},
}

// withSettings answers 404 when the Settings page is not available.
func (s *Server) withSettings(next func(http.ResponseWriter, *http.Request, viewer)) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		if s.deps.Settings == nil {
			http.NotFound(w, r)
			return
		}
		next(w, r, v)
	}
}

// specByID finds an app in the catalog.
func specByID(id string) (AppSpec, bool) {
	for _, a := range Catalog {
		if a.ID == id {
			return a, true
		}
	}
	return AppSpec{}, false
}

// appHealth is what the latest look says about one app, by its ID: "ok"
// with its version when it read the app, a status and what is wrong when
// not, or "" when the look did not read it.
func (s *Snapshot) appHealth(id string) (status, version, summary string) {
	if s == nil {
		return "", "", ""
	}
	for _, x := range s.Services {
		if strings.EqualFold(x.Name, id) {
			if x.Up {
				return "ok", x.Version, ""
			}
			return "fail", "", "Queue Goblin cannot read it (see Links)."
		}
	}
	if s.Downloads != nil {
		for _, c := range s.Downloads.Clients {
			if strings.EqualFold(c.Kind, id) {
				if c.Status == "ok" {
					return "ok", c.Version, ""
				}
				return c.Status, "", c.Summary
			}
		}
	}
	for _, a := range s.Apps {
		if strings.EqualFold(string(a.Kind), id) {
			if a.Status == "ok" {
				return "ok", a.Version, ""
			}
			return a.Status, "", a.Summary
		}
	}
	if rq := s.Requests; rq != nil {
		if id == "seerr" && rq.Seerr {
			if rq.Up {
				return "ok", rq.Version, ""
			}
			return "fail", "", "Queue Goblin cannot read it."
		}
		if sv := rq.Server; sv != nil && strings.EqualFold(sv.Name, id) {
			if sv.Up {
				return "ok", sv.Version, ""
			}
			return "fail", "", sv.Summary
		}
	}
	if h := s.Hosts; h != nil {
		switch {
		case id == "proxmox" && h.Proxmox != nil:
			if h.Proxmox.Error != "" {
				return "warn", "", "Queue Goblin cannot read it: " + h.Proxmox.Error + "."
			}
			return "ok", h.Proxmox.Version, ""
		case id == "docker" && h.Docker != nil:
			if h.Docker.Error != "" {
				return "warn", "", "Queue Goblin cannot read it: " + h.Docker.Error + "."
			}
			return "ok", h.Docker.Version, ""
		}
	}
	return "", "", ""
}

// anyApp reports whether any app is set up, here or in the environment.
func (st SettingsState) anyApp() bool {
	for id, a := range st.Apps {
		if a.Source != "" && id != "notify" {
			return true
		}
	}
	return false
}

// settingsLook is the latest look for the Settings pages: nil before the
// first one, and with no refresher, so the pages say "Not read yet".
func (s *Server) settingsLook() *Snapshot {
	if s.deps.Refresher == nil {
		return nil
	}
	return s.deps.Refresher.Latest()
}

type settingsPageData struct {
	View     settingsView
	Writable bool
	Problem  string
	Lockdown bool
	Orbit    orbitSource // read-only: never holds the read token
	Digest   string      // the weekly digest's note, "" when off
	NoDest   bool        // the digest is on but nothing will be sent
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	st := s.deps.Settings.State()
	p := page{Title: "Settings", Nav: "settings", CSRF: v.sess.CSRF}
	if id := r.URL.Query().Get("saved"); id != "" {
		if a, ok := specByID(id); ok {
			p.Flash = a.Name + " is saved. Queue Goblin is reading it now."
		}
	}
	if id := r.URL.Query().Get("removed"); id != "" {
		if a, ok := specByID(id); ok {
			p.Flash = a.Name + " is removed."
		}
	}
	snap := s.settingsLook()
	p.Data = settingsPageData{View: newSettingsView(st, snap), Writable: st.Writable, Problem: st.Problem,
		Lockdown: s.cfg.Lockdown, Orbit: s.orbitSource(r, st, snap), Digest: st.Digest, NoDest: st.DigestNoDest}
	s.render(w, r, "settings", http.StatusOK, p)
}

type appFormData struct {
	Tested    string // a token for secrets that passed a test, kept on the server
	Spec      AppSpec
	State     AppState
	Values    map[string]string // what to show in the inputs (never a secret)
	Cleared   map[string]bool   // optional secrets whose "Forget the saved one" box stays ticked
	Writable  bool
	Problem   string
	Lockdown  bool
	TestOK    string
	TestError string
	// Status and Facts are the summary under the name: from the latest
	// look once the app is set up (appSummary), else "Not set up". Chip
	// is set when the status is not calm.
	Status, Facts string
	Chip          bool
}

func (s *Server) appForm(w http.ResponseWriter, r *http.Request, v viewer, spec AppSpec, status int, values map[string]string, mod func(*page, *appFormData)) {
	st := s.deps.Settings.State()
	as := st.Apps[spec.ID]
	if values == nil || as.Source == "env" {
		// The saved values; for an app set in the environment always its
		// own, never what a refused POST typed.
		values = map[string]string{}
		for k, val := range as.Values {
			values[k] = val
		}
	}
	d := appFormData{Spec: spec, State: as, Values: values, Writable: st.Writable, Problem: st.Problem, Lockdown: s.cfg.Lockdown, Facts: "Not set up"}
	if as.Source != "" && spec.ID != "notify" {
		d.Status, d.Facts = appSummary(s.settingsLook(), spec.ID)
		d.Chip = d.Status != "ok"
	} else if spec.ID == "notify" {
		d.Facts = alertsFacts(as)
	}
	p := page{Title: spec.Name + " settings", Nav: "settings", CSRF: v.sess.CSRF}
	if mod != nil {
		mod(&p, &d)
	}
	p.Data = d
	s.render(w, r, "settings_app", status, p)
}

func (s *Server) settingsAppPage(w http.ResponseWriter, r *http.Request, v viewer) {
	spec, ok := specByID(r.URL.Query().Get("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.appForm(w, r, v, spec, http.StatusOK, nil, nil)
}

// formValues reads an app's fields from the form, checked. A secret left
// empty is omitted: the saved one stays. An optional secret left empty with
// its "clear" box ticked is there, empty: the saved one goes.
func formValues(r *http.Request, spec AppSpec) (map[string]string, string) {
	out := map[string]string{}
	for _, f := range spec.Fields {
		val := strings.TrimSpace(r.PostFormValue(f.Name))
		if len(val) > 4096 || strings.IndexFunc(val, unicode.IsControl) >= 0 {
			return nil, f.Label + " is too long or has characters that cannot be in it."
		}
		switch f.Kind {
		case "secret":
			if val == "" && !(f.Optional && slices.Contains(r.PostForm["clear"], f.Name)) {
				continue
			}
		case "url":
			if val != "" {
				u, err := url.Parse(val)
				good := err == nil && ((u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "tcp") && u.Host != "" ||
					u.Scheme == "unix" && u.Path != "")
				if !good {
					return nil, f.Label + " must be an address like " + f.Placeholder + "."
				}
				if u.User != nil {
					return nil, f.Label + " must not hold a user name or password: use the fields for them."
				}
			}
		case "select":
			allowed := false
			for _, o := range f.Options {
				allowed = allowed || o == val
			}
			if !allowed {
				return nil, f.Label + " has a value Queue Goblin does not know."
			}
		}
		out[f.Name] = val
	}
	return out, ""
}

// missing names a required field that is empty and not saved already.
func missing(spec AppSpec, values map[string]string, as AppState) string {
	for _, f := range spec.Fields {
		if f.Optional {
			continue
		}
		if f.Kind == "secret" {
			if _, typed := values[f.Name]; !typed && !as.SecretSet[f.Name] {
				return "Enter the " + strings.ToLower(f.Label) + "."
			}
			continue
		}
		if values[f.Name] == "" {
			return "Enter the " + strings.ToLower(f.Label) + "."
		}
	}
	return ""
}

// halfLogin says how to drop Maintainerr's saved login when the user name
// was emptied but the saved password would be kept: Maintainerr sends both
// or neither, and "give both or neither" alone does not say how.
func halfLogin(spec AppSpec, values map[string]string, as AppState) string {
	if spec.ID != "maintainerr" {
		return ""
	}
	user, pass := userField(spec.ID, true).Name, passField(spec.ID, true).Name
	if _, typed := values[pass]; values[user] == "" && !typed && as.SecretSet[pass] {
		// The form has a box for the API key too: name the password's.
		return spec.Name + ": the user name is empty, but a password is saved. Tick the password's \"Forget the saved one\" box to drop it."
	}
	return ""
}

func (s *Server) settingsAppPost(w http.ResponseWriter, r *http.Request, v viewer) {
	spec, ok := specByID(r.PostFormValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	st := s.deps.Settings.State()
	as := st.Apps[spec.ID]
	values, problem := formValues(r, spec)
	shown, cleared := map[string]string{}, map[string]bool{}
	for k, val := range values {
		if !isSecretField(spec, k) {
			shown[k] = val
		} else if val == "" {
			cleared[k] = true
		}
	}
	// form shows the form again, as typed: never a secret, and a "clear" box
	// stays ticked.
	form := func(status int, mod func(*page, *appFormData)) {
		s.appForm(w, r, v, spec, status, shown, func(p *page, d *appFormData) {
			d.Cleared = cleared
			mod(p, d)
		})
	}
	fail := func(status int, msg string) {
		if values == nil {
			shown = nil
		}
		form(status, func(p *page, d *appFormData) { p.Error = msg })
	}
	// An app set in the environment is refused first, whatever was typed:
	// its page then says only that (and shows the environment's values).
	switch {
	case as.Source == "env":
		fail(http.StatusConflict, spec.Name+" is set in the environment, so it is changed there, not here.")
		return
	case problem != "":
		fail(http.StatusBadRequest, problem)
		return
	}
	// Secrets that just passed a test are kept on the server for a few
	// minutes, so Save need not ask for them again; they never go back to
	// the browser, and go only to the address they were tested with.
	tested, moved := s.takeTested(r.PostFormValue("tested"), v, spec, values)
	if moved != "" {
		fail(http.StatusBadRequest, RetypeMessage(moved))
		return
	}
	for k, val := range tested {
		if _, typed := values[k]; !typed {
			values[k] = val
		}
	}
	if msg := missing(spec, values, as); msg != "" {
		fail(http.StatusBadRequest, msg)
		return
	}
	if msg := halfLogin(spec, values, as); msg != "" && st.Writable && !s.cfg.Lockdown {
		fail(http.StatusBadRequest, msg)
		return
	}
	action := r.PostFormValue("action")
	if action == "save" {
		if s.cfg.Lockdown {
			fail(http.StatusForbidden, "Settings are locked (QUEUE_GOBLIN_UI_LOCKDOWN).")
			return
		}
		if !st.Writable {
			fail(http.StatusConflict, st.Problem)
			return
		}
		if !s.confirmPassword(w, r, v, settingsPassword, fail) {
			return
		}
	}
	// One live check at a time, shared with Trace and Profiles.
	select {
	case s.traceSem <- struct{}{}:
		defer func() { <-s.traceSem }()
	default:
		w.Header().Set("Retry-After", "5")
		fail(http.StatusTooManyRequests, "Another check is running. Try again in a moment.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	found, terr := s.deps.Settings.Test(ctx, spec.ID, values)
	if no := (Rejected{}); errors.As(terr, &no) {
		// Refused before any call: nothing was read, and Save anyway would
		// be refused alike, so the reason is all the page says.
		fail(http.StatusBadRequest, no.Reason)
		return
	}
	if action != "save" {
		form(http.StatusOK, func(p *page, d *appFormData) {
			if terr != nil {
				d.TestError = terr.Error()
				return
			}
			d.TestOK = found
			// Only what was typed is kept: a cleared secret is not, so
			// unticking "clear" before Save keeps the saved one.
			secrets := map[string]string{}
			for k, val := range values {
				if isSecretField(spec, k) && val != "" {
					secrets[k] = val
				}
			}
			if len(secrets) > 0 {
				d.Tested = s.keepTested(v, spec, secrets, values)
			}
		})
		return
	}
	if terr != nil && r.PostFormValue("anyway") != "1" {
		form(http.StatusBadRequest, func(p *page, d *appFormData) {
			d.TestError = terr.Error()
			p.Error = "Not saved: Queue Goblin could not read " + spec.Name + " with these settings. Fix them, or tick \"Save anyway\"."
		})
		return
	}
	if err := s.deps.Settings.Save(ctx, spec.ID, values); err != nil {
		var no Rejected
		if errors.As(err, &no) {
			s.deps.Logf("info", "settings for %s not saved: %v", spec.ID, err)
			fail(http.StatusBadRequest, "Not saved: "+no.Reason)
			return
		}
		s.deps.Logf("error", "saving the settings for %s failed: %v", spec.ID, err)
		fail(http.StatusInternalServerError, "Queue Goblin could not save the settings: "+err.Error())
		return
	}
	s.dropTested(r.PostFormValue("tested"))
	s.deps.Logf("info", "settings for %s saved from %s", spec.ID, s.clientAddr(r))
	// Always /settings on this server (see settingsReturn); reviewed for
	// Semgrep's open-redirect.
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, settingsReturn("saved", spec.ID), http.StatusSeeOther)
}

func (s *Server) settingsRemovePost(w http.ResponseWriter, r *http.Request, v viewer) {
	spec, ok := specByID(r.PostFormValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	st := s.deps.Settings.State()
	fail := func(status int, msg string) {
		s.appForm(w, r, v, spec, status, nil, func(p *page, d *appFormData) { p.Error = msg })
	}
	switch {
	case s.cfg.Lockdown:
		fail(http.StatusForbidden, "Settings are locked (QUEUE_GOBLIN_UI_LOCKDOWN).")
		return
	case st.Apps[spec.ID].Source != "ui":
		fail(http.StatusConflict, spec.Name+" is not saved here.")
		return
	case !st.Writable:
		fail(http.StatusConflict, st.Problem)
		return
	}
	if !s.confirmPassword(w, r, v, settingsPassword, fail) {
		return
	}
	if err := s.deps.Settings.Remove(r.Context(), spec.ID); err != nil {
		s.deps.Logf("error", "removing the settings for %s failed: %v", spec.ID, err)
		fail(http.StatusInternalServerError, "Queue Goblin could not remove the settings: "+err.Error())
		return
	}
	s.deps.Logf("info", "settings for %s removed from %s", spec.ID, s.clientAddr(r))
	// Always /settings on this server (see settingsReturn); reviewed for
	// Semgrep's open-redirect.
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, settingsReturn("removed", spec.ID), http.StatusSeeOther)
}

// settingsReturn is where a change goes back to: always the Settings page,
// with an app id taken from the catalog by comparison, never from the
// request.
func settingsReturn(what, id string) string {
	for _, a := range Catalog {
		if a.ID == id {
			if what == "removed" {
				return "/settings?removed=" + a.ID
			}
			return "/settings?saved=" + a.ID
		}
	}
	return "/settings"
}

// settingsPassword is the Settings forms' password check (confirmPassword):
// throttled like a sign-in, whose 429 it shares (signInLimited, with
// Retry-After), and counted with every other password form of the session
// (S25). Its log line reads "a settings change from 192.0.2.10 had the
// wrong password".
var settingsPassword = pwForm{what: "a settings change"}

// tested holds secrets that passed a test, for one session and one app,
// for testedFor; at most maxTested are kept.
type tested struct {
	csrf    string
	app     string
	secrets map[string]string
	where   map[string]string // the destination fields as typed for the test
	until   time.Time
}

const (
	testedFor = 10 * time.Minute
	maxTested = 32
)

func (s *Server) keepTested(v viewer, spec AppSpec, secrets, values map[string]string) string {
	s.testedMu.Lock()
	defer s.testedMu.Unlock()
	now := s.deps.Now()
	if s.tested == nil {
		s.tested = map[string]tested{}
	}
	for k, t := range s.tested {
		if now.After(t.until) {
			delete(s.tested, k)
		}
	}
	if len(s.tested) >= maxTested {
		for k := range s.tested { // bounded memory: drop any one
			delete(s.tested, k)
			break
		}
	}
	where := map[string]string{}
	for _, f := range spec.Fields {
		if val, ok := values[f.Name]; ok && f.Destination {
			where[f.Name] = val
		}
	}
	tok := auth.Token(16)
	s.tested[tok] = tested{csrf: v.sess.CSRF, app: spec.ID, secrets: secrets, where: where, until: now.Add(testedFor)}
	return tok
}

// takeTested returns the secrets kept under tok when it belongs to this
// session and app and has not expired. When the typed values name another
// destination than the test did, it returns none, and, if one of them would
// have been used (it was not typed again), moved says what changed (see
// AppSpec.Moved).
func (s *Server) takeTested(tok string, v viewer, spec AppSpec, typed map[string]string) (secrets map[string]string, moved string) {
	if tok == "" {
		return nil, ""
	}
	s.testedMu.Lock()
	defer s.testedMu.Unlock()
	t, ok := s.tested[tok]
	if !ok || !auth.Equal(t.csrf, v.sess.CSRF) || t.app != spec.ID || s.deps.Now().After(t.until) {
		return nil, ""
	}
	if moved := spec.Moved(t.where, typed); moved != "" {
		for k := range t.secrets {
			if _, again := typed[k]; !again {
				return nil, moved
			}
		}
		return nil, ""
	}
	return t.secrets, ""
}

// dropTested forgets secrets once they are saved.
func (s *Server) dropTested(tok string) {
	s.testedMu.Lock()
	defer s.testedMu.Unlock()
	delete(s.tested, tok)
}

func isSecretField(spec AppSpec, name string) bool {
	for _, f := range spec.Fields {
		if f.Name == name {
			return f.Kind == "secret"
		}
	}
	return false
}
