package action

// Search is cut from 1.0 (programme decision, 2026-11-23): the Search verb
// ships only once the lab proves every S13 deny case, and until then Queue
// Goblin says where the app's own search is. These lines are fixed text:
// no title, address or app answer goes into them, and nothing is read to
// say them.

// searchButton is where each app's own search for one item lives, by the
// app's own words.
var searchButton = map[App]string{
	Sonarr: "the series page > Search Monitored",
	Radarr: "the movie page > Search Movie",
}

// ManualSearch is the line for one item that a search would help: a
// request with no release found, or a download removed without searching
// again. "" for an app that does not search.
func ManualSearch(app App) string {
	b, ok := searchButton[app]
	if !ok {
		return ""
	}
	return "Search for it in " + app.Name() + ": Wanted > Missing, or " + b + "."
}

// ManualSearchWanted is the line for an app's whole Wanted list: missing
// items and items below the cutoff. "" for an app that does not search.
func ManualSearchWanted(app App) string {
	b, ok := searchButton[app]
	if !ok {
		return ""
	}
	return "Search in " + app.Name() + ": Wanted > Missing or Cutoff Unmet, or " + b + "."
}
