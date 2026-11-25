package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/trash"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// Guided is what the TRaSH checks read from an app, besides its settings.
type Guided interface {
	CustomFormats(ctx context.Context) ([]arr.Format, error)
	QualityProfiles(ctx context.Context) ([]arr.QualityProfile, error)
	QualitySizes(ctx context.Context) ([]arr.QualitySize, error)
	DownloadClients(ctx context.Context) ([]arr.DownloadClient, error)
}

// guided is one app's data for the TRaSH checks.
type guided struct {
	formats     []arr.Format
	formatsRead bool // false when the custom formats could not be read
	profiles    []arr.QualityProfile
	sizes       []arr.QualitySize
	clients     []arr.DownloadClient
	errs        []readErr
}

// readErr is a read that failed: what was read, and why.
type readErr struct {
	what string
	err  error
}

// readGuided makes the four reads at once; errors keep a fixed order.
func readGuided(ctx context.Context, g Guided) guided {
	var d guided
	var errs [4]error
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); d.formats, errs[0] = g.CustomFormats(ctx) }()
	go func() { defer wg.Done(); d.profiles, errs[1] = g.QualityProfiles(ctx) }()
	go func() { defer wg.Done(); d.sizes, errs[2] = g.QualitySizes(ctx) }()
	go func() { defer wg.Done(); d.clients, errs[3] = g.DownloadClients(ctx) }()
	wg.Wait()
	d.formatsRead = errs[0] == nil
	for i, what := range []string{"custom formats", "quality profiles", "quality sizes", "download clients"} {
		if errs[i] != nil {
			d.errs = append(d.errs, readErr{what, errs[i]})
		}
	}
	return d
}

// propers is the Propers and Repacks setting as the app's settings page
// names it, not as its API sends it ("doNotPrefer").
func propers(v string) string {
	switch v {
	case "preferAndUpgrade":
		return "Prefer and Upgrade"
	case "doNotUpgrade":
		return "Do Not Upgrade Automatically"
	case "doNotPrefer":
		return "Do Not Prefer"
	}
	return words.Camel(v)
}

// source names the guide a check follows: "TRaSH Guides (bc42f96, 10 Nov
// 2026)".
func source(s *trash.Snapshot) string {
	return fmt.Sprintf("TRaSH Guides (%s, %s)", s.Commit[:7], words.Date(s.Date))
}

// trashChecks compares one app with the TRaSH Guides.
func trashChecks(svc string, set arr.Settings, haveSettings bool, d guided, s *trash.Snapshot) []Check {
	g := s.Apps[svc]
	if g == nil {
		return nil
	}
	app := title(svc)
	src := source(s)
	var out []Check
	add := func(c Check) {
		c.App, c.Source = svc, src
		if c.Key == "" {
			c.Key = "setup:" + svc + ":trash-" + strings.ToLower(strings.ReplaceAll(c.Name, " ", "-"))
		}
		out = append(out, c)
	}
	mm := "Settings > Media Management"
	naming := mm + " > Episode Naming"
	if svc == "radarr" {
		naming = mm + " > Movie Naming"
	}

	if haveSettings {
		c := Check{Area: "Media management", Name: "Rename", Have: onOff(set.Rename), Want: "on", Where: naming, Status: OK,
			Why: "File names carry the quality, custom formats and release group, which upgrades and re-imports rely on."}
		if !set.Rename {
			c.Status = Warn
			c.Why = fmt.Sprintf("%s keeps the release's own file names, so the quality, custom formats and release group are not in them and a re-import has less to go on.", app)
		}
		add(c)
		c = Check{Area: "Media management", Name: "Analyse video files", Have: onOff(set.AnalyseVideo), Want: "on",
			Where: mm + " > File Management", Status: OK, Why: "Custom formats and names that use the video's details (HDR, codec, audio) work."}
		if !set.AnalyseVideo {
			c.Status = Warn
			c.Why = fmt.Sprintf("%s does not read files' video details, so custom formats and names that use them (HDR, codec, audio) do not work for files already in the library.", app)
		}
		add(c)
		c = Check{Area: "Media management", Name: "Propers and Repacks", Have: propers(set.PropersAndRepacks), Want: propers("doNotPrefer"),
			Where: mm + " > File Management", Status: OK, Why: "The Repack/Proper custom formats decide, by score."}
		_, repackFormat := formatNamed(d.formats, "Repack/Proper")
		switch {
		case set.PropersAndRepacks == "doNotPrefer":
		case !d.formatsRead:
			c.Status = Unknown
			c.Why = "Queue Goblin could not read the custom formats, so it cannot tell whether this matters."
		case !repackFormat:
			c.Why = "Fine as it is: this setting matters once you use TRaSH's Repack/Proper custom format, which takes the decision over."
		default:
			c.Status = Info
			c.Why = "You use TRaSH's Repack/Proper custom format, and TRaSH sets this to Do Not Prefer so the format decides by score; otherwise the app prefers any proper, even one your formats score lower."
		}
		add(c)
		c = Check{Area: "Media management", Name: "Use Hardlinks", Have: onOff(set.Hardlinks), Want: "on",
			Where: mm + " > Importing", Status: OK, Why: "A finished torrent is hardlinked into the library, so it keeps seeding without taking twice the space."}
		if !set.Hardlinks {
			c.Status = Warn
			c.Why = "Every import is a copy, so a seeding torrent takes twice the space (and a move takes longer)."
			if d.clients != nil && !usesTorrents(d.clients) {
				c.Status = Info
				c.Why = fmt.Sprintf("%s has no torrent client, so imports are moves and this does not matter yet; turn it on before adding one, or each seeding torrent takes twice the space.", app)
			}
		}
		add(c)
		if set.Rename {
			out = append(out, namingChecks(svc, set, g, src)...)
		}
	}
	if len(d.sizes) > 0 || len(d.profiles) > 0 {
		if c, ok := sizeCheck(svc, d, g); ok {
			add(c)
		}
	}
	if len(d.formats) > 0 {
		add(formatsCheck(svc, d.formats, g))
	}
	for _, p := range d.profiles {
		if c, ok := profileCheck(svc, p, d.formats, g); ok {
			add(c)
		}
	}
	for _, c := range conflictChecks(svc, d.profiles, g) {
		add(c)
	}
	for _, c := range d.clients {
		if !c.Enable || c.Protocol != "usenet" || c.RemoveCompleted == nil || *c.RemoveCompleted {
			continue
		}
		add(Check{Area: "Download clients", Name: c.Name + ": Remove Completed", Key: fmt.Sprintf("setup:%s:client-%d-remove", svc, c.ID),
			Have: "off", Want: "on", Where: "Settings > Download Clients > " + c.Name, Status: Info,
			Why: fmt.Sprintf("Imported downloads stay in %s's history and folder after %s has imported them.", c.Name, app)})
	}
	return out
}

// namingChecks compares the file and folder formats with every variant
// TRaSH publishes (default, Plex, Emby, Jellyfin, original, p2p).
func namingChecks(svc string, set arr.Settings, g *trash.App, src string) []Check {
	var n map[string]map[string]json.RawMessage
	_ = json.Unmarshal(g.Naming, &n)
	strs := func(m map[string]json.RawMessage) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			var s string
			if json.Unmarshal(v, &s) == nil {
				out[k] = s
			}
		}
		return out
	}
	var fileVariants, folderVariants, seasonVariants map[string]string
	if svc == "radarr" {
		fileVariants, folderVariants = strs(n["file"]), strs(n["folder"])
	} else {
		var std map[string]json.RawMessage
		_ = json.Unmarshal(n["episodes"]["standard"], &std)
		fileVariants, folderVariants, seasonVariants = strs(std), strs(n["series"]), strs(n["season"])
	}
	where := "Settings > Media Management > Episode Naming"
	what := "Standard Episode Format"
	folder := "Series Folder Format"
	if svc == "radarr" {
		where, what, folder = "Settings > Media Management > Movie Naming", "Standard Movie Format", "Movie Folder Format"
	}
	var out []Check
	one := func(name, have string, variants map[string]string, why string) {
		if len(variants) == 0 {
			return
		}
		c := Check{App: svc, Area: "Naming", Name: name, Key: "setup:" + svc + ":trash-" + strings.ToLower(strings.ReplaceAll(name, " ", "-")),
			Where: where, Source: src, Have: have, Want: variants["default"], Status: OK}
		var names []string
		for k := range variants {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if strings.TrimSpace(variants[k]) == strings.TrimSpace(have) {
				c.Why = fmt.Sprintf("It is TRaSH's %q format.", k)
				out = append(out, c)
				return
			}
		}
		c.Status, c.Why = Info, why
		if c.Want == "" {
			c.Want = variants["standard"] // Radarr's name for the default
		}
		if c.Want == "" {
			c.Want = variants[names[0]]
		}
		out = append(out, c)
	}
	one(what, set.StandardFormat, fileVariants, "It differs from TRaSH's formats. Theirs carry the quality, custom formats, media details and release group, which help re-imports and upgrades; a Plex, Emby or Jellyfin variant adds the database id.")
	one(folder, set.FolderFormat, folderVariants, "It differs from TRaSH's folder formats. Theirs add the database id the media server can match on (the Plex, Emby or Jellyfin variants).")
	if svc == "sonarr" {
		one("Season Folder Format", set.SeasonFolderFormat, seasonVariants, "It differs from TRaSH's season folder format.")
	}
	return out
}

// sizeCheck compares minimum sizes with TRaSH's: a lower minimum lets in
// smaller (often fake or poor) releases. TRaSH has several size tables:
// series or movie, and anime and SQP ones, which count when a profile's
// name points to them.
func sizeCheck(svc string, d guided, g *trash.App) (Check, bool) {
	tables := sizeTables(svc, g)
	if len(tables) == 0 {
		return Check{}, false
	}
	c := Check{Area: "Quality", Name: "Quality sizes", Where: "Settings > Quality", Want: "TRaSH's minimums, in MB per minute", Status: OK}
	if len(d.sizes) > 0 {
		have := map[string]float64{}
		for _, s := range d.sizes {
			have[s.Quality] = s.Min
		}
		f, ok := fitSizes(have, tables, mainTable(svc), family(d.profiles))
		if !ok {
			return Check{}, false
		}
		c.Have = fmt.Sprintf("%d of %d at or above", f.compared-len(f.low), f.compared)
		c.Why = fmt.Sprintf("Every compared quality's minimum is at or above TRaSH's %s table.", tableName(f.table))
		if len(f.low) > 0 {
			c.Status = Info
			c.Why = fmt.Sprintf("Lower minimums than TRaSH's %s table let in smaller releases, which are often fakes or poor encodes: %s.", tableName(f.table), short(f.low, 5))
		}
		return c, true
	}
	// Sonarr 5 keeps sizes on each profile. Profiles named like TRaSH's are
	// compared if there are any, else every profile that sets sizes; each
	// is named, since an unused profile may well keep the defaults.
	var named, all []arr.QualityProfile
	for _, p := range d.profiles {
		if len(profileSizes(p)) == 0 {
			continue
		}
		all = append(all, p)
		if _, ok := g.ProfileByName(p.Name); ok {
			named = append(named, p)
		}
	}
	if len(named) > 0 {
		all = named
	}
	var below []string
	compared := 0
	for _, p := range all {
		f, ok := fitSizes(profileSizes(p), tables, mainTable(svc), family([]arr.QualityProfile{p}))
		if !ok {
			continue
		}
		compared++
		if len(f.low) > 0 {
			below = append(below, fmt.Sprintf("%s (against TRaSH's %s table): %s", p.Name, tableName(f.table), short(f.low, 3)))
		}
	}
	if compared == 0 {
		return Check{}, false
	}
	c.Where = "Settings > Profiles (Sonarr 5 keeps sizes on each profile)"
	c.Have = fmt.Sprintf("%d of %d profiles at or above", compared-len(below), compared)
	c.Why = "Every compared profile's minimums are at or above one of TRaSH's size tables."
	if len(below) > 0 {
		c.Status = Info
		if len(below) > 3 {
			below = append(below[:3], fmt.Sprintf("and %d more profiles", len(below)-3))
		}
		c.Why = "Lower minimums than TRaSH's let in smaller releases, which are often fakes or poor encodes. " + strings.Join(below, "; ") + "."
	}
	return c, true
}

// mainTable is the size table for most libraries: "series" or "movie".
func mainTable(svc string) string {
	if svc == "radarr" {
		return "movie"
	}
	return "series"
}

// sizeTables are TRaSH's size tables for the app, the main one first.
func sizeTables(svc string, g *trash.App) []trash.SizeSet {
	var out []trash.SizeSet
	for _, ss := range g.Sizes {
		switch {
		case ss.Type == mainTable(svc):
			out = append([]trash.SizeSet{ss}, out...)
		case len(ss.Qualities) > 0:
			out = append(out, ss)
		}
	}
	return out
}

// tableName is how a size table is named in advice.
func tableName(t string) string {
	return strings.NewReplacer("sqp", "SQP", "uhd", "UHD", "-", " ").Replace(t)
}

// family is the kind of size table the profiles' names point to: "anime"
// or "sqp" when a name mentions anime or SQP (as TRaSH's do), else "".
func family(profiles []arr.QualityProfile) string {
	for _, p := range profiles {
		n := strings.ToLower(p.Name)
		switch {
		case strings.Contains(n, "anime"):
			return "anime"
		case strings.Contains(n, "sqp"):
			return "sqp"
		}
	}
	return ""
}

// profileSizes are the minimums a Sonarr 5 profile sets, by quality name.
func profileSizes(p arr.QualityProfile) map[string]float64 {
	out := map[string]float64{}
	var walk func([]arr.ProfileItem)
	walk = func(items []arr.ProfileItem) {
		for _, it := range items {
			if it.Quality != nil && it.MinSize != nil {
				out[it.Quality.Name] = *it.MinSize
			}
			walk(it.Items)
		}
	}
	walk(p.Items)
	return out
}

// sizeFit is how a set of minimums compares with one TRaSH table.
type sizeFit struct {
	table    string
	compared int
	low      []string
}

// fitSizes compares minimums with the main table and with the tables of
// the kind the profile names point to (anime, SQP). A table they fully
// meet is the answer. Otherwise the advice uses the closest table of that
// kind, else the main table. ok is false when no table shares a quality
// with them. tables has the main table first.
func fitSizes(have map[string]float64, tables []trash.SizeSet, main, kind string) (sizeFit, bool) {
	var fits []sizeFit
	for _, t := range tables {
		if t.Type != main && (kind == "" || !strings.HasPrefix(t.Type, kind)) {
			continue
		}
		f := sizeFit{table: t.Type}
		qs := append([]trash.QualitySize(nil), t.Qualities...)
		sort.Slice(qs, func(i, j int) bool { return qs[i].Quality < qs[j].Quality })
		for _, q := range qs {
			h, ok := have[q.Quality]
			if !ok {
				continue
			}
			f.compared++
			if h+0.05 < q.Min {
				f.low = append(f.low, fmt.Sprintf("%s %g (TRaSH %g)", q.Quality, h, q.Min))
			}
		}
		if f.compared > 0 {
			fits = append(fits, f)
		}
	}
	if len(fits) == 0 {
		return sizeFit{}, false
	}
	for _, f := range fits {
		if len(f.low) == 0 {
			return f, true
		}
	}
	best := -1
	for i, f := range fits {
		if kind != "" && strings.HasPrefix(f.table, kind) && (best < 0 || len(f.low) < len(fits[best].low)) {
			best = i
		}
	}
	if best < 0 {
		best = 0 // the main table
	}
	return fits[best], true
}

// formatNamed finds a custom format by name, ignoring case.
func formatNamed(formats []arr.Format, name string) (arr.Format, bool) {
	for _, f := range formats {
		if strings.EqualFold(strings.TrimSpace(f.Name), name) {
			return f, true
		}
	}
	return arr.Format{}, false
}

// usesTorrents reports an enabled torrent download client.
func usesTorrents(clients []arr.DownloadClient) bool {
	for _, c := range clients {
		if c.Enable && c.Protocol == "torrent" {
			return true
		}
	}
	return false
}

func toTrash(ss []arr.FormatSpec) []trash.Spec {
	out := make([]trash.Spec, len(ss))
	for i, s := range ss {
		out[i] = trash.Spec{Implementation: s.Implementation, Negate: s.Negate, Required: s.Required, Fields: s.Fields}
	}
	return out
}

// formatsCheck finds custom formats named like TRaSH's whose conditions
// differ from TRaSH's current version (an older copy, or an edited one).
func formatsCheck(svc string, formats []arr.Format, g *trash.App) Check {
	var same, differ []string
	for _, f := range formats {
		t, ok := g.FormatByName(f.Name)
		if !ok {
			continue
		}
		if trash.SameSpecs(t.Specs, toTrash(f.Specs)) {
			same = append(same, f.Name)
		} else {
			differ = append(differ, f.Name)
		}
	}
	matched := len(same) + len(differ)
	c := Check{Area: "Custom formats", Name: "Custom formats", Where: "Settings > Custom Formats", Status: OK,
		Have: fmt.Sprintf("%d of %d named like TRaSH's", matched, len(formats)), Want: "TRaSH's current conditions"}
	switch {
	case matched == 0:
		c.Why = "None of the custom formats is named like one of TRaSH's, so there is nothing to compare."
	case len(differ) == 0:
		c.Why = fmt.Sprintf("All %d match TRaSH's current version.", matched)
	default:
		sort.Strings(differ)
		list := differ
		if len(list) > 8 {
			list = append(append([]string(nil), list[:8]...), fmt.Sprintf("and %d more", len(differ)-8))
		}
		c.Status = Info
		c.Have = fmt.Sprintf("%d of %d differ", len(differ), matched)
		c.Why = "These differ from TRaSH's current version (an older copy, or edited): " + strings.Join(list, ", ") + ". Importing them again from the guide, or syncing with a tool such as Recyclarr, brings them up to date."
	}
	return c
}

// profileCheck compares a profile named like one of TRaSH's with it: the
// formats it must have, and their scores in TRaSH's score set.
func profileCheck(svc string, p arr.QualityProfile, formats []arr.Format, g *trash.App) (Check, bool) {
	tp, ok := g.ProfileByName(p.Name)
	if !ok {
		return Check{}, false
	}
	score := map[string]int{}
	for _, fi := range p.FormatItems {
		name := fi.Name
		if name == "" {
			for _, f := range formats {
				if f.ID == fi.Format {
					name = f.Name
				}
			}
		}
		score[strings.ToLower(name)] = fi.Score
	}
	var differ, missing []string
	compared := 0
	for name := range tp.FormatItems {
		t, ok := g.FormatByName(name)
		if !ok {
			continue
		}
		want, ok := t.Score(tp.ScoreSet)
		if !ok {
			continue
		}
		compared++
		got, has := score[strings.ToLower(name)]
		switch {
		case !has || (got == 0 && want != 0):
			missing = append(missing, name)
		case got != want:
			differ = append(differ, fmt.Sprintf("%s %d (TRaSH %d)", name, got, want))
		}
	}
	if compared == 0 {
		return Check{}, false
	}
	sort.Strings(differ)
	sort.Strings(missing)
	listed := fmt.Sprintf("The %d formats TRaSH's profile lists score as TRaSH's.", compared)
	if compared == 1 {
		listed = "The one format TRaSH's profile lists scores as TRaSH's."
	}
	c := Check{Area: "Profiles", Name: p.Name + " profile", Key: fmt.Sprintf("setup:%s:trash-profile-%d", svc, p.ID),
		Where: "Settings > Profiles > " + p.Name, Want: "TRaSH's " + tp.Name + " scores", Status: OK,
		Have: fmt.Sprintf("%d of %d scores as TRaSH's", compared-len(differ)-len(missing), compared),
		Why:  listed + " " + groupsNote}
	if len(differ)+len(missing) == 0 {
		return c, true
	}
	c.Status = Info
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "not scored: "+short(missing, 6))
	}
	if len(differ) > 0 {
		parts = append(parts, "scored differently: "+short(differ, 6))
	}
	c.Why = "It is named like TRaSH's profile but " + strings.Join(parts, "; ") + ". " + groupsNote
	return c, true
}

// groupsNote: TRaSH adds its unwanted formats to profiles through groups,
// which the snapshot does not hold yet.
const groupsNote = "TRaSH's groups of unwanted formats, such as BR-DISK and LQ, are not compared."

func short(list []string, n int) string {
	if len(list) > n {
		return strings.Join(list[:n], ", ") + fmt.Sprintf(" and %d more", len(list)-n)
	}
	return strings.Join(list, ", ")
}

// conflictChecks finds profiles that score two formats TRaSH says never to
// use together (they match the same releases in opposite ways).
func conflictChecks(svc string, profiles []arr.QualityProfile, g *trash.App) []Check {
	var out []Check
	for _, p := range profiles {
		scored := map[string]bool{}
		for _, fi := range p.FormatItems {
			if fi.Score != 0 {
				scored[strings.ToLower(fi.Name)] = true
			}
		}
		for _, group := range g.Conflicts {
			var both []string
			for _, n := range group {
				if scored[strings.ToLower(n)] {
					both = append(both, n)
				}
			}
			if len(both) > 1 {
				out = append(out, Check{Area: "Profiles", Name: p.Name + " conflicting formats",
					Key:   fmt.Sprintf("setup:%s:trash-conflict-%d-%s", svc, p.ID, strings.ToLower(strings.ReplaceAll(both[0], " ", "-"))),
					Where: "Settings > Profiles > " + p.Name, Status: Warn, Have: strings.Join(both, " and "), Want: "only one of them",
					Why: "TRaSH says never to score these together: they match the same releases in opposite ways, so the scores fight."})
			}
		}
	}
	return out
}
