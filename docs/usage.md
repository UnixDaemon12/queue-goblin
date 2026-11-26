# Using Queue Goblin

The command-line views and the web UI in detail. To install, start with the [README](../README.md).

## queue-goblin trace (why is this not here?)

One binary with subcommands. Every view reads your apps and changes nothing. Configure it with environment variables, or add your apps in the web UI under Settings:

```bash
export QUEUE_GOBLIN_SONARR_URL=http://sonarr.lan:8989
export QUEUE_GOBLIN_SONARR_API_KEY_FILE=/run/secrets/sonarr_key   # or QUEUE_GOBLIN_SONARR_API_KEY
export QUEUE_GOBLIN_RADARR_URL=http://radarr.lan:7878
export QUEUE_GOBLIN_RADARR_API_KEY_FILE=/run/secrets/radarr_key

go run ./cmd/queue-goblin trace "example show"
go run ./cmd/queue-goblin trace -json "sample movie"
```

`queue-goblin trace` rules so far: not monitored, downloading (with progress),
paused, stalled, client unreachable, failed, import blocked (permissions,
disk space, no files / path mapping, sample, not an upgrade, unmatched),
grabbed but never imported, no release ever grabbed (with
indexer/download-client health as evidence), nothing expected yet (no
monitored episode has aired), relevant service health. Exit codes: 0 when
the search ran, 3 when nothing was found and a service could not be
searched.

Also: manual import required (release matched only by grab history), and
naming a blocked or failed upgrade as an upgrade.

## queue-goblin links (link doctor)

```bash
export QUEUE_GOBLIN_PROWLARR_URL=https://prowlarr.lan
export QUEUE_GOBLIN_PROWLARR_API_KEY_FILE=/run/secrets/prowlarr_key

go run ./cmd/queue-goblin links            # problems only
go run ./cmd/queue-goblin links -v         # every layer of every check
go run ./cmd/queue-goblin links -json -since 72h
```

Checks every connection, in both directions, and names the lowest layer that
fails:

- **Queue Goblin → each app**, from the machine Queue Goblin runs on: DNS, TCP to every
  address, TLS (verification and days left), an HTTP request without a key,
  then the API key. The key is sent only once every lower layer passed.
- **Sonarr/Radarr → Prowlarr, Prowlarr → Sonarr/Radarr, the *arrs → download
  clients, Prowlarr → each failing indexer's site, and anything → outside
  sites**, judged from each app's own records: its health checks, recent
  error log, indexers, Prowlarr's apps, and Prowlarr's history of RSS and
  search queries (which indexer, whether it answered, when). A test from
  Queue Goblin's machine says nothing about Sonarr's own path, so Queue Goblin never
  pretends it does.
- **One failing indexer is one item:** when Prowlarr's records show one
  indexer failing now, or an app's request failed at its site with no answer
  since, the apps' reports about it go on Prowlarr → that indexer's site,
  keyed by Prowlarr's indexer ID, and Sonarr/Radarr → Prowlarr stay ok.
  Network, key, 403 and 404 errors, and every indexer from Prowlarr failing
  together (unless one is seen failing on its own), stay on Sonarr/Radarr →
  Prowlarr, as does Prowlarr's own connection (with a VPN, DNS or proxy
  hint). The rules and their known limits are in `CHANGELOG.md`.
- **Positive evidence:** a grab through Prowlarr after the newest error
  proves that direction works again, and matching indexer lists show that a
  failed sync has caught up.
- **Cross-checks:** a Prowlarr → app timeout that coincides with the app
  failing to reach Prowlarr is attributed to the reverse direction. A
  "(Prowlarr)" entry that still holds a name Prowlarr needs is named exactly.
  So are indexers pointing at an old Prowlarr address, including a changed
  port or http/https.
- **More than one app of a kind:** a second app in Prowlarr (such as a 4K
  Sonarr Queue Goblin does not watch) gets its own link, named after the app, and
  its errors and indexers are never mixed with the watched one's.
- **Exit codes** for scripts and monitors: 0 ok/info, 3 warning or unknown,
  4 failure.

## queue-goblin stuck

```bash
go run ./cmd/queue-goblin stuck          # exit 0 when nothing is stuck, 3 otherwise
go run ./cmd/queue-goblin stuck -json
```

Every download that needs attention across Sonarr and Radarr, in one list
grouped by cause, using the same rules as `trace`. On top of that:

- **Patterns:** when several items in a group share an indexer, download
  client or release group (and when they were added), it says so once. Its
  example: three different releases arriving as samples from one indexer
  usually have one cause, not three.
- **Possible wrong release:** the release name is missing at least half of
  the item's significant title words, for example a different film grabbed
  as an upgrade. Alternate and foreign titles can trigger it, so it is
  worded as "possible".
- Upgrades are labelled as upgrades, from the queue's own embedded episode
  or movie, without loading the whole library.

## queue-goblin indexers (scoreboard)

```bash
go run ./cmd/queue-goblin indexers            # last 7 days
go run ./cmd/queue-goblin indexers -days 30 -json
```

Shows which indexers actually deliver, using Prowlarr's own statistics:
grabs and share of grabs, requests, failure rate and average response.
Indexers that are disabled, paused after failures, failing, slow, or polled
without a single grab are flagged. `queue-goblin stuck` uses the shares to say
when a shared indexer "proves little" because it supplies most grabs anyway.

## queue-goblin release and queue-goblin profiles (quality-profile dry run)

```bash
go run ./cmd/queue-goblin release "Show.Name.S01E01.2160p.WEB-DL.DV.H.265-GROUP"
go run ./cmd/queue-goblin release -app radarr -profile "Ultra HD" "Movie.2020.1080p.BluRay.x264-GROUP"
go run ./cmd/queue-goblin release -size 4.2GB -protocol torrent "Show.Name.S01E01.1080p.WEB-DL-GROUP"
go run ./cmd/queue-goblin profiles        # settings that can never work
```

`queue-goblin release` answers "would Sonarr or Radarr grab this release, and
why?". The application parses the name itself (quality, custom formats and
score, and the series, episode or movie it matches), and Queue Goblin applies the
decision rules: monitored, quality allowed, minimum custom format score,
language (Radarr), already queued, on the blocklist (by name only, so a hit
gives "cannot tell": the apps block only the exact upload), release profiles
(required and ignored terms, including `/regex/i` terms, for the item's
tags), and the upgrade rules against your existing file (upgrades allowed,
cutoff met, better quality, proper or repack (a repack only from your file's
release group), a better score by at least the minimum step). With `-size`
(like `4.2GB` or `4.2GiB`) the size is checked against the quality's limits
for the runtime and episode count; with
`-protocol` the delay profile says exactly how long the app waits (the
top-quality and score bypasses apply only to the profile's preferred
protocol), or that the protocol is switched off. `-profile` judges against another profile
("what if this were my 4K profile?"). Exit code 0 means it would grab it, 3
means it would not or Queue Goblin cannot tell. Not checked, and always said so:
indexer settings and flags, because a name does not say which indexer it came
from; custom formats that test size or indexer flags; the global maximum
size; free disk space; propers found by RSS for a file older than 7 days; the
size of specials (Sonarr); and, for Radarr, the movie's minimum availability.
Terms with a flag other than `i`, an empty `//`, or syntax Go and .NET read
differently (`\Q`, `\x{…}`, `\p`, `[[:alpha:]]`, and `\b`, `\w`, `\d`, `\s` on
a name with non-ASCII letters) are not checked either, nor terms past 1,000
per profile or 2,000 in all. With `-size`, an item with no runtime gives
"cannot tell", and so does a single Sonarr episode up to twice the maximum
(Sonarr doubles it for some first and last episodes of a season).

`queue-goblin profiles` finds settings that can never work: no allowed quality, a
minimum score higher than every positive score added together, a score
cutoff that can never be reached, a cutoff that is not an allowed quality,
and custom formats that score 0 everywhere. It also notes when upgrades for
a better score can never happen.

## queue-goblin library

```bash
go run ./cmd/queue-goblin library            # next 7 days
go run ./cmd/queue-goblin library -days 14 -json
```

The library behind Sonarr and Radarr:
- **Storage:** free space on every volume that holds a root folder. A share mounted by both apps is shown once. Low space must cross both a share (5% warns, 2% fails) and an absolute floor (200 GiB warns, 50 GiB fails), so a big array at 3% with terabytes left is a note, not an alarm.
- **Folders the apps do not know:** folders on disk inside a root folder that are not in the library.
- **Wanted:** monitored items missing, and below their profile's cutoff. Only the totals are read, never the lists.
- **Coming up:** episodes airing and movie release dates in the window, with unmonitored ones flagged.

Exit codes: 0 fine, 3 warning or a read error, 4 failure.

In `queue-goblin serve`, the Library page's Coming up looks
`QUEUE_GOBLIN_UPCOMING_DAYS` ahead (14 days unless set). A monitored item
without a file can get a tag:
- **Won't be grabbed:** no working indexer watches for it.
- **Won't be downloaded:** no working download client would take it, by
  the app's own client rule.
- **Won't be imported:** its folder hand-off, root folder or volume fails.
- **Cannot tell:** a read the rules need failed: health, indexers,
  download clients, or Radarr's availability delay.

How the tags count:
- A warning tag counts once its problem held for `QUEUE_GOBLIN_JOURNAL_CONFIRM`
  looks in a row, and the journal confirmed it where it tracks it.
- A risk read from settings counts once they stayed the same that long.
- A failed read shows Cannot tell at once for an item no confirmed
  problem tags. A failed read of Radarr's availability delay keeps the
  last delay, so it shows Cannot tell only while none was ever read. In
  that time, a Radarr film whose date needs the delay shows Cannot tell
  even if a confirmed problem tags it.
- An app that is down, or a calendar Queue Goblin cannot read, is one Cannot
  tell line in the "At risk" list.
- The "At risk" list names the causes, with links.
- While an item in the next 7 days is at risk, the Overview shows one
  warning row, linked to Coming up. No badge counts it, and neither does
  `queue_goblin_overall_status`.
- Coming up is never a journal entry or an alert. The weekly digest
  counts the items at risk in the next 7 days.

## queue-goblin downloads

```bash
export QUEUE_GOBLIN_SABNZBD_URL=https://sabnzbd.example.lan QUEUE_GOBLIN_SABNZBD_API_KEY_FILE=~/.config/queue-goblin/sabnzbd.key
export QUEUE_GOBLIN_NZBGET_URL=https://nzbget.example.lan QUEUE_GOBLIN_NZBGET_USER=viewer QUEUE_GOBLIN_NZBGET_PASSWORD_FILE=~/.config/queue-goblin/nzbget.pass
export QUEUE_GOBLIN_TRANSMISSION_URL=http://transmission.example.lan:9091 QUEUE_GOBLIN_TRANSMISSION_USER=viewer QUEUE_GOBLIN_TRANSMISSION_PASSWORD_FILE=~/.config/queue-goblin/transmission.pass
export QUEUE_GOBLIN_DELUGE_URL=http://deluge.example.lan:8112 QUEUE_GOBLIN_DELUGE_PASSWORD_FILE=~/.config/queue-goblin/deluge.pass
go run ./cmd/queue-goblin downloads          # -json for scripts
```

Transmission's URL may carry its RPC base (default `/transmission`).
Deluge is read through its web UI, which must be connected to its daemon.
For Transmission, a category with no torrents yet is the folder the apps
make, `<download folder>/<category>`; after that Queue Goblin follows the
labelled torrents. For Deluge, a label's folder comes from its torrents, or
else Deluge's move-completed or download folder. A folder set in the app's
client settings (Transmission's Directory, Deluge's Completed or Download
Directory) is used as the app sends it. rTorrent/ruTorrent is not
supported: ruTorrent's only list call returns torrent names, and none of
its read calls gives rTorrent's default folder.

The hand-off from the download clients to Sonarr and Radarr:
- **Clients:** each download client Queue Goblin can read itself (SABnzbd,
  NZBGet, qBittorrent, Transmission, Deluge): queue, speed, free space where downloads finish
  (not for qBittorrent, which reports it only in calls Queue Goblin does not make),
  paused, failed jobs, torrents in error. Low space warns under 50 GiB and
  fails under 10 GiB. A client that Sonarr and Radarr both have switched
  off (or do not list) is shown as a standby, since nothing is sent to it.
  Paused, it is a note; unreachable, it is a warning rather than a failure.
- **Folders:** for every app and download client, where the client puts
  finished downloads for the app's category, how the app sees that folder
  after its remote path mappings, and whether the app can actually see it.
  When it cannot, Queue Goblin looks for the fix and checks it through the app
  before suggesting it: a mapping the other app already uses for the same
  client, or the same folder under one of the app's own mounts. A folder the
  client has not created yet (no download in that category so far) is a
  note, not a failure.
- **Hardlinks:** for torrent clients, whether the downloads and every root
  folder share one reported mount. Copies can take extra space while a torrent
  seeds. Mount reports alone do not prove that an actual hardlink can be created.

For Docker mount evidence, configure the Docker reader and explicitly map each app
and its torrent client with `QUEUE_GOBLIN_DOCKER_CONTAINERS`, for example
`sonarr=shows,radarr=movies,qbittorrent=torrents`. Use unique container names or IDs
on that engine. The app's client address must match Queue Goblin's direct client
scheme, host, port and base path. Downloads compares the finished-file locations
with every library root. “Docker source matches” means Docker reported a shared
mount source; “Docker sources split” means it reported separate source paths.
Neither measures filesystem identity or actual hardlinks. Missing, ambiguous or
contradictory evidence stays unknown. Mixed or incomplete category samples supply no
Docker proof. An explicit finished directory in the app can supply the location.
Deluge Web can control a separate storage daemon, so its mount evidence stays unknown.
Raw Docker host paths are not published.

Without a client's own settings, Queue Goblin still reads the folder from the
app's own path check when the app reports a problem. Use NZBGet's
restricted user: it can read but not change settings, and NZBGet masks
passwords for it. qBittorrent checks the `Host` header, so use the address
qBittorrent knows itself by.

Exit codes: 0 fine, 3 warning or a read error, 4 failure.

## queue-goblin setup (how the apps are configured)

```bash
go run ./cmd/queue-goblin setup          # problems only; -all lists every check; -json for scripts
```

Checks the settings that break the hand-off between the apps when they are
wrong, each with where it is in the app, what it is, what is recommended and
why: Completed Download Handling (off means nothing is ever imported on its
own), Redownload Failed, the free-space check on import, indexers with RSS
and Automatic Search (at least one of each), indexers that are never used,
and, in Prowlarr, each app's sync categories (TV for Sonarr, movies for
Radarr) and sync level. The web UI shows them on the Config page, failures
count in the menu, and warnings and failures go to "Needs you", the journal
and alerts.

It also compares Sonarr and Radarr with the TRaSH Guides
(https://trash-guides.info), each such check marked with its source:
Rename, Analyse video files, Propers and Repacks (only when you use TRaSH's
Repack/Proper custom format), Use Hardlinks (a note when the app has no
torrent client), the naming formats against every TRaSH variant (default,
Plex, Emby, Jellyfin, original, p2p), the quality size minimums (Sonarr 5:
on the profiles), custom formats named like TRaSH's whose conditions differ
from TRaSH's current version, the scores of profiles named like TRaSH's,
formats TRaSH says never to score together, and usenet clients that keep
imported downloads. The TRaSH data is a snapshot of one commit, built into
Queue Goblin by a maintainer tool (MIT licence, see `internal/trash/LICENSE-TRASH`);
nothing is downloaded while Queue Goblin runs, and the Config page names the
commit and its date.

Exit codes: 0 fine, 3 warning or a read error, 4 failure.

## queue-goblin apps (the supporting apps)

```bash
export QUEUE_GOBLIN_BAZARR_URL=https://bazarr.example.lan QUEUE_GOBLIN_BAZARR_API_KEY_FILE=~/.config/queue-goblin/bazarr.key
export QUEUE_GOBLIN_FLARESOLVERR_URL=http://flaresolverr.example.lan:8191   # no key
export QUEUE_GOBLIN_GLUETUN_URL=http://gluetun.example.lan:8000 QUEUE_GOBLIN_GLUETUN_API_KEY_FILE=~/.config/queue-goblin/gluetun.key
export QUEUE_GOBLIN_GLUETUN_CLIENT=qbittorrent   # the torrent client that runs behind Gluetun
go run ./cmd/queue-goblin apps               # -json for scripts
```

For each supporting app: is it up, and is it still connected to the apps
it works with. The web UI's Apps page lists every app in sections, each
with its version and uptime, problem cards first; problems go to "Needs
you", the journal, alerts and `queue_goblin_app_up{app}` /
`queue_goblin_app_status{app}`.

| App | Settings | What Queue Goblin checks |
|---|---|---|
| Bazarr | `QUEUE_GOBLIN_BAZARR_URL`, `_API_KEY_FILE` | its live connection to Sonarr and Radarr, its health issues, wanted subtitles, providers held back after errors |
| Lidarr | `QUEUE_GOBLIN_LIDARR_URL`, `_API_KEY_FILE` | health, queue errors, missing albums, unreachable root folders |
| Jackett | `QUEUE_GOBLIN_JACKETT_URL`, `_API_KEY_FILE` | how many indexers it has set up, and every Sonarr or Radarr indexer at Jackett's address that points at a Jackett indexer it no longer has (each search there fails); one at another address is only a note |
| FlareSolverr | `QUEUE_GOBLIN_FLARESOLVERR_URL` | up and ready; with Prowlarr set up, the setup check also says whether Prowlarr's FlareSolverr proxy is used at all (it is used only by indexers that share its tag) |
| Gluetun | `QUEUE_GOBLIN_GLUETUN_URL`, `_API_KEY_FILE`, `QUEUE_GOBLIN_GLUETUN_CLIENT` | the VPN is running, the forwarded port, and whether the torrent client behind it listens on that port (Transmission and Deluge; qBittorrent reports its port only in settings that hold passwords, so Queue Goblin cannot check it) |
| Autobrr | `QUEUE_GOBLIN_AUTOBRR_URL`, `_API_KEY_FILE` | each enabled IRC network connected and healthy |
| Tautulli | `QUEUE_GOBLIN_TAUTULLI_URL`, `_API_KEY_FILE` | connected to Plex, or no Plex server set up at all |
| Unpackerr | `QUEUE_GOBLIN_UNPACKERR_URL`, `_API_KEY_FILE` (a key whose role only reads metrics) | failed extractions, and whether it can read each app's queue (from its metrics, which must be turned on) |
| Tdarr | `QUEUE_GOBLIN_TDARR_URL`, `_API_KEY_FILE` (Tdarr 3 needs one: Tools > API Keys) | nodes connected and working, files waiting, failed health checks (files that may be damaged) and failed transcodes |
| Maintainerr | `QUEUE_GOBLIN_MAINTAINERR_URL`; optional `_API_KEY_FILE` (sent as `X-Api-Key`; Maintainerr checks none yet); only when a login in front of it asks: `QUEUE_GOBLIN_MAINTAINERR_USER`, `_PASSWORD_FILE` (https only) | up, version, update available |
| Cleanuparr | `QUEUE_GOBLIN_CLEANUPARR_URL` | up |

Maintainerr has no login of its own and, through 3.32.0, checks no API
key, so put a login in front of it. Its key is optional: set
`QUEUE_GOBLIN_MAINTAINERR_API_KEY_FILE` or Settings → Maintainerr → API key, and
Queue Goblin sends it as `X-Api-Key` only to that address, so it keeps working
once Maintainerr checks it; like the other apps' keys it may go over
`http://`. If its address then asks for a password, set
`QUEUE_GOBLIN_MAINTAINERR_USER` and `QUEUE_GOBLIN_MAINTAINERR_PASSWORD_FILE`, or use
Settings → Maintainerr. Queue Goblin sends them as HTTP Basic auth only to that
address and only over https; with an `http://` address it refuses to start,
test or save. The certificate must be trusted: on Linux, put a private CA in
a folder of its own, say `/certs`, and set `SSL_CERT_DIR=/etc/ssl/certs:/certs`
(`SSL_CERT_FILE` replaces the system bundle). On macOS and Windows either
variable replaces the system's trust.

Gluetun's key should belong to a role that allows only
`"GET /v1/vpn/status"` and `"GET /v1/portforward"` in its control server's
`config.toml`; Queue Goblin never reads the VPN settings (they hold the VPN
account) or the public address. Queue Goblin cannot see which torrent client runs
behind Gluetun, so `QUEUE_GOBLIN_GLUETUN_CLIENT` names it: then a client on
another port is a warning; without it, only a note. A Tdarr API key can do
anything Tdarr can (including reading its users), and Jackett takes its key
only in the URL's query; Queue Goblin makes a fixed, short list of read calls to
each and never prints the URL.

Not supported on purpose: Huntarr, whose project was withdrawn in
February 2026 after its settings were found to hand out the *arr apps' API
keys without a password. Readarr is retired upstream. Recyclarr, Configarr,
Kometa and Decluttarr are scheduled jobs with no API to read (the Config
page's TRaSH checks show whether Recyclarr's sync holds). Ombi, Wizarr and
Tracearr are built around users and requests. Byparr has no status call.

Exit codes: 0 fine, 3 warning, 4 failure.

## queue-goblin hosts (where each app runs)

```bash
export QUEUE_GOBLIN_PROXMOX_URL=https://pve.example.lan:8006 QUEUE_GOBLIN_PROXMOX_TOKEN_ID='queue-goblin@pve!queue-goblin'
export QUEUE_GOBLIN_PROXMOX_TOKEN_FILE=~/.config/queue-goblin/proxmox.token QUEUE_GOBLIN_PROXMOX_FINGERPRINT=AB:CD:...
export QUEUE_GOBLIN_DOCKER_URL=http://socket-proxy.example.lan:2375
go run ./cmd/queue-goblin hosts              # -json for scripts
```

For every app Queue Goblin watches: the Proxmox VM or LXC, or the Docker
container, it runs in, and whether that is running. A stopped VM, or a
container that has exited, keeps restarting or is unhealthy, goes to "Needs
you", the journal and alerts, and shows on the app's failing link, so "Sonarr
does not answer" comes with "its VM is stopped". The Apps page shows what
is not running and folds the full list;
`queue_goblin_host_running{service,source}` and
`queue_goblin_host_status{service,source}` carry it to Orbit.

Queue Goblin matches a guest by its name or tags, and a container by its compose
service, image or name. When it guesses wrong or cannot choose, map them:
`QUEUE_GOBLIN_PROXMOX_GUESTS=sonarr=101,radarr=102` and
`QUEUE_GOBLIN_DOCKER_CONTAINERS=sonarr=media-sonarr-1` (`none` says an app is not
there). Proxmox needs a token with the PVEAuditor role and is reached over
HTTPS only, trusted by a certificate fingerprint (`QUEUE_GOBLIN_PROXMOX_FINGERPRINT`)
or a CA file (`QUEUE_GOBLIN_PROXMOX_CA_FILE`). Docker is read through a socket proxy
that allows only `GET /containers/json` and `/version` (see docs/install.md;
never the socket itself, which is root on the host). At start Queue Goblin checks
that the proxy refuses inspect, logs, archive and export, and warns if it does
not; Settings → Docker → Test shows the result, and History records each
change. `QUEUE_GOBLIN_DOCKER_PROJECT` limits it to one compose project. Exit codes:
0 fine, 3 warning, 4 failure.

## queue-goblin requests (Seerr, and Plex, Jellyfin or Emby)

```bash
export QUEUE_GOBLIN_SEERR_URL=https://seerr.example.lan QUEUE_GOBLIN_SEERR_API_KEY_FILE=~/.config/queue-goblin/seerr.key
export QUEUE_GOBLIN_PLEX_URL=https://plex.example.lan QUEUE_GOBLIN_PLEX_TOKEN_FILE=~/.config/queue-goblin/plex.key
# or, for Jellyfin or Emby instead of Plex:
# export QUEUE_GOBLIN_JELLYFIN_URL=https://jellyfin.example.lan QUEUE_GOBLIN_JELLYFIN_API_KEY_FILE=~/.config/queue-goblin/jellyfin.key
# export QUEUE_GOBLIN_EMBY_URL=https://emby.example.lan QUEUE_GOBLIN_EMBY_API_KEY_FILE=~/.config/queue-goblin/emby.key
go run ./cmd/queue-goblin requests           # -json for scripts
```

Each of Seerr's newest 50 requests, followed to where it has stopped:
waiting for approval, declined, not sent (Seerr could not hand it over),
not in the app (approved but never added), not monitored (or a requested
season not monitored), searching (a warning two days after approval without
a release), downloading, stuck (with the stuck group), partly in the
library, in the library, available, removed (Seerr marks it deleted),
blocklisted, and unknown (sent to another Seerr server, such as a 4K one, or
its app is not reachable). Queue Goblin reads one Radarr and one Sonarr, taken to
be Seerr's default non-4K server, or its only non-4K one. A request followed
before keeps its last stage, with a note, while it cannot be followed. A
request not in Sonarr or Radarr yet is named through Seerr's own lookup,
once. Queue Goblin also checks that Seerr adds new requests to a root folder the
app really has.

Sonarr and Radarr must tell the media server about new files (Settings >
Connect, a Plex Media Server or Emby/Jellyfin connection with Update
Library, On Import and On Upgrade); otherwise new files appear only at the
server's next scheduled scan. Queue Goblin checks each app's connection and says
what is missing (rename and delete are recommended too). A webhook to a
scan trigger (Autoscan or Autopulse, at `/triggers/...`) counts too; Queue Goblin
sees the webhook, not whether the trigger passes it on.

A film Radarr will not search for yet (not out, by its minimum
availability) and a season with no aired episode show as "not out yet",
with the date when the app knows it, not as a search problem.

The media server (Plex, Jellyfin or Emby, one at a time): its library scan
(running; for Jellyfin and Emby also failed with its error, or never run), whether
every root folder is inside a library (a library folder with the same name
at another mount path counts, since the server often mounts the share
elsewhere), and its movie and episode counts beside the files Radarr and
Sonarr have. The web UI adds a Requests page, a media server panel on the
Library page, and a Requests stop at the start of the line and a media
server stop at its end.

Seerr, Plex, Jellyfin and Emby only hand out administrator keys or tokens
(a Plex token can do anything its account can). Queue Goblin makes only read
calls, never the ones that return keys, people or devices (Seerr's
settings, Jellyfin's and Emby's key lists, users and sessions, Emby's full
system information with its outside address; Plex's sessions, accounts,
preferences and plex.tv), and it does not decode requesters' e-mail
addresses.

## History and alerts

Every check is compared with the one before. When something starts or stops
being a problem (a link, a client, a folder, a disk, a stuck group, an
indexer), or a version, a download folder, the root folders or Prowlarr's
indexers change, Queue Goblin writes it to its journal: the History page, and
`/api/v1/journal` (signed in, or the read token with a widened scope). A change must be seen in two checks in a row
(`QUEUE_GOBLIN_JOURNAL_CONFIRM`), so a single blip is ignored. While an app is
down, the problems it reports about itself are held, not marked resolved,
so its outage is one alert, not a resolution followed by everything again.
This answers "what changed before it broke": for example a version update
an hour before a link failed.

Alerts send the same changes to your phone or chat: one message per check,
listing everything that changed together, with a link to the page that
explains it. Problems found on Queue Goblin's first look are not sent. At most 12
messages go out an hour (`QUEUE_GOBLIN_NOTIFY_MAX_PER_HOUR`). Past that, warnings
and changes wait in History and the next alert counts them; a new failure
still arrives, as a short summary. Security events get at most one summary an
hour of their own.

```bash
export QUEUE_GOBLIN_NOTIFY_URL=https://ntfy.example.lan/queue-goblin     # ntfy topic URL (default kind)
export QUEUE_GOBLIN_NOTIFY_TOKEN_FILE=/run/secrets/ntfy_token      # optional for ntfy
export QUEUE_GOBLIN_PUBLIC_URL=https://queue-goblin.example.lan          # adds a link to each alert
go run ./cmd/queue-goblin notify-test                              # sends one test alert
```

| Variable | Default | Meaning |
|---|---|---|
| `QUEUE_GOBLIN_NOTIFY_URL` | unset (off) | ntfy topic URL, Gotify server, Discord webhook, or any JSON webhook |
| `QUEUE_GOBLIN_NOTIFY_KIND` | `ntfy` | `ntfy`, `gotify`, `discord` or `webhook` |
| `QUEUE_GOBLIN_NOTIFY_TOKEN_FILE` | unset | ntfy access token, or the Gotify application token (required for Gotify) |
| `QUEUE_GOBLIN_NOTIFY_MIN` | `warn` | lowest problem sent: `warn`, `fail`, or `unknown` |
| `QUEUE_GOBLIN_NOTIFY_CHANGES` | off | `1` also sends version and setting changes |
| `QUEUE_GOBLIN_NOTIFY_BRIEF` | by destination | unset: brief (counts only, no names, paths or links) when the destination is outside the LAN, full on it; `1` always brief; `0` always full (a warning in the log at start and on every settings save, and on the Overview, when the destination is outside the LAN). The log says which applies and why |
| `QUEUE_GOBLIN_NOTIFY_MAX_PER_HOUR` | `12` | 1 to 120; warnings and changes past it go to History only; failures still arrive as a summary |
| `QUEUE_GOBLIN_JOURNAL_CONFIRM` | `2` | checks in a row before a change counts (1 to 10) |
| `QUEUE_GOBLIN_DIGEST` | unset (off) | the weekly digest: `off`, or a day and a 24-hour time, `sun 18:00` or `sun-18:00`, in local time (`TZ`); environment only; anything else stops the start |

Full alerts carry names and paths from your stack. A public ntfy topic can be
read by anyone who guesses its name: use your own ntfy server or a token.
Destinations outside your LAN get brief alerts by default.

## Weekly digest

Once a week, one message to your alert destination: what arrived, what
failed, and what waits on you.

```bash
export QUEUE_GOBLIN_DIGEST=sun-18:00     # or "sun 18:00"; local time from TZ
go run ./cmd/queue-goblin digest         # prints this week's digest; sends nothing, writes nothing
```

- **Sections:** Arrived, Failed (with what is fixed since), Waiting on
  you, and Also (apps with an update waiting).
- **Full or brief,** as every alert (`QUEUE_GOBLIN_NOTIFY_BRIEF`).
  - Full: at most 8 items a section and 3,500 bytes.
  - Brief: counts only.
- **Never in it:** a path, key or download id, or a URL but the link to
  Queue Goblin.
  - An app's reason or a problem's text that looks like a path, host or
    address is left out; the count stays. Queue Goblin first drops invisible
    formatting characters and narrow spaces, and reads fullwidth ASCII and
    some lookalike dots, colons, slashes and at signs as ASCII. The text
    is then left out when it holds:
    - `/`, `\`, `@`, `=`, `&`, `[`, `]`, `<`, `>` or a backtick;
    - a dot between two letters or digits, or a colon before a digit or
      another colon (at the very start too), or between two ASCII hex
      digits (combining marks, and the characters of the next rule that
      are not letters or digits, are skipped here);
    - between two letters or digits, any character other than ASCII, a
      Latin, Greek or Cyrillic letter (not a modifier letter or a letter
      such as the sinological dot), a space, a curly quote or a dash;
      alone, or in a run of such characters that are not letters or
      digits.
  - So a combining mark between letters (a decomposed accent too), and a
    word of three or more letters in Chinese, Japanese or another script,
    leave the text out as well.
  - A bare host name (`qbit-vm`) cannot be told from a word, so it passes.
    So does a letter that looks like another one between letters (a
    dotless ı, the Cyrillic palochka ӏ).
  - Titles are shown as the apps give them, cleaned like any alert text.
- **When:** the first check at or after that time; `QUEUE_GOBLIN_REFRESH` sets
  how late.
- **Skipped** when Queue Goblin started over a day late, or it would go out
  over a day, a refresh and an hour late (a paused host).
- **At most one in 6 days,** outside the hourly cap.
- **A failed send** (after the usual alert retries) is tried again at the
  first check 15 minutes or more later, 3 tries in all.
- **First start sends nothing.** A new install's first digest covers only
  the time since it started, and says so.
- Settings shows the schedule; the start log names its time zone.
- `queue-goblin digest` always prints the full text, whatever
  `QUEUE_GOBLIN_NOTIFY_BRIEF` says, and leaves out the update and Coming up
  lines, so it can differ from what is sent.

## Disk forecast

Queue Goblin keeps one free-space reading per volume per hour for two weeks and
fits a line to the last seven days. The Library page says "At this rate,
full in about 23 days" (or "Not filling up"), a volume that fills within 14
days needs you (within 3 days it fails), and
`queue_goblin_storage_days_left{service,mount}` goes to Orbit. The first forecast
appears after a day of readings.

## Updates and backups

The Apps page's "Updates and backups" section lists every app Queue Goblin reads,
the version it runs and whether it reports an update waiting; a row folds
open for how to update and the backup details. No setting.

- **Update check:** Sonarr, Radarr, Prowlarr, Lidarr, Bazarr, Tautulli,
  Seerr and Maintainerr. Other apps say "Not available from this app".
- **How to update:** Sonarr, Radarr, Prowlarr and Lidarr also say how
  they are updated: by itself, with its container image, with a package
  manager, or outside the app.
- **Backups:** for Sonarr, Radarr, Prowlarr, Lidarr and Bazarr, the
  newest backup and whether it is recent.
  - Recent: within the app's own interval plus a day.
  - Bazarr: 2 days when daily, 8 when weekly.
  - For the first four, a backup run that left no file warns too.
- **On the Overview:** a backup that is not recent needs you, and goes to
  History and alerts. An update waiting is only a note.
- **How often:**
  - The update checks of Sonarr, Radarr, Prowlarr, Lidarr and Tautulli
    make the app call the internet. Queue Goblin asks each at most every 12
    hours while it runs. After a start, the first check comes within an
    hour.
  - Seerr's and Maintainerr's flags come with the status read each look
    makes (every `QUEUE_GOBLIN_REFRESH`). Seerr's own source shows that read
    asks GitHub, through Seerr's cache, while Seerr's version check is on
    (its default). Maintainerr's was not checked.
  - Backup and task lists, how Sonarr, Radarr, Prowlarr and Lidarr are
    updated, and Bazarr's releases are read hourly.
  - Queue Goblin never asks an update service itself.
- **Metrics:** `queue_goblin_update_available{service}` and
  `queue_goblin_backup_age_seconds{service}`.

Queue Goblin sees only that an app wrote a backup into its own folder, not
whether it is copied anywhere else.

## queue-goblin serve (web UI, metrics)

```bash
export QUEUE_GOBLIN_DATA_DIR=/var/lib/queue-goblin                 # admin password hash lives here
export QUEUE_GOBLIN_READ_TOKEN_FILE=/run/secrets/queue_goblin_read  # optional: turns on /metrics (token access to /metrics only, unless QUEUE_GOBLIN_READ_TOKEN_SCOPE widens it)
go run ./cmd/queue-goblin serve                              # http://127.0.0.1:8484
```

On first start the log prints a one-time **setup code**, valid for 60
minutes; a fresh one replaces it every hour (the line ends "(valid for 60
minutes)"), so use the newest line. On the server, `queue-goblin setup-code`
prints the current code: run it as Queue Goblin's user (or root) with the same
`QUEUE_GOBLIN_DATA_DIR` as the service. Open the UI, enter the code, and choose the
admin password. Only someone who can read the log or the server can finish
setup. `queue-goblin passwd` sets or resets the password from the
command line, reading it from the terminal with echo off or from standard
input.

Ctrl-C, SIGTERM and SIGHUP (a closed terminal) stop it cleanly: the check
in progress ends, background work is waited for (up to 25 s), and it exits
0. Started under `nohup` (SIGHUP ignored), it leaves SIGHUP ignored and
keeps running after the terminal closes.

- **Pages:** five places in the top bar, each with its pages as tabs:
  Overview; Downloads (Downloads, Stuck); Library (Library, Requests);
  Stack (Apps, with where each app runs and how to add more, Links, Config,
  Indexers); Tools (Trace, Profiles, History). The gear opens Settings
  (every app: add, test, change or remove it, with keys sealed by a master
  key), Account and Paired tools. On phones the places are a tab bar at the
  bottom. A place's badge counts what the Overview lists for its pages
  ("99+" past 99). "Needs you" has one section per place, worst first,
  three items each, with the place's badge number; the page has the rest.
  Each item there shows its status as a word and a shape. Pages say what
  is wrong in plain words, and a page with a failing check has one "Check
  all again" button in that section's title bar (the page head then says
  only when it was checked).
- **The line:** the Overview draws the path a download takes (indexers,
  Prowlarr, Sonarr and Radarr, download clients, import, library) as one
  line. Each stop and each stretch between stops shows its real status, so a
  problem shows where it is. Below it, "Needs you" lists only what needs a
  person; notes are folded away. Every command-line view has a page. Light and dark themes
  follow the system, and there is no JavaScript at all.
- **Snoozes:** open Snoozes from Overview to hide a known problem from Needs you and badges and
  pause its change alerts. Choose a day, a week, or until its detail changes (up to 30 days).
  A worse status ends the snooze immediately. Weekly reports can still include snoozed problems
  from History. The snapshot, status line and health metrics keep the observed health;
  `queue_goblin_snoozed` separately counts active snoozes behind the metrics read token.
  Optional reasons, up to 120 characters, appear only on the private Snoozes page.
- **Snapshot:** every `QUEUE_GOBLIN_REFRESH` (default 5m) Queue Goblin takes one look at
  the stack, and pages and metrics read that snapshot, so they are instant
  and never hammer the apps. "Check now" takes a fresh look on demand,
  limited to one every 15 s.
- **`/metrics`** (Prometheus text, bearer read token), for Orbit's exporter
  collector: `queue_goblin_overall_status` is the stack's worst status (0 ok, 1
  info, 2 unknown, 3 warn, 4 fail), and at least 2 when the last look is
  older than three refresh intervals and a minute. Prowlarr read and
  holding no indexer is 4: nothing can be searched, and the Overview
  counts it as a failing item under Stack, which History and the alerts
  track too (an indexer list Queue Goblin could not read is Unknown on the
  Overview's line and counts nowhere). The Overview headline
  counts the same plus Queue Goblin's own access warnings (a widened read token,
  full metric labels, full alerts outside the LAN), so while one is on it
  can say "needs a look" while the metric stays lower;
  `queue_goblin_worst_status` covers links only; `queue_goblin_link_status{from,to}`,
  `queue_goblin_links{status}`, `queue_goblin_service_up{service}`,
  `queue_goblin_service_info{service,version}`,
  `queue_goblin_cert_expiry_days{service}`, `queue_goblin_stuck_total`,
  `queue_goblin_stuck{service,cause}`, `queue_goblin_indexer_*{indexer}`,
  `queue_goblin_storage_{free_bytes,total_bytes,status}{service,mount}`,
  `queue_goblin_root_folder_accessible{service,path}`,
  `queue_goblin_unmapped_folders{service,path}`, `queue_goblin_missing{service}`,
  `queue_goblin_cutoff_unmet{service}`, `queue_goblin_upcoming{service,monitored}`
  (items in the next `QUEUE_GOBLIN_UPCOMING_DAYS`),
  `queue_goblin_download_client_{up,status,paused,standby,queued,failed,errored,speed_bytes,free_bytes}{client}`,
  `queue_goblin_download_folder_{status,visible}{service,client}`,
  `queue_goblin_download_hardlink_possible{service,client}`,
  `queue_goblin_storage_days_left{service,mount}`, `queue_goblin_seerr_up`,
  `queue_goblin_seerr_requests{state}`, `queue_goblin_request_stage{stage}`,
  `queue_goblin_media_server_{up,items,scan_failed}{server}`,
  `queue_goblin_host_{running,status}{service,source}`,
  `queue_goblin_update_available{service}` (1 waiting, 0 none, absent when
  Queue Goblin cannot tell), `queue_goblin_backup_age_seconds{service}` (absent when
  there is none, or Queue Goblin cannot read or judge the app's backups), and
  snapshot age and duration. Status
  values: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail. Labels are minimal by
  default: app kinds, statuses, causes and stages are shown; paths, mounts,
  indexer names, outside sites and names you gave apps or download clients
  show as stable IDs (`id-` plus 12 hex characters, keyed by
  `metrics-labels.key` in the data directory). `QUEUE_GOBLIN_METRICS_LABELS=full`
  shows them; with a read token, Queue Goblin warns at start and on the Overview
  while it is on.
- **Go runtime gauges on `/metrics`:** `queue_goblin_go_heap_inuse_bytes`,
  `queue_goblin_go_memory_limit_bytes` (9223372036854775807 means no limit)
  and `queue_goblin_go_goroutines`, behind the read token like every other
  series, with no old-name copy. When GOMEMLIMIT is unset, Queue Goblin sets
  the Go soft memory limit to 90% of the cgroup memory limit, leaving at least
  16 MiB, and logs the decision once at start. The shipped compose and service
  files set GOMEMLIMIT themselves (100MiB under 128m; 200MiB under 256M). A
  GOMEMLIMIT you set always wins, including GOMEMLIMIT=off.
- **`/api/v1/snapshot`** and **`/api/v1/journal`** (JSON; a signed-in
  session, or the read token only when `QUEUE_GOBLIN_READ_TOKEN_SCOPE` widens it).
  They carry release titles, paths and indexer names.
- **`/healthz`** for liveness: it answers `ok`, nothing else. `queue-goblin healthcheck` calls it
  from inside the container, at the `QUEUE_GOBLIN_LISTEN` address (loopback when
  Queue Goblin listens on every address).

| Variable | Default | Meaning |
|---|---|---|
| `QUEUE_GOBLIN_LISTEN` | `127.0.0.1:8484` | address to listen on (`:8484` in the container) |
| `QUEUE_GOBLIN_DATA_DIR` | user config dir `/queue-goblin` | holds `admin.json` and `metrics-labels.key` (mode 0600) |
| `QUEUE_GOBLIN_READ_TOKEN_FILE` | unset (`/metrics` answers 401 to everyone; `/api/v1` for signed-in browsers only) | bearer token for `/metrics`: 24+ characters, and one that is easy to guess stops start-up (`openssl rand -hex 24`). 10 wrong tokens per client per 5 minutes, then 429 |
| `QUEUE_GOBLIN_READ_TOKEN_SCOPE` | `metrics` | what the read token opens: a comma list of `metrics`, `snapshot`, `journal`; must include `metrics`; environment only. Widening it is warned at start and on the Overview |
| `QUEUE_GOBLIN_METRICS_LABELS` | `minimal` | `minimal` or `full`; environment only |
| `QUEUE_GOBLIN_TLS_CERT_FILE`, `QUEUE_GOBLIN_TLS_KEY_FILE` | unset | serve HTTPS directly (each a regular file of at most 1 MiB) |
| `QUEUE_GOBLIN_TRUSTED_PROXIES` | none | reverse-proxy addresses or CIDRs whose `X-Forwarded-*` headers are believed. List a proxy on the same machine too: a listed proxy is never "this machine". An entry that can never name a proxy (link-local, zoned, `::`, `0.0.0.0`) stops the start |
| `QUEUE_GOBLIN_ALLOW_HTTP` | off | allow sign-in over plain HTTP from the network; signed-in pages then show a "Not secure" chip, and the app settings form a "Not secure" line above its fields |
| `QUEUE_GOBLIN_UI_LOCKDOWN` | off | turn off password changes, every fix-it action, and opening, allowing or resuming a pairing in the UI; only `queue-goblin passwd` and `queue-goblin pairs` can |
| `QUEUE_GOBLIN_ACTIONS` | unset (off) | fix-it actions to turn on: comma list of `queue`, `search`, `import`, `requests`; environment only; a typo stops the start. Import re-check, Seerr retry and torrent removal are available; search is not yet available ([actions.md](actions.md)) |
| `QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET` | `20` | searches an hour fix-it actions may start, 1 to 60; environment only; a typo stops the start |
| `QUEUE_GOBLIN_ALLOWED_HOSTS` | unset (any address) | the addresses other tools use to reach Queue Goblin, such as `https://queue-goblin.example.com:8484`, comma-separated: a pairing window opens only for one of them, exactly. An item that is not an `http://` or `https://` address with a host and an optional port stops the start |
| `QUEUE_GOBLIN_REFRESH` | `5m` | 1m to 24h |
| `QUEUE_GOBLIN_UPCOMING_DAYS` | `14` | how far ahead the Library's Coming up, `queue_goblin_upcoming` and `/api/v1/snapshot`'s library look, 1 to 30 days; anything else stops the start |
| `QUEUE_GOBLIN_LOG_LEVEL` | `info` | `off`, `error`, `warn`, `info`, `debug`, `trace` (one line per request and per call Queue Goblin makes: method, host, API path without query, status, time; Proxmox, Docker and alerts by host only). Lines are redacted on a best-effort basis; the one-time setup code prints at every level. Queue Goblin refuses to run with `GODEBUG=http2debug`, because Go then logs passwords |
| `QUEUE_GOBLIN_SABNZBD_URL`, `QUEUE_GOBLIN_SABNZBD_API_KEY_FILE` | unset | read SABnzbd directly |
| `QUEUE_GOBLIN_NZBGET_URL`, `QUEUE_GOBLIN_NZBGET_USER`, `QUEUE_GOBLIN_NZBGET_PASSWORD_FILE` | unset | read NZBGet directly (its restricted user is enough) |
| `QUEUE_GOBLIN_QBITTORRENT_URL`, `QUEUE_GOBLIN_QBITTORRENT_USER`, `QUEUE_GOBLIN_QBITTORRENT_PASSWORD_FILE` | unset | read qBittorrent directly |
| `QUEUE_GOBLIN_TRANSMISSION_URL`, `QUEUE_GOBLIN_TRANSMISSION_USER`, `QUEUE_GOBLIN_TRANSMISSION_PASSWORD_FILE` | unset | read Transmission directly |
| `QUEUE_GOBLIN_DELUGE_URL`, `QUEUE_GOBLIN_DELUGE_PASSWORD_FILE` | unset | read Deluge directly (through its web UI) |
| `QUEUE_GOBLIN_SEERR_URL`, `QUEUE_GOBLIN_SEERR_API_KEY_FILE` | unset | follow requests from Seerr (or Jellyseerr/Overseerr) |
| `QUEUE_GOBLIN_JELLYFIN_URL`, `QUEUE_GOBLIN_JELLYFIN_API_KEY_FILE` | unset | check Jellyfin's scan, libraries and counts |
| `QUEUE_GOBLIN_PLEX_URL`, `QUEUE_GOBLIN_PLEX_TOKEN_FILE` | unset | check Plex's scan, libraries and counts instead (one media server at a time) |
| `QUEUE_GOBLIN_EMBY_URL`, `QUEUE_GOBLIN_EMBY_API_KEY_FILE` | unset | check Emby's scan, libraries and counts instead |
| `QUEUE_GOBLIN_<APP>_URL`, `QUEUE_GOBLIN_<APP>_API_KEY_FILE` | unset | the supporting apps (see `queue-goblin apps`) |
| `QUEUE_GOBLIN_MAINTAINERR_API_KEY_FILE` | unset | Maintainerr's API key, optional (it checks none yet) |
| `QUEUE_GOBLIN_MAINTAINERR_USER`, `QUEUE_GOBLIN_MAINTAINERR_PASSWORD_FILE` | unset | the login in front of Maintainerr, both or neither (https only) |
| `QUEUE_GOBLIN_GLUETUN_CLIENT` | unset | `qbittorrent`, `transmission` or `deluge`: the torrent client behind Gluetun |
| `QUEUE_GOBLIN_MASTER_KEY_FILE` | `/keys/master.key` in the image; set by `install.sh` | the master key that seals settings saved in the web UI (created there when missing, except in systemd's credentials folder); without it, Settings is read-only |
| `QUEUE_GOBLIN_PROXMOX_URL`, `_TOKEN_ID`, `_TOKEN_FILE`, `_FINGERPRINT` or `_CA_FILE` | unset | read Proxmox for where each app runs (`queue-goblin hosts`) |
| `QUEUE_GOBLIN_PROXMOX_GUESTS` | unset | `app=vmid,…` when name matching guesses wrong |
| `QUEUE_GOBLIN_DOCKER_URL`, `QUEUE_GOBLIN_DOCKER_PROJECT` | unset | read Docker through a socket proxy; optionally one compose project |
| `QUEUE_GOBLIN_DOCKER_CONTAINERS` | unset | `app=container,…` when matching guesses wrong |

A container image (`Dockerfile`, distroless, non-root) and an example
`compose.yaml` with read-only root, dropped capabilities, memory (no swap
on top: `memswap_limit` equals `mem_limit`; with a matching `GOMEMLIMIT`),
CPU and process limits, and a 40 s stop grace
period (so the last alert is sent) are included.

Images: no image is published yet. The image workflow is on hold: a `v*`
tag runs vet, the tests and a reproducible-build check for amd64 and
arm64, then refuses to publish. Build the image yourself from the
`Dockerfile` until a reviewed change lifts the hold.

**Pairing with Orbit and Atlas** (homelab/1, the suite's pairing spec):
an admin opens a window under Paired tools and the other tool's request
waits on the Allow screen; both need HTTPS (never plain HTTP, whatever
`QUEUE_GOBLIN_ALLOW_HTTP` says). Pairing is off while `QUEUE_GOBLIN_MASTER_KEY_FILE`
is inside the data directory. `queue-goblin pairs` does the same from the
server's terminal (Linux, as Queue Goblin's user, over the admin socket in its
runtime directory, see [install.md](install.md)): `open`,
`list`, `show`, `approve` (every bundle the request asked for that this
version offers; `-bundles` narrows them), `deny`, `close`, `revoke`,
`resume` and `disconnect-all`. A paired tool granted graph or events
reads Queue Goblin's homelab/1 graph (apps, download clients) and problem
events. Placement is not offered yet.

Not yet: the opt-in "Test" calls, and the native Orbit
card.


## queue-goblin demo (try it with invented data)

```bash
queue-goblin demo                       # http://127.0.0.1:8485
queue-goblin demo -listen 127.0.0.1:9000
```

Serves the full web UI over invented data. It listens on the loopback
address only (any other address is refused), contacts nothing, keeps its
data in a temporary folder it deletes on exit, and prints a one-time
password to sign in with. Fix-it actions, Settings changes and pairing are
off. Ctrl-C ends it.

## Support bundle

Settings > Support > Preview a support summary > Download support bundle
(`GET /settings/support-bundle`, admin only). The preview page shows what
the bundle holds first. Attach it to a bug report.
It holds versions, counts, check results and the names of settings that
are set, never their values, keys, addresses, paths or titles.

## Known limits

- **Calls per look:** with every kind of app and client set up, the first
  look after a start makes up to 142 calls to your apps, above the
  128-call target (it also signs in to the download clients and reads
  some hourly checks). Later looks make about 120. Lowering the first look
  is planned for 1.0.x.
- **Import re-check counts and clocks:** the follow-up's "imported" count
  compares the app's history time with Queue Goblin's own clock. Keep both
  hosts on NTP: if the app's clock is behind, a real import shows as
  "unconfirmed"; if it is ahead, an import made just before the re-check
  can be counted as the re-check's.
