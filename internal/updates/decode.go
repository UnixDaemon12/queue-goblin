package updates

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

// MaxBody bounds every answer these decoders read (1 MiB): an /update list
// is a few KB, a backup list or task list less.
const MaxBody = 1 << 20

// MaxBackups is how many backups are kept, newest first.
const MaxBackups = 10

var errShape = errors.New("not the expected JSON")

// stamp is a time that reads as zero from anything it cannot parse, and
// from the year-1 value the apps send for "never", so one odd date never
// fails a whole answer.
type stamp time.Time

func (s *stamp) UnmarshalJSON(b []byte) error {
	*s = stamp{}
	var str string
	if json.Unmarshal(b, &str) != nil {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, str); err == nil {
			if t.Year() > 1 {
				*s = stamp(t.UTC())
			}
			return nil
		}
	}
	return nil
}

func (s stamp) time() time.Time { return time.Time(s) }

// rawRelease is one /update entry, named fields only: never url, hash,
// fileName or changes (remote text and download links).
type rawRelease struct {
	Version     string `json:"version"`
	Branch      string `json:"branch"`
	ReleaseDate stamp  `json:"releaseDate"`
	Installed   bool   `json:"installed"`
	Installable bool   `json:"installable"`
	Latest      bool   `json:"latest"`
}

// DecodeRelease reads entry 0 of an *arr app's /update answer (the newest
// release on its branch) and stops there: later entries are not decoded.
// ok is false for an empty list.
func DecodeRelease(body []byte) (Release, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return Release{}, false, errShape
	}
	if !dec.More() {
		return Release{}, false, nil
	}
	var r rawRelease
	if err := dec.Decode(&r); err != nil {
		return Release{}, false, errShape
	}
	return Release{Version: clip(r.Version, 40), Branch: clip(r.Branch, 40), ReleaseDate: r.ReleaseDate.time(),
		Installed: r.Installed, Installable: r.Installable, Latest: r.Latest}, true, nil
}

// DecodeBackups reads an *arr app's /system/backup list: name, type, size
// and time of each file. Never path: it is the app's route that downloads
// the zip, which holds the app's key and every credential it keeps. The
// newest MaxBackups are kept, newest first.
func DecodeBackups(body []byte) ([]Backup, error) {
	var raw []struct {
		Name string  `json:"name"`
		Type string  `json:"type"`
		Size float64 `json:"size"`
		Time stamp   `json:"time"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, errShape
	}
	out := make([]Backup, 0, len(raw))
	for _, r := range raw {
		out = append(out, Backup{Name: clip(r.Name, 200), Type: clip(r.Type, 20), Size: int64(max(r.Size, 0)), Time: r.Time.time()})
	}
	return Newest(out), nil
}

// Newest sorts backups newest first and keeps MaxBackups.
func Newest(list []Backup) []Backup {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Time.After(list[j].Time) })
	if len(list) > MaxBackups {
		list = list[:MaxBackups]
	}
	return list
}

// DecodeBackupTask finds the Backup task in an *arr app's /system/task
// list and keeps its interval (minutes), lastExecution and lastStartTime.
func DecodeBackupTask(body []byte) (Task, error) {
	var raw []struct {
		Name          string  `json:"name"`
		TaskName      string  `json:"taskName"`
		Interval      float64 `json:"interval"`
		LastExecution stamp   `json:"lastExecution"`
		LastStartTime stamp   `json:"lastStartTime"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Task{}, errShape
	}
	for _, r := range raw {
		if strings.EqualFold(r.TaskName, "Backup") || (r.TaskName == "" && strings.EqualFold(r.Name, "Backup")) {
			return Task{Found: true, Interval: time.Duration(max(r.Interval, 0)) * time.Minute,
				LastExecution: r.LastExecution.time(), LastStartTime: r.LastStartTime.time()}, nil
		}
	}
	return Task{}, nil
}

// DecodeHow reads how an *arr app is updated from its /system/status
// answer. Nothing else in it (paths, authentication, the database) is
// decoded.
func DecodeHow(body []byte) (How, error) {
	var raw struct {
		Mechanism      string `json:"packageUpdateMechanism"`
		Message        string `json:"packageUpdateMechanismMessage"`
		PackageVersion string `json:"packageVersion"`
		Branch         string `json:"branch"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return How{}, errShape
	}
	return How{Mechanism: clip(raw.Mechanism, 20), Message: clip(raw.Message, 2000),
		PackageVersion: clip(raw.PackageVersion, 60), Branch: clip(raw.Branch, 40)}, nil
}

// clip bounds a decoded string, in runes, without changing it otherwise.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
