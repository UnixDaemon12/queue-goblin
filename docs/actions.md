# Fix-it actions

Queue Goblin is read-only by default. Fix-it actions are an opt-in: buttons that ask Sonarr, Radarr or
Seerr to do one exact thing, each confirmed with your Queue Goblin password. This page says how to turn
them on, what each one sends, what Queue Goblin keeps of it, and what it cannot undo.

> **Status in this version.** Import re-check, failed Seerr request retry and torrent queue removal
> are available when explicitly enabled. `search` is unavailable in 1.0: its name is accepted in
> `QUEUE_GOBLIN_ACTIONS`, but it adds no button and sends no search. See
> [Searching in 1.0](#searching-in-10) for what to do instead.

## Turning them on and off

Set `QUEUE_GOBLIN_ACTIONS` in the environment to the actions you want, as a comma list:

| Word | Action | Changes |
|---|---|---|
| `queue` | Remove a stuck torrent | Sonarr or Radarr removes the whole download, deletes its files and blocklists the release, without searching again |
| `search` | Search now (unavailable in 1.0) | Nothing: no button and no write. Start says this version does not have it |
| `import` | Retry imports | Sonarr or Radarr checks its finished downloads again |
| `requests` | Retry a failed Seerr request | Seerr sends the request to Radarr or Sonarr again |

- Unset or empty: off. There is no `all`, so a later action is never turned on by an old setting.
- A word Queue Goblin does not know, an empty item (`queue,,search`), a word given twice or a blank
  inside a word stops Queue Goblin from starting. The error names the item's place, never its text.
- `QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET` sets how many searches an hour the actions may start: 1 to 60,
  20 when unset. A typo stops the start, even while `search` is off.
- `QUEUE_GOBLIN_ACTIONS_PRERELEASE=sonarr5` also gives buttons to the one Sonarr 5 prerelease build
  checked in the lab (see Versions). Unset or empty is off. Any other value stops the start, even
  while actions are off. It turns no action on, and changes nothing for the read token, the API or
  paired tools.
- All three are read from the environment only. Settings in the web UI refuse them.
- `QUEUE_GOBLIN_UI_LOCKDOWN=1` locks every action whatever `QUEUE_GOBLIN_ACTIONS` says: Queue Goblin builds no
  writer, makes none of the reads that serve only actions, and every page shows one line instead
  of the buttons.

While actions are on, Queue Goblin says so at start ("QUEUE_GOBLIN_ACTIONS is on (queue, import): Queue Goblin may
…"), on the Overview, and in the footer of every signed-in page. Sign-in and setup pages say
nothing about it either way.

### HTTPS

The buttons need HTTPS from any other machine, because every action sends your password. Put Queue Goblin
behind your proxy with TLS (set `QUEUE_GOBLIN_TRUSTED_PROXIES` to the proxy), or give it a certificate
with `QUEUE_GOBLIN_TLS_CERT_FILE` and `QUEUE_GOBLIN_TLS_KEY_FILE`. From the machine Queue Goblin runs on, plain HTTP
works.

### Versions

Buttons show only for versions checked against the real apps. Anything else gets no button and
one line, such as "Queue Goblin's fix-it buttons support Sonarr 4; this Sonarr reports 5.0.0.2941."

| App | Buttons |
|---|---|
| Sonarr 4 | yes (checked on 4.0.20) |
| Sonarr 5.0.0.3041 (prerelease) | only with `QUEUE_GOBLIN_ACTIONS_PRERELEASE=sonarr5` (checked on 5.0.0.3041) |
| Any other Sonarr 5 build | no: every Sonarr 5 build so far is a prerelease |
| Radarr 6 | yes (checked on 6.4.4) |
| Radarr 7.0.3, build 10918 or later | yes (checked on 7.0.3.10918) |
| Radarr 7.0.0 to 7.0.2, 7.0.3 before build 10918, 7.0.4 or later, 8 or later, 5 or earlier | no |
| Seerr 3.5 up to (not including) 4.0 | yes (checked on 3.5.2) |
| Seerr 4 or later, before 3.5, Overseerr, Jellyseerr, development builds | no |

A range opens only after Queue Goblin's reads and writes are checked in a test lab against a stable
release inside it. A prerelease never opens a range by default. The prerelease opt-in opens only
the exact build that was checked, and every page with its buttons (Stuck and the confirmation
page) says "Sonarr 5.0.0.3041 is a prerelease: its fix-it buttons are on by the prerelease opt-in".
A Sonarr 5 update to any other build gets no button until that build is checked.

A version that cannot be read, or reads as anything but plain numbers, gets no button. Queue Goblin reads
the version again when you open the confirmation page and again when you confirm: an app updated
in between gets nothing ("Sonarr was updated since you looked (now 4.0.21.3100). Nothing was
sent.").

## How an action runs

1. A button opens a confirmation page. Queue Goblin reads the item live from the app (GET only) and
   shows what will happen, what cannot be undone, the searches left this hour, and the exact
   request in a closed "Exact request sent to Sonarr" box (method, path, query and body; never the
   address or the key). "Nothing has been sent yet. Reloading this page only looks again."
2. You type your Queue Goblin password and confirm. Queue Goblin checks again that the item, its state, the
   app's version and Queue Goblin's own settings are what the page showed; if anything changed, it sends
   nothing and says why.
3. Queue Goblin writes a "started" record to its action log, then sends the one request, once. A request
   is never sent again by itself; one with no answer is reported as unknown.
4. You land back on the page you came from, with the outcome shown once at the top. Reloading that
   page never runs the action again. A fresh look at your apps starts at once.

Each confirmation is good for 5 minutes and for one run only. Three wrong passwords in one
session, on any password form (actions, Settings, the password change), sign that session out.

## What each action sends

These are the requests the three enabled actions can send. Everything else Queue Goblin sends to these apps is a read.

| Action | App | Request |
|---|---|---|
| `queue` | Sonarr, Radarr | `DELETE /api/v3/queue/{id}` with exactly `removeFromClient=true`, `blocklist=true`, `changeCategory=false` and `skipRedownload=true` (no search) |
| `import` | Sonarr, Radarr | `POST /api/v3/command` `{"name":"RefreshMonitoredDownloads"}` |
| `requests` | Seerr | `POST /api/v1/request/{id}/retry`, no body |

The key goes only in the `X-Api-Key` header. Queue Goblin refuses, before building it, any request not
in this table: another command (a season, series or library-wide search, a manual import, a
restart), another query flag, a PUT, any settings write, and every write to Prowlarr, Lidarr, the
download clients and the media servers. To follow a command it reads
`GET /api/v3/command/{id}`, only for commands it started in the last hour.

## Limits

| Limit | Value |
|---|---|
| Actions of every kind | 60 an hour |
| Searches | `QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET` an hour (20 by default), at most 10 per click |
| The same item again | not within 15 minutes of Queue Goblin's last action on it, or of the app's own last search |
| Retry imports | once per app every 2 minutes |
| Confirmation pages | 30 per session in 10 minutes |
| Live checks | one at a time |
| Follow-ups | 4 at once, each at most 5 minutes |

A limit answers "Try again in 12 min" and sends nothing. Every action that leads to a search
counts, with an upper bound when Queue Goblin cannot know the exact number, because each search goes to
every indexer with automatic search on.

## What Queue Goblin keeps

- **The action log**, `actions.jsonl` in the data folder (mode 0600): a "started" record before
  each request, a "result" record after it, and "followup" records for what a later check found.
  At 4 MiB it becomes `actions.jsonl.1` and a new file starts. It survives the journal's limit and
  `QUEUE_GOBLIN_LOG_LEVEL=off`. Queue Goblin reads its last hour back at start, so the limits survive a
  restart. If the file cannot be written, or cannot be trusted, no action runs, and the pages show
  "Fix-it buttons are off: Queue Goblin cannot write its action log." in place of the buttons.
- **Refused runs** (a wrong password, a state that changed, a limit at the last moment) go to
  `actions-refused.jsonl`, only while the session still holds the confirmation page's ticket, at
  most 20 in 10 minutes (one more record then counts the rest), so they can never push real
  records out. The third wrong password ends the session
  and its tickets, so it is in History and the alert summary instead, as every wrong password on
  an action is.
- One record holds the action's id, the verb, the app, the item's ids and name, the exact request,
  the search weight, the session's label (not the cookie), your address, the outcome, the app's
  HTTP status and a fixed note. Never a key, password, cookie, form token, confirmation token, app
  address, download id, file path, answer body, app message or Seerr requester.
- **History** shows one entry per action ("Removed and blocklisted a download of … in Sonarr."),
  and a warning when a later check found bad news. The read token's `/api/v1/journal` leaves
  them out.
- **The log** gets one line per action: "action a-3f9a1c2e7b10 queue on Sonarr queue item
  381932952 from 192.0.2.10 (session 7c41d0aa): done, HTTP 200". No title.
- **Alerts** count actions in the hourly summary ("2 fix-it actions: 1 search, 1 download
  removal."), never their titles, and send it within an hour whatever `QUEUE_GOBLIN_REFRESH` is. A wrong
  password on an action, and a session signed out after 3 wrong passwords on any password form,
  are security events: they reach History and the summary whatever `QUEUE_GOBLIN_ACTIONS` says (decision
  D13), and the summary goes out at most once an hour, so 50 wrong passwords in a minute send one
  alert. No metric counts actions.

## What Queue Goblin cannot undo

- **Remove a stuck torrent** deletes the whole download and all of its downloaded files from the
  download client and blocklists the release. One button represents every queue row in the same
  download; a season pack is one removal. The confirmation names the client and verified scope,
  including episode count and range where available. An uncertain scope is refused. Completed
  samples need an extra confirmation that they are neither an upgrade nor a wanted download.
  Usenet removal is unavailable. Queue Goblin always requests no new search.
- **Retry a Seerr request** approves the request in Seerr. Seerr sends the requester a "Request
  Approved" notice (and "Request Failed" if it fails again). With its "Tag Requests" option on,
  Seerr also creates or adds the requester's tag in Radarr or Sonarr. Seerr records its own admin
  as the one who changed the request; Queue Goblin's action log is the only record of who pressed the
  button.

## Import re-checks

Retry imports asks the app to run `RefreshMonitoredDownloads`. Acceptance means the app accepted
the re-check. Queue Goblin uses the latest accepted path evidence. Unread mappings,
overlapping mappings to different destinations, or a contradicted finished-folder handoff
block the re-check for that app. An unread health check blocks it when the finished folder
is unknown. Separate live checks verify Completed Download Handling and the waiting queue.
A completed re-check does not establish that a file was imported.

## Searching in 1.0

Queue Goblin 1.0 does not start searches. The `search` action ships only once the lab proves that
it never searches while the app has paused its indexers, and that proof is not done.

- `QUEUE_GOBLIN_ACTIONS=search` still starts. The log says this version does not have it, and no
  search button appears.
- Where a search would help, the page says where the app's own search is, in one line:
  - **Library**, Wanted: under "How to search", for each app with items missing or below the
    cutoff. Use Wanted > Missing or Cutoff Unmet in Sonarr or Radarr.
  - **Requests**: a request with no release found for too long. Search for it in Sonarr from
    Wanted > Missing, or the series page > Search Monitored. In Radarr, use Wanted > Missing or
    the movie page > Search Movie.
  - **Stuck**: a removal never searches again. Its preview and its result say where to search.
- These lines read nothing and send nothing. They link to no app address: the address Queue
  Goblin uses to reach an app is not always one your browser can open.

## Seerr retries in detail

When retries are enabled, the ordinary request look also reads the newest 20 failed requests and
includes eligible older failures in Requests. A request outside that verified page gets no retry,
even if it appears among recent requests. The failed-request list is a separate Seerr read. Routing proof uses the shared limit of
40 Sonarr and Radarr item lookups per look, including at most three extra proof lookups per
app kind. Actions off and UI lockdown keep their existing read budget.

- Queue Goblin offers a retry only for a failed, non-4K request that went to Seerr's one default non-4K
  server, when Seerr has exactly one such server, and when Queue Goblin's look shows that this server is
  the Radarr or Sonarr Queue Goblin reads: at least 2 of Seerr's requests for that server match items in
  Queue Goblin's app by id, and none points elsewhere. Queue Goblin never reads Seerr's settings (they hold the
  app keys), so this is a check by matching ids. If a Seerr admin repoints that server between the
  look and the click, Queue Goblin cannot see it beforehand; its check after the retry reports it.
- For a TV request, the episode counts come from Seerr (TMDB), which can number episodes
  differently from Sonarr. Queue Goblin counts up to one search per episode plus one per season, since
  Seerr may add the show as anime or daily, and refuses more than 10.

**What cannot be sent through again:** requests Seerr approved but never added (delete and request
again in Seerr); TV requests for a show Sonarr already has (use Sonarr’s own search); TV requests whose
seasons could need more than 10 searches; films Radarr has but does not monitor (monitor it, then
use Radarr’s own search); films Radarr does not consider out yet or is downloading; 4K and non-default-server
requests; requests while Seerr has no single default server, or while Queue Goblin cannot yet confirm it
is the one it reads; failed requests beyond the newest 20 (use Seerr's own Retry).

## What never changes

- With `QUEUE_GOBLIN_ACTIONS` unset, Queue Goblin never sends a request that changes an app, and
  `POST /actions` answers like any unknown path.
- No action runs from a link or a page load. The read token, the API and the Orbit card never start
  one.
- No key, password or token is shown or logged, to anyone, the admin included.
