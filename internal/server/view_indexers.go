package server

import (
	"fmt"
	"html/template"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The Indexers page (roadmap 2.9): Prowlarr's scoreboard
// as a data table from 641px and one cell per indexer on phones, problems
// first and the fine ones folded under them. Each row is one indexer's
// own: one indexer failing is that indexer's problem, never Prowlarr's.
// The header counts what the Indexers tab's badge counts (placeCounts).
// No indexers at all is a Failing card, since Sonarr and Radarr then
// cannot find anything; but when Prowlarr's indexer list could not be
// read, Queue Goblin does not know that, and says Unknown.

func init() {
	registerView("indexers", func(s *Server) template.FuncMap {
		c := &pageNeeds{}
		return template.FuncMap{
			"ixBoard": func(p page) ixBoard {
				_, needs := c.get(s, p)
				return buildIxBoard(p.Snapshot, s.deps.Settings != nil, s.deps.Now(), needs)
			},
		}
	})
}

// ixRow is one indexer's row.
type ixRow struct {
	Name, Status              string
	Share                     float64
	Percent, Failed, Response string
	Grabs                     int
	Line                      string   // its first note, 12 words at most; "" when its group's heading says it
	More                      []string // its notes in full, when the line leaves some out
	Links                     bool     // a link that needs a person explains its failure
	Group                     string   // on a group's first row: the cause the group's rows share
	GroupN                    int      // and how many rows share it
}

// ixBoard is the whole page.
type ixBoard struct {
	Prowlarr    bool // Prowlarr is set up
	Read        bool // its scoreboard was read
	Days, Grabs int
	Total       int        // every indexer
	Need        placeCount // the page's own problems, as its tab's badge counts them
	Calm        bool       // nothing on the page needs a person: "All good"
	None        bool       // Prowlarr's list was read and holds no indexer
	Notes       []string   // what Queue Goblin could not read
	NotesLine   string     // the notes' card line
	Rows        []ixRow    // open: the rows that are not fine, or every row when all are
	Fine        []ixRow    // folded under them: the fine rows
	Apps        string     // "Sonarr and Radarr": who searches through the indexers
	Href        string     // Prowlarr's settings page, "" without one
}

// ixPaused is how the indexers package words Prowlarr's pause; the page
// says the time as the other pages do, never as an ISO date.
const ixPaused = "Prowlarr has paused it after failures until "

// The command's notes the page keys on (cmd/queue-goblin's scoreboard), in
// lower case: a test keeps them in step.
const (
	ixListPhrase    = "prowlarr's indexer list"
	ixBackoffPhrase = "prowlarr's back-off records"
)

func buildIxBoard(sn *Snapshot, settings bool, now time.Time, needs []Attention) ixBoard {
	var v ixBoard
	if sn == nil {
		return v
	}
	if _, ok := specByID("prowlarr"); ok && settings {
		v.Href = "/settings/app?id=" + url.QueryEscape("prowlarr")
	}
	var apps []string
	for _, x := range sn.Services {
		if strings.EqualFold(x.Name, "prowlarr") {
			v.Prowlarr = true
		} else {
			apps = append(apps, kindName(x.Name))
		}
	}
	switch n := len(apps); n {
	case 0:
		v.Apps = "Sonarr and Radarr"
	case 1:
		v.Apps = apps[0]
	default:
		v.Apps = strings.Join(apps[:n-1], ", ") + " and " + apps[n-1]
	}
	r := sn.Indexers
	if r == nil {
		return v
	}
	v.Read, v.Days, v.Grabs, v.Total = true, r.Days, r.TotalGrabs, len(r.Rows)
	// No rows says there are no indexers only when the list was read: a
	// note about anything but the back-off records leaves it unknown.
	v.None, v.NotesLine = len(r.Rows) == 0, "Queue Goblin could not read all of Prowlarr's records"
	for _, n := range r.Notes {
		if n = strings.TrimSpace(trace.Clean(n)); n != "" {
			v.Notes = append(v.Notes, n)
			low := strings.ToLower(n)
			if !strings.Contains(low, ixBackoffPhrase) {
				v.None = false
			}
			if strings.Contains(low, ixListPhrase) {
				v.NotesLine = "Queue Goblin could not read Prowlarr's indexer list"
			}
		}
	}
	for _, g := range Groups(needs, math.MaxInt) {
		if areaPage[g.Name] == "indexers" {
			for _, a := range g.Items {
				v.Need.add(a.Status, 1)
			}
		}
	}
	covered := coveredIndexers(sn.Links, now)
	calm := v.Need.Total() == 0 && len(v.Notes) == 0
	var rows []ixRow
	for _, row := range r.Rows {
		st := pillClass(row.Status)
		x := ixRow{Name: trace.Clean(row.Name), Status: st, Share: row.Share, Grabs: row.Grabs,
			Percent: fmt.Sprintf("%.0f%%", row.Share*100), Failed: fmt.Sprintf("%.0f%%", row.FailRate*100),
			Links: (st == "warn" || st == "fail") && covered[row.ID]}
		if row.AvgMs > 0 {
			x.Response = fmt.Sprintf("%.1f s", row.AvgMs/1000)
		}
		var notes []string
		for _, n := range row.Notes {
			if n == x.Failed+" of requests failed" {
				continue // the Failed column says it
			}
			if rest, ok := strings.CutPrefix(n, ixPaused); ok && rest != "" && !row.BackoffUntil.IsZero() {
				n = "Paused by Prowlarr after failures until " + words.When(row.BackoffUntil, now)
			}
			if n = strings.TrimSpace(trace.Clean(n)); n != "" {
				notes = append(notes, n)
			}
		}
		if len(notes) > 0 {
			x.Line = appShortLine("", notes[0], ": ", ", so ", "; ", ". ")
			if len(notes) > 1 || appCapFirst(strings.TrimSuffix(notes[0], ".")) != x.Line {
				x.More = notes
			}
		}
		if st == "fail" || st == "warn" || st == "unknown" {
			calm = false
		}
		rows = append(rows, x)
	}
	// The same cause on several rows that need a look is said once, as a
	// heading over them (design rule 8).
	shared := map[string]int{}
	for _, x := range rows {
		if x.Status != "ok" && x.Line != "" {
			shared[x.Status+"\x00"+x.Line]++
		}
	}
	group := func(x ixRow) string {
		if x.Status != "ok" && x.Line != "" && shared[x.Status+"\x00"+x.Line] > 1 {
			return x.Line
		}
		return ""
	}
	// Problems first, worst first; a group together; then the busiest.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if order[a.Status] != order[b.Status] {
			return order[a.Status] > order[b.Status]
		}
		if ga, gb := group(a), group(b); ga != gb {
			return ga != "" && (gb == "" || ga < gb)
		}
		return a.Grabs > b.Grabs
	})
	groups := make([]string, len(rows))
	for i := range rows {
		groups[i] = group(rows[i])
	}
	for i, g := range groups {
		if g == "" {
			continue
		}
		if i == 0 || groups[i-1] != g || rows[i-1].Status != rows[i].Status {
			rows[i].Group, rows[i].GroupN = g, shared[rows[i].Status+"\x00"+g]
		}
		rows[i].Line = ""
	}
	// The fine rows fold under the others; when every row is fine they are
	// the scoreboard itself, open.
	for _, x := range rows {
		if x.Status == "ok" {
			v.Fine = append(v.Fine, x)
		} else {
			v.Rows = append(v.Rows, x)
		}
	}
	if len(v.Rows) == 0 {
		v.Rows, v.Fine = v.Fine, nil
	}
	v.Calm = calm && v.Total > 0
	return v
}
