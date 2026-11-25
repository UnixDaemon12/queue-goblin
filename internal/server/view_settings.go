package server

import (
	"html/template"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// The Settings pages (roadmap 2.13, 2.14 and B11). Settings: a link cell
// per app that is set up, in its section, with its state from the latest
// look (a status shape only in a section that mixes states, roadmap 1.5);
// the apps not set up, by name, under "Add an app" (folded once one is set
// up); Alerts; Show in Orbit. An app set in Queue Goblin's environment carries a
// lock, and the page says once where those are changed. One app's page:
// read-only cells when the app is set in the environment, else a
// Connection and a Confirm section in one form. A key or password is only
// ever shown as saved.

func init() {
	registerView("settings", func(*Server) template.FuncMap {
		return template.FuncMap{"optionLabel": optionLabel, "whereLine": whereLine}
	})
}

// settingsView is the Settings page's list of apps.
type settingsView struct {
	Sections  []settingsSection // the sections with an app set up, in catalog order
	Add       []settingsCell    // the apps not set up, Alerts aside
	Alerts    settingsCell
	EnvApps   int  // apps with the lock: set in Queue Goblin's environment
	EnvAlerts bool // Alerts set there too
	Connected int  // apps set up, Alerts aside
}

// settingsSection is one section of apps that are set up.
type settingsSection struct {
	ID, Name string
	Cells    []settingsCell
}

// settingsCell is one app's cell: its name, whether it is set in the
// environment, its status from the latest look ("" when not set up) and
// one line of facts. Chip is set when the status is not calm, Lead when
// its section mixes states (an OK cell then shows its check).
type settingsCell struct {
	ID, Name, Facts string
	Env, Chip, Lead bool
	Status          string
}

// sectionIDs name the sections for their headings' ids.
var sectionIDs = map[string]string{groupArr: "arr", groupClients: "clients", groupMedia: "media", groupApps: "apps", groupHosts: "hosts"}

// newSettingsView lays the catalog out with each app's state and health.
func newSettingsView(st SettingsState, snap *Snapshot) settingsView {
	var v settingsView
	for _, g := range settingGroups {
		sec := settingsSection{ID: sectionIDs[g], Name: g}
		for _, a := range Catalog {
			if a.Group != g {
				continue
			}
			as := st.Apps[a.ID]
			c := settingsCell{ID: a.ID, Name: a.Name, Env: as.Source == "env"}
			switch {
			case a.ID == "notify":
				c.Name, c.Facts = "Destination", alertsFacts(as)
				v.Alerts = c
			case as.Source == "":
				v.Add = append(v.Add, c)
			default:
				c.Status, c.Facts = appSummary(snap, a.ID)
				c.Chip = c.Status != "ok"
				sec.Cells = append(sec.Cells, c)
			}
			switch {
			case c.Env && a.ID == "notify":
				v.EnvAlerts = true
			case c.Env:
				v.EnvApps++
			}
		}
		mixed := false
		for _, c := range sec.Cells {
			mixed = mixed || c.Chip
		}
		for i := range sec.Cells {
			sec.Cells[i].Lead = mixed
		}
		v.Connected += len(sec.Cells)
		if len(sec.Cells) > 0 {
			v.Sections = append(v.Sections, sec)
		}
	}
	return v
}

// appSummary is an app's status and facts line from the latest look: ok
// and "Connected · version", or what is wrong; Unknown until a look reads
// an app that was just saved ("Not read yet").
func appSummary(snap *Snapshot, id string) (status, facts string) {
	status, version, summary := snap.appHealth(id)
	switch status {
	case "":
		return "unknown", "Not read yet"
	case "ok":
		if version == "" {
			return "ok", "Connected"
		}
		return "ok", "Connected · " + version
	}
	return chipOf(status).Class, causeFacts(summary) // a word it does not know is Unknown, never a calm OK
}

// causeFacts is a problem's cause in the Overview's words, without the
// app's name, which the cell's title already says (roadmap 1.9): "Deluge
// does not answer: connection refused." is "Not reachable · connection
// refused", "qBittorrent has 1 torrent in an error state." is "1 torrent
// in an error state", and an app Queue Goblin cannot read is "Not reachable ·
// see Links".
func causeFacts(summary string) string {
	s := strings.TrimSuffix(strings.TrimSpace(trace.Clean(summary)), ".")
	if s == "Queue Goblin cannot read it (see Links)" {
		return "Not reachable · see Links"
	}
	for _, verb := range []string{" does not answer", " has ", " is ", " are "} {
		i := strings.Index(s, verb)
		if i <= 0 || strings.ContainsAny(s[:i], ":·") {
			continue
		}
		rest := strings.TrimSpace(s[i+len(verb):])
		if verb == " does not answer" {
			if why := strings.TrimSpace(strings.TrimPrefix(rest, ":")); why != "" && strings.HasPrefix(rest, ":") {
				return "Not reachable · " + why
			}
			return "Not reachable"
		}
		if rest != "" {
			return rest
		}
	}
	return s
}

// alertsFacts is the Alerts cell's facts line: where alerts go and the
// lowest problem sent, in words, or that they are not set up.
func alertsFacts(as AppState) string {
	if as.Source == "" {
		return "Not set up"
	}
	kind, min := as.Values["QUEUE_GOBLIN_NOTIFY_KIND"], as.Values["QUEUE_GOBLIN_NOTIFY_MIN"]
	if kind == "" {
		kind = "ntfy" // notify's defaults
	}
	if min == "" {
		min = "warn"
	}
	return optionLabel(kind) + " · " + optionLabel(min)
}

// optionWords are the lists' options in words (ux.md 4.6); the values sent
// stay the same. Each value means one thing in every list.
var optionWords = map[string]string{
	"":     "None",
	"ntfy": "ntfy", "gotify": "Gotify", "discord": "Discord", "webhook": "Webhook",
	"warn": "Needs attention and worse", "fail": "Failing only", "unknown": "Unknown and worse",
	"qbittorrent": "qBittorrent", "transmission": "Transmission", "deluge": "Deluge",
}

// optionLabel is an option's words.
func optionLabel(value string) string {
	if w, ok := optionWords[value]; ok {
		return w
	}
	return value
}

// whereLine is the help line where an app keeps its key or password.
func whereLine(spec AppSpec) string {
	if spec.Where == whereNoKey {
		return "No key needed."
	}
	return "Where to find it: " + spec.Where + "."
}
