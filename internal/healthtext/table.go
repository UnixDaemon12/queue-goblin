package healthtext

// entry is what Queue Goblin says about one health check source.
type entry struct {
	text string // the plain line, 12 words at most, without the app's name
	fix  string // where to change it
	page string // the Queue Goblin page that owns this problem, or ""
	// own: the app's message is the point (a packager's note, why an
	// update cannot install), so Text shows the app's words and text is
	// only the Brief.
	own bool
	// covers are the keys of Queue Goblin's own problems that say the same as
	// this check, "<app>" standing for the app's id; one ending in ":" or
	// ">" covers every key it starts. A line alerts only while none of
	// them is raised (Line.AlertsAmong). prowlarrCovers replaces covers
	// for Prowlarr's own check of that source. Only problems that are
	// raised from this very check, or from the same condition, are listed:
	// the Links page's "<app> → download clients" carries every download
	// client check, "<app> → prowlarr" the indexer checks of indexers
	// Prowlarr manages, setup the settings it checks, and the Library and
	// Indexers pages missing root folders and failing Prowlarr indexers
	// (under the indexer's link, link:prowlarr>indexer:<id>, when it has
	// one).
	covers, prowlarrCovers []string
	// update: a notice or warning from this source is an update notice,
	// folded into Report.Updates; at error it is a line like any other.
	// Sonarr, Radarr, Prowlarr and Lidarr send "a new update is available"
	// at warning level (Prowlarr at error once its build is over 180 days
	// old) and an update that cannot install at error.
	update bool
}

// unknownBrief is the Brief of a source the table does not know: a fixed
// sentence, so no word of the app's reaches alerts or the journal.
const unknownBrief = "A health check Queue Goblin has no plain words for yet"

// table maps a source, lower case, to its words. The names are the health
// check classes of Sonarr, Radarr, Prowlarr and Lidarr, as their source
// trees named them on 2026-11-13 (a test keeps that list); they were not
// checked against a running app. A source missing
// here, or renamed later, only means the app's own words show instead.
//
// A page is set when another Queue Goblin page already explains the problem
// (one home per problem): Downloads for the hand-off to download clients,
// Indexers for indexer failures, Links for Prowlarr's sync, Library for
// root folders and mounts, Config for the settings Queue Goblin checks, Apps
// for updates.
var table = map[string]entry{
	// Download clients and the hand-off.
	"downloadclientcheck": {text: "Cannot use any download client",
		fix: "Settings → Download Clients: add one, or test the one there.", page: "/downloads", covers: []string{"link:<app>>download clients"}},
	"downloadclientstatuscheck": {text: "A download client is paused after repeated failures",
		fix: "Settings → Download Clients: test it, and check the client is running.", page: "/downloads", covers: []string{"link:<app>>download clients"}},
	"downloadclientrootfoldercheck": {text: "A download client saves into a library folder",
		fix: "Point the client's download folder outside the root folders.", covers: []string{"link:<app>>download clients"}},
	"downloadclientsortingcheck": {text: "A download client sorts downloads, so imports can fail",
		fix: "Turn off sorting for this category in the download client.", covers: []string{"link:<app>>download clients"}},
	"downloadclientremovescompleteddownloadscheck": {text: "A download client removes finished downloads before import",
		fix: "Turn off removal in the client; the app removes them after import.", covers: []string{"link:<app>>download clients"}},
	"remotepathmappingcheck": {text: "Cannot see where a download client puts finished downloads",
		fix: "Settings → Download Clients → Remote Path Mappings, or the mounts.", page: "/downloads", covers: []string{"folder:<app>:", "link:<app>>download clients"}},
	"importmechanismcheck": {text: "Completed Download Handling is off",
		fix: "Settings → Download Clients: turn on Completed Download Handling.", page: "/config", covers: []string{"setup:<app>:completed-download-handling", "link:<app>>download clients"}},

	// Indexers.
	"indexerstatuscheck": {text: "Indexers are paused after failures",
		fix: "Settings → Indexers: test the failing indexer.", page: "/indexers", covers: []string{"link:<app>>prowlarr"}, prowlarrCovers: []string{"indexer:", "link:prowlarr>indexer:"}},
	"indexerlongtermstatuscheck": {text: "Indexers have failed for more than six hours",
		fix: "Settings → Indexers: test the failing indexer.", page: "/indexers", covers: []string{"link:<app>>prowlarr"}, prowlarrCovers: []string{"indexer:", "link:prowlarr>indexer:"}},
	"indexerrsscheck": {text: "No indexer has RSS on, so nothing is grabbed unasked",
		fix: "Settings → Indexers: turn on RSS for at least one.", page: "/config", covers: []string{"setup:<app>:indexer-rss", "link:<app>>prowlarr"}},
	"indexersearchcheck": {text: "No indexer has Automatic Search on",
		fix: "Settings → Indexers: turn on Automatic Search for at least one.", page: "/config", covers: []string{"setup:<app>:indexer-search", "link:<app>>prowlarr"}},
	"indexerjackettallcheck": {text: "An indexer uses Jackett's \"all\" feed, which is not supported",
		fix: "Add each Jackett indexer on its own."},
	"indexerdownloadclientcheck": {text: "An indexer names a download client that no longer exists",
		fix: "Settings → Indexers: pick a download client for it."},
	"indexernodefinitioncheck": {text: "An indexer's definition is gone from Prowlarr",
		fix: "Prowlarr → Indexers: delete it or add its replacement."},
	"indexervipcheck": {text: "An indexer's VIP status ends soon",
		fix: "Renew it on the indexer's site, then update it in Prowlarr."},
	"indexervipexpiredcheck": {text: "An indexer's VIP status has expired",
		fix: "Renew it on the indexer's site, then update it in Prowlarr."},
	"indexerproxystatuscheck": {text: "An indexer proxy is paused after failures",
		fix: "Prowlarr → Settings → Indexers: test the proxy."},
	"applicationstatuscheck": {text: "Cannot sync indexers to an app after failures",
		fix: "Prowlarr → Settings → Apps: test the app.", page: "/links"},
	"applicationlongtermstatuscheck": {text: "Cannot sync indexers to an app for over six hours",
		fix: "Prowlarr → Settings → Apps: test the app.", page: "/links"},

	// The library and its folders.
	"rootfoldercheck": {text: "A root folder is missing",
		fix: "Check the mount, or change the folder in Settings → Media Management.", page: "/library", covers: []string{"rootfolder:<app>:"}},
	"mountcheck": {text: "A library folder is on a read-only mount",
		fix: "Mount it read-write for the app.", page: "/library"},
	"recyclingbincheck": {text: "Cannot write to the recycling bin folder",
		fix: "Settings → Media Management: fix or clear the recycling bin."},
	"removedseriescheck": {text: "A series was removed from TheTVDB",
		fix: "Open it in the app, then replace or delete it."},
	"removedmoviecheck": {text: "A movie was removed from TMDb",
		fix: "Open it in the app, then replace or delete it."},
	"removedartistcheck": {text: "An artist is gone from the app's metadata source",
		fix: "Open it in the app, then replace or delete it."},
	"importliststatuscheck": {text: "Import lists are paused after failures",
		fix: "Settings → Import Lists: test each list."},
	"importlistrootfoldercheck": {text: "An import list adds to a root folder that is missing",
		fix: "Settings → Import Lists: pick a root folder that exists."},
	"moviecollectionrootfoldercheck": {text: "A collection adds to a root folder that is missing",
		fix: "Movies → Collections: pick a root folder that exists."},

	// Connections and the system.
	"notificationstatuscheck": {text: "Notifications are paused after failures",
		fix: "Settings → Connect: test each connection."},
	"systemtimecheck": {text: "The system clock is off by more than a day",
		fix: "Fix the host's time sync (NTP)."},
	"proxycheck": {text: "Cannot reach the proxy set in the app",
		fix: "Settings → General → Proxy: check the host and port."},
	"appdatalocationcheck": {text: "Its data folder sits where an update would delete it",
		fix: "Move the data folder out of the install folder."},
	"apikeyvalidationcheck": {text: "Its API key is too short",
		fix: "Settings → General: make a new key, then give Queue Goblin the new one."},
	"packageglobalmessagecheck": {text: "A note from the people who package the app",
		fix: "Read the note in System → Status.", own: true},
	"releasebranchcheck": {text: "The app follows an update branch that gets no updates",
		fix: "Settings → General → Updates: pick a supported branch."},
	"updatecheck": {text: "The app cannot update itself, or is far behind",
		fix: "System → Updates in the app.", page: "/apps", own: true, update: true},
}
