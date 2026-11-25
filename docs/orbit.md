# Show Queue Goblin in Uptime Goblin

Uptime Goblin (formerly Orbit) reads Queue Goblin's `/metrics` with its
Prometheus exporter source. It takes about five minutes and needs no change
to Uptime Goblin. Queue Goblin's **Settings** page shows the same settings
under **Show in Orbit**, filled in with your address and your apps.

## 1. Give Queue Goblin a read token

`/metrics` answers 401 to everyone until Queue Goblin has a read token.

1. Make a random token of 24 characters or more, for example with
   `openssl rand -hex 24`. Keep it in your password manager. Queue Goblin refuses
   to start with a token that is short or easy to guess.
2. Give it to Queue Goblin:
   - **Linux service:** `sudo ./install.sh --add-key read_token` and paste
     the token. Add the `QUEUE_GOBLIN_READ_TOKEN_FILE=` line it prints to
     `/etc/queue-goblin/queue-goblin.env`, then `sudo systemctl restart queue-goblin`.
   - **Docker:** put it in `secrets/queue_goblin_read_token`, readable by user
     65532 only, and uncomment the `QUEUE_GOBLIN_READ_TOKEN_FILE` and
     `queue_goblin_read_token` lines in `compose.yaml`.

Settings shows only whether a token is set, never the token. By default the
token opens `/metrics` and nothing else. `QUEUE_GOBLIN_READ_TOKEN_SCOPE` can widen
it; Uptime Goblin needs nothing more, so leave it unset.

## 2. Add the source in Uptime Goblin

Add a source of the type **Prometheus exporter**:

| Uptime Goblin setting | Value |
|---|---|
| `apiUrl` | Queue Goblin's HTTPS address as Uptime Goblin reaches it, such as `https://queue-goblin.example.lan:8484` |
| `metricPath` | `/metrics` |
| `apiKey` | the read token; Uptime Goblin sends it as a Bearer token |
| `metrics` | the mappings below, under **Advanced settings** |

```json
[
  {"key":"status","label":"Queue Goblin status","path":"queue_goblin_overall_status"},
  {"key":"snoozed","label":"Snoozed problems","path":"queue_goblin_snoozed"},
  {"key":"stuck","label":"Stuck downloads","path":"queue_goblin_stuck_total"},
  {"key":"check_age","label":"Last check age","path":"queue_goblin_snapshot_age_seconds","unit":"s"},
  {"key":"sonarr_up","label":"Sonarr up","path":"queue_goblin_service_up","labels":{"service":"sonarr"}},
  {"key":"radarr_up","label":"Radarr up","path":"queue_goblin_service_up","labels":{"service":"radarr"}},
  {"key":"prowlarr_up","label":"Prowlarr up","path":"queue_goblin_service_up","labels":{"service":"prowlarr"}}
]
```

- `queue_goblin_overall_status` is the worst status of Queue Goblin's checks: 0 ok,
  1 info, 2 unknown, 3 warn, 4 fail. It takes in whether each app answers,
  certificates, stuck downloads, links, indexers, download clients and
  folders, apps, hosts and the Docker proxy test, setup checks, requests
  and the media server, and the library; any app Queue Goblin cannot reach, *arr
  or supporting, is fail. It leaves out read errors that do not stop an app
  answering (indexer statistics, queues, folder, setup and library reads),
  supporting-app checks that could not run, request journeys Queue Goblin cannot
  follow, and Queue Goblin's own access warnings, which the Overview counts.
  Prowlarr read and holding no indexer is fail (4), as the Overview's
  failing item for it is (History and Queue Goblin's own alerts say it too);
  an indexer list Queue Goblin could not read adds nothing. It is at least 2 when the last look is older than
  three refresh intervals and a minute, and 2 before the first look
  finishes, while `queue_goblin_snapshot_age_seconds` counts from Queue Goblin's start.
  (`queue_goblin_worst_status` covers the links only.)
- `queue_goblin_snoozed` counts active snoozes. A snoozed warning or failure
  still contributes to `queue_goblin_overall_status` and Uptime Goblin can
  still alert on that reading. Snoozing hides the item from Needs you and
  badges and pauses Queue Goblin's change alerts for it. Weekly reports
  can still include snoozed problems from History.
- `labels` picks exact label values. Uptime Goblin adds up every series that
  matches, so always filter `queue_goblin_service_up` by `service`: without the
  filter you get the number of apps that are up.
- Keep one `_up` line per app Queue Goblin reads. Settings lists yours.
- A reading Queue Goblin does not export is left out in Uptime Goblin, not shown as 0.

### Renamed from Gluarr

Before 1.0 every metric was named `gluarr_*`. From 1.0 they are
`queue_goblin_*`, with the same labels and values (links from Queue Goblin
itself keep `from="gluarr"`). Until 1.2, `/metrics` also serves the pre-1.0 series
under their old `gluarr_*` name, behind the same read token, with a HELP that
says it is deprecated, so a source set up before the upgrade keeps its
readings. Change each `path` from `gluarr_...` to `queue_goblin_...` before
1.2, when the old names go. Select one name per reading to avoid counting
the same series twice.

The `queue_goblin_snoozed` count and the `queue_goblin_go_*` runtime gauges
use the new names only.

### Label IDs

By default, any label that could name your media or network (paths, mounts,
indexers, outside hosts, names people chose) shows in `/metrics` as an ID
such as `id-3f2a9c01b7e4`: an HMAC of the label and the value under
`metrics-labels.key`, so one name has a different ID under each label. An
ID stays the same while that key stays the same; replacing or deleting the
key changes every ID. With `QUEUE_GOBLIN_METRICS_LABELS=full`, `/metrics` shows
the names instead, and back in the default mode the same IDs return while
the key is unchanged. To look an ID up, sign in and open **Settings → Show
in Orbit → What the IDs in /metrics stand for**. The read token never sees
that list, and `/api/v1` answers the read token 403 unless
`QUEUE_GOBLIN_READ_TOKEN_SCOPE` widens it.

## 3. Choose one sender

Either Uptime Goblin alerts on these readings, or Queue Goblin's own alerts do. Never
both, or every problem arrives twice.

- **Uptime Goblin sends.** Add rules to the source, for example a warning or
  failure for ten minutes, and no fresh check for twenty:

  ```json
  [
    {"key":"status","operator":"gt","threshold":2,"forSeconds":600},
    {"key":"check_age","operator":"gt","threshold":1200}
  ]
  ```

  Raise `1200` if `QUEUE_GOBLIN_REFRESH` is longer than 5m. Then turn Queue Goblin's
  alerts off: **Settings → Alerts → Remove Alerts**, or, when Queue Goblin's
  environment sets `QUEUE_GOBLIN_NOTIFY_URL`, remove it there and restart.
- **Queue Goblin sends.** Add no rules to the source in Uptime Goblin, or mute its
  measurement notifications (`"alerts": {"notifyMeasurements": false}`).
  Uptime Goblin still shows the readings.

Either way, keep Uptime Goblin's connection alert for the source: Queue Goblin cannot
report its own outage.

## 4. Network

- **HTTPS:** Queue Goblin serves it itself (`QUEUE_GOBLIN_TLS_CERT_FILE` and
  `QUEUE_GOBLIN_TLS_KEY_FILE`) or sits behind your reverse proxy. Over plain HTTP
  the token crosses the network unencrypted. The certificate must match the
  name in `apiUrl`. For a private CA, give Uptime Goblin its CA with
  `NODE_EXTRA_CA_CERTS`; never turn certificate checks off.
- **Firewall:** allow Uptime Goblin's host to reach Queue Goblin's HTTPS port (8484, or
  your proxy's 443), and nothing more.
- **Both on one host:** use a shared private container network (then
  `apiUrl` is Queue Goblin's name on that network) or the host's LAN address.
  Never turn on `ORBIT_ALLOW_LOOPBACK`: it is a global switch that widens
  what every Uptime Goblin source can reach.

## Check it

Click **Test connection** on the source in Uptime Goblin. It should list the
readings.

| What you see | Fix |
|---|---|
| 401 Unauthorized | Queue Goblin has no read token yet (step 1), or the token in Uptime Goblin is not Queue Goblin's. Paste it again. |
| 429 Too Many Requests | Too many wrong tokens from Uptime Goblin's address. Fix the token; it works again within 5 minutes. Queue Goblin's log names the address. |
| Loopback refused | Use the LAN address or a shared network (step 4). |
| Certificate error | Match the certificate to `apiUrl`, or give Uptime Goblin the CA. |
| A reading is missing | Check the metric name and labels against Queue Goblin's Settings. |
