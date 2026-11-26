# Install Queue Goblin

About ten minutes. Queue Goblin only reads your apps: it never changes them
(fix-it actions are opt-in, and this version has none yet:
[actions.md](actions.md)).

Pick one way to run it. Every way, you set up your apps in the browser.

- **A. Linux service**: a VM or LXC with systemd. One script does it all.
- **B. Docker container**: anywhere Docker Compose runs.
- **C. Portainer, Dockhand, Cosmos or Runtipi**: see
  [install-platforms.md](install-platforms.md).

## A. Linux service

On the machine that will run Queue Goblin, with Go 1.27 or newer, or Docker, to
build it:

```bash
git clone https://github.com/UnixDaemon12/queue-goblin.git queue-goblin && cd queue-goblin
sudo ./install.sh
```

On a first install from a terminal (without `--no-prompt`) it asks for your
admin password first (answer `n` to choose it in the browser with a setup
code instead). If you set it here, nothing but the queue-goblin account and its
empty folders is made until it is set. Then it installs Queue Goblin as its own
locked-down service and prints the address. If you chose the browser, get
the setup code with `sudo -u queue-goblin env QUEUE_GOBLIN_DATA_DIR=/var/lib/queue-goblin
/usr/local/bin/queue-goblin setup-code`, or take the newest line of `sudo
journalctl -u queue-goblin | grep 'one-time setup code' | tail -n 1`; a fresh code
replaces it every hour. If you stop it once the password
is saved, run it again to finish. Open the address and add your apps under
**Settings**.

If it says the program does not run from its temporary folder, run it again
with `TMPDIR` set to a folder that allows running programs and that the
queue-goblin user can reach, for example `sudo env TMPDIR=/var/tmp bash ./install.sh`.
`TMPDIR` must be a full path from `/` with no `:` (Go and Docker use it); the
check for encrypted keys uses a folder of its own in `/run`. A key `_FILE` setting must name a credential (a bare name) or a full
path; a relative path stops the script.

Prefer to type the keys here? `sudo ./install.sh --terminal` asks for
Sonarr, Radarr and Prowlarr. `sudo ./install.sh --add-key sabnzbd_key` adds
another key later.

To upgrade, `git pull` and run `sudo ./install.sh` again. Your settings stay.
Before an upgrade replaces the program, install.sh stops Queue Goblin and saves
a snapshot in `/var/backups/queue-goblin` (root only). It keeps the two newest,
and while an upgrade has not finished, the one from before it. Key files kept
in clear are never copied; they stay where they are. There is no automatic
rollback. If an upgrade fails, `sudo ./install.sh --restore <time>` puts back
the program, settings, keys and data. If a restore is cut short, run the same
command again to finish it. What a restore replaced is kept as `*.pre-restore`.
Remove those folders once Queue Goblin runs as you want: a later restore
refuses while they are there. A data or settings folder that is a link, or a
key file inside the data folder, stops the upgrade before anything changes. A
Queue Goblin that finds data from a newer release refuses to start and says so.

**If an upgrade fails,** the new program may already have replaced the old
one, even though the installer reports that Queue Goblin did not start. Do
not delete settings or keys to make it start. Putting back the old program
alone is not enough if the new one already changed its data: restore the
program, the service files, the data and the master key together from the
same backup, then check that Queue Goblin starts and shows your settings.
`--uninstall` removes it (`--purge` also removes the settings, keys and
data).

An upgrade stops before changing anything when the master key is gone while
settings saved in the web UI are there: the script's own, or the file your
own `QUEUE_GOBLIN_MASTER_KEY_FILE` names (`--add-key` stops too; a credential that
setting names is left to you). It also stops when a key it keeps (a credential
name, or a file in `/etc/queue-goblin/secrets`) that a key setting names is gone.
For the master key, put it back, or move `/var/lib/queue-goblin/settings.json`
aside to start again. With keys kept as encrypted credentials (systemd 251
or newer, where the installer's check that systemd can hand one to a service
passes), a plain backup can go back as `/etc/queue-goblin/secrets/master_key`,
owned by root with mode 0600, and the script encrypts it. With keys kept as
files (older systemd, or containers such as many LXCs), put it there owned
by root, group queue-goblin, mode 0640. For another key, such as the read token,
the message names the key: store it again with
`sudo ./install.sh --add-key NAME`. A key your own drop-in loads
(`LoadCredential=` and the like) goes in the setting by its full path,
`/run/credentials/queue-goblin.service/NAME`; such a drop-in must not load a
credential named `master_key`. A `_FILE` setting holds a key's name, never
the key.

With keys kept as encrypted credentials, while `/etc/queue-goblin/secrets` is
there (even with nothing left to move), an upgrade and `--add-key` also stop
at a `queue-goblin.env` line the script does not read as systemd does: a `\`
outside single quotes (also at the end of a comment), a value that starts
with a quote but is not one pair of quotes around the rest, or a carriage
return inside the line. A value with no `/` in it is left unless it runs on
into the next line (it ends in a `\` or in a quote left open). The message
gives line numbers only. Write the value plainly or in single quotes (they
keep a `\` as it is), or remove the line, and run it again. A password that
holds both `'` and `\` can go without quotes, with each `\` written `\\`
(systemd reads that as one), as long as it holds no `/`; one that also holds
a `/` fits none of these: remove its line, store it with `--add-key NAME`,
then set the matching `_FILE` setting to `NAME`.

If the installer says "GODEBUG has http2debug", remove `http2debug` from
`GODEBUG` (or run `sudo` without `-E`) and run it again.

## B. Docker container

Docker containers and a Linux install script are required distribution routes.
The native `install.sh` route above is retained; do not run both against the
same data. This checkout is not release clearance: image publication and
Linux runtime validation must complete before following a release deployment.

For Linux Compose, review a checked-out release. The default is the official
`ghcr.io/unixdaemon12/queue-goblin:latest` image. No image is published
yet: the image workflow is on hold and refuses to publish. Until the hold
is lifted, this default cannot be pulled; build from the checkout instead
with `docker compose up -d --build` (the repository's `compose.yaml`).
Docker Engine and the Compose plugin must already be installed and
accessible. This helper does not install packages,
change firewall rules, configure a proxy, or enable application actions.

```bash
# Default: official latest. No image is pulled by --dry-run.
bash packaging/deploy.sh --dry-run
bash packaging/deploy.sh
# Retrieve the setup code locally, do not share it.
docker compose --env-file /dev/null -p queue-goblin -f packaging/stack.yaml exec queue-goblin /queue-goblin setup-code
```

The dry run does not contact Docker or create files. A normal run validates
Compose, explicitly pulls the selected Queue Goblin image, then reconciles only the
Queue Goblin service in the fixed `queue-goblin` project on your selected Docker
context/endpoint; check that destination before running it. Repeating the same command
keeps its named data/key volumes. It does not delete volumes, back up data,
or promise schema rollback. Before updating, back up data and its
separate master key and consult the release migration instructions. Existing
Compose deployments with another project name must keep that name and use
Compose directly, not this helper, to avoid starting a second instance.

### Controlled updates and optional pins

`:latest` alone does not update a running container. Run the helper again
when ready: it validates configuration, pulls only Queue Goblin, then runs
`up -d --no-deps --pull never queue-goblin`. Compose recreates the service if its
image changed; no timer, watchtower, host package upgrade or automatic restart
scheduler is installed.

To choose a fixed release or digest instead, set one suffix (not a full
registry URL) before invoking the same helper:

```bash
export QUEUE_GOBLIN_IMAGE_REF=':1.2.3'  # example only; choose a published release
# Or: export QUEUE_GOBLIN_IMAGE_REF='@sha256:<64 lowercase hex characters>'
bash packaging/deploy.sh --dry-run
bash packaging/deploy.sh
# Return to latest for subsequent invocations: unset QUEUE_GOBLIN_IMAGE_REF
```

Record the currently running image digest and make restorable backups before
updating. For rollback, select that earlier digest and rerun the helper only
if the release supports the current data schema; restore the compatible data
backup and separately backed-up master key when required. An image rollback
alone does not reverse migrations. No backup or restore is performed by this
helper: see [Back up and restore (Docker)](#back-up-and-restore-docker). The old `QUEUE_GOBLIN_IMAGE_DIGEST` variable is refused by the helper; use
`QUEUE_GOBLIN_IMAGE_REF=@sha256:...` instead, so an old pin is never silently ignored.
Direct Compose users must also migrate that variable; Compose itself does not
validate the helper's suffix allowlist.

The stack binds only `127.0.0.1:8484`; use a host reverse proxy with HTTPS and
set `QUEUE_GOBLIN_TRUSTED_PROXIES` to its exact address as seen by Queue Goblin. A remote
browser cannot connect directly to this loopback port. Container-only proxies
need an explicitly reviewed network arrangement; the helper does not create
one. Plain HTTP remains off. Environment files are not loaded automatically
by the helper; export only the documented settings deliberately.

The `exec queue-goblin /queue-goblin setup-code` command above prints the current setup code (in the image the program is
`/queue-goblin`). The log has it too, renewed every hour: `docker compose --env-file /dev/null -p queue-goblin -f
packaging/stack.yaml logs queue-goblin | grep 'one-time setup code' | tail -n 1`.

To build the image yourself instead, clone the repository and run `docker
compose up -d --build` in it; `compose.yaml` is the development source-build route, not the
official-image deployment.

Open Queue Goblin, enter the setup code, choose a password of 12 characters or
more, and add your apps under **Settings**.

Through Docker's port mapping your browser is never "this machine", so
sign-in needs HTTPS through your reverse proxy, or an explicitly reviewed plain-HTTP arrangement with `QUEUE_GOBLIN_ALLOW_HTTP=1`
on a network you trust (this does not expose the loopback port). Until HTTPS is set up, signed-in pages
show "Not secure"; Account › Connection says how to fix it.

### Back up and restore (Docker)

The image has no shell and no `tar`, so copy the volumes out of the
stopped container with `docker cp`. It writes a tar stream that keeps each
file's owner (65532) and mode. Run these in the folder with your
`compose.yaml`. For the helper's stack, put
`--env-file /dev/null -p <project> -f packaging/stack.yaml` after each
`docker compose`. `<project>` is the part before `_gluarr-data` in
`docker volume ls`: `queue-goblin` for a new stack, or the old project
name the helper keeps for a stack deployed before the rename.

**Back up**

```bash
umask 077    # the archives hold your settings and the vault key
docker compose stop queue-goblin
C=$(docker compose ps -aq queue-goblin)
docker cp "$C":/data/. - > queue-goblin-data.tar
docker cp "$C":/keys/. - > queue-goblin-keys.tar
docker compose start queue-goblin
tar -tvf queue-goblin-data.tar | head    # settings.json, admin.json, ...
```

- `queue-goblin-keys.tar` holds the vault key (`master.key`) that unlocks
  every key saved in the web UI. Keep it apart from the data archive,
  where only you can read it: anyone with both has your app keys. Without
  it the saved settings cannot be opened, and you enter your apps again.
- With the master key in a Docker secret (`QUEUE_GOBLIN_MASTER_KEY_FILE`),
  back up that secret file the same way.
- Note the image you run. An older release refuses data a newer one
  wrote, so restore with that image or a newer one. This prints its
  registry digest (the `@sha256:...` part is the value to restore with):

  ```bash
  docker image inspect --format '{{if .RepoDigests}}{{index .RepoDigests 0}}{{else}}no registry digest: {{.Id}}{{end}}' "$(docker compose images -q queue-goblin)"
  ```

  An image you built or loaded yourself has no ghcr.io digest. This prints
  its local image ID, or a digest under your local image name. Keep that
  image, or rebuild the same release, to restore with.

**Restore** (this replaces both volumes; check the archives first)

```bash
docker compose rm -sf queue-goblin       # stop and remove the container
docker volume ls                         # find <project>_gluarr-data and <project>_gluarr-keys
docker volume rm <project>_gluarr-data <project>_gluarr-keys
# helper stack with a pinned image: export QUEUE_GOBLIN_IMAGE_REF=@sha256:<digest noted at backup>
docker compose create queue-goblin       # new container, empty volumes
C=$(docker compose ps -aq queue-goblin)
docker cp - "$C":/data < queue-goblin-data.tar
docker cp - "$C":/keys < queue-goblin-keys.tar
docker compose start queue-goblin
```

- `<project>` is the folder name, or the helper's project above. An
  install upgraded from before the rename keeps its old project name
  ([Upgrade checklist](#upgrade-checklist), step 3).
- `docker cp` restores each file's owner (65532) and mode from the
  archive. The volume's top folder takes its owner and mode from the image
  (65532, 0700). Leave out `-a`: Docker 26 (Debian 13's
  package) refuses it for this image.
- The helper's stack defaults to the `:latest` image. If you pinned a
  digest, export the same `QUEUE_GOBLIN_IMAGE_REF` before `create`.
- Sign in and check that Settings shows your apps. Then repeat every
  pairing revocation and Disconnect all made since the backup.

## Renamed from Gluarr

Queue Goblin was called Gluarr before 1.0. Everything that showed the old
name now shows the new one, and 1.0 still accepts the old names, with a
notice, until 1.2.

| Before | From 1.0 |
|---|---|
| `gluarr` command, `cmd/gluarr` | `queue-goblin`, `cmd/queue-goblin` |
| `GLUARR_*` settings | `QUEUE_GOBLIN_*` (the old name is read when the new one is unset) |
| `gluarr_*` metrics | `queue_goblin_*`; until 1.2 every series is also served under its `gluarr_*` name, marked deprecated in its HELP |
| `/etc/gluarr/gluarr.env`, `/var/lib/gluarr`, `/run/gluarr` | `/etc/queue-goblin/queue-goblin.env`, `/var/lib/queue-goblin`, `/run/queue-goblin` |
| `gluarr.service`, account `gluarr` | `queue-goblin.service`, account `queue-goblin` |
| `ghcr.io/unixdaemon12/gluarr` | `ghcr.io/unixdaemon12/queue-goblin` |
| Compose service `gluarr` | `queue-goblin` (the `gluarr-data` and `gluarr-keys` volumes keep their names) |
| Webhook alert JSON `"source": "gluarr"` | `"source": "queue-goblin"` (a receiver that filters on the source must match the new value) |
| Plex `X-Plex-Client-Identifier` and Jellyfin/Emby `DeviceId` `gluarr` | `queue-goblin`: the media server lists a new device once; you can remove the old one |
| `links` text output naming Gluarr | names Queue Goblin; its JSON keeps `"gluarr"` as the link source, as `/metrics` does in its `from` label |

What keeps working until 1.2:

- **Settings.** Each `QUEUE_GOBLIN_X` falls back to `GLUARR_X`. A start that
  uses an old name logs one line listing what to rename. Both names set to
  different values stop the start, naming both.
- **Sign-in.** A browser signed in before the upgrade stays signed in: the
  old cookie is replaced by the new one on its next page.
- **Saved settings.** `settings.json` keeps the names it was written with,
  so the release before 1.0 can still open it.
- **The data folder** when you never set one (`<user config>/gluarr`): it
  is used, with a notice, until `<user config>/queue-goblin` exists.
- **The `gluarr` command**, after a Linux service upgrade: it runs
  `queue-goblin` and says so.
- **Metrics.** `/metrics` serves every series under both names, behind the
  same read token, so rules and panels that read `gluarr_*` keep working.
- **Docker overrides.** The image's own defaults (listen address, `/data`,
  `/keys/master.key`) never count as a setting you made, so a compose file
  that sets `GLUARR_MASTER_KEY_FILE` (for a Docker secret),
  `GLUARR_DATA_DIR` or `GLUARR_LISTEN` still starts.
- **Stack variables.** `packaging/stack.yaml` and `deploy.sh` read
  `GLUARR_ALLOW_HTTP` and `GLUARR_TRUSTED_PROXIES` when the new names are
  unset.

Security opt-ins are the exception to "unset or empty": when
`QUEUE_GOBLIN_ALLOW_HTTP`, `_TRUSTED_PROXIES`, `_UI_LOCKDOWN`, `_ACTIONS`,
`_READ_TOKEN_SCOPE` or `_METRICS_LABELS` is set to empty (to turn it off) and
its `GLUARR_` name is still set, the start stops and names both, so a stale
old setting cannot turn it back on.

### Upgrade checklist

1. Back up the data folder and the master key (Linux service:
   `/var/lib/gluarr` and `/etc/gluarr`; Docker: the `gluarr-data` and
   `gluarr-keys` volumes, see
   [Back up and restore (Docker)](#back-up-and-restore-docker)).
2. **Linux service:** run `sudo ./install.sh` from the new release, as for
   any upgrade. The move first takes a snapshot of the Gluarr layout; to go
   back, use `--undo-rename`, not `--restore`. Before anything else it moves the Gluarr layout, logging
   each step: it stops `gluarr.service`, renames `/etc/gluarr` and
   `/var/lib/gluarr` (only within one file system: otherwise it stops and
   changes nothing), writes `queue-goblin.env` with the new names (mode
   0600; the old file stays as `gluarr.env.migrated`), renames the account
   and group, and keeps the old unit, drop-in and program as `*.migrated`.
   A step that fails puts everything back; if putting it back cannot
   finish, the installer says what to check and keeps its record, and
   `--undo-rename` finishes the job. If everything is put back but
   `gluarr.service` does not start again (or cannot be enabled again), the
   installer says which, and keeps a short record: fix the service
   (`systemctl status gluarr.service`), then run `--undo-rename` again, or
   run the installer again to finish the move. A run that was cut short is
   finished by the next one. Before moving anything it stops, changing nothing, when
   `gluarr.env` is a link or sets one setting under both names, or when
   `/var/lib/gluarr` is there but the `gluarr` account is gone. The rewrite
   renames only setting names, never text in values or comments.
   `sudo ./install.sh --undo-rename` puts the Gluarr layout back and starts
   `gluarr.service` again. It refuses, changing nothing, once Queue Goblin
   was updated after the move, `queue-goblin.env` changed, keys were added,
   or the upgrade turned Gluarr's key files into encrypted credentials
   (Gluarr's settings name the files): those changes would not carry back.
   `--undo-rename --force` undoes it anyway; then fix those by hand.
3. **Docker Compose:** pull the new release and run
   `docker compose up -d --remove-orphans` in the same folder (the project
   name, and so the volumes, stay the same; `--remove-orphans` replaces the
   old `gluarr` container). `packaging/deploy.sh` does this by itself: when
   project `gluarr`'s volumes hold the data, it keeps that project (and its
   `--remove-orphans` removes any other service in it). When both
   `gluarr_gluarr-data` and `queue-goblin_gluarr-data` exist it stops and
   asks you to keep the pair that holds your settings. Rename
   `GLUARR_IMAGE_REF`, `GLUARR_ALLOW_HTTP` and `GLUARR_TRUSTED_PROXIES` to
   their `QUEUE_GOBLIN_` names (they work, with a notice, until 1.2).
   In your own `compose.yaml`, rename any `GLUARR_` override, such as
   `GLUARR_MASTER_KEY_FILE` for a Docker secret, to `QUEUE_GOBLIN_`.
   The service is now `queue-goblin`, not `gluarr`: in a
   `compose.override.yaml` (or any other file you add with `-f`), rename the
   `gluarr:` key under `services:` to `queue-goblin:` before you run `up`.
   Until you do, the upgrade fails.
4. **Portainer and other stack tools:** keep the stack's name, update it
   from the new `packaging/stack.yaml`, and let it remove services no longer
   in the file. Rename the stack variables `GLUARR_ALLOW_HTTP` and
   `GLUARR_TRUSTED_PROXIES` to `QUEUE_GOBLIN_ALLOW_HTTP` and
   `QUEUE_GOBLIN_TRUSTED_PROXIES` (the new stack file reads the old ones until
   1.2).
5. Rename every `GLUARR_` setting to `QUEUE_GOBLIN_` (the start log lists
   the ones still in use).
6. **Uptime Goblin (formerly Orbit) or Prometheus:** change metric paths from
   `gluarr_*` to `queue_goblin_*` before 1.2 ([orbit.md](orbit.md)); both
   are served until then.
7. **Webhook receivers** that filter on `"source": "gluarr"`: match
   `queue-goblin`. **Plex, Jellyfin, Emby:** a new device named
   `queue-goblin` appears once; remove the old `gluarr` one if you like.
8. Scripts that call `gluarr`: call `queue-goblin`.

## How your keys are kept

- **In the browser:** a saved key is never shown again, only "Saved". Saving
  or removing an app asks for your Queue Goblin password. A key you just tested is
  held on the server for ten minutes, so Save does not ask for it again. A
  saved key goes only to the address it was saved with: change the address
  and Settings asks for the key again, even to test. A tested key goes only
  to the address it was tested with. Where a save can work (not under
  lockdown, settings writable, the app not set in the environment), an
  optional saved one (Maintainerr's key or password, Tdarr's key,
  Transmission's password, the alerts token) has a **Forget the saved one**
  box: tick it and save to drop it. Maintainerr's key and password each have
  a box; dropping the password also needs the user name emptied.
- **On disk:** everything saved in Settings is in one file, sealed with
  AES-256-GCM. Nothing in it can be read or changed without the master key.
- **The master key** lives apart from that file:
  - Linux service: an encrypted systemd credential, tied to this machine (and
    its TPM when it has one). In containers that cannot use credentials,
    such as many LXCs, a file only root and Queue Goblin can read.
  - TPM: systemd seals to the TPM only when the machine boots with UEFI, has
    a TPM 2.0 (on Proxmox, add a TPM state disk, version 2.0) and has the
    TPM libraries installed (on Debian 13: `libtss2-esys-3.0.2-0t64`,
    `libtss2-mu-4.0.1-0t64` and `libtss2-rc0t64`). Without all three the key is sealed to the machine's own
    credential key instead, which still keeps it off any backup of the data.
  - Docker: its own volume (`/keys`), so a backup of the data volume never
    holds it. Or a Docker secret (see `compose.yaml`).
  - Lose it, and you enter the apps again. Back it up apart from the data.
  - Keep `QUEUE_GOBLIN_MASTER_KEY_FILE` outside the data directory, as both
    layouts above do. Pairing with Orbit and Atlas is off while the key
    file is inside it, since a backup of the data would then hold the key
    (Queue Goblin says so at start).
- **The environment wins:** an app set in Queue Goblin's environment (`QUEUE_GOBLIN_*`)
  shows as "From the environment" and cannot be changed in the browser.
  Queue Goblin's own security settings (address, TLS, proxies, lockdown) are only
  ever set there.

## Where each app keeps its key

Each app's Settings page says where to find it. In short:

| App | Where to find the key | Settings |
|---|---|---|
| Sonarr, Radarr, Prowlarr, Lidarr, Bazarr | Settings → General → API Key | `QUEUE_GOBLIN_<APP>_URL`, `QUEUE_GOBLIN_<APP>_API_KEY_FILE` |
| SABnzbd | Config → General → API Key | `QUEUE_GOBLIN_SABNZBD_URL`, `QUEUE_GOBLIN_SABNZBD_API_KEY_FILE` |
| NZBGet | Settings → Security → RestrictedUsername and RestrictedPassword | `QUEUE_GOBLIN_NZBGET_URL`, `_USER`, `_PASSWORD_FILE` |
| qBittorrent | Tools → Options → Web UI: user name and password | `QUEUE_GOBLIN_QBITTORRENT_URL`, `_USER`, `_PASSWORD_FILE` |
| Transmission | Its RPC user name and password | `QUEUE_GOBLIN_TRANSMISSION_URL`, `_USER`, `_PASSWORD_FILE` |
| Deluge | Its web UI password | `QUEUE_GOBLIN_DELUGE_URL`, `_PASSWORD_FILE` |
| Seerr, Jellyseerr, Overseerr | Settings → General → API Key | `QUEUE_GOBLIN_SEERR_URL`, `_API_KEY_FILE` |
| Plex | Open any item → Get Info → View XML: the `X-Plex-Token` in the address | `QUEUE_GOBLIN_PLEX_URL`, `QUEUE_GOBLIN_PLEX_TOKEN_FILE` |
| Jellyfin | Dashboard → API Keys → add one named queue-goblin | `QUEUE_GOBLIN_JELLYFIN_URL`, `_API_KEY_FILE` |
| Emby | Its server settings → API Keys → New API Key | `QUEUE_GOBLIN_EMBY_URL`, `_API_KEY_FILE` |
| Jackett | The API key at the top of its dashboard | `QUEUE_GOBLIN_JACKETT_URL`, `_API_KEY_FILE` |
| Tautulli | Settings → Web Interface → API key | `QUEUE_GOBLIN_TAUTULLI_URL`, `_API_KEY_FILE` |
| Tdarr 3 | Tools → API Keys | `QUEUE_GOBLIN_TDARR_URL`, `_API_KEY_FILE` |
| Autobrr | Settings → API Keys | `QUEUE_GOBLIN_AUTOBRR_URL`, `_API_KEY_FILE` |
| Gluetun | A control-server role that may only read (see the README) | `QUEUE_GOBLIN_GLUETUN_URL`, `_API_KEY_FILE`, `QUEUE_GOBLIN_GLUETUN_CLIENT` |
| FlareSolverr, Cleanuparr | No key | `QUEUE_GOBLIN_<APP>_URL` |
| Maintainerr | Settings → API key (optional: Maintainerr checks none yet). No login of its own; a user name and password only for a login in front of it | `QUEUE_GOBLIN_MAINTAINERR_URL`, optional `_API_KEY_FILE`, then `_USER`, `_PASSWORD_FILE` (https) |

Pick one media server: Plex, Jellyfin or Emby.

SABnzbd checks the caller's address and the host name before the key. If
Test says "SABnzbd blocked this address before checking the key", add
Queue Goblin's address to SABnzbd's Config → Special → `local_ranges` (behind a
reverse proxy, SABnzbd checks the `X-Forwarded-For` address the proxy adds);
if it says SABnzbd refused the host name, add that name to `host_whitelist`
or use SABnzbd's IP address.

## Reach it safely

Put Queue Goblin behind your reverse proxy with HTTPS, set
`QUEUE_GOBLIN_TRUSTED_PROXIES` to the proxy's address, and have the proxy pass the
Host header with the port the browser used, the scheme and the client's
address. For nginx:

```nginx
proxy_set_header Host $http_host;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

`$host` drops the port, so on any port but the scheme's default every form
is refused. Without `X-Forwarded-For`, every sign-in attempt counts against
the proxy's address. List a proxy on the same machine too. For the Linux
service that is `127.0.0.1`. In Docker the container sees the bridge
gateway instead, so list the address Queue Goblin's log names. Once `127.0.0.1` is
listed, plain HTTP from the server itself or through an `ssh -L` tunnel no
longer counts as this machine: sign in through the proxy. Write IPv4
proxies as IPv4. Give Queue Goblin its own host name, not a
port on a host that runs other apps: browsers send a host's cookies to every
port on it.

The stylesheet and icon are served at paths that name their content
(`/static/style.<hash>.css`), so a proxy may cache `/static/*.<hash>.*` for
good; keep `Vary: Accept-Encoding`, since Queue Goblin gzips them for browsers that
ask. Pages are never cached.

## Check what it found

- **Stack › Links**: every connection between your apps. Anything red says
  what to fix.
- **Overview**: "Needs you" lists only what needs a person.

When Links is all green, setup is done.

## Optional

### See whether each app's VM or container is running

**Proxmox.** Create a read-only token on any Proxmox node:

```bash
pveum user add queue-goblin@pve
pveum acl modify / --users queue-goblin@pve --roles PVEAuditor
pveum user token add queue-goblin@pve queue-goblin --privsep 1
pveum acl modify / --tokens 'queue-goblin@pve!queue-goblin' --roles PVEAuditor
```

Then add Proxmox under Settings: its address (`https://<node>:8006`), the
token ID `queue-goblin@pve!queue-goblin`, the token's secret (the UUID), and the SHA-256
fingerprint from Node → System → Certificates.

**Docker.** Run a socket proxy that allows only the two calls Queue Goblin makes,
and point Queue Goblin at it. Never give Queue Goblin the Docker socket itself: it is
root on the host.

```yaml
  socket-proxy:
    image: wollomatic/socket-proxy:1.13.2@sha256:ff95d6ff6c27853005ef85eb8f4ab5923dc3d2f1e055f98fb6aeeaceec3fe848
    restart: unless-stopped
    user: "65534:<docker group id>"   # stat -c %g /var/run/docker.sock
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 64m
    command:
      - -listenip=0.0.0.0
      - -allowfrom=queue-goblin
      - -allowGET=^(/v[0-9]+\.[0-9]+)?(/version|/containers/json)$$
    volumes: ["/var/run/docker.sock:/var/run/docker.sock:ro"]
```

Only `GET /version` and `GET /containers/json` pass; every other call is
refused, and only the container named `queue-goblin` may connect (`$$` is how
compose writes `$`). Don't use tecnativa's proxy with `CONTAINERS=1`: it also
lets anyone who reaches it read each container's settings (environment
secrets included), logs and files. Then add Docker under Settings with the
address `http://socket-proxy:2375`. For the Linux service, use
`-allowfrom=<Queue Goblin's IP>`, publish the proxy's port to Queue Goblin's machine
only, and use `http://<docker host>:2375`.

When it starts, and every hour after that, Queue Goblin checks the proxy with a
container ID that doesn't exist, so blocked requests in the proxy's log are
expected. If the check finds inspect, logs, archive or export open, it goes
to Needs you. After you fix the proxy, the warning clears at your next
Check now, or within about 10 minutes. Podman's Docker API is checked the
same way.

Queue Goblin matches a VM, LXC or container to an app by its name, tags, compose
service or image. If it guesses wrong, map them on the same page, for
example `sonarr=101,radarr=102` or `sonarr=media-sonarr-1`.

### Alerts

Add Alerts under Settings: an ntfy topic, a Gotify server, a Discord webhook
or any JSON webhook. Test sends one test alert.

### Metrics for Orbit or Prometheus

Put a random token (`openssl rand -hex 24`) in a key file and set
`QUEUE_GOBLIN_READ_TOKEN_FILE` to it; Queue Goblin refuses one that is short or easy to
guess. `/metrics` then answers with that token, and
the token opens nothing else. To let a tool read the JSON too, set
`QUEUE_GOBLIN_READ_TOKEN_SCOPE=metrics,snapshot` (add `journal` for history). Those
carry release titles, file paths and indexer names, so widen it only for a
tool you trust, over HTTPS; Queue Goblin warns at start and on the Overview while
it is widened.

To show Queue Goblin in Orbit, follow [orbit.md](orbit.md). Settings → **Show in
Orbit** has the source settings ready to copy.

### Pair with Orbit and Atlas

Pairing needs HTTPS. Behind a proxy, list it in `QUEUE_GOBLIN_TRUSTED_PROXIES`, or
the Paired tools page says pairing needs HTTPS. Optionally set
`QUEUE_GOBLIN_ALLOWED_HOSTS` to the addresses the other tools use to reach
Queue Goblin (`https://queue-goblin.example.com`, comma-separated).

To pair from the server's terminal with `queue-goblin pairs` (Linux), Queue Goblin
needs a runtime directory of its own, mode 0700, outside the data volume.
The packaged unit (`RuntimeDirectory=queue-goblin`, mode 0700) and both
Compose files (a 1 MiB tmpfs at `/run/queue-goblin`: 0700, owned by 65532,
noexec, nosuid, nodev) set one. If you keep your own copy of either, add the
same. If you change `user:`, set the tmpfs uid= and gid= for
`/run/queue-goblin` to match. Run `sudo -u queue-goblin queue-goblin pairs …`
natively, or `docker exec -it <container> queue-goblin pairs …`, never
`docker run`.

Without it, Queue Goblin logs that the admin socket is off, and pairing works in
the browser only.

## Next steps

- Show Queue Goblin in Uptime Goblin (formerly Orbit): [orbit.md](orbit.md). Choose one sender: Uptime Goblin's
  alerts or Queue Goblin's Alerts, never both.
