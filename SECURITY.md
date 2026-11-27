# Security policy

Queue Goblin holds API keys for many apps in your stack. One compromise
could reach all of them, so security comes first.

## Supported versions

| Version | Security fixes |
|---|---|
| 1.0.x | yes |
| Versions before 1.0 | no |

Only the latest release gets security fixes. Update before you report.

## Reporting a vulnerability

Report security problems privately on GitHub:

1. Open the repository's **Security** tab.
2. Choose **Report a vulnerability** (GitHub's private vulnerability
   reporting).

Please include:

- the version (`queue-goblin version`, or the image tag);
- how you run it (Docker, the Linux service, or the binary);
- the steps to reproduce it, and what you expected instead.

Leave out real keys, host names, addresses and library titles.
Do not open a public issue, discussion or pull request for a security
problem.

## Threat model

What Queue Goblin protects:

- **Your app keys**, tokens and passwords.
- **Your stack's layout**: hosts, paths, indexers, clients and titles.
- **Admin access** to Queue Goblin itself.

Who it trusts:

- The admin who knows the Queue Goblin password.
- The operating system account Queue Goblin runs as, and root on its host.
- The reverse proxies you list in `QUEUE_GOBLIN_TRUSTED_PROXIES`.
- The apps you configure, for what they say about themselves.

Out of scope:

- Anyone who can read both the master key and `settings.json` (root on
  the host, or Queue Goblin's own account) can read the saved keys.
- Keys are in Queue Goblin's memory while it runs.
- The security of the apps themselves, and of their own keys. Most of
  them only hand out full-access keys.
- Plain HTTP on a network you do not trust. Use HTTPS.

## Who can reach what

Every route declares its access where it is registered. Anything not
listed below is closed by default.

| Caller | Can reach | Never |
|---|---|---|
| Anyone | `/login`, `/setup`, `/static/` (stylesheet and icon), `/healthz` (answers only `ok`) | anything about your stack |
| Read token | `/metrics`; `/api/v1/snapshot` and `/api/v1/journal` only if `QUEUE_GOBLIN_READ_TOKEN_SCOPE` names them | a page, a form or a fix-it action |
| Signed-in admin | every page, Settings, every form, `/api/v1` | a saved secret |
| Paired tool | the signed suite routes under `/api/suite/v1/` | any other route |
| Admin socket | the `queue-goblin pairs` commands | another OS user |

- A method a route does not have answers exactly like an unknown path
  (404). Odd spellings of a path get the same answer. The router never
  redirects.
- A page asked for without a session sends you to sign in.
- The admin socket serves only Queue Goblin's own OS user, checked by the
  kernel (Linux only; it stays off elsewhere).
- Widen the read token only for a tool you trust, over HTTPS. The snapshot
  and journal carry titles, paths and indexer names. While it is widened,
  Queue Goblin warns at every start and on the Overview.

## Secrets

- Secrets are **write-only**. No page, API answer, metric, log line or
  alert ever returns an app key, token or password, the master key or a
  webhook address. Not even to the admin.
- Settings shows a saved secret only as "Saved".
- In logs and error text, a holder of a credential prints only its name,
  and a secret value prints `[hidden]`.
- Saved settings live in `settings.json` (mode 0600), sealed as one
  AES-256-GCM blob. Its key is derived with HKDF-SHA256 from a 32-byte
  master key. Any change to the file is detected.
- The master key is kept apart from the data:
  - Linux service: an encrypted systemd credential where the system
    supports it, otherwise a file only root and Queue Goblin can read.
  - Docker: its own volume (`/keys`) or a Docker secret.
- A master key file other users can read or write is refused.
- Keys from the environment are read from `*_FILE` paths (Docker
  secrets), never from command-line flags.
- One secret, one role: Queue Goblin refuses to start when an app key or
  the read token is the master key, or an app key is the read token.
- A saved secret goes only to the address it was saved with. Change the
  address and you must type the secret again.
- Error text and log lines pass through best-effort redaction as a second
  line of defence. It can miss a secret in a shape it does not know.

## Sign-in and sessions

- **Setup code.** First-run setup needs a one-time code printed in the
  server log. It is 16 random bytes and lasts 60 minutes, then a new one is
  logged. `queue-goblin setup-code` prints the current one.
- **Password.** One admin password, hashed with PBKDF2-HMAC-SHA256 at
  600,000 iterations and a 16-byte salt, in `admin.json` (mode 0600).
- **Rate limits.** Sign-in, setup, password change and the password a
  Settings change asks for share one limit: 5 failures per client address
  (an IPv6 /64 counts as one) and 50 overall per 15 minutes. Then 429 with
  `Retry-After`.
- **Read token limit.** At least 24 characters, and easy-to-guess tokens
  stop the start. Wrong or missing tokens are limited to 10 per client per
  5 minutes.
- **Cookies.** A session is 32 random bytes in an HttpOnly,
  SameSite=Strict cookie, with the `__Host-` prefix and Secure over HTTPS.
  Only a SHA-256 digest is kept, in memory.
- **Session life.** 7 days idle, 30 days at most, and every session ends
  on restart. At most 64 exist.
- **Password change** signs out every other session.
- **Wrong passwords.** The third wrong password in one session, on any
  password form, signs that session out.
- **CSRF and same origin.** Every POST checks the `Origin` (scheme, host
  and port must match), then the session, then a CSRF token. No route
  skips this.
- **Headers.** A strict Content-Security-Policy (no JavaScript at all),
  `X-Frame-Options: DENY`, `nosniff`, HSTS over HTTPS and `no-store` on
  every page.
- **Lockdown.** With `QUEUE_GOBLIN_UI_LOCKDOWN=1`, password changes,
  Settings changes and fix-it actions are off in the browser. Only
  `queue-goblin passwd` on the server changes the password, so a stolen
  session cannot.
- Cookies belong to a host name, not a port. Give Queue Goblin a host
  name of its own.

## Network

- **HTTPS.** Sign-in is refused over plain HTTP from the network. Use an
  HTTPS reverse proxy listed in `QUEUE_GOBLIN_TRUSTED_PROXIES` that sends
  `X-Forwarded-Proto: https`, or give Queue Goblin a certificate with
  `QUEUE_GOBLIN_TLS_CERT_FILE` and `QUEUE_GOBLIN_TLS_KEY_FILE`.
- Forwarding headers count only from a listed proxy. Always list a proxy
  on the same host too.
- Plain HTTP from the same machine is allowed, because it never leaves it.
- **`QUEUE_GOBLIN_ALLOW_HTTP=1`** allows sign-in over plain HTTP. Use it
  only on a network you trust. Pages then show a "Not secure" chip.
- **No proxy from the environment.** `HTTP_PROXY` and `HTTPS_PROXY` are
  ignored, so keys go only to the host you configured.
- **Outbound only to what you configure.** Queue Goblin contacts the apps
  you set up, and your alert destination if you set
  `QUEUE_GOBLIN_NOTIFY_URL`. Hosts found in remote data are shown, never
  contacted.
- App keys go in a header, never in a URL, except where an app accepts
  them nowhere else (SABnzbd, Jackett). Those request URLs never appear in
  errors or logs.
- Redirects are never followed, so a redirect cannot carry a key away.
- Alerts to a destination outside your LAN are brief by default: counts
  only, with no names, paths or hosts.
- Automatic full alerts use only checked LAN addresses for their actual
  connections. If a local destination's DNS changes to a public address,
  delivery fails; check the address or choose brief messages.

## Fix-it actions

Queue Goblin is read-only by default.

- Actions are **off** unless `QUEUE_GOBLIN_ACTIONS` names them. They can
  be set only in the environment.
- Every run needs a signed-in admin, a same-origin form, its CSRF token
  and the **admin password**. Each confirmation works once, for 5 minutes.
- From another machine, actions need HTTPS. Lockdown turns them all off.
- The read token, the API and paired tools can never start one.
- A "started" record is written to the action log before every request.
  If it cannot be written, nothing is sent. Queue Goblin never retries a
  write.

| Action | What it can do | What it cannot do |
|---|---|---|
| `import` | Ask Sonarr or Radarr to re-check finished downloads | Import, move or delete a file |
| `requests` | Ask Seerr to retry one failed request | Change Seerr's settings or users |
| `queue` | Remove one torrent download in Sonarr or Radarr, delete its files and blocklist the release | Start a new search, remove a Usenet download |

Actions run only on app versions checked in a test lab against a stable
release: Sonarr 4, Radarr 6, Radarr 7.0.3 (build 10918 or later) and
Seerr 3.5. A prerelease never opens a version by itself. Sonarr 5
5.0.0.3041, a prerelease checked in the same way, gets actions only when
`QUEUE_GOBLIN_ACTIONS_PRERELEASE=sonarr5` is set in the environment.

`search` is accepted in the setting but does nothing in this version.
Every other request (any other command, setting or app) is refused before
it is built. Details: [docs/actions.md](docs/actions.md).

## Pairing

- Queue Goblin can pair with other Server Goblins tools.
- Nothing is paired until an admin opens a pairing window and approves the
  tool. Opening a window and approving need HTTPS.
- Apart from the pairing exchange itself, every request on the suite
  routes must be signed by a paired tool. Anything else gets no data.
- Pairing is off when there is no usable master key, or when the master
  key file is inside the data directory.
- Pairing records and keys are sealed with the master key.
- Under lockdown, only `queue-goblin pairs` on the server can open a
  window or approve.
- `QUEUE_GOBLIN_ALLOWED_HOSTS` limits which addresses a window opens for.
- Every pairing change is recorded in History and survives a restart. The
  records hold kinds, pair IDs, times and counts, never codes, keys or
  signatures. An admin can dismiss a pairing alert on the Paired tools
  page; the record stays, and a new event raises the alert again.
- After restoring a backup, repeat every revocation and Disconnect all
  made since the backup.
- Approve only tools you trust. A compromised paired tool can report a
  rollback and freeze all pairings, even without a data grant. This stops
  access, does not grant it, and records the reporting key in the audit.
  Recovery requires pairing again. This is the shared protocol's tradeoff
  for detecting a restore that could bring revoked access back.

## Support bundle and demo

- The support bundle (Settings > Support > Preview a support summary >
  Download support bundle) is for admins only and built from a fixed list
  of fields: versions, counts, check results and the
  names of settings that are set. It never holds keys, host names,
  addresses, paths, titles or snooze reasons, and is never cached.
- `queue-goblin demo` listens on the loopback address only and refuses any
  other. It never contacts another host, uses a temporary data folder it
  deletes on exit, still needs a sign-in (a one-time password it prints),
  and has fix-it actions, Settings changes and pairing turned off.

## Container and service hardening

Docker image and `compose.yaml`:

- Distroless static base image, pinned by digest.
- Runs as uid and gid 65532, never root.
- Read-only root filesystem.
- All capabilities dropped, `no-new-privileges`.
- Memory, CPU and process limits.

Linux service (`install.sh`):

- Its own system user with no login shell.
- No capabilities, `NoNewPrivileges`, `ProtectSystem=strict`, no home
  folders, private `/tmp` and devices, and a system-call filter.
- Memory and task limits.
- The installer reads keys without echo and never puts them on a command
  line.

## Data kept and where

All files are in the data directory (`/var/lib/queue-goblin` for the Linux
service, `/data` in Docker), mode 0600 unless noted.

| File | Holds |
|---|---|
| `admin.json` | the admin password hash |
| `settings.json` | settings saved in the browser, sealed |
| `metrics-labels.key` | the key that turns metric labels into IDs |
| `journal.jsonl`, `journal-state.json` | History: problem summaries, versions, folder paths |
| `storage-samples.json` | disk space samples |
| `digest-state.json` | when the weekly digest last ran |
| `snoozes.json` | snoozed items and their reasons |
| `actions.jsonl`, `actions-refused.jsonl` | the fix-it action log |
| `suite-pairs.sealed` | pairing records, sealed |
| `setup-code` | the one-time setup code, only while setup is open |

- None of them holds an app key in clear text.
- Keep the master key outside the data directory, as the defaults do.
- `/metrics` labels are minimal by default: names of media and
  infrastructure become IDs. `QUEUE_GOBLIN_METRICS_LABELS=full` shows the
  names.

## Known limits

- An older copy of `settings.json` sealed with the same key is accepted.
  There is no rollback protection.
- Redaction is best effort. A secret glued to a word by `-`, `_`, `+` or
  `/` is beyond its rules.
- The read token is accepted over plain HTTP. Send it over HTTPS or a
  network you trust.
- Clients behind one NAT, or behind a proxy you did not list, share one
  rate limit.
- A reverse proxy on the same host that is not listed, and adds no
  forwarding header, looks like the local machine. List it.
- Over plain HTTP, download client passwords and app keys cross the
  network readable, as they do in the apps themselves.
- Jackett takes its key only in the URL, so a proxy between Queue Goblin
  and Jackett may log it. Prefer a direct connection.
- A hard link to the master key inside the data directory is not
  detected.
- If both tools of a pair are restored from a backup made before a
  revocation, nothing can detect it. Repeat the revocation.
