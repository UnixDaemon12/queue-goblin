package demo

import (
	"context"

	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

// settings is the demo's Settings page: the invented apps, shown as set
// up, with saving off. Test, Save and Remove refuse without reading or
// writing anything (the server refuses those forms before they get here
// anyway; this is the second lock).
type settings struct{}

// settingsOff is the Settings page's notice.
const settingsOff = "Demo: settings are off here. Nothing you type is tested, saved or sent."

// settingsApps are the apps the Settings page shows as set up, with their
// invented addresses.
var settingsApps = map[string]string{
	"sonarr":       "http://sonarr.invented.lan:8989",
	"radarr":       "http://radarr.invented.lan:7878",
	"prowlarr":     "http://prowlarr.invented.lan:9696",
	"sabnzbd":      "http://sabnzbd.invented.lan:8080",
	"qbittorrent":  "http://qbittorrent.invented.lan:8080",
	"transmission": "http://transmission.invented.lan:9091",
	"seerr":        "http://seerr.invented.lan:5055",
	"jellyfin":     "http://jellyfin.invented.lan:8096",
	"bazarr":       "http://bazarr.invented.lan:6767",
	"flaresolverr": "http://flaresolverr.invented.lan:8191",
	"gluetun":      "http://gluetun.invented.lan:8000",
	"tdarr":        "http://tdarr.invented.lan:8265",
}

func (settings) State() server.SettingsState {
	st := server.SettingsState{Writable: false, Problem: settingsOff, Apps: map[string]server.AppState{}}
	for _, spec := range server.Catalog {
		u, ok := settingsApps[spec.ID]
		if !ok {
			continue
		}
		as := server.AppState{Source: "ui", Values: map[string]string{}, SecretSet: map[string]bool{}}
		for _, f := range spec.Fields {
			switch f.Kind {
			case "secret":
				as.SecretSet[f.Name] = true
			case "url":
				as.Values[f.Name] = u
			}
		}
		st.Apps[spec.ID] = as
	}
	return st
}

func (settings) Test(context.Context, string, map[string]string) (string, error) {
	return "", server.Rejected{Reason: settingsOff}
}

func (settings) Save(context.Context, string, map[string]string) error {
	return server.Rejected{Reason: settingsOff}
}

func (settings) Remove(context.Context, string) error { return server.Rejected{Reason: settingsOff} }
