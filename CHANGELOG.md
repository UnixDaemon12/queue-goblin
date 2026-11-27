# Changelog

## Unreleased

### RC4 (unreleased)
- **Security:** installer probes run as the validated service account,
  with a cleared environment. Snapshot creation copies the saved program
  without executing it; new snapshot version labels say `unknown`, and
  older snapshots still restore by timestamp. Media-server responses mask the configured
  key before they reach pages, history or alerts; oversized error details
  are withheld. Automatic full alerts verify the actual LAN connection,
  including after a DNS change. The pairing trust tradeoff is documented
  in SECURITY.md; the shared protocol and its pins are unchanged.
- **Commit stamp everywhere:** a release copy carries a COMMIT file beside
  VERSION, and install.sh builds that commit in (it refuses a COMMIT that
  is not a plain commit id). `compose.yaml` passes COMMIT to the image
  build: `COMMIT=$(git rev-parse HEAD) docker compose up -d --build`, or
  `COMMIT=$(cat COMMIT)` in a release copy; unset, it says unknown.
- **Apps page:** the Add apps fold is one link per app; each app's own
  Settings page says where its key is. The empty page is smaller.
- **Fixes:** a pairing dismissal whose record was written but whose file
  then failed to close is kept and reported as saved (before, it said it
  failed, then took effect after a restart).
- Docs: the platform guide says image publication is on hold.
- Moved test-only helpers out of product files, including three unchanged
  definitions in the shared pairing kit. The coordinated kit source pin
  changes; the pairing protocol, specification and vectors stay unchanged.

### Release candidate 3 (2026-11-25)
- **Sonarr 5 prerelease opt-in:** `QUEUE_GOBLIN_ACTIONS_PRERELEASE=sonarr5`
  (environment only; any other value stops the start) gives fix-it buttons
  to the one Sonarr 5 prerelease build checked in a lab, 5.0.0.3041. Pages
  that offer a Sonarr action then say it is a prerelease opt-in.
- **Apps page:** also per-look bytes and new connections per app kind, and
  Queue Goblin's own memory.
- `queue-goblin version` and the support bundle name the commit when it is
  built from a git checkout or with the image's COMMIT build argument.
- **Fixes:** a pairing alert restored from History no longer sticks on the
  Overview while pairing is off; a dismissal that cannot be saved says so;
  start-up removes every kind of temporary file a killed process can leave;
  the demo cleans up when its terminal closes and its support bundle says
  it is a demo; the Overview names both apps when Sonarr and Radarr each
  miss the media server; "1 finished item", not "items"; the homelab/1
  reader checks duplicate members in linear time.
- Paired tools granted graph or events can read Queue Goblin's homelab/1
  graph (apps, download clients) and problem events. Placement is not
  offered yet.
- Docs: the image workflow is on hold (no image is published yet), and the
  support bundle's path is Settings > Support > Preview a support summary >
  Download support bundle.
- **Known limits (1.0):** the first look after a start makes up to 142 calls
  to the apps with every kind set up, above the 128-call target (later looks
  about 120; lowering it is planned for 1.0.x). The import re-check's
  "imported" count compares the app's history time with Queue Goblin's
  clock, so keep both hosts on NTP.

### Release candidate 2 (2026-11-25)
- **Support bundle:** Settings > Support > Preview a support summary >
  Download support bundle gives a small file for bug reports, built from a
  fixed list of fields (versions, counts, check results, which settings are
  set). No keys, addresses, paths or titles.
- **Demo mode:** `queue-goblin demo` serves the web UI over invented data on
  127.0.0.1:8485. It contacts nothing, needs its printed one-time password,
  and keeps actions, Settings and pairing off.
- **Apps page:** per-app request, error and timeout counts, also on
  `/metrics` by app kind only; an app shows as slow only after three slow
  looks.
- `queue_goblin_go_open_fds` joins the runtime gauges on `/metrics`.
- Leftover temporary files from a killed process are removed at start.
- **Pairing audit:** every pairing change is recorded in History, survives
  restarts and carries no secrets. Pairing alerts can be dismissed; a new
  event raises them again.
- **Search:** stays unavailable in 1.0. Library and Requests now say how to
  search in Sonarr or Radarr yourself.
- **Fix-it actions on Radarr 7.0.3** (build 10918 or later), checked in a
  lab against the stable release. Sonarr 5 stays without actions while all
  its builds are prereleases. The version check now compares build numbers.
- **Docs:** the README is now short install steps; the full reference is
  docs/usage.md. SECURITY.md is now a short policy, so older entries below
  refer to detail it no longer holds.
- **Image:** OCI labels (title, description, source, version) and a
  reproducible-build check in the image workflow.

### Fix-it actions and Docker evidence (2026-11-24)
- Opt-in import re-check, failed Seerr retry and torrent queue removal are available. Queue
  removal confirms the whole pack, deletes its downloaded files and blocklists it without a new
  search. Usenet removal and Search now remain unavailable.
- Requests includes eligible entries from Seerr's newest 20 failures, with fresh routing proof.
- Snoozes hide known problems from Needs you and badges and pause change alerts. A worse status
  ends the snooze; real health and weekly History reports remain visible. Reasons stay private.
- Downloads compares Docker-reported torrent download and library mount sources when both
  containers are explicitly mapped on one engine. Ambiguous or contradictory evidence stays
  unknown; matching sources do not prove that actual hardlinks work.

### Pages (1.0)
- Stuck and Requests pages rebuilt: a cell per download or request, causes
  and stages as chips, details folded. Library At-risk rows now name their
  status, not just a colour. Stylesheet trimmed by 5 KB.

### Fixes and hardening (1.0)
- Pairing: answers echo the request's pair ID and epochs (spec 12.4.4);
  statements must name their own request's pair (12.4.3); a retried revoke
  names the key it is sent to, and a refused statement has no effect
  (12.4.5). New: the descriptor; bundle requests, which the admin grants with
  `queue-goblin pairs grant -bundles a,b -asked <list> <pair>`; and the
  reverse direction (`queue-goblin pairs reverse -address URL <pair>`).
  Approvals name the exact list they showed and refuse a changed one ("the
  request changed: review again"). Bundle-list changes are recorded up to 20
  a day per pairing, then counted. Pairing spec revised (sha256
  e7131028…); vectors 501 cases (MANIFEST 01df39bd…).
- Installer snapshots before upgrades and the rename (kept in
  `/var/backups/queue-goblin`, root only, two generations), `--restore`
  (resumable), a data FORMAT marker so an older release refuses newer data,
  and a VERSION file ahead of git describe.
- A soft memory limit from the cgroup when GOMEMLIMIT is unset (90%, at least
  16 MiB spare), and three Go runtime gauges on /metrics.
- The admin socket's runtime directory now exists in the systemd unit,
  compose.yaml and packaging/stack.yaml, so `queue-goblin pairs` works there.
  The Linux peer check (SO_PEERCRED) is now tested against real other users
  (uid 65534 and root) on Linux. This lifts the 2026-11-18 known limit.
- The Linux installer's `--undo-rename` keeps a record of the move until
  `gluarr.service` has started again, says whether the enable or the start
  failed, and a later run stops the old service before moving anything.
- Capacity estimates treat a queue older than the maximum age as stale, even
  at the largest age setting.
- The History page uses about half the memory per page.
- Import re-check is refused, before any request, when an app has
  overlapping folder mappings to different folders, or when its mappings or
  health checks could not be read.
- The image workflow is on hold: it vets and tests, then refuses to publish.

### Pairing kit revision PK (1.0)
- Each paired key has its own replay cache, kept in time order, so one busy
  key no longer slows checks for the others. A request sent again within
  its 5 minutes is always refused as a replay, even after its pairing ends;
  an idle key's memory is freed about 6 minutes after its last request.
- Ed25519: a signature whose R is non-canonical or small-order is refused
  before verification, and a public key that is not on the curve is refused
  when it is read. A small-order key is still refused as a weak key.
- A revoke never runs the generation checks and never confirms a record
  that is waiting for first use. A replayed request on a replaced or
  re-paired record changes nothing.
- Pairing spec revised (sha256 `0be4073b…`); it records that the outside
  cryptographic review was replaced by AI reviews and an independent security scan (12.5).
  Vectors gain an Ed25519 edge-case file (MANIFEST `e677b589…`, 477
  cases).

### Renamed from Gluarr (1.0)
Gluarr is now Queue Goblin, everywhere it shows: the `queue-goblin` command
and `cmd/queue-goblin`, the Go module `github.com/UnixDaemon12/queue-goblin`,
`QUEUE_GOBLIN_*` settings, `queue_goblin_*` metrics, the `queue_goblin_session`
and `__Host-queue_goblin` cookies, `/etc/queue-goblin`, `/var/lib/queue-goblin`,
`/run/queue-goblin`, `queue-goblin.service` and its account, the
`ghcr.io/unixdaemon12/queue-goblin` image, the Compose service and every
page, log line and alert. Entries below keep the name they shipped under.
- **Compatibility until 1.2:** `GLUARR_X` is read when `QUEUE_GOBLIN_X` is
  unset (both set to different values stop the start, naming both; one log
  line lists old names in use); the old session cookie is accepted and
  replaced; `settings.json` keeps its stored names, so a rollback opens it;
  the old default data folder is used with a notice; `GLUARR_IMAGE_REF`,
  `GLUARR_ALLOW_HTTP` and `GLUARR_TRUSTED_PROXIES` still work in `deploy.sh`
  and `packaging/stack.yaml`; `deploy.sh` keeps Compose project `gluarr`
  when its volumes hold the data, and stops when both projects have data
  volumes. A security opt-in set empty under its new name with its old name
  still set stops the start. The image applies its listen address, data
  folder and master key file as defaults (`QUEUE_GOBLIN_IMAGE_DEFAULTS=1`)
  rather than as variables, so a compose file's `GLUARR_` overrides of
  them still start.
- **install.sh** moves a Gluarr host in one logged, re-runnable step, puts
  everything back when a step fails (and says so, keeping its record, when
  that cannot finish), refuses to move data across file systems, rewrites
  only setting names, and has `--undo-rename`, which refuses once Queue
  Goblin was updated or its settings or keys changed after the move
  (`--force` overrides). A `gluarr` shim runs `queue-goblin`.
- **Metrics:** `queue_goblin_*`, and until 1.2 every series again under its
  `gluarr_*` name, marked deprecated; update Uptime Goblin (formerly Orbit)
  sources and Prometheus rules before 1.2. Label values are unchanged
  (links from Queue Goblin itself keep `from="gluarr"`).
- **Unchanged on purpose:** key-derivation and sealing labels, the pairing
  software name (`gluarr`), the pinned pairing spec and vectors, stored
  JSON keys and journal fields, and the Compose volume names.
- Plex now sees the client identifier `queue-goblin`, Jellyfin and Emby the
  device ID `queue-goblin`, and the generic webhook body says
  `"source": "queue-goblin"`.

### 2026-11-18
- **Overview:** "Needs you" has one section per place (Downloads, Library, Stack, Gluarr itself), worst first and, within a status, the heaviest first, three cells each plus "N more"; each count is the place's badge (Gluarr itself counts the gear's Settings, Account and Paired tools tabs and the Overview's own items), and recovered links count nowhere. A cell's title is its subject and its facts the effect. Also new: Now downloading (three moving downloads), Storage (disks worst first, each with its own free space), and Setup while a step is left (folded while something needs you). While something needs you, the line's OK stops show only their names, and so does a stop whose place has a section under Needs you, which says why (the Import stop keeps its stuck count, the Stuck tab's number). Each Needs-you cell, and each disk that is not fine, shows its status as a chip with its word and shape; on a phone the chip goes under the facts. An all-fine Storage list shows no shapes. Sonarr and Radarr with no version read say "Running". The Services table is gone (Apps lists every app). With nothing to do the headline is "All good".
- **No indexers is a counted failure (decision D14):** with Prowlarr read and holding no indexer, Prowlarr is a failing item under Stack, the Indexers stop is Failing (B3), and Overall and `gluarr_overall_status` are fail (4). An indexer list Gluarr could not read stays Unknown and counts nowhere. History and the alerts track it too (`setup:prowlarr:no-indexers`, fail).
- **Coming up's items at risk are a warning again (decision D15):** the Overview shows one quiet warning row ("3 upcoming items at risk", its triangle in the warning colour, the whole row a link to the Library's Coming up) at the end of the Library's Needs-you box, or of Storage, or in a box of its own; the Library shows its At risk causes. No section count, chip, badge, Overall or `gluarr_overall_status` counts it, so every counted number still equals its badge.
- **Settings:** in the reading column, as Account is. One cell per app that is set up, in its section, with "Connected · version" or its status and what is wrong; a status shape only where a section mixes states. Apps not set up are listed by name under "Add an app" (open on a new install). Alerts shows where alerts go and the lowest problem in words (ntfy and "Needs attention and worse" by default), with the digest note under it. Show in Orbit keeps its warnings in view and folds how to add Gluarr (source settings, the line on alerts, the JSON) and the label IDs. Apps set in Gluarr's environment carry a lock, and one line says how many (Alerts by name) and where they are changed.
- **One app's settings:** set in the environment, it is read-only: values as text, a key only as Saved or Not set, Check now in place of Test (it returns to Settings); a crafted change is refused first and the page still shows the environment's values. Otherwise Connection and Confirm sections, the test result under the buttons, and Remove folded at the bottom. A save refused after a failed test has one banner, with the reason under the buttons. Lists show words; saved values are unchanged. FlareSolverr and Cleanuparr say "No key needed."
- **History, Trace and Profiles:** History groups bursts and flips, shows pages of 50 with Older, and filters with a row of buttons (All, the default, Problems, Changes); each page stays under 30 KB whatever the journal holds. Trace shows a timeline, and a failed newest download shows as where the title is. Profiles: a visit no longer calls Sonarr or Radarr; the form uses labelled rows; an SxxEyy name asks Sonarr only, or every app when no Sonarr is set up.
- **Check all again:** Links, Downloads, Indexers, Config and Apps show one "Check all again" button. It sits in the title bar of the first section with a failing row, or in the No indexers card. It runs every check again, like Check now, and gives the result in the page's banner. It needs no password, works under `GLUARR_UI_LOCKDOWN` and without `GLUARR_ACTIONS`, and never shows on a page where nothing fails. While it shows, the page head says only when the page was checked, so a page has one refresh button.
- **Fix-it actions:** `gluarr serve` reads `GLUARR_ACTIONS` (a typo stops the start) and wires writers, the version gate, the action log, History, log lines, alerts within an hour, a fresh look and follow-ups. No action is in this version yet, so nothing changes. Refused runs (a wrong password, a state that changed, a limit at the last moment) now reach `actions-refused.jsonl`. New docs/actions.md.
- **Security events whatever `GLUARR_ACTIONS` says (decision D13):** a session signed out after 3 wrong passwords on any form, and a wrong password on a fix-it action, reach History and the alert summary. The security summary's budget bounds them: 50 wrong passwords in a minute send one alert.
- **Pairing (S1) is wired:** the suite guard runs in front of every route. New: Paired tools (the gear's third tab) and the Allow screen, `gluarr pairs` over a peer-checked admin socket, `GLUARR_ALLOWED_HOSTS`, and lockdown and HTTPS rules for pairing. A trusted proxy that says http is no longer HTTPS, even over TLS, and a proxy Gluarr does not trust never counts for pairing.
- **Paired tools and the Allow screen:** pairing's alerts are one Needs-you item, as the gear's badge, the tab and the Overview count them (more than one is one fold, "3 pairing alerts this week", with each alert once inside it). Ended pairings fold inside the Paired box. The Allow screen says the window's end once, names a request by its software and version ("Atlas 0.9.0", from where), its key as "Key", an address without its default port, and a refusal in plain words ("did not send a pairing request").
- **Plain words:** a Settings cell with a problem says its cause as the Overview does ("Not reachable · connection refused", "1 torrent in an error state"). Profiles says "1 custom format scores 0" and "2 custom formats score 0", never "format(s)". Trace and Profiles focus their field only before a run, so a phone's keyboard does not cover the results.
- **Page budgets count words as a browser shows them:** each text node is a word of its own, so a cell's title and facts are no longer counted as one. Measured so, the Overview is 169 words (lab) and 173 (large), over roadmap 2.1's 150 (its budget file says why); the Library's ceilings are 252 and 396, the Downloads page's 218 and 503.
- **Stylesheet:** 40,931 bytes, 9,913 gzipped; 34,800 outside the legacy block (16 under decision D11's 34 KB, after the Allow screen's fold divider joined C10's rule and the Overview's and Library's fold lists became one C10 rule); the legacy block shrank from 10,992 to 6,131 bytes.
- **Known limits:**
  - No fix-it verb is built, so no action can run; the arr writer may still use HTTP/2 over https.
  - The admin socket's Linux peer check (SO_PEERCRED) was tested only with an injected check on macOS. The packaged service and compose files do not set its runtime directory yet (docs/install.md says how).
  - Profiles still fills its picker only after a check (the look's snapshot holds no profiles yet).
  - Downloads, Stuck and Requests do not link titles to Trace yet.

### Window 2 (2026-11-18)
- **Downloads:** one cell per download (a season pack once): its state as a word and a shape, progress, size, time left and client; 25 at first, then "Show all" (`?all=1`, every download the look kept, at most 500) and "Show fewer". The stuck and failed downloads the Stuck page lists are one link cell to Stuck ("4 stuck · 1 failed", with the two main causes), in the colour the Stuck page and its badge give them (Needs attention unless one fails). Imported downloads the client still holds fold under "Imported · n", without a chip. "How to fix" shows only on a download Stuck lists, and Trace only on one the app matched to a series or film. A download whose size has not changed for 6 hours is Stalled, counted in memory from Gluarr's start. The summary counts stuck downloads and the clients and folders that need you, the same numbers as the Downloads badge, and says "All good" when nothing does. Identical folder problems show once with a count; "N checked" counts the cells the Fine fold holds; notes fold away. A number keeps its unit on one line ("4.4 GB", "1 h 40 min") and a line ends with the dot between facts, never starts with it.
- **Links:** what is broken now as one card per cause (how many, four targets and "+N more"); links Gluarr could not check in their own section, not counted as broken; errors quiet for an hour fold into "Recovered in the last 24 h" (not while a health check, a Prowlarr outage or, for a Prowlarr sync, a blocked indexer or indexer lists that differ still say it); notes and working links fold; one line when every link works. Health-only links say what the check means in plain words. Link ends (an indexer's name comes from Prowlarr) lose control characters. A recovered link no longer counts in the Links badge, the Overview or `gluarr_overall_status` (it needs no one); its own status, its metric, alerts and the journal are unchanged.
- **Config:** a summary of the settings to change, one cell per setting with Why and Where folded (a setting repeated word for word is one cell with a count), notes and fine settings folded; "All settings fine" when nothing needs changing. Every count on the page counts settings as the cells show them, a repeat once, so "N to change" is the Config badge's number; settings Gluarr could not read are "N unknown", apart.
- **Apps:** every app Gluarr watches, in sections, each with its version and uptime. What the Apps tab counts comes first, problem cards then Not running, with the badge's numbers. An app whose problem lives on another page says where in a neutral tag ("On Downloads") instead of a chip and links there, so the chips on the page add up to the header. "All good" when nothing needs you. Updates and backups shows each app's running version, with the backups caveat as one line under the list; a backup rule that is only a note ("only when asked") leaves an up-to-date row calm. The hosts fold reads "Where your apps run · 9 of 18 containers". On phones an app's name keeps 6rem, and a chip follows the facts in every cell.
- **Indexers:** problems first, fine indexers folded, a shared cause said once. On phones each indexer is one cell ("12 grabs · 3% failed · 1.2 s"). No indexers is Failing; an indexer list Gluarr cannot read is Unknown. Indexer names take the body size, as item titles do on every page. An indexer whose failure a link explained counts on its own once that link has recovered, the same in Needs you, the Overview, the badges and the Indexers page (it was counted nowhere), and its row no longer says "See Links".
- **Library:** one card per disk, worst first (same-disk volumes merge; under `/mnt`, `/media` and `/srv` the second path segment counts; a disk with a folder out of reach fails), calm disks folded once there are four or more, and three or more disks with the same forecast shown once with the others under "Also full in about 5 days · n"; the forecast in its own colour, At risk as one line per cause, Coming up rows that name their apps (one row when two apps list an episode the same way), media-server checks as cells with chips, Worth knowing folded (its chip only when an item needs someone), and what Gluarr could not read after what it did read. The summary's chips are what the Library badge counts; items at risk and a calendar not read are facts beside them.
- **Every page at a larger font:** the layout's widths switch at em of the reader's font size and the page widths are rem, so at a 20px font the top bar shows all five places from 721px up (it hid Tools before) and 1280px gets the 16px layout of 1024px. On a phone under about 385px at a 20px font the tab bar shows icons only (their names stay for screen readers) and the Stack tabs sit two by two. The top bar grows with the font, so from 45em to 64em the places, their badges and the current place's outline stay inside it (at a 20px font a 52px bar cut them at the window's top edge). On a phone while the "Not secure" chip shows, the brand is its icon alone under 20.5em and the chip a lock alone under 17em, their words kept for screen readers, so the top bar fits a 320px screen at a 20 or 24px font (it was 344px wide at 20px).
- **First run:** Downloads, Library, Links, Config and Indexers show the same cell that leads to where apps are added (Settings, or Apps' "Add apps" while settings come from the environment); Config says a check is coming only once Sonarr, Radarr or Prowlarr is set up.
- **Stuck and Requests:** until their pages are rebuilt, they open like their sibling tabs: the tab names the page, with no visible title or lead paragraph.
- **Fix-it actions, server side (not switched on):** `POST /actions` with its confirmation page, single-use tickets, limits and one-shot flashes. `gluarr serve` gives the server no backend while no verb is built (it reads `GLUARR_ACTIONS`, but no verb is built yet), so a signed-in form gets an unknown path's answer (404), a form without a session the same 401 or 403 as any admin form, and Gluarr still sends Sonarr, Radarr and Seerr only GET requests. The HTTPS warning and refusal point to Account › Connection; "Cannot be undone" is in the failing colour.
- **Password forms:** one wrong-password counter per session covers Settings, the password change and fix-it actions; the third wrong password signs that session out. A session that ends, for any reason, drops its tickets, flashes and counter. "Check now" reports through a one-shot flash, so the address no longer gets `?check=skipped`. The sign-in and setup pages no longer say "Read-only".
- **Fix-it actions, record (groundwork):** the action log (`internal/audit`), `journal.Record` for action events, and alerts that count fix-it actions per verb with fixed security texts. Window 3 wires them; with no verb built, only the security events are written.
- **Alerts:** a security summary the destination refuses is tried again after 5 minutes, doubling up to an hour, instead of at every check; changing the alert destination tries at once.
- **Faster looks:** an app log exception is redacted from its first line only, and each log record once; on 168 records with full stack traces the log read takes about 12 ms instead of about 160 ms, and about 2 ms when the records were read before. Kept log lines are copies, so no stack trace stays in memory. The supporting apps keep up to 8 idle connections per app, open connections not capped. A test counts every call one look sends.
- **Pairing (S1), provider core:** `internal/suite/provider` and `internal/suite/store` serve homelab/1 pairing and signed exchange behind the suite guard, with records sealed at rest and audit records delivered off the request path. Window 3 wires them into the server. A nonce cache per key outside 1,024 to 65,536 stops the provider at start (`ErrNonceCap`) instead of running with a cache the kit refused.
- **Pairing kit, set 2:** OpenResponse refuses a body over 1,048,592 bytes and any content type but application/octet-stream before hashing; the nonce cache is refused below 1,024 and above 65,536 per key, and a zero cache fails closed; the 14 pairing answers are tested against homelab/1's handler, refusal and walk codes; query keys sort alone (a=1&a-b=1); the pairing vectors hold 454 cases, MANIFEST 2cc1a044…959e.
- **Stylesheet:** 41,228 bytes, 10,073 gzipped; 30,236 outside the legacy block (484 under decision D9's 30 KB, after the width queries moved to the shorter range syntax and the shell's comments to the design notes); the legacy block shrank from 13,452 to 10,992 bytes. The page blocks' comments moved into the design notes to fit.
- **Known limits:**
  - The queue fields, season-pack grouping and the Done state were checked against fixtures only, never Sonarr 4 or Radarr 6.

### Fixes, settings that never print their keys, the pairing kit (2026-11-17)
- **Check now** tests the Docker socket proxy again, so a fixed proxy stops warning at once instead of up to 10 minutes later.
- The Overview's access warnings (read-token scope, full metric labels, full alerts outside the LAN) link to Account's Access section, which says they are set in Gluarr's environment and need a restart.
- One very large look can no longer carry `journal.jsonl` past its 16 MiB read cap: a write that would pass 8 MiB rewrites the file with the newest events that fit, so a start no longer sets the history aside.
- A static file whose name no request could fetch as written stops Gluarr at start.
- **Settings print as names:** `dl.Config`, `notify.Config`, `server.Config`, `apps.Login` and `hosts.ProxmoxConfig` print only their name (`dl.Config(sabnzbd)`) for every fmt verb and in log/slog. Each key, token, password and the alerts' destination is a `hidden.Text`, which prints `[hidden]` (also in JSON) and shows only an address where fmt prints fields. Before, they printed their key with any verb. The credential test no longer exempts them and also judges exported state types.
- **Trace:** the recent history gives times as the other pages do ("Mon 00:00") and events in words ("Download failed"), has column headings, leaves out a release known only by its hash, and fits a 320px phone. Stuck's "added" times read the same way.
- **Config:** the TRaSH Guides date reads like "30 Oct 2026".
- **Apps:** "Where they run" is App, State and Up, with where each app runs under its name, so the Up column is in view on a 320px phone.
- **Library:** Coming up's cause lines are 20 words at most, with the same meaning.
- **Settings › Maintainerr:** the page leads with where the key is. The key's help and a new help under the user name each take 12 words: the key is optional until Maintainerr checks keys, and the user name and password are only for a reverse proxy's login, over https.
- **install.sh:**
  - An upgrade or `--add-key` stops before changing anything when the file your own `GLUARR_MASTER_KEY_FILE` names is gone while saved settings exist (Gluarr would make a new key and the saved settings would no longer open).
  - A `GLUARR_MASTER_KEY_FILE` that names the script's own master key by a `..` path or a link is no longer taken as your own key.
  - The `gluarr.env` stop lets through a value with no `/` that does not run on into the next line, so a password holding `'` and `\` can be written as systemd reads it.
  - While key files move, each path lookup gets 10 seconds; a path that does not answer keeps the key files and is named once.
  - The relative-path and kept-key checks read only a setting's last line, as systemd does, so a line a later one overrides no longer stops an upgrade.
  - `--uninstall` and `--purge` make no temporary folder, so an unusable `TMPDIR` does not stop them.
- **Pairing (S1), groundwork only:** Gluarr now owns a written `homelab/1` pairing and signed-exchange spec, with its decisions and the questions for the outside cryptographic review. `internal/kit` implements it with the standard library only (framing, pairing code, key schedule, check words, signed requests, sealed responses, statements, nonce cache, identity keys sealed at rest), and test vectors pin its bytes (447 of them) with a SHA-256 manifest for Atlas and Orbit to check against. No route uses it yet. Its check words are BIP-39's English list with 17 words replaced; that list's MIT licence ships in the image as `/licenses/LICENSE-BIP39`.
- **SonarQube** (Orbit's Security First gate): no vulnerabilities and no security hotspots. Five tests' "identical expressions" findings compare a secret's two halves; they now share one helper.
- Known limits:
  - Nothing of install.sh's ran on real Linux, systemd or gawk this round; the hung mount was a slow stand-in. A password holding `'`, `\` and `/` together still stops at the `gluarr.env` check.
  - Coming up's download-folder line names each client as named in Sonarr, so long names or three or more clients can take it past 20 words.
### Go 1.27.4, fresh base images, security reports (2026-11-17)
- The image is built with Go 1.27.4 (Go 1.27.3's net/http had GO-2026-6859, an HTTP/1 server crash) on the current `golang:1.27-alpine` and `distroless/static-debian13` digests. govulncheck, Trivy (both images and the repository), Semgrep, staticcheck and shellcheck are clean; see SECURITY.md.
- Security problems are reported through GitHub's private vulnerability reporting (SECURITY.md).
- docs/install.md B runs the published image through `packaging/stack.yaml`; building from source stays as the alternative.

### New look and navigation, plain words, fix-it groundwork, updates and backups, Coming up, weekly digest (2026-11-13)
- **Look:** every page is boxed: sections with a solid title bar, a solid line between rows, and status shown as a word and a shape. What is fine is grey; only what needs you has colour. A filling disk's forecast and meter are amber, and form fields have clearer borders. On touch screens the brand and each stop of the Overview's line take a 44px touch. The stylesheet and icon are served at content-hashed paths, cached for a year and gzipped.
- **Navigation:** five places (Overview, Downloads, Library, Stack, Tools) and Settings, with each place's pages as tabs under the top bar; the tabs fit every phone from 320px wide, even with four "99+" badges. On phones the places are a tab bar at the bottom, each in its own fifth, so the place you are in is always in view, and the bar never scrolls sideways.
  - Badges count what the Overview lists for their pages, Unknown included; a stuck cause counts its downloads; past 99 a badge shows 99+, and on phones it stays inside its place.
  - Over plain HTTP from another machine, signed-in pages show a "Not secure" chip linking to Account › Connection (it replaces the banner), and the app settings form says so above its fields.
  - Account lists Gluarr's own access warnings and no longer repeats its tab as a heading. Sign-in and setup are shorter.
- **Plain words:** Links, Config and Trace's verdicts say what happened in plain words (no network or health-check codes, no hashes as names), and settings are named as the apps name them (Full Sync, Add and Remove Only, Do Not Prefer). Fixed "since since" and cut brackets on the Overview, nested brackets on Links, "RSS 0 of 0" on Config, and lower-case app names. The same words reach History, alerts and the text fields of `/api/v1/snapshot` (summary, evidence, hint, have, want, source, errors); statuses, keys, labels and field names are unchanged.
- **Connections:** up to 8 idle connections are kept per address (scheme, host and port) for Sonarr, Radarr and Prowlarr, and per download client, so a look reuses them; open connections are not capped. Sonarr's, Radarr's and Prowlarr's health lists and an item's history (Trace) are decoded item by item within the same 16 MiB cap. The queue records each download's time left and expected finish (not shown yet).
- **Updates and backups:** a section on the Apps page with a row per app that folds open: its version, whether it reports an update waiting, and how to update it. For Sonarr, Radarr, Prowlarr, Lidarr and Bazarr it also shows the newest backup and whether it is recent.
  - A backup that is not recent goes to Needs you, History and alerts (`backup:<app>`). An update waiting is a note on the Overview.
  - Update checks that make an app call the internet run at most every 12 hours per app while Gluarr runs; after a start, the first comes within an hour.
  - Backup lists are now read, Lidarr's and Bazarr's included; a backup file never is.
  - How Sonarr, Radarr, Prowlarr and Lidarr are updated is read hourly; it needs no internet.
- **Coming up:** in `gluarr serve`, the Library's calendar looks `GLUARR_UPCOMING_DAYS` ahead (1 to 30, default 14; was 7).
  - It tags each monitored item that won't be grabbed, downloaded or imported.
  - A warning tag counts once its problem held for `GLUARR_JOURNAL_CONFIRM` looks. A failed read shows Cannot tell at once for an item no confirmed problem tags. While Radarr's availability delay was never read, a film whose date needs it shows Cannot tell even if a confirmed problem tags it.
  - The Overview warns of items at risk in the next 7 days, as the Library does; no badge and not `gluarr_overall_status` count it. An item's tag follows its title.
  - Never a journal entry or an alert; the weekly digest counts the items at risk.
- **Weekly digest:** `GLUARR_DIGEST` (off by default; `sun 18:00` or `sun-18:00`, local time) sends what arrived, failed and waits on you, at most one in 6 days, outside the hourly cap. Settings shows the schedule, and a warning while no alert destination is set. `gluarr digest` prints it and sends or writes nothing.
  - A full digest leaves out a reason or problem text that looks like a path, host or address, by one stated rule (README); a word of three or more letters in Chinese, Japanese or another script, or a decomposed accent between letters, is left out too.
- **Metrics:** new `gluarr_update_available{service}` and `gluarr_backup_age_seconds{service}`. `gluarr_upcoming` now counts over `GLUARR_UPCOMING_DAYS` (14 by default; was 7). An update waiting or an item at risk is an Overview note, so `gluarr_overall_status` can read 1 (info).
- **API:** `/api/v1/snapshot` has a new `updates` object (each app's update state and newest backup). Its `library.days` and `library.upcoming` now cover `GLUARR_UPCOMING_DAYS`.
- **Fix-it actions, groundwork only:** a Sonarr/Radarr writer and a Seerr writer with fixed allowlists, the live reads actions will need, and the action contract (tickets, limits, a wrong-password counter). Nothing uses them yet: no page or route can run an action, `GLUARR_ACTIONS` is not read, and Gluarr still sends Sonarr, Radarr and Seerr only GET requests.
- **Read-path tests:** one shared scan pins every read in `internal/arr`, Seerr's in `internal/media`, and every request in `internal/apps`, a POST's body included. The scan refuses backup files, `/config/host`, log files and manual import (Lidarr included); a proxy, a skipped TLS check or a TLS key log set on a transport; any use of Go's default transport but one clone whose proxy is cleared at once, a client without its transport, a transport given through an interface, a client held by value, and Go's default client; and a replaced package transport, even through an alias or a method. The packages they import get the same scan. It refuses an arr API prefix that is not a constant, and judges each with each path. For the writers it refuses rows made or changed outside a writer's list; a matcher other than one pinned form, with exactly the call's parameter types, whose `fits` reads no package variable, calls only a short list and writes no second list; and a send check other than one pinned form, or one that changes or copies the call after it (what they do not refuse is in SECURITY.md). They catch mistakes in ordinary code, not code written to get past them (SECURITY.md).
- **No proxy from the environment, tested by behaviour:** with `HTTP_PROXY` and `HTTPS_PROXY` set, every arr, media, apps, download-client, Docker and Proxmox client sends straight to its app and the proxy gets nothing.
- **Credentials print as names:** every type the module-wide test finds holding a key, token, password, cookie, session digest, ticket, the saved settings or the TLS key pair prints only its name (`arr.Client(sonarr)`, `vault.Store`, `server.Server` and so on) for every fmt verb and in log/slog, and keeps the credential behind a pointer to text or two pointers deep, so fmt shows an address even where it prints fields (`%w` with a format that is not a constant, a value copy). Three kinds have no print methods and are listed: settings handed to a constructor (Known limits), admin.json's own form, and a holder's state, kept two pointers deep, which no other type may hold. The test finds credentials by field name (every name redact treats as secret, a name ending in `auth` or `sid` included, and more: `adminPass`, `passphrase`, `bearer`, `jwt`, `otp` and `hmac` among them; each alternative has a planted field) and by the standard library's credential types, and also fails when another type holds a holder or its state where fmt would print it; each holder has a print test. Before, a value copy or `%w` printed the session digests, and the Seerr writer, the arr reader, the download clients, the settings store and others printed their keys; the Settings page's backend held the whole environment, keys included (it now keeps only the names it needs), and the TLS reloader printed an Ed25519 key under `%s`. admin.json is unchanged.
- **Internal:** a setup checklist builder, a snooze store and a plain-words health table (on no page yet), and a look memo in `internal/arr` that no look uses yet; a fix-it action's reads never go through it. The layout guards read each stylesheet rule once, so `go test -race ./...` fits Go's default 10-minute timeout again; they now also read each place's width and alignment, the tab bar's display, sides, bottom, top and overflow, heights that clip the bar, and the root font size.
- **Known limits:**
  - The new reads and fields were checked against fixtures only, and both writers against test servers only, never a running app.
  - With the browser's font size at 20px (Chrome's "Large"), a "99+" badge on the phone tab bar sticks out of its place by up to 4.5px on screens up to 395px wide; it touches no other place's icon or label, but the last place's badge is cut by the screen's edge. At that size the labels Overview and Downloads also overlap by up to 8px on a 320px screen, and touch at 360px. Larger font sizes were not measured.
  - Only the Account, sign-in and setup pages are rebuilt in the new components; the others keep their markup, restyled to look boxed, until their own rebuild.
  - The static guards do not check Plex or Jellyfin paths, what `calllog` prints or packages outside the scan, among others (SECURITY.md, Known limits of the static guards).
  - A client's address or a user name is not treated as a credential (SECURITY.md).
  - The digest's full mode passes a bare host name (`qbit-vm`) and a letter that looks like another (a dotless ı). `gluarr digest` always prints the full text and leaves out the update and Coming up lines.
  - The arr writer may use HTTP/2 over https (not checked).

### Maintainerr API key (2026-11-12)
- Optional `GLUARR_MAINTAINERR_API_KEY` (or `_FILE`) and an API key field in Settings → Maintainerr, sent as `X-Api-Key` only to its address, alone or with the login. Maintainerr checks no key yet (through 3.32.0); Gluarr sends it so it keeps working when Maintainerr does. A key set in the environment used to be read and silently dropped.
- A refusal without a Basic challenge while a key is set says Maintainerr, or a proxy in front of it, refused the request; a 403 with a Basic challenge is reported as a proxy's refusal, never the key's. With both a login and a key, a 401 without a challenge now gets that sentence rather than the login's.
- Settings: the key has its own Forget box; the empty-user-name message names the password's box. Lab: a lab-only key that `leakcheck.py` searches.

### Setup code: renewed hourly, and `gluarr setup-code` (2026-11-12)
- The setup code lasts 60 minutes. Gluarr logs a fresh one each hour, at every log level (the line ends "(valid for 60 minutes)"), and the old one stops working. GUI platforms keep reading it from the log; take the newest line.
- `gluarr setup-code` prints the current code from `<data>/setup-code` (0600, removed when setup closes or Gluarr stops). Linux service: `sudo -u gluarr env GLUARR_DATA_DIR=/var/lib/gluarr /usr/local/bin/gluarr setup-code`; Docker: `docker compose exec gluarr /gluarr setup-code`. install.sh's summary names it.
- Known limits: an unclean stop leaves the file with a dead code until the next start; two Gluarrs on one data folder can remove each other's file.

### Security: one secret never serves two roles (2026-11-12)
- **Gluarr stops when the read token is the master key**, or when an app's key, password or token (the alert token too) is the master key or the read token. Before, every such clash started, a Settings save of the read token as Sonarr's key was saved, and `gluarr links` sent the master key to Sonarr as its API key. It covers the same file by any path, link or hard link, a credential's bare name and its path, and a copy (base64 against hex too). A master key Gluarr refuses (open to other users, or a key pasted into its setting) still counts. Messages name the two settings, never a value or a path. Saved settings that break the rule are left out at start, with a log line; the Settings page refuses such a key before any call; the other commands check before they call any app. Two apps may share a key. Found by the Atlas session.
- **install.sh** stops before changing anything when a setting names the master key or the read token in a spelling it resolves (`//`, `/./`, `..`, a link made before the run, a hard link, a key file not made yet), and checks again before the unit is installed. `--add-key NAME` stops when `GLUARR_MASTER_KEY_FILE` names NAME (before, it could replace your own master key, which cannot be undone). On every systemd version it also stops on a `gluarr.env` line it reads differently from systemd. **Upgrade note:** such a `gluarr.env` now stops an upgrade, naming the line by number.
- An unreadable TLS file is named by its setting, never its path.
- Known limits: install.sh compares paths, not contents, reads only `gluarr.env`, and does not resolve `/proc/self` spellings; when a command other than `serve` cannot read the master key or the read token itself, it cannot compare a copy of it; a value wrapped in quotes is not matched; the Settings refusal can confirm a guess that a typed value is one of Gluarr's own secrets.

### install.sh and key paths: an `=` in the temporary path, relative key paths (2026-11-12)
- **install.sh** gives the new program to `/bin/sh` for the password step, never to `env`, so a `TMPDIR` with `=` can no longer make it run the system's `passwd` as the gluarr user. The check that systemd can hand encrypted keys to a service keeps its file in a root-only folder of its own in `/run`, never in `TMPDIR`, so a `TMPDIR` that PID 1 cannot see (or a long or odd one) no longer leaves keys as plain files; if that folder cannot be made, the script stops before changing anything. A relative `TMPDIR`, or one with a `:`, stops an install or `--add-key` at once, because Go and Docker would read it otherwise (`//`, `.` and `..` are fine). Found by the Atlas session.
- **Key paths:** Gluarr refuses a key `_FILE` setting with a relative path at start, naming only the setting, so a pasted key holding a `/` is never used as a file name. An upgrade or `--add-key` stops on one before changing anything. **Upgrade note:** a hand-written relative key path (it worked before, from `/` under systemd) must become a full path. A key pasted into `GLUARR_MASTER_KEY_FILE` is refused, and the master key's errors never quote its path.
- install.sh: an address or proxy answer with a quote, a backslash or a control character is asked again (a typed `\n` used to start a new setting); `--binary` takes a file whose name starts with `-`.
- install.sh: advice names the script by its full path, quoted for the shell (also after `sudo bash install.sh`). A `$0` starting with `-`, or an exported `CDPATH`, no longer half-installs, and an install without `packaging/` beside the script stops before doing anything. `--help` works with a `=` in the path. `--binary ""` stops instead of building from source. A key setting of `.` or `..` stops an upgrade, as a relative path does. A failing removal of the temporary folder keeps the exit status and the left-behind note.
- Known limits: the relative-path check also stops on a line that a later line overrides; advice lines name the script by its full path, quoted for the shell, and whether `sudo` reads such a path holding `=` as a setting was not tried; when the script is piped into `bash`, its advice names `$PWD/bash`; `--uninstall` and `--purge` still make a temporary folder they never use.

### install.sh: the password first, keys moved all together, no key lost on an upgrade (2026-11-12)
- **The admin password comes first** on a first install with a terminal. If you choose to set it there and it is not set (Ctrl-C included), nothing but the gluarr account and its empty folders is made, nothing is started, and the script says so. A Ctrl-C or SIGTERM at the password step always stops it, also once the password is saved, and the message says which; run it again to finish.
- Before the password is asked for, it checks that the gluarr user can run the new program from the temporary folder; a noexec or unreachable `TMPDIR` is named, with `sudo env TMPDIR=/var/tmp ./install.sh` as the fix.
- **The gluarr account:** refused when its primary group is not `gluarr`, when another group or account shares its user or group ID, has its group as primary group or is in its group, or when it has a login shell or is not a system account. A `gluarr` group without the account is refused too.
- **Key files move into credentials all together:** every key is encrypted first, then the drop-in is rewritten and loaded, then the settings change, and only then are the files removed. A stopped move names the files it left, and the next run finishes it. A key file named like a key itself stays a file, unless a credential of that name already holds the same key.
- Upgrades delete a plaintext key file in `/etc/gluarr/secrets` whose credential holds the same key, even one no setting names. Symlinks stay, and so does a master key file that `GLUARR_MASTER_KEY_FILE` names (only that setting keeps `master_key`). Other key files stay when a non-key setting, a quoted or indented key setting, or another path to the file (`//`, `/./`, `..`, a link, relative) names them.
- **An upgrade stops before changing anything** when the master key is gone but saved settings are there, or when a key the script keeps (a credential name or a file in `/etc/gluarr/secrets`) that a key setting names is gone, the read token included. A value that looks like a pasted key is never printed: the stop names the setting and the key name to use. `--add-key` refuses a name that looks like a key.
- When your own `GLUARR_MASTER_KEY_FILE` is set, the file it names stays, and no other master key is made while saved settings are there. With keys kept as encrypted credentials (systemd 251 or newer, where the installer's credential check passes; containers such as LXC keep files), `/run/credentials/gluarr.service/master_key` (also written with `//` or `/./`), the script's own credential, is not your own.
- Key settings are read as systemd reads `gluarr.env` (indented, trailing blanks, CRLF, one pair of quotes around the value). With keys kept as encrypted credentials, while `/etc/gluarr/secrets` is there, an upgrade or `--add-key` stops before changing anything at a line it may read otherwise (a `\` outside single quotes, a comment ending in `\`, a value starting with a quote that is not one pair around it, a carriage return inside the line), named by line number only.
- **Upgrade notes:**
  - An install that worked before can stop at the account checks, at a missing kept key, or at a `gluarr.env` line it does not read as systemd does. Each message says what to change; `docs/install.md` has the details.
  - A key your own drop-in loads (`LoadCredential=` and the like) goes in its setting by its full path, `/run/credentials/gluarr.service/NAME`.
- Gluarr's start-up error for a `_FILE` value without a folder (where there is no systemd credentials folder) names the setting, never the value, so a key pasted there no longer reaches the log lines the installer prints when Gluarr does not start.
- **Known limits:** an upgrade does not stop when the file your own `GLUARR_MASTER_KEY_FILE` names is gone; a `..` form of `/run/credentials/gluarr.service/master_key` still counts as your own; a plain password setting holding both `'` and `\` cannot pass the `gluarr.env` stop (store it with `--add-key NAME` and set the `_FILE` setting to that name); a NUL byte in `gluarr.env` was not tried. While key files move into credentials, every setting value that holds a `/` is compared with each key file (`-ef`), which looks the path up, so a value on a hung network mount could make the script wait (not tried).
- Checked: the install tests (stand-ins for systemd, runuser and the account tools) and shellcheck on macOS. Before the last round of `gluarr.env` changes, a reviewer ran real util-linux 2.41.5 runuser, bash 5.2 and the real `gluarr passwd` in a throwaway Debian 13 container (a Ctrl-C through a terminal, SIGTERM to the group and to the script alone). The `gluarr.env` checks were compared with a model of systemd's parser under BSD awk and mawk. Not run: a full install or upgrade on a Linux host after these changes, real systemd reading the odd lines, and gawk.

### Changed: one failing indexer behind Prowlarr is one item (2026-11-12)
- **One failing indexer is one item:** Prowlarr → the indexer's site, keyed by Prowlarr's indexer ID, with one Overview item and one alert; Sonarr/Radarr → Prowlarr stay ok. Gluarr now reads Prowlarr's history of RSS and search queries (four fields only; see SECURITY.md).
- The apps' reports move there while Prowlarr shows the indexer failing now (its newest RSS or search query failed, its back-off record shows a failure it has not answered since, or its failure check names it), or while a request that failed at its site has not been answered since. A failure it recovered from proves nothing.
- Once it answers again, an app still pausing it is a note on its link while the failure behind that pause is at most 6 hours old. That failure is the newer of the last of its run in Prowlarr's history and the app's own request that failed at its site (a grab failing while the site's API answers). This holds only while nothing shows the indexer failing again, Prowlarr still has it enabled, Prowlarr's own outage does not cover it, the app logged nothing blaming Prowlarr itself at or after the indexer's first answer after that failure, and every indexer the app's check names qualifies.
- Network, key, 403 and 404 errors, and an unreachable or unwatched Prowlarr, stay on Sonarr/Radarr → Prowlarr. So does every indexer an app has from Prowlarr failing (in one app, or in all apps together), unless one is seen failing on its own: at its site, or while Prowlarr's history shows another indexer answering in or after its first failing round.
- **Prowlarr's own connection** is one item on each app's link to Prowlarr, with a VPN, DNS or proxy hint, when two or more indexers fail with none other answering since they began (an answer in their first round counts until they have failed twice more), or one fails twice that way while another, already failing on its own, failed again since the newest answer. With the history unread: two or more pauses that began within 15 minutes of each other. An indexer already failing on its own keeps its link.
- `gluarr serve` reuses the previous look's history read once when a read fails, if it is at most one refresh interval and a minute old; `gluarr links` does not.
- **DNS wording:** musl's (Alpine's) "Name does not resolve" and "Name has no usable address", and glibc's "Non-recoverable failure in name resolution", are DNS errors. musl's "Try again (host:port)" and "Non-recoverable error (host:port)" are, only in the shape .NET writes them: at the start of the text or after `: `, `, ` or `. `, with a host name (not an IP address), and the `)` ending the message or a line (a log entry's message and exception are read as separate lines), or just before an inner exception (` ---> `) or a stack frame (` at Name.`). Text that also says "connection refused" reads as refused.
- **Upgrade:** an open `link:sonarr>prowlarr` or `link:radarr>prowlarr` item about one indexer resolves once, and a `link:prowlarr>indexer:N` item (N is Prowlarr's indexer ID) opens in its place. History shows the move once, and alerts send it like any other change.
- **Known limits:**
  - With one indexer in Prowlarr, or every indexer an app has from Prowlarr failing while Prowlarr's history (or no history read) shows no other indexer answering, RSS and search failures and failures Prowlarr passed on stay on Sonarr/Radarr → Prowlarr, also after the indexer recovers, unless a request failed at its site.
  - A failure Prowlarr passed on for an indexer (5xx, 429, a broken response) is on the indexer's link only while Prowlarr shows it failing now. Once it answers any RSS or search query, that failure moves to Sonarr/Radarr → Prowlarr: fail within its hour, then warn while it stays in the window. This includes a grab Prowlarr fetched itself (torrents, or with redirects off) that failed while the site's API still answers: after the next answer, usually within one RSS interval, the failure and the app's pause show on Sonarr/Radarr → Prowlarr.
  - A grab limit (429 on a grab through Prowlarr) is placed from a log shape not yet seen from a real Sonarr.
  - Only the newest 250 failed and 250 answered queries are read. On a busy Prowlarr an old recovery can read as a current failure, and the app's link to Prowlarr can show info while Prowlarr fails for that app.
  - Only error-level entries are read. Prowlarr failing for the app in a way it logs only as a warning (a rejected key, say) hides while the app's only RSS indexer fails on its own, or for up to 6 hours while its check names only indexers that answered again, including after a failed grab at the site.
  - Pauses whose failure is over 6 hours old warn on Sonarr/Radarr → Prowlarr.
  - Two independent site failures can read as Prowlarr's connection; the first keeps its link.
  - A look whose history read failed (twice in a row in serve, any in `gluarr links`) judges without it, and then a back-off record that has ended still counts as a failure.
  - An app's own message in musl's shape still reads as DNS ("Import failed: Non-recoverable error (disk:5)", "Search failed, try again (prowlarr:9696)", or one followed by ` at example.invented.lan`). The error is a wrong kind of network error; nothing is hidden by it.
  - Failures older than `-since` are not seen.
- Checked: unit and replay tests, mutation runs and both fuzz targets (30 s each, before the last DNS wording change); Prowlarr 2.7.0 honoured the history filters in the lab. Not run: these rules against the lab, a live `gluarr serve`, Sonarr 5.0 or other Prowlarr versions.

### Security: files are never waited on; SIGHUP stops cleanly (2026-11-12)
- **No file hangs Gluarr:** a named pipe swapped in for a `*_FILE` key file while Gluarr reads it no longer makes it wait forever. The TLS certificate and key must now be regular files of at most 1 MiB; a named pipe there used to hang the start, or every HTTPS connection while serving.
- The Proxmox and Docker CA files (now at most 1 MiB, and every refusal names its setting), `journal-state.json`, `journal.jsonl` and `storage-samples.json` are looked at before they are opened, opened without blocking, and used only when regular files. Appends to `journal.jsonl` never write into a pipe.
- A pipe, device, socket or directory in place of a journal or samples file is moved to `<name>.corrupt-<time>` and Gluarr starts fresh. One put in place of `journal.jsonl` while Gluarr runs is moved aside at the next look with events, and the events kept are written to a new file. A socket put at a journal file between Gluarr's look and its open no longer stops the start. Copies set aside in the same second are numbered and no longer replace each other.
- **`gluarr serve` stops cleanly on SIGHUP** (a closed terminal), as on SIGTERM and Ctrl-C: it used to be killed with no shutdown. Started under `nohup`, SIGHUP stays ignored.
- Unix-only tests carry a build tag, so `GOOS=windows go vet ./...` passes.
- Known limits: one look has no fixed size bound, so in an extreme case `journal.jsonl` passes the 16 MiB read cap before its next rewrite (rewritten at the next look with events, or moved aside if Gluarr starts first). Not run: the Linux path for a socket swapped in at the open (darwin only), Windows tests (vetted only).

### Security: redaction settles, and error text goes through it (2026-11-12)
- **Redaction repeats until the text stops changing**, so redacting twice changes nothing. A text that never settles shows `[text hidden: it may hold a secret]`.
- It masks most random-looking base64 keys of 40 characters or more, in either alphabet (miss rates in SECURITY.md), and keeps most ordinary paths, release names and names: `S01E02`, `BluRay` and `Disc1` count as words. A run of parts with a number inside (`HDR10Plus`) or short random-looking codes can still be masked whole. A secret glued to a word by `-`, `_`, `+` or `/` is beyond the rules.
- A value, a Basic sentence, the word after Bearer, or a URL next to a Bearer token no longer hides the next secret.
- **Error text** on pages, in JSON answers and alerts, and in command output now goes through redaction. The exceptions are the places listed in SECURITY.md: the Settings page's vault and test errors, and two link-check notes (the API error on a Gluarr → app link and Prowlarr's apps note), which stay unredacted on the Links and Overview pages, in History, the journal, `gluarr links`, the snapshot API and alerts; no secret is known to reach them. A test fails on any new unredacted place it can see. Command and start-up errors now also lose the word after a name ending in `key:`, sometimes two (`cannot load the TLS certificate and key: *** failed to find any PEM data in key input`; an unreadable key reads `… key: *** /etc/gluarr/tls.key: *** denied`).
- **Router:** start-up stops on a route that names HEAD or an empty or unknown method. It also stops on a path with a byte the router never sees as written (a space, `?`, `#`, `|`, `\`, a double quote, `<`, `>`, `^`, a backquote, `{` or `}` outside `/{$}`, a control or a non-ASCII byte), and on `%`, as an escape would match one spelling only. Embedded static file names are not checked against these bytes.

### Security: every POST checked in one place; fixed refusals; Settings retype and Forget (2026-11-12)
- **Every POST is checked centrally**, origin first, then the session (or, for sign-in and setup, the transport), then its token, before any handler; the public forms too. No route opts out, and a test keeps that list empty.
- **Refusals are fixed:** the authorization matrix test pins each route, credential and method over the transports each state needs (see SECURITY.md). A signed-in form without a session answers 401. The sign-in limit's 429 carries `Retry-After` on sign-in, setup, password change, and settings save and remove, and the page's wait is rounded up to match (it used to round down). A password change under lockdown shows the Account page with its banner. With `admin.json` broken, pages go straight to sign-in, and a refused sign-in or setup form shows the sign-in-off page with no form. Before setup, a valid sign-in goes to setup and a refused one shows the setup page; a setup after it goes to sign-in.
- **Proxy help** says `proxy_set_header Host $http_host;` (keeps the port) with `X-Forwarded-Proto` and `X-Forwarded-For`; the log line for a foreign Origin from this machine gives all three nginx lines.
- **Settings:** a test refused because the address (or the Proxmox certificate fingerprint) changed reads nothing and says only to type the key again, as a 400 (it was a 200). After a test elsewhere, retyping the key at the new address is enough. **Forget the saved one** drops a saved optional secret (Maintainerr's password, Tdarr's key, Transmission's password, the alerts token) where a save can work; for Maintainerr it drops only the password, so empty the user name too. Where the box is shown, an emptied Maintainerr user name with the password kept gets a 400 that says to tick it. The Maintainerr placeholder is an `https://` address.
- Not run: a real nginx, and a browser view of the Forget box.

### Security: saved keys stay with their address; Maintainerr behind a login (2026-11-12)
- **Saved keys went wherever a test pointed.** Settings → Test merged the saved key or password under a changed address, and a test needs only a session (no admin password, also under lockdown), so anyone signed in could send an app's saved key to an address of their own. A key kept from a test also went to whatever address the save named. Now a changed address, Proxmox fingerprint or alert destination needs the key typed again, for every app (all 21 apps with a secret were affected). Found by the reviewer of the Maintainerr change.
- **Maintainerr behind a login:** optional `GLUARR_MAINTAINERR_USER` and `GLUARR_MAINTAINERR_PASSWORD` (or `_FILE`), and the same fields in Settings, sent as HTTP Basic auth over https only, with plain messages for a 401. Maintainerr itself has no login, so its own docs ask for one in front of it.
- Lab: Maintainerr behind Caddy with Basic auth; `leakcheck.py` searches base64 at every alignment, so a secret inside a Basic header is found (`--self-test`).

### Security: Orbit's review of Phase R (2026-11-12)
- **Breaking: a read token that is short or easy to guess stops start-up** (few different characters, long runs of one character, a straight run, one short pattern repeated, more than half of it written twice (in any case, or backwards), a pattern repeated with small differences, or mostly repeats, runs and keyboard rows). Make one with `openssl rand -hex 24`. In three checks of 5 million random tokens in each common `openssl rand` shape, none of `-hex 24`, `-base64 32` or `-base64 18` was refused; about 1 in a million `-hex 12` and 3 in 15 million `-hex 16` were. 2,000 real ones from `openssl` each for `-hex 24` and `-base64 32` all passed.
- **`/metrics` and signed-out `/api/v1`** answer 401 to a missing token exactly as to a wrong one, also when no token is set (was 404). Tokens are compared as SHA-256 digests in constant time, and the scheme name `Bearer` in any case. 10 wrong or missing tokens per client per 5 minutes, then 429 with `Retry-After` for every attempt, logged with the address; bearer attempts on `/metrics` and `/api/v1` count toward the same limit; an IPv6 address that has sent the right token is its own client until Gluarr restarts, so its /64 neighbours cannot lock it out meanwhile. Hosts sharing one IPv4 address still share a limit: list your reverse proxy in `GLUARR_TRUSTED_PROXIES`.
- **`gluarr_overall_status` is 2 before the first look** finishes, and `gluarr_snapshot_age_seconds` counts from start, so a first look that never finishes fires Orbit's age rule.
- **Settings → Show in Orbit** lists what each label ID in `/metrics` stands for, for the signed-in admin only; the read token and `/api/v1` never get the list.
- `docs/orbit.md`: what the metric takes in and leaves out, label IDs, 401 and 429. Found by the Orbit session; each item verified with a test that failed first, fixed, and independently reviewed, repaired and re-reviewed.

### Security: Atlas's review of the kit, verified and fixed (2026-11-12)
- **Paths:** only exact route paths are routed. Odd paths (`//x?q=…`, `/x/./y`, `/%6detrics`, `/static`) and `*` targets now answer exactly like an unknown path. Before, Go's router answered them with a 307 that put the whole query in `Location`, or let an escaped name reach a route, and `OPTIONS *` got Go's own bare 200 without Gluarr's security headers. Every answer except a served static file is `no-store`. (KIT-1, PKG-5)
- **Plain HTTP from this machine:** a same-host proxy that is listed or adds any forwarding header no longer makes its clients local, and a loopback POST counts as local only with its page's Origin. A same-host proxy that is not listed and adds no header still cannot be told apart from this machine, so list it. (AUTH-3)
- **Origins** must match the scheme as well as host and port. A form refused only for the scheme says what to change. (AUTH-5)
- **Trusted proxies:** IPv4-mapped entries now work. Entries that can never name a proxy stop the start, quoting the entry: link-local, zoned, `::192.0.2.1`, `::`, `0.0.0.0`, and IPv6 ranges that take in the IPv4-mapped block, such as `::/64`. (KIT-5)
- **admin.json:** a file that does not load no longer leaves setup open or the old password working. Gluarr starts with sign-in off and says why (it used to refuse to start, or, with a link to nowhere, offer setup), and sign-in stays off until `gluarr passwd` writes a good file. Setup never replaces a password set with `gluarr passwd`, and a web password change checks the file on disk. (AUTH-1, AUTH-2)
- **Form cookie:** `__Host-gluarr_form` over HTTPS; any value that is not a real token's length is refused. (AUTH-6)
- **Logs:** best-effort redaction of every line, net/http's and Go's standard logger included; key-file warnings follow `GLUARR_LOG_LEVEL`; every command refuses to run with `GODEBUG=http2debug`, which makes Go log passwords. (KIT-9, KIT-10)
- **install.sh:** no silent exit when `hostname -I` or `systemctl --version` fails; the summary prints after a failed `gluarr passwd`; it stops with a message when systemd cannot enable the service; an IPv6 address is bracketed in the Open address. (PKG-1, and its review)
- **Follow-ups from the reviews:**
  - The trace request log names a request whose path is no route's `(unmatched)` and a nonstandard method `(other)`, never what the client sent. The router refuses at start a route that is not an exact path, or one listed twice.
  - A POST from this machine with no `Origin` is told what is missing. A refused form from this machine naming another site in its `Origin` is logged once per run, with the whole proxy fix. Origins compare only all-digit ports.
  - While `admin.json` does not load, the sign-in page shows no password form. A `gluarr passwd` rename that lands mid-read is read again once, instead of switching sign-in off for a request.
  - install.sh stops at once, with a plain message, when `GODEBUG` contains `http2debug` (for example passed on by `sudo -E`), for every action; an install or upgrade used to stop with the misleading "the built program does not run on this machine".
  - serve's log lines go through one serialised writer (two loggers raced on it; seen only in tests).
- **Upgrade notes:**
  - With `GLUARR_ALLOW_HTTP` behind an HTTPS proxy: list the proxy in `GLUARR_TRUSTED_PROXIES` and have it send `X-Forwarded-Proto`.
  - With `127.0.0.1` or `::1` listed: plain-HTTP sign-in from the server itself is refused; sign in through the proxy.
  - Scripts that POST over plain HTTP on this machine must send an `Origin` header.
  - A broken `admin.json` no longer stops the start; sign-in is off instead.
  - `GODEBUG=http2debug` is refused by every command.
- Found by the Atlas session from reading the code. Each finding was checked with a test that failed on the old code, fixed, and reviewed by an independent reviewer, and repaired and re-reviewed where the review found more.

### Fixed: SABnzbd's address refusal no longer blamed on the key (2026-11-12)
- SABnzbd refuses a caller outside its `local_ranges` (or whose reverse proxy's `X-Forwarded-For` address is outside them) with HTTP 403 before it looks at the API key. Settings → Test said "SABnzbd refused the key or password." for it, with a correct key. It now says: "SABnzbd blocked this address before checking the key. Add Gluarr's address to SABnzbd Config → Special → local_ranges (or check the reverse proxy's X-Forwarded-For)." The Downloads page names the cause too ("HTTP 403: external internet access denied, address outside local_ranges").
- The same for SABnzbd's host name check (a host name in Gluarr's URL that is not in its `host_whitelist`): "SABnzbd refused the host name in the address before checking the key. Add that name to SABnzbd Config → Special → host_whitelist, or use SABnzbd's IP address."
- Gluarr recognises SABnzbd's own 403 wording (checked against SABnzbd's source) and never passes the answer's text on. A wrong key ("API Key Incorrect"), and a 403 that carries no reason (SABnzbd's `api_warnings` off), still say the key or password was refused. Other apps' messages are unchanged.

### Security: Phase R, before the joint public release (2026-11-12)
- **Tool-wide status.** `gluarr_overall_status` is the worst of everything the Overview counts (links, certificates, requests, indexers, downloads, stuck, library, setup, apps, hosts), in the order fail > warn > unknown > info > ok; a snapshot older than three refresh intervals and a minute counts as unknown. The Overview headline counts the same plus access warnings, which the metric leaves out. Before, a link at warn or unknown hid a failure elsewhere. `gluarr_worst_status` covers links only, as its help text now says.
- **The read token opens `/metrics` only** (breaking: a tool reading `/api/v1` with it now gets 403). `GLUARR_READ_TOKEN_SCOPE=metrics,snapshot,journal` widens it again, environment only, warned at every start and on the Overview while it is on (decision D7: minimal by default, richer access opt-in).
- **Minimal metric labels by default.** Paths, mounts, indexer names, outside sites and names people chose show as stable IDs keyed per install (`metrics-labels.key`); app kinds, statuses, causes and stages stay readable. `GLUARR_METRICS_LABELS=full` restores them, warned at start and on the Overview while on (with a read token).
- **Docker socket proxy:** the docs and the lab now use an exact-path allowlist (wollomatic 1.13.2, pinned): `GET /containers/json` and `/version` only. Measured in the lab, tecnativa's `CONTAINERS=1` also returned a container's environment, logs, files and whole filesystem. At start Gluarr checks the proxy with an ID no container has and warns in Needs you when inspect, logs, archive or export are open; it checks again hourly, or every 10 minutes while one is open or it could not tell. Podman's answers are recognised (checked against Podman's source and a live Podman 5.8), a cut-off answer is "could not tell" rather than a refusal, and a check cut short by a deadline is never kept.
- **Alerts:** a new failure is never dropped by the hourly cap (past it, it arrives as a summary), security events (key prefix `security:`, none yet) get one summary an hour of their own, and alerts to destinations outside the LAN are brief by default (no names, paths or links). Brief alerts no longer carry the link. Alerts never go through `HTTP_PROXY`/`HTTPS_PROXY`. Saving settings no longer resets the alert budget. The destination's name is looked up on first use, not during every settings save. `GLUARR_NOTIFY_BRIEF=0` with a destination outside the LAN is a warning at start, on each save and on the Overview (even before any app is set up).
- **`GLUARR_LOG_LEVEL=trace`:** one line per request and per call Gluarr makes, to every connector, never with a query string, header, cookie, key, body or error text. App calls name the API path, never the configured base path (which can hold a secret); Proxmox, Docker and alert delivery name the host only.
- **Docker in Settings:** Test shows the socket-proxy self-test ("proxy ok", the warning, or "could not tell"), its result has its own History state, and a Docker 403 now says the proxy must allow `GET /containers/json` and `/version` (not "refused the key"). Settings and setup hints ask for that allowlist.
- **Answers that tell a stranger nothing:** a method a route does not have answers exactly like an unknown path (no 405 or `Allow` header); `/healthz` always answers `ok` (staleness shows only to the admin and the read token); `X-Forwarded-Host` counts only its last element from a trusted proxy, normalised.
- **install.sh** runs `gluarr passwd` as the gluarr user, so root never writes into that user's folder (no chown a planted link could redirect). Found by the Atlas session while porting the kit.
- **Orbit:** `docs/orbit.md` shows Gluarr in Orbit with no Orbit change (a Prometheus source, the mappings, "choose one sender"), and Settings → Show in Orbit has the source ready to copy, never the token.
- Checked: a four-lens review found 19 problems, each fixed with a test (the fixes have not had a second review); the lab leak check, with every lab app connected, found 0 leaks in 324 answers and nothing answering a stranger; Semgrep 0 findings.

### Security: every route declares who may reach it (2026-11-11)
- Routes are registered from one table where each says its access: public (sign-in, setup, static files, health), the read token (`/metrics`), token or session (`/api/v1`), or a signed-in session (pages, Settings, forms). A test fails if the public list changes and checks every other route refuses anonymous requests and a wrong token, and that the read token never opens a page.
- A test fails if anything the API or pages are built from gains a field named like a key, token, secret, password or credential. An audit found no field that could carry a secret: app and indexer addresses are shown only as `scheme://host`, alert destinations only as kind and host.
- SECURITY.md: a "Who can reach what" section, and the rule that no secret leaves Gluarr, not even for its admin; another tool gets data only for a named use, through a token scoped to it.
- A repeatable leak check in the integration lab. With every lab app connected it crawls every page (signed in, then after a fresh look), every route with the read token, a wrong token and none, a Settings test and save, Gluarr's log and its alerts, and searches all of it for every lab secret and every 12-character piece of one. First run: 51 secrets, 258 answers, 0 leaks, nothing answered a stranger.
- Fixed (found by the leak check): saving settings that cannot work, such as a second media server, answered 500 and named environment variables. It now answers 400 on the same form with a sentence: "Gluarr watches one media server, and Jellyfin is set in Gluarr's environment. Remove it there first." (or "already set up. Remove Jellyfin first, then save Emby."). Only a failure to store settings is still a 500.

### Added: install guides for Portainer, Dockhand, Cosmos and Runtipi (2026-11-11)
- `docs/install-platforms.md`: short steps for each, from the published image, with `packaging/stack.yaml` for Portainer and Dockhand (paste it or deploy it from Git) and ready-to-paste files for Cosmos and Runtipi. Every platform uses Docker volumes for `/data` and `/keys`: Runtipi makes its app-data folders readable by all users on every start, and Gluarr refuses a master key others can read. Cosmos does not apply `read_only`, `tmpfs` or `pids_limit`; the guide says so.
- A sign-in refused for want of HTTPS that came through a proxy Gluarr does not trust now says so on the page, and the log names the proxy's address once, ready to copy into `GLUARR_TRUSTED_PROXIES`. Behind Cosmos or Runtipi that address is an internal Docker one.
- Tried on each platform in throwaway lab machines (Portainer 2.45.3, Dockhand 1.0.57, Cosmos 0.23.4, Runtipi 4.12.0) with a locally built image: deploy, setup code from the platform's own logs, sign-in end to end (plain HTTP, and HTTPS through Cosmos's and Runtipi's proxies with the trusted address copied from Gluarr's log), restarts, and the key file staying 0400 in its volume. Then installed for real on a Runtipi host. The guides now use each platform's actual button names; Runtipi's file has no empty value, no `tmpfs` and its limits under `deploy`, because Runtipi refuses or drops those. Not run: the Git deploy paths (the repository is private) and pulling the published image (not published yet).

### Licence (2026-11-11)
- Gluarr is licensed under the GNU Affero General Public License, version 3 or later (`LICENSE`): free to use, study, share and change, and every changed version shared or run for others over a network stays open. The image carries the licence texts in `/licenses` and the label `org.opencontainers.image.licenses`.

### Added: set up every app in the browser, with sealed keys (2026-11-11)
- A Settings page (top right): every app Gluarr can watch, grouped, with its state. Each app's page has its fields, where to find its key, Test (reads it once) and Save (tests first; asks for your Gluarr password). A saved key is never shown again. Gluarr now starts with no apps at all and leads to Settings after the first sign-in; saved settings apply at once, without a restart.
- Keys saved in the browser are sealed in `settings.json` with AES-256-GCM under a master key kept apart from the data (`GLUARR_MASTER_KEY_FILE`): a systemd credential for the Linux service, its own `/keys` volume in Docker (created on first start), or a Docker secret. Any change to the file is detected. The environment still wins, one app at a time, and Gluarr's own security settings stay environment-only.
- `install.sh`: the browser is the default (`--gui`); `--terminal` keeps the questions; `--add-key NAME` adds a key later. Keys are encrypted systemd credentials (TPM2 when present) after the script checks this machine can hand them to a service; in containers that cannot (such as many LXCs), files only root and Gluarr can read. Plain key files from an earlier install move into credentials. A key file named without a folder is read from systemd's credentials folder.
- Docker: the image builds for amd64 and arm64 by cross-compiling, has `/data` and `/keys` volumes, and `compose.yaml` works with no app settings. `.dockerignore` lets only the Go sources into the build.
- A release workflow builds and pushes `ghcr.io/unixdaemon12/gluarr` when a `v*` tag is pushed (tests first; SBOM and provenance; every action pinned by commit), tagging `latest` for stable releases only. Not run yet: the image will be public, once its licence and docs are ready (see the plan).
- Tested: the whole first run in a browser against a fresh container and against the Linux service (setup code, Settings, a wrong key, Test, Save, restart), the sealed file on disk, and the installer's modes on Ubuntu (an LXC, so the file fallback) and Debian 13 (systemd 257, credentials).


### Added: install script, and where each app runs (2026-11-11)
- `install.sh` installs Gluarr as a locked-down systemd service on Linux: it builds the program (with Go 1.27 or in the Dockerfile's Go container), asks for Sonarr, Radarr and Prowlarr and their keys, sets the admin password, and starts it. Run again to upgrade; `--uninstall` and `--purge` remove it. Tested on Ubuntu in OrbStack: install with and without questions, upgrade, uninstall and purge.
- `docs/install.md`: one short walkthrough for both the Linux service and Docker, with where every app keeps its key. The Apps page lists every app that is not set up yet, with its settings.
- Proxmox and Docker (`gluarr hosts`, the Apps page, the overview's Services table, failing link cards, the journal, alerts and `gluarr_host_{running,status}`): the VM, LXC or container each app runs in, and whether it is running, healthy or locked. Read-only: a PVEAuditor token over pinned HTTPS for Proxmox; a socket proxy that allows only containers for Docker. Checked in the lab against 17 containers through tecnativa/docker-socket-proxy v0.5.0. Proxmox is from its API reference only (NOT_RUN against a real Proxmox).
- `gluarr version`.

### Changed: the interface (2026-11-11)
- The menu has three groups: your media, your stack, and tools.
- "Needs you" groups problems by page, worst first, with a short label and one clause each, at most four per page; the headline counts them ("3 things are broken").
- Links lists problems first and folds the working links into one list; Config and Downloads fold the settings and folders that are fine; the Apps page uses cards; app names are written as the apps write them.
- Shorter wording everywhere: link summaries ("refused 1h ago and not since"), hints, the scan-trigger and app summaries (the worst problem, and a count of the rest).
- Phone fixes: no sideways scrolling on the Overview and Indexers, banners keep their margins, and "1.2 s" no longer breaks across lines.

### Fixed: full review (2026-11-11)
- Six reviewers read every package; about 110 findings, each verified and fixed with a regression test (some partly; see the plan). Highlights:
  - Security: a password set with `gluarr passwd` now signs browsers out; the overall sign-in limit can no longer lock out an address that signed in before, and IPv6 counts per /64; redaction covers any URL scheme, passkeys in paths, whole Authorization and Cookie headers and escaped quotes, and health messages too; app clients ignore `HTTP_PROXY`; `/history` and connection settings no longer decode values Gluarr does not use; qBittorrent is no longer asked for `sync/maindata` (it returned the public address and every tracker passkey), so Gluarr no longer shows qBittorrent's free space or firewalled state (this corrects the Gluetun entry above: Gluetun's port is compared only for Transmission and Deluge); Discord text is escaped; key files must be regular files of at most 8 KiB.
  - Bugs: Prowlarr's setup checks reach the web UI; the setup code prints at every log level; a full disk reads as 0 free, not unknown; request warnings wait for release or airing; recoveries are always sent; failed alerts are retried; Windows client paths map; old log errors no longer hide a live health error; TRaSH profile checks say what they compared.
  - Performance: snapshot stages run at once; library totals are cached for an hour; the journal skips unchanged writes; NZBGet and qBittorrent lists are read one entry at a time.
- go.mod now says Go 1.27, so the binary uses Go 1.27's defaults (the CPU limit from the container's cgroup, no SHA-1 TLS signatures).
- The tracked build binary was removed from the repository.

### Added: companion apps people commonly run (2026-11-11, G8)
- Gluetun on the Apps page and in `gluarr apps`: the VPN is running, the forwarded port, and whether the torrent client behind it listens on that port (Transmission's and Deluge's listening port, qBittorrent's "firewalled" state). `GLUARR_GLUETUN_CLIENT` names that client, since Gluarr cannot see it; without it a different port is only a note. Gluarr's key should belong to a role that allows only the two read routes; it never reads the VPN settings or the public address.
- Jackett: how many indexers it has set up, and every Sonarr or Radarr indexer that points at a Jackett indexer it no longer has.
- Tdarr: nodes connected and working, files waiting, failed health checks (a warning: the file may be damaged) and failed transcodes. Tdarr 3 needs an API key.
- Emby as a third media server (`GLUARR_EMBY_URL`, `GLUARR_EMBY_API_KEY_FILE`): library scan, libraries covering the root folders, counts, and the apps' "Emby / Jellyfin" connections.
- A Sonarr or Radarr webhook to a scan trigger (Autoscan or Autopulse, at `/triggers/...`) counts as telling the media server about new files; it was a false warning.
- Tautulli without a Plex server set up is a warning; before, it showed as fine.
- Checked in the lab against Gluetun (on a lab WireGuard server, with a role-limited key that is refused on the settings and public address), Jackett, Tautulli v2.19.1, Tdarr 3.07.00, Emby 4.10.2.0 and Autoscan 1.4.0. Jackett's `status:failing` filter does not answer the indexer list, so Gluarr cannot tell which Jackett indexers fail.
- Not added, on purpose: Readarr (retired), Recyclarr, Configarr, Kometa and Decluttarr (no API), Ombi, Wizarr and Tracearr (built around people), Byparr (no status call).

### Changed: standby download clients (2026-11-11, glue wave G5)
- A download client that Sonarr and Radarr were both read for and neither has switched on is shown as a standby: a Standby tag on the Downloads page, "on standby" on the overview, `gluarr_download_client_standby{client}`, and a note (not a warning) when it is paused or offline. Unreachable, it is a warning rather than a failure. Any app with a client of that kind switched on, or an app that could not be read, keeps the usual warnings.
- Checked against a real SABnzbd 5.1.3 (paused, set up but switched off in Sonarr 5 and Radarr 6, which use NZBGet): it was a warning that made `gluarr downloads` exit 3; it is now a note and the exit is 0.
- The Downloads page's empty state names Transmission and Deluge too.

### Added: Transmission and Deluge (2026-11-11, glue wave G4)
- Transmission and Deluge as direct download clients in `gluarr downloads`, the web UI and metrics: version, queue, speed, errored torrents, free space, and the folder check (labels, Transmission's category subfolder, Deluge's move-completed folder). Checked in the lab against Transmission 4.1.4 and Deluge 2.2.0 with Sonarr 4.0.20 and Radarr 6.4.4.
- A folder set in an app's client settings (Transmission's Directory, Deluge's Completed or Download Directory) is used for the folder check.
- rTorrent/ruTorrent is not supported (its only list call returns names, and no read call gives its default folder).

### Added: supporting apps (2026-11-11, glue wave G6)
- `gluarr apps` and an Apps page: Bazarr (its live connection to Sonarr and Radarr, health, wanted subtitles, held-back providers), Lidarr (health, queue errors, missing albums, root folders), FlareSolverr (up and ready), Autobrr (IRC networks connected), Tautulli (connected to Plex), Unpackerr (failed extractions, and whether it can read each app's queue, from its metrics), Maintainerr and Cleanuparr (up). Problems go to "Needs you", the journal, alerts and `gluarr_app_up` / `gluarr_app_status`. Shapes from each app's API reference; not yet checked against live installs.
- The setup check says whether Prowlarr's FlareSolverr proxy is used at all (a proxy is used only by indexers that share its tag).
- Checked in the lab against Bazarr (linked to Sonarr and Radarr; its health warning shown), Lidarr (its health failures shown) and FlareSolverr 3.5.2, with Prowlarr's untagged FlareSolverr proxy reported as unused. Autobrr, Tautulli, Unpackerr, Maintainerr and Cleanuparr are from their API references only.
- The menu has a row of its own on every screen wider than a phone, so all thirteen pages stay visible.
- Huntarr is deliberately not supported (withdrawn in February 2026 after its settings handed out *arr keys without a password).

### Added: TRaSH Guides checks (2026-11-11, glue wave G3)
- The setup check and Config page compare Sonarr and Radarr with the TRaSH Guides (snapshot of commit bc42f96, 2026-11-10, MIT licence, built in by a maintainer tool; nothing is fetched at run time): Rename, Analyse video files, Propers and Repacks (only with TRaSH's Repack/Proper format), Use Hardlinks (a note without a torrent client), naming formats against every TRaSH variant, quality size minimums (Sonarr 5 profiles too), custom formats that differ from TRaSH's current version, scores in profiles named like TRaSH's, formats never to score together, and usenet clients that keep imported downloads.
- Checked live against Sonarr 5 and Radarr 6: 23 settings fine, 8 notes (naming, size minimums, Radarr's hardlinks with no torrent client).

### Added: setup check and media server connections (2026-11-11, glue wave G1 and G2)
- `gluarr setup` and a Config page: Completed Download Handling, Redownload Failed, the free-space check on import, indexers with RSS and Automatic Search, unused indexers, and Prowlarr's per-app sync categories and sync level, each with where the setting is, what it is, what is recommended and why. Failures count in the menu; warnings and failures go to "Needs you", the journal, alerts and `gluarr_setup_checks{app,status}`. Checked live: 14 settings fine.
- Whether Sonarr and Radarr tell Plex or Jellyfin about new files (Settings > Connect, Update Library on import and upgrade; rename and delete recommended), on the Library page and in `gluarr requests`. Checked live: both fine.
- The Library page no longer says "Last library scan: , ..." for a server that reports no scan result (Plex).

### Added: Plex, and fixes from the first real-stack runs (2026-11-11)
- Plex as the media server (`GLUARR_PLEX_URL`, `GLUARR_PLEX_TOKEN_FILE`), in place of Jellyfin: library scan, libraries covering the root folders, and its movie and episode counts beside the apps'. Read through `/identity`, `/library/sections` and zero-size item counts only; never sessions, accounts, preferences or plex.tv. Checked against a real Plex Media Server 1.43.5 (571 movies, 9,079 episodes, read in half a second).
- Checked against a real Seerr (Overseerr) with 287 requests, Sonarr 5, Radarr 6 and NZBGet 26.3, which found:
  - Seerr took 20 s to list requests, so the list timed out: request lists now get 60 s and the two run side by side;
  - only 10 requests were named ("Movie request 272"): all 50 now are, a few at a time, cached;
  - "Example Show (2026) (2026)": a year Sonarr already puts in a title is no longer doubled;
  - films not out yet (by Radarr's minimum availability) and seasons with nothing aired warned "no release found in 54 days": they are now "not out yet", with the due date;
  - "Requests (Seerr )" and "NZBGet " with an empty version.
- A library folder at another mount path with the same name now covers a root folder (the media server often mounts the share elsewhere).
- staticcheck runs clean (two unused bits of code removed).

### Fixed: full code review (2026-11-11)
Six reviewers read every package; each fix below has a regression test, and fuzz tests now cover the parsers and the data files.

- **Crash:** a disk-samples file containing `null` crashed the server at its first reading (found by the new fuzz tests).
- **Secrets in logs:** redaction now also removes the user and password in a URL, the query after a `)` in a path (Sonarr writes `/(removed)/`), quoted JSON secrets (`"password":"..."`), prefixed names (`access_token`, `x-api-key`), quoted values and Basic credentials, and no longer masks "Basic authentication".
- **Download folders:**
  - a missing folder right under the root is a failure with a fix, not "not created yet";
  - an unreadable mapping or health list is unknown and reported, never a verdict;
  - a second client of the same kind at another host is no longer judged by the first one's folders;
  - a health message about "qBit VPN" no longer lands on "qBit";
  - torrents on different mounts warn even with hardlinks off;
  - SABnzbd `tv*` category folders, qBittorrent's default manual mode (folders taken from where its torrents really go), NZBGet variables Gluarr cannot resolve, and Windows folder names in any case.
- **Clients:** SABnzbd is asked for one slot, not its whole history (`limit=0` means everything), and an unreadable failed history is unknown, not zero. Queues include downloads the apps could not match to a series or movie. A REAL release outranks propers and repacks, as in the apps.
- **History and alerts:**
  - a problem moving between warn and fail is now confirmed;
  - value changes need two checks in a row, as documented;
  - blips leave nothing behind, and "since" never points at an old resolution;
  - an overlong or cut-short line in the journal file no longer loses later events;
  - files are flushed before they replace the old ones;
  - while an app is down, its own problems (folders, root folders, storage, stuck groups, indexers while Prowlarr is down, requests while Seerr is) are held instead of "resolved", so an outage no longer sends a "Resolved" for each, then every alert again when it returns (found in the lab with Radarr stopped);
  - one change is its own alert title;
  - fail to warn is sent as "less severe", never "resolved".
- **Forecast:** volumes that stop appearing are dropped after two weeks; future-dated samples no longer block new ones; space being freed is not "filling".
- **Library:** Windows disks match their root folders, and two apps' local disks with the same mount path no longer share one journal key.
- **CLI:**
  - `library` and `profiles` exit 4 on a failure even when a read also failed;
  - `trace` says when the search itself failed (exit 3) and that nothing is expected yet for a series with nothing aired;
  - `stuck` no longer says "nothing is stuck" when a queue could not be read;
  - `links -since 90m` prints "1h30m";
  - stuck groups no longer invent a release group "DL" or flag correct releases as wrong;
  - names embedded in the apps' reasons no longer change trace's verdict;
  - trace dates are local.
- **Dry run and links:**
  - an unreadable required term no longer skips the ignored terms;
  - delay bypasses apply only to the preferred protocol;
  - unreadable terms are never "passed";
  - regex flags other than `i` and empty patterns are not checked;
  - a runtime of 0 with `-size` gives "cannot tell";
  - multi-episode files are read once;
  - a group's own allowed flag counts, as in the apps;
  - a second Sonarr or Radarr in Prowlarr gets its own link;
  - hosts with `_`, IPv6 and single-name hosts are recognised in errors;
  - disabled syncs, hand-added indexers, download-client errors and changed Prowlarr ports are judged correctly.
- **Sign-in and the server:**
  - parallel wrong passwords can no longer get past the throttle (each attempt counts before the check);
  - a sign-in checked against the old password during a password change no longer survives it;
  - every `X-Forwarded-For` line is read;
  - "Check now" finishes even when the browser leaves;
  - a check cut short (shutdown, or out of time) never reaches the journal, the forecast or alerts, and shutdown waits briefly for alerts in flight;
  - `/profiles` rejects control characters with 400 instead of echoing them;
  - a busy check answers 429;
  - certificate days read "expired" and round the same way everywhere;
  - the healthcheck uses `GLUARR_LISTEN`;
  - `gluarr passwd` turns echo back on after Ctrl-C;
  - the menu wraps instead of hiding pages at medium widths (not yet checked in a browser).
- **Requests:**
  - a request Seerr sent to another server (a 4K Radarr, say) is no longer looked up in the one Gluarr reads;
  - the search warning counts from approval;
  - Jellyfin problems get their own headline;
  - deleted and blocklisted media, and unknown stages, show up;
  - Seerr setting problems colour the Requests stop;
  - a season Sonarr does not have is "unknown", not "not monitored";
  - a request that cannot be followed this check (app down, lookup limit) keeps its last stage, so it neither resolves nor alerts again;
  - "Tomorrow" and "Yesterday" survive daylight-saving changes.
- **Metrics:** one series per link (the worst), each metric family in one block, and no `-1` for an unknown failed count. Forecast and storage keys are per volume and stay the same through an outage; existing disk samples start over once after this update (a day before the first forecast).

### Added: request journey and Jellyfin (`gluarr requests`, M4)
- Each of Seerr's newest requests followed to where it stopped: waiting for approval, declined, not sent, never added to the app, not monitored (or a requested season not monitored), searching (a warning after two days), downloading, stuck, partly in, in the library, available. Requests not in the apps yet are named through Seerr. Seerr's default root folder is checked against the app's real ones.
- Jellyfin's library scan (running, failed, never run), root folders outside every library, and its counts beside the apps' files.
- A Requests page, a Jellyfin panel on the Library page, a Requests stop at the start of the line and a Jellyfin stop at its end, "Needs you" items, journal entries and metrics (`gluarr_seerr_*`, `gluarr_request_stage`, `gluarr_media_server_*`).
- Read-only, and never the calls that return keys or people (see SECURITY.md). Checked in the lab against Seerr 3.5.1 and Jellyfin 12.4.0 with three requests (one waiting for approval, two being searched for); not yet against a real install.
- "Needs you" items say since when (from the journal).

### Added: history and alerts
- A journal of what changed and when: problems as they start and end (links, services, certificates, stuck groups, indexers, storage, root folders, download clients and folders), and changes to versions, download folders, root folders and Prowlarr's indexers. A change must hold for two checks in a row. A History page and `/api/v1/journal` show it.
- Alerts to ntfy, Gotify, Discord or any JSON webhook (`GLUARR_NOTIFY_*`): one message per check listing everything that changed together, problems from warn (or fail) up and their recoveries, versions and settings on request, a brief mode without names or paths, a link to the page that explains it, and at most 12 an hour. `gluarr notify-test` sends a test. Checked end to end against a real ntfy server in the lab: a paused SABnzbd raised one alert, and resuming it sent one "Resolved".

### Added: disk forecast
- One free-space reading per volume per hour, kept two weeks; a line fitted to the last seven days gives "full in about N days". Shown on the Library page, in "Needs you" under 14 days (fail under 3), and as `gluarr_storage_days_left`.

### Added: the dry run checks more (`gluarr release`)
- The blocklist for the matched series or movie, release profiles (required and ignored terms, `/regex/i` terms, tags; indexer-only profiles are noted, not applied), the size against the quality's limits for the runtime and episode count (`-size 4.2GB`; Sonarr 5's limits on profile items, otherwise the quality definitions), and the delay profile (how long the app waits, bypasses, and protocols switched off; `-protocol`). The Profiles page has size and protocol fields. Checked in the lab against Sonarr 4.0.20 and Radarr 6.4.4: a release profile rejected an x265 release and the size limits came from Sonarr 4's quality definitions.

### Changed
- Sizes under 10 GB show one decimal ("4.2 GB").

### Added: download clients and the hand-off to the library (`gluarr downloads`, part of M7)
- Reads SABnzbd, NZBGet and qBittorrent directly, read-only: queue, speed, free space where downloads finish, paused, failed jobs, torrents in error. Low space warns under 50 GiB and fails under 10 GiB.
- For every app and download client: where the client puts finished downloads for the app's category, the same folder after the app's remote path mappings, and whether the app can see it. When it cannot, Gluarr finds a fix and checks it through the app first: a mapping the other app already uses for that client, or the same folder under one of the app's own mounts. A category folder the client has not created yet is a note, although the apps report it as an error.
- Hardlinks: whether finished torrents and every root folder share a mount. If they do not, each torrent is copied and takes twice the space while it seeds. Hardlinks switched off on a shared mount is a note.
- A Downloads page; the line's "Download clients" stop shows the clients' own health, and folder problems colour the stretch into Import. The apps' folder warnings on the Links page take Gluarr's checked verdict. Metrics: `gluarr_download_client_*{client}`, `gluarr_download_folder_{status,visible}{service,client}`, `gluarr_download_hardlink_possible{service,client}`.
- Configured with `GLUARR_{SABNZBD,NZBGET,QBITTORRENT}_URL` plus a key file (SABnzbd) or a user and password file. Without them, the folder still comes from the app's own path check when the app reports a problem.
- Built and tested against a lab (Sonarr 4.0.20, Radarr 6.4.4, SABnzbd 5.1.3, NZBGet 26.3, qBittorrent 5.3.0). Not yet checked against a real install.

### Added: integration lab (development only)
- A throwaway stack in Docker with random lab-only keys, seeded with deliberate mistakes (a missing remote path mapping, a library on its own volume, a folder not created yet), and Gluarr itself locked down as in production.

### Changed: container image
- Built and scanned for the first time (OrbStack, 2026-11-11): 21 MB. Moved to `distroless/static-debian13`, because the Debian 12 base had 4 out-of-date packages; both base images are now pinned by digest. Trivy (image and repository), govulncheck and Semgrep report nothing; see SECURITY.md for the two reviewed Semgrep suppressions.
- `compose.yaml` shows `TZ` for the time zone used on the pages.

### Fixed
- A password set with `gluarr passwd` before the first browser setup was ignored until a restart, and the one-time setup code could still replace it. Setup now ends as soon as a password exists.
- The `/refresh` redirect picks its target from constants by comparison (no request value reaches it); `/downloads` added.
- App names in link summaries are capitalised ("Sonarr reports ...").

### Added: library health (`gluarr library`, part of milestone M7)
- Storage under every root folder, with a share mounted by both apps shown once. Low space must cross both a share and an absolute floor, so a large array at a few percent free is a note, not an alarm. Unreachable root folders fail.
- Folders on disk inside a root folder that are not in the library (count, and up to five names).
- Monitored items missing and below the cutoff, read as totals only (one record per request).
- What airs or releases in the next 1 to 30 days (default 7), with unmonitored items flagged.
- A Library page and metrics: `gluarr_storage_*`, `gluarr_root_folder_accessible`, `gluarr_unmapped_folders`, `gluarr_missing`, `gluarr_cutoff_unmet`, `gluarr_upcoming`. Checked live, read-only, against Sonarr 5.0.0.2941 and Radarr 6.4.4.10685.

### Changed: a calmer, clearer web UI
- The Overview draws the path a download takes (indexers, Prowlarr, Sonarr and Radarr, download clients, import, library) as one line, with each stop and each stretch coloured by its real status. On a phone it runs downwards. It lights up once on load, and not at all when reduced motion is requested.
- "Needs you" lists only what needs a person: failing links, stuck groups, certificates expiring within 21 days, failing indexers, library problems. Notes are folded away.
- One row of places that scrolls sideways on a phone instead of wrapping; "Check now" moved beside each page's title; quieter slate surfaces with colour kept for status; proper plurals; no decorative arrows or separators.

### Added: quality-profile dry run (`gluarr release`, `gluarr profiles`, milestone M6)
- `gluarr release <name>`: would Sonarr or Radarr grab this release, and why. The application parses the name with its own parse call (read-only; no search, no download), giving the quality, the custom formats and score, and the series, episodes or movie it matches. Gluarr then applies the rules: monitored, quality allowed, minimum score, language (Radarr), the exact release already queued, and the upgrade rules against the existing file. Checked live on 2026-11-10 against Sonarr 5.0.0.2941 and Radarr 6.4.4.10685.
- `-profile NAME` judges against another profile; `-app` asks one application; `-json`. Exit 0 means it would grab it, 3 that it would not or Gluarr cannot tell. What is not checked (size, blocklist, release and delay profiles, indexer settings) is always listed.
- `gluarr profiles`: settings that can never work (no allowed quality, an unreachable minimum or cutoff score, a cutoff that is not allowed) and custom formats that score 0 in every profile. It notes when same-quality upgrades for a better score can never happen.
- The web UI has a Profiles page with both. A profile name shared by Sonarr and Radarr ("Any") is listed once.

### Changed
- The history of the private repository was rewritten at UnixDaemon12's request (2026-11-10): a real show title and two film titles in a test were replaced by invented titles, and the maintainer's real name was replaced by the GitHub handle UnixDaemon12 in files, commit messages and commit authors. Author and commit dates are unchanged.

### Added: indexer scoreboard (`gluarr indexers`)
- Per indexer, from Prowlarr's own statistics (default 7 days, `-days` 1–90): grabs, share of all grabs, requests (search, RSS and auth), failure rate and average response. Flags indexers that are disabled, paused by Prowlarr after failures, failing (10% or more warns, 50% or more fails), slow (3 s or more), or polled without a single grab.
- The web UI has an Indexers page, with share bars drawn by the native `<meter>` element so the strict CSP holds. `/metrics` adds `gluarr_indexer_{grabs,requests,failure_ratio,response_seconds,status}{indexer}`.
- `gluarr stuck` and the Stuck page weigh indexer patterns against how busy the indexer is: "all 3 came from indexer X, which supplied 61% of all grabs in the last 7 days, so this alone proves little". This avoids blaming an indexer just for being the main source.

### Added: web UI and metrics (`gluarr serve`, milestone M3)
- Pages: Overview (a headline that weighs links and stuck downloads, services with versions and certificate days), Stuck, Links (layer details, evidence, hints), Trace and Account. No JavaScript; light and dark themes; usable at phone width.
- Background snapshot every `GLUARR_REFRESH` (default 5m), plus "Check now" (at most one every 15 s). Pages and metrics never call the apps directly.
- `/metrics` in Prometheus text format for Orbit's exporter collector, `/api/v1/snapshot` JSON, and `/healthz`. The machine endpoints need a bearer read token and are off without one.
- Sign-in: first-run setup with a one-time code from the log; PBKDF2-SHA256 at 600,000 iterations; in-memory sessions; CSRF and same-origin checks; throttling; HTTPS by default with a localhost exception and an explicit `GLUARR_ALLOW_HTTP`; trusted-proxy support; lockdown.
- `gluarr passwd`, which takes the password from the terminal with echo off or from standard input, and `gluarr healthcheck` for containers.
- `Dockerfile` (distroless, non-root) and an example `compose.yaml` with a read-only root, dropped capabilities, and memory, CPU and process limits.
- An inventory of 19 input boundaries with their limits and tests (development documentation).

### Changed
- `gluarr stuck` groups have short titles ("Blocked as a sample"), and pattern values keep the casing first seen ("NZBGet").

### Fixed
- The first live browser test found every sign-in rejected. `Referrer-Policy: no-referrer` makes browsers send `Origin: null` on same-site form POSTs, which the same-origin check rejects. Now `same-origin`, with a regression test.

### Added: stuck overview (`gluarr stuck`, milestone M2c)
- Every download needing attention across Sonarr and Radarr, grouped by cause, worst and largest group first, with a hint per cause.
- Pattern flags: a shared indexer, download client (compared case-insensitively across apps) or release group within a group, and how close together the items were added. A sample-specific note gives the likely shared cause, labelled as not certain.
- Possible-wrong-release check: the release name is missing at least half of the item's significant title words. It handles punctuation, "&", apostrophes, numeric titles and years inside titles.
- The queue client now asks the apps to embed the series/episode (Sonarr) or movie (Radarr). Entries carry the item title, year, episode (S01E07), added time and protocol, and Radarr entries carry an upgrade flag from the movie's file.
- Exit codes: 0 when nothing is stuck, 3 when something is or a queue could not be read.

### Added: link doctor (`gluarr links`, milestone M2)
- Layer-by-layer probe of each configured service from Gluarr's machine: DNS, TCP to every resolved address (a dead IPv6 address next to a working IPv4 one is a warning), TLS with verification and days left, an HTTP request with no key, then the API key. Later layers are marked skipped, never passed, after a failure.
- The links between the apps, judged from each app's own health, error log, indexers and (for Prowlarr) apps. Covers Sonarr/Radarr → Prowlarr, Prowlarr → Sonarr/Radarr, the *arrs → download clients, and any app → outside sites (indexer sites, the Servarr update service).
- Evidence is classified by layer (DNS, refused, timeout, unreachable, TLS, HTTP 401/403/404/409/429/5xx, CDN origin down, truncated response, duplicate indexer name), with a read-only hint for each.
- Positive evidence: a grab through a Prowlarr indexer after the newest error marks the link as working. Prowlarr's enabled indexers all present in an app with matching IDs marks an older failed sync as caught up.
- Cross-checks: a Prowlarr → app timeout that coincides with the app failing to reach Prowlarr is attributed to that direction (labelled as inferred). A 409 from an app is matched with its own "UNIQUE constraint failed: Indexers.Name". Stale "(Prowlarr)" entries are named, including the one holding a name Prowlarr needs, and indexers pointing at an old Prowlarr address are flagged.
- `-json`, `-v`, `-since`, and exit codes 0 (ok/info), 3 (warning/unknown), 4 (failure).
- Prowlarr support in the client (v1 API): status, health, indexers, apps, indexer status, logs. For Sonarr/Radarr: status, indexers, logs and recent grabs.
- `internal/redact`, which strips secrets from remote text.

### Changed
- The `tracer` prototype is now the `gluarr` binary, with subcommands. `tracer trace <title>` became `gluarr trace [-json] <title>`.
- Environment variables renamed from `TRACER_*` to `GLUARR_*`.
- The Go module path is now `github.com/UnixDaemon12/gluarr`, matching the private GitHub repo.
- `gluarr trace -json`: queue entries now carry `statusMessages` (`file` and `messages`) and `hasFile`, in place of a flat `messages` list.

### Fixed (found in the first live run, 2026-11-10)
- A title that already contains its year was shown with the year twice, as in "Show (2026) (2026)".
- NZBGet's status summary was labelled "error:" even when every step had succeeded. It is now "download client says:".
- The release name was repeated as a "message:" line. Status messages whose title is the release name no longer repeat it, and reasons are labelled "reason:".
- File and release names were part of the text used to classify an import block, so a title containing "sample" or "permission" could change the verdict. Only reasons and the client's status text are classified now.
- Library listings were limited to 16 MiB in total, which would fail at roughly 1,150 series or 2,700 movies. They are now streamed one item at a time, with a 256 MiB bound.

### Added
- A rule for Radarr and Sonarr's "matched by ID. Manual Import required" block.
- Blocked or failed upgrades are named as upgrades: from Sonarr's per-episode `episodeHasFile`, or when a movie already has its file. A complete library also shows its "all files in the library" line next to a blocked upgrade.
- A record, kept with the test fixtures, of which fields were checked against live Sonarr 5.0.0.2941 and Radarr 6.4.4.10685.
- `gluarr help`. An unknown command exits with code 2, and control characters are stripped before the command name is echoed back.
- A plan with UnixDaemon12's decisions, the architecture, milestones and open items (development documentation).
