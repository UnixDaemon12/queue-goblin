// Package updates judges what the apps say about updates and backups, for
// the Apps page's "Updates and backups" panel, the Overview and /metrics.
// It reads nothing itself: the readers in internal/arr and internal/apps
// fetch the answers, and the decoders here keep only named fields.
package updates

import "time"

// Update states.
const (
	Waiting = "waiting" // the app reports a newer release
	Current = "current" // the app reports none
	Unknown = "unknown" // no usable answer
	None    = "none"    // the app has no update check Queue Goblin reads
)

// Report is the panel: one row per app Queue Goblin reads.
type Report struct {
	Rows []Row `json:"rows"`
}

// Row is one app.
type Row struct {
	Service string  `json:"service"` // Queue Goblin's kind word: sonarr, bazarr, sabnzbd
	Name    string  `json:"name"`    // as people write it
	Version string  `json:"version,omitempty"`
	Update  Update  `json:"update"`
	Backups Backups `json:"backups,omitzero"` // zero when the app has no backup list Queue Goblin reads
}

// Update is what the update cell says.
type Update struct {
	State   string   `json:"state"`
	Newest  string   `json:"newest,omitempty"` // the waiting version, when the app names one
	Text    string   `json:"text"`
	How     string   `json:"how,omitempty"`     // how to update, in plain words
	Message string   `json:"message,omitempty"` // the package author's own words, cleaned and clipped
	Notes   []string `json:"notes,omitempty"`
}

// IsWaiting reports whether the app reports a newer release.
func (u Update) IsWaiting() bool { return u.State == Waiting }

// Backups is what the backup cell says.
type Backups struct {
	Status string    `json:"status,omitempty"` // ok, info, warn or unknown
	Text   string    `json:"text,omitempty"`   // the rule's sentence
	Newest string    `json:"newest,omitempty"` // "2 days ago, scheduled"
	Name   string    `json:"name,omitempty"`   // the newest file's name when it has the app's own shape, else "a backup"
	Time   time.Time `json:"time,omitzero"`    // the newest backup's time
}

// Check is one app's answer about updates.
type Check struct {
	// Waiting is nil when the app gave no answer Queue Goblin can use.
	Waiting *bool
	// Newest is the newest version the app names (the *arrs, Bazarr).
	Newest string
	// Running is the version the app ran when it answered.
	Running string
	// AsReported names an app whose "no update" also covers "could not
	// look" (Tautulli), so the cell says whose word it is.
	AsReported string
}

// How is how an *arr app is updated, from /system/status.
type How struct {
	Mechanism      string // builtIn, script, external, apt or docker
	Message        string // the package author's text
	PackageVersion string
	Branch         string
}

// Release is entry 0 of an *arr app's /update list.
type Release struct {
	Version     string
	Branch      string
	ReleaseDate time.Time
	Installed   bool
	Installable bool
	Latest      bool
}

// Backup is one file in an app's backup list.
type Backup struct {
	Name     string
	Type     string    // scheduled, manual, update; Bazarr: backup
	Size     int64     // bytes, when the app says
	SizeText string    // Bazarr's own words ("1.2 MB")
	Time     time.Time // the file's time
	DayOnly  bool      // Time is a day (Bazarr), not a moment
}

// Task is an *arr app's backup task.
type Task struct {
	Found         bool
	Interval      time.Duration
	LastExecution time.Time
	LastStartTime time.Time
}

// Schedule is Bazarr's backup schedule.
type Schedule string

// Bazarr's schedules; "" is one Queue Goblin cannot read.
const (
	Daily  Schedule = "daily"
	Weekly Schedule = "weekly"
	Manual Schedule = "manual"
)

// Listing is what an app's backup reads returned: the files and the
// schedule (an *arr app's backup task, or Bazarr's schedule).
type Listing struct {
	List     []Backup
	Task     Task
	Schedule Schedule
	Bazarr   bool
}

// Judge applies the listing's rule: Bazarr's, or the *arr apps'.
func (l Listing) Judge(name string, now time.Time, loc *time.Location) Backups {
	if l.Bazarr {
		return JudgeBazarr(l.List, l.Schedule, now, loc)
	}
	return JudgeArr(name, l.List, l.Task, now, loc)
}
