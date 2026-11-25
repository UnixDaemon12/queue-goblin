package arr

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DownloadClient is one download client as Sonarr or Radarr has it set up.
// Only the fields Queue Goblin needs are kept: never the API key, username or
// password, which the apps return masked anyway.
type DownloadClient struct {
	ID             int    `json:"id"`
	Name           string `json:"name"`
	Implementation string `json:"implementation"`
	Protocol       string `json:"protocol"`
	Enable         bool   `json:"enable"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	TLS            bool   `json:"tls"`
	URLBase        string `json:"urlBase,omitempty"`
	Category       string `json:"category,omitempty"`
	// Directory is a folder set in the app's client settings, which the app
	// sends with every download: Transmission's and rTorrent's Directory,
	// Deluge's Completed Directory or else its Download Directory.
	Directory string `json:"directory,omitempty"`
	// Whether the app removes a download from the client once it is
	// imported, or once it failed (nil when the app does not say).
	RemoveCompleted *bool `json:"removeCompleted,omitempty"`
	RemoveFailed    *bool `json:"removeFailed,omitempty"`
	// Tags pick which series or movies the app sends to this client: a
	// client with tags takes only items sharing one (the apps' own rule).
	Tags []int `json:"tags,omitempty"`
}

// DownloadClients lists the app's download clients.
func (c *Client) DownloadClients(ctx context.Context) ([]DownloadClient, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		ID             int    `json:"id"`
		Name           string `json:"name"`
		Implementation string `json:"implementation"`
		Protocol       string `json:"protocol"`
		Enable         bool   `json:"enable"`
		RemoveDone     *bool  `json:"removeCompletedDownloads"`
		RemoveFailed   *bool  `json:"removeFailedDownloads"`
		Tags           []int  `json:"tags"`
		// Only the fields in keptFields are decoded; the client's key,
		// user name and password are skipped.
		Fields []rawField `json:"fields"`
	}
	if err := c.getOnce(ctx, c.api("/downloadclient"), nil, &raw); err != nil {
		return nil, err
	}
	catField, dirField := "tvCategory", "tvDirectory"
	if c.flavor == Radarr {
		catField, dirField = "movieCategory", "movieDirectory"
	}
	out := make([]DownloadClient, 0, len(raw))
	for _, r := range raw {
		d := DownloadClient{ID: r.ID, Name: r.Name, Implementation: r.Implementation, Protocol: r.Protocol, Enable: r.Enable,
			RemoveCompleted: r.RemoveDone, RemoveFailed: r.RemoveFailed, Tags: r.Tags}
		var dir, completed, download string
		for _, f := range r.Fields {
			if len(f.Value) == 0 {
				continue
			}
			switch f.Name {
			case "host":
				_ = json.Unmarshal(f.Value, &d.Host)
			case "port":
				_ = json.Unmarshal(f.Value, &d.Port)
			case "useSsl":
				_ = json.Unmarshal(f.Value, &d.TLS)
			case "urlBase":
				_ = json.Unmarshal(f.Value, &d.URLBase)
			case catField:
				_ = json.Unmarshal(f.Value, &d.Category)
			case dirField:
				_ = json.Unmarshal(f.Value, &dir)
			case "completedDirectory":
				_ = json.Unmarshal(f.Value, &completed)
			case "downloadDirectory":
				_ = json.Unmarshal(f.Value, &download)
			}
		}
		// The order the apps use themselves when they say where a client's
		// downloads finish.
		for _, v := range []string{dir, completed, download} {
			if v = strings.TrimSpace(v); v != "" {
				d.Directory = v
				break
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// PathMapping is one of the app's remote path mappings: where a download
// client's folder (Remote, as the client sees it) appears locally.
type PathMapping struct {
	Host   string `json:"host"`
	Remote string `json:"remotePath"`
	Local  string `json:"localPath"`
}

// PathMappings lists the app's remote path mappings.
func (c *Client) PathMappings(ctx context.Context) ([]PathMapping, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var out []PathMapping
	err := c.get(ctx, c.api("/remotepathmapping"), nil, &out)
	return out, err
}

// Hardlinks reports whether the app is set to hardlink finished torrents
// into the library instead of copying them.
func (c *Client) Hardlinks(ctx context.Context) (bool, error) {
	if c.flavor == Prowlarr {
		return false, ErrUnsupported
	}
	var raw struct {
		CopyUsingHardlinks bool `json:"copyUsingHardlinks"`
	}
	err := c.getOnce(ctx, c.api("/config/mediamanagement"), nil, &raw)
	return raw.CopyUsingHardlinks, err
}

// ErrBadPath is returned for a path Queue Goblin will not ask about.
var ErrBadPath = errors.New("not an absolute folder path")

// MaxPath is the longest path Queue Goblin will ask an app about, in characters.
const MaxPath = 1024

// FolderExists asks the app whether it can see a folder, by listing the
// folder's parent and looking for its name. The app's own "type" call
// answers "folder" even for paths that do not exist, so it cannot be used.
// Only folder names come back, and none of them is kept.
func (c *Client) FolderExists(ctx context.Context, p string) (bool, error) {
	if c.flavor == Prowlarr {
		return false, ErrUnsupported
	}
	parent, name, err := SplitFolder(p)
	if err != nil {
		return false, err
	}
	if name == "" {
		return true, nil // a filesystem root
	}
	var raw struct {
		Directories []struct {
			Name string `json:"name"`
		} `json:"directories"`
	}
	q := url.Values{"path": {parent}, "includeFiles": {"false"}, "allowFoldersWithoutTrailingSlashes": {"true"}}
	if err := c.getOnce(ctx, c.api("/filesystem"), q, &raw); err != nil {
		return false, err
	}
	for _, d := range raw.Directories {
		// Windows folders match in any case, as Windows itself does.
		if d.Name == name || (windows(p) && strings.EqualFold(d.Name, name)) {
			return true, nil
		}
	}
	return false, nil
}

// SplitFolder checks a folder path and splits it into its parent (with a
// trailing separator) and its last element. It accepts POSIX paths and
// Windows drive paths, the two kinds the apps report.
func SplitFolder(p string) (parent, name string, err error) {
	if p == "" || utf8.RuneCountInString(p) > MaxPath || strings.IndexFunc(p, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0 {
		return "", "", ErrBadPath
	}
	if windows(p) {
		clean := strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`)
		if len(clean) <= 2 {
			return clean + `\`, "", nil
		}
		if strings.Contains(clean+`\`, `\..\`) || strings.Contains(clean+`\`, `\.\`) {
			return "", "", ErrBadPath
		}
		if clean[2] != '\\' {
			return "", "", ErrBadPath // D:Downloads is relative to the drive's current folder
		}
		i := strings.LastIndex(clean, `\`)
		return clean[:i+1], clean[i+1:], nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", "", ErrBadPath
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "/", "", nil
	}
	dir, base := path.Split(clean)
	return dir, base, nil
}

// windows reports a path that starts with a drive letter, like D:\Downloads.
func windows(p string) bool {
	return len(p) >= 2 && p[1] == ':' && unicode.IsLetter(rune(p[0]))
}
