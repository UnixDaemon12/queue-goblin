package audit

import (
	"fmt"
	"strconv"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
)

// Every text in this file is fixed: it names an app (from the closed set)
// and, in the journal text only, the item's name. None takes an app's
// message, an address, a path or a download id (S16, S17, S19). A change
// that needs a new follow-up adds a Note and its line in followNotes.

// resultNote is a result record's note: by verb and outcome only.
func resultNote(v action.Verb, app action.App, o action.Outcome, pending bool) string {
	name := app.Name()
	switch o {
	case action.Failed:
		return name + " answered with an error."
	case action.Unknown:
		return "No answer from " + name + " in time: it may or may not have done it."
	}
	switch {
	case v == action.Queue && pending:
		return name + " took the removal; it was not confirmed yet."
	case v == action.Queue:
		return name + " removed the download and blocklisted the release."
	case v == action.Search && pending:
		return name + " accepted the search; it was still running."
	case v == action.Search:
		return name + " finished the search."
	case v == action.Import && pending:
		return name + " accepted the re-check; it was still running."
	case v == action.Import:
		return name + " re-checked its finished downloads."
	case v == action.Requests && pending:
		return "Seerr took the request; it has not reached the app yet."
	}
	return "Seerr sent the request through again."
}

// Reason is why a run was refused after its ticket was found (S8 steps 9,
// 11 and 12), for a refused record's note.
type Reason uint8

// The reasons.
const (
	WrongPassword Reason = iota + 1 // step 9: the Queue Goblin password was wrong
	StateChanged                    // step 11: the live state no longer matched the plan
	LimitReached                    // step 12: a limit was reached at the reservation
)

var refusedNotes = map[Reason]string{
	WrongPassword: "Refused: wrong Queue Goblin password. Nothing was sent.",
	StateChanged:  "Refused: the app's state changed since the confirmation page. Nothing was sent.",
	LimitReached:  "Refused: one of Queue Goblin's limits was reached. Nothing was sent.",
}

// moreNote counts the refusals past RefusedCap in one window.
func moreNote(n int) string {
	if n == 1 {
		return "1 more refusal in these 10 minutes, not recorded one by one."
	}
	return strconv.Itoa(n) + " more refusals in these 10 minutes, not recorded one by one."
}

// Note is what a follow-up found, as fixed text.
type Note uint8

// The follow-up notes (sections 3.0, 3.1, 3.5 and S21 of the actions
// design). The App of a Followup is the app the text names: for a Seerr
// retry, the Radarr or Sonarr the request goes to.
const (
	// NoteConfirmedFailed: the app recorded the failed download (action 1).
	NoteConfirmedFailed Note = iota + 1
	// NoteNotRecordedFailed: the app removed the download but recorded no
	// failure, so it may grab the same release again (action 1; bad news).
	NoteNotRecordedFailed
	// NoteFinished: a command the app was still running finished.
	NoteFinished
	// NoteNotFinished: the command ended without success (bad news).
	NoteNotFinished
	// NoteStillRunning: the command was still running when the follow-up
	// stopped after 5 minutes.
	NoteStillRunning
	// NoteNotChecked: Queue Goblin's settings changed, so the follow-up stopped
	// (S21).
	NoteNotChecked
	// NoteSeerrAdded: Seerr added the request to the app.
	NoteSeerrAdded
	// NoteSeerrNotAdded: Seerr approved it but did not add it (bad news).
	NoteSeerrNotAdded
	// NoteSeerrOtherItem: Seerr says it added it, but the app Queue Goblin reads
	// has another item under that id (bad news).
	NoteSeerrOtherItem
	// NoteResultNotConfirmed never claims that a completed command is still running.
	NoteResultNotConfirmed
	// Import outcomes are derived from checked per-item queue/history evidence.
	NoteImportsConfirmed
	NoteImportsUnconfirmed
	// Seerr completion is observed state, not proof nothing was sent.
	NoteSeerrAlreadyAvailable
	NoteSeerrRetryFailed
)

// 13 and 14 are the Seerr retry notes above.
const NoteSearchVerified Note = 15

type SearchCounts struct {
	Grabbed int `json:"-"`
	Total   int `json:"-"`
}

type followNote struct {
	outcome action.Outcome
	bad     bool // bad news: an action:followup journal event (S19)
	text    func(app string) string
}

var followNotes = map[Note]followNote{
	NoteSeerrAlreadyAvailable: {action.Done, false, func(string) string { return "Seerr now marks this request completed." }},
	NoteSeerrRetryFailed:      {action.Failed, true, func(string) string { return "Seerr marks this retry failed again. Check Seerr’s settings and log." }},
	NoteResultNotConfirmed:    {action.Unknown, true, func(a string) string { return "Queue Goblin could not confirm the result. Check " + a + "'s history." }},
	NoteImportsConfirmed:      {action.Done, false, func(a string) string { return a + " imports were confirmed." }},
	NoteImportsUnconfirmed:    {action.Unknown, true, func(a string) string { return "Some " + a + " imports remain unconfirmed." }},
	NoteSearchVerified:        {action.Done, false, func(a string) string { return a + " search history was checked." }},

	NoteConfirmedFailed: {action.Done, false, func(a string) string {
		return "Confirmed: " + a + " recorded the failed download and blocklisted the release."
	}},
	NoteNotRecordedFailed: {action.Failed, true, func(a string) string {
		return a + " removed the download but did not record it as failed, so it may grab the same release again. Check " + a + "'s blocklist."
	}},
	NoteFinished:     {action.Done, false, func(a string) string { return a + " finished it." }},
	NoteNotFinished:  {action.Failed, true, func(a string) string { return a + " reported that it did not finish it." }},
	NoteStillRunning: {action.Unknown, false, func(a string) string { return a + " was still working on it after 5 minutes." }},
	NoteNotChecked:   {action.Unknown, false, func(string) string { return "Not checked: Queue Goblin's settings changed." }},
	NoteSeerrAdded:   {action.Done, false, func(a string) string { return "Seerr added it to " + a + "." }},
	NoteSeerrNotAdded: {action.Failed, true, func(a string) string {
		return "Seerr approved it but has not added it to " + a + "; check Seerr's " + a + " servers."
	}},
	NoteSeerrOtherItem: {action.Unknown, true, func(a string) string {
		return "Seerr says it added it to " + a + ", but the " + a + " Queue Goblin reads has a different item under that id."
	}},
}

// Followup is what a follow-up found: a Note, the app its text names, and
// the app item ids it saw (the movie or series a Seerr retry reached),
// which the limiter remembers.
// ImportCounts contains bounded numeric outcomes only, never upstream messages.
type ImportCounts struct {
	Imported    int `json:"-"`
	Waiting     int `json:"-"`
	Unconfirmed int `json:"-"`
}

type Followup struct {
	Search *SearchCounts `json:"-"`
	Import *ImportCounts `json:"-"`

	Note  Note
	App   action.App
	Items []action.ItemKey
}

// text is the note's fixed text; "" for a note that is not one.
func (f Followup) validImport() bool {
	isImport := f.Note == NoteImportsConfirmed || f.Note == NoteImportsUnconfirmed
	if !isImport {
		return f.Import == nil
	}
	c := f.Import
	if c == nil || (f.App != action.Sonarr && f.App != action.Radarr) {
		return false
	}
	if c.Imported < 0 || c.Imported > 20 || c.Waiting < 0 || c.Waiting > 20 || c.Unconfirmed < 0 || c.Unconfirmed > 20 {
		return false
	}
	total := c.Imported + c.Waiting + c.Unconfirmed
	if total < 1 || total > 20 {
		return false
	}
	return (f.Note == NoteImportsConfirmed) == (c.Waiting == 0 && c.Unconfirmed == 0)
}

func (f Followup) validSearch() bool {
	if f.Note != NoteSearchVerified {
		return f.Search == nil
	}
	c := f.Search
	return c != nil && (f.App == action.Sonarr || f.App == action.Radarr) && c.Total >= 1 && c.Total <= 10 && c.Grabbed >= 0 && c.Grabbed <= c.Total && (f.App != action.Radarr || c.Total == 1)
}

func (f Followup) text() string {
	if !f.validSearch() {
		return ""
	}
	if f.Note == NoteSearchVerified && f.validImport() {
		if f.Search.Grabbed == 0 {
			return f.App.Name() + " searched and grabbed nothing. If no indexer answered, see Indexers."
		}
		return fmt.Sprintf("%s searched and found releases for %d of %d items.", f.App.Name(), f.Search.Grabbed, f.Search.Total)
	}
	if !f.validImport() {
		return ""
	}
	if f.Import != nil {
		return fmt.Sprintf("%s import re-check: %d imported, %d still waiting, %d unconfirmed.", f.App.Name(), f.Import.Imported, f.Import.Waiting, f.Import.Unconfirmed)
	}

	n, ok := followNotes[f.Note]
	if !ok {
		return ""
	}
	return n.text(f.App.Name())
}

// Event is the journal event for the run's result (S19): key
// action:<verb>, kind action, info when done and warn otherwise, fixed
// text per verb and outcome with the item's name (never an app message,
// the address or the session label), linked to the page the form came
// from. journal.Record takes it as it is.
func (a *Action) Event(r action.Result) journal.Event {
	status := journal.Info
	if r.Outcome != action.Done {
		status = journal.Warn
	}
	return journal.Event{Time: a.log.now(), Key: "action:" + string(a.base.Verb), Kind: journal.KindAction, Status: status,
		Text: journalText(a.base.Verb, a.base.App, r.Outcome, r.Pending, a.base.Target.Title), Href: a.href()}
}

// FollowupEvent is the journal event for a follow-up whose news is bad
// (action:followup, warn, its fixed note); ok is false for good news,
// which goes only to the action log (S19).
func (a *Action) FollowupEvent(f Followup) (e journal.Event, ok bool) {
	if !f.validImport() || !f.validSearch() {
		return journal.Event{}, false
	}
	n, known := followNotes[f.Note]
	if !known || !n.bad || !f.validImport() {
		return journal.Event{}, false
	}
	return journal.Event{Time: a.log.now(), Key: journal.KeyActionFollowup, Kind: journal.KindAction, Status: journal.Warn,
		Text: f.text(), Href: a.href()}, true
}

// LogLine is the run's log line (S18): "action a-3f9a1c2e7b10 queue on
// Sonarr queue item 381932952 from 192.0.2.10 (session 7c41d0aa): done,
// HTTP 200". No title, ticket, CSRF token or download id.
func (a *Action) LogLine(r action.Result) string {
	b := a.base
	out := string(r.Outcome)
	if r.Outcome == action.Done && r.Pending {
		out = "done, not confirmed"
	}
	addr := "an unknown address"
	if b.By.Addr.IsValid() {
		addr = b.By.Addr.String()
	}
	line := fmt.Sprintf("action %s %s on %s %s from %s (session %s): %s", b.ID, b.Verb, b.App.Name(), targetWords(*b.Target), addr, b.By.Session, out)
	if s := httpStatus(r.HTTP); s != 0 {
		line += fmt.Sprintf(", HTTP %d", s)
	}
	return line
}

// FollowupLine is a follow-up's log line: "action a-3f9a1c2e7b10
// follow-up: <its fixed note>".
func (a *Action) FollowupLine(f Followup) string {
	t := f.text()
	if t == "" {
		t = "nothing known"
	}
	return "action " + a.base.ID + " follow-up: " + t
}

// href is the page the form came from, when it is one of the pages that
// hold fix-it forms.
func (a *Action) href() string {
	if from, ok := action.ParseFrom(string(a.from)); ok {
		return string(from)
	}
	return ""
}

// targetWords names a target by its ids, for the log line.
func targetWords(t Target) string {
	switch t.What {
	case action.WhatQueue:
		return fmt.Sprintf("queue item %d", t.Item)
	case action.WhatImports:
		return "finished downloads"
	case action.WhatSeason:
		return fmt.Sprintf("season %d of series %d", t.Season, t.Item)
	}
	return fmt.Sprintf("%s %d", t.What, t.Item)
}

// journalText is the journal text for a run: fixed per verb and outcome,
// with the item's name.
func journalText(v action.Verb, app action.App, o action.Outcome, pending bool, item string) string {
	name := app.Name()
	switch v {
	case action.Queue:
		thing := "a download"
		if item != "" {
			thing = "a download of " + item
		}
		switch o {
		case action.Done:
			return "Removed and blocklisted " + thing + " in " + name + "."
		case action.Failed:
			return name + " answered with an error when asked to remove " + thing + "."
		}
		return "No answer from " + name + " when asked to remove " + thing + "; it may or may not have done it."
	case action.Search:
		thing := "an item"
		if item != "" {
			thing = item
		}
		switch {
		case o == action.Done && pending:
			return "Asked " + name + " to search for " + thing + "; it was still searching."
		case o == action.Done:
			return "Searched for " + thing + " in " + name + "."
		case o == action.Failed:
			return name + " answered with an error when asked to search for " + thing + "."
		}
		return "No answer from " + name + " when asked to search for " + thing + "; it may or may not have done it."
	case action.Import:
		switch {
		case o == action.Done && pending:
			return "Asked " + name + " to re-check its finished downloads; it was still working on it."
		case o == action.Done:
			return "Asked " + name + " to re-check its finished downloads."
		case o == action.Failed:
			return name + " answered with an error when asked to re-check its finished downloads."
		}
		return "No answer from " + name + " when asked to re-check its finished downloads; it may or may not have done it."
	}
	thing := "the request"
	if item != "" {
		thing = "the request for " + item
	}
	switch {
	case o == action.Done && pending:
		return "Seerr took " + thing + "; it has not reached the app yet."
	case o == action.Done:
		return "Sent " + thing + " through Seerr again."
	case o == action.Failed:
		return "Seerr answered with an error when asked to send " + thing + " through again."
	}
	return "No answer from Seerr when asked to send " + thing + " through again; it may or may not have done it."
}
