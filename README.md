# Queue Goblin

Queue Goblin watches Sonarr, Radarr, Prowlarr, your download clients and
Seerr, and shows on one page what is stuck, where, and why.

- **Finds the problem.** A download that never imports, a request that never
  arrived, an indexer that keeps failing, a broken link between two apps.
- **Says what to do.** Each problem names its cause in plain words.
- **Changes nothing by default.** It only reads your apps. Three fix-it
  actions exist, each off until you turn it on ([docs/actions.md](docs/actions.md)).
- **Small and locked down.** One Go binary, no JavaScript, about 30 MB of
  memory. Everything but the sign-in page needs a password or a token, and
  saved keys are encrypted.

Works with Sonarr, Radarr, Prowlarr, Lidarr, qBittorrent, Transmission,
Deluge, SABnzbd, NZBGet, Seerr, Plex, Jellyfin and Emby.

### Renamed from Gluarr

Before 1.0 it was called Gluarr. The old command, settings, paths and
cookies keep working, with a notice, until 1.2: see the upgrade checklist
in [docs/install.md](docs/install.md#renamed-from-gluarr).

## What you need

- A Linux machine, VM or LXC (amd64 or arm64) with Docker and Compose, or
  with systemd for the native service.
- To build from source: Go 1.27 or newer, or Docker.
- The address and API key of each app you want it to watch. You add them in
  the browser after install.
- A reverse proxy with HTTPS is recommended. Without one, sign-in works only
  on a network you trust (see step 4).

## Install with Docker

1. Get the code:

   ```bash
   git clone https://github.com/UnixDaemon12/queue-goblin.git
   cd queue-goblin
   ```

2. Open `compose.yaml` and set `QUEUE_GOBLIN_TRUSTED_PROXIES` to your
   reverse proxy's address (or uncomment `QUEUE_GOBLIN_ALLOW_HTTP: "1"` on a
   trusted network without HTTPS).

3. Build and start it:

   ```bash
   docker compose up -d --build
   ```

4. Get the one-time setup code:

   ```bash
   docker compose exec queue-goblin /queue-goblin setup-code
   ```

5. Open `http://127.0.0.1:8484` (or your proxy's address), enter the code
   and choose the admin password.

6. Add your apps under **Settings** (the gear).

More options (deploy helper, Portainer, Dockhand, Cosmos, Runtipi):
[docs/install.md](docs/install.md#b-docker-container) and
[docs/install-platforms.md](docs/install-platforms.md).

## Install as a Linux service

1. Get the code:

   ```bash
   git clone https://github.com/UnixDaemon12/queue-goblin.git
   cd queue-goblin
   ```

2. Run the installer. It builds Queue Goblin, creates its own locked-down
   account and service, and prints the address:

   ```bash
   sudo ./install.sh
   ```

   It asks for the admin password first. Answer `n` to choose it in the
   browser instead.

3. If you chose the browser, get the setup code:

   ```bash
   sudo -u queue-goblin env QUEUE_GOBLIN_DATA_DIR=/var/lib/queue-goblin /usr/local/bin/queue-goblin setup-code
   ```

4. Open the printed address, sign in, and add your apps under **Settings**.

Details, including keys kept by systemd and the reverse proxy setup:
[docs/install.md](docs/install.md#a-linux-service).

## Update

Back up first (next section). Then:

- **Docker:** `git pull` and `docker compose up -d --build`.
- **Linux service:** `git pull` and `sudo ./install.sh`. The installer takes
  a snapshot before it replaces anything; `sudo ./install.sh --restore TIME`
  puts it back.

## Back up and restore

- **Docker:** [docs/install.md](docs/install.md#back-up-and-restore-docker).
  Back up both volumes: data, and the separate master key.
- **Linux service:** [docs/install.md](docs/install.md#a-linux-service).
  Keep `/etc/queue-goblin` and `/var/lib/queue-goblin` together.

## Uninstall

- **Docker:** `docker compose down` (add `-v` to delete the data and key
  volumes too).
- **Linux service:** `sudo ./install.sh --uninstall` removes the service and
  the program and keeps your data. `sudo ./install.sh --purge` removes
  everything.

## Try it without your apps

`queue-goblin demo` serves the full web UI over invented data, on this
machine only. It contacts nothing and changes nothing.

1. Build it: `go build -o queue-goblin ./cmd/queue-goblin`
2. Run `./queue-goblin demo` and note the one-time password it prints.
3. Open `http://127.0.0.1:8485` and sign in with it. Ctrl-C ends the demo
   and deletes its data.

## Use it

- The web UI's **Overview** draws the path a download takes, from indexers
  to your library, and lists only what needs you.
- Every page also exists as a command: `queue-goblin trace "a title"`,
  `queue-goblin links`, `queue-goblin stuck` and more.
- `/metrics` (with a read token) feeds Prometheus or Uptime Goblin.

All commands, pages, settings and metrics: [docs/usage.md](docs/usage.md).
Fix-it actions: [docs/actions.md](docs/actions.md).
Uptime Goblin: [docs/orbit.md](docs/orbit.md).

## Help and security

- Questions and bugs: open an issue on GitHub and attach a support bundle
  (**Settings > Support > Preview a support summary > Download support
  bundle**). It holds versions, counts and check results only: no keys,
  addresses, paths or titles.
- Security problems: report them privately, as described in
  [SECURITY.md](SECURITY.md).

## Licence

Queue Goblin is free software: you may use, study, share and change it under the
[GNU Affero General Public License](LICENSE), version 3 or (at your option)
any later version. Every changed version you share, or run for others over a
network, must stay open under the same licence. Copyright (C) 2026
UnixDaemon12.

The TRaSH Guides snapshot built into Queue Goblin is MIT-licensed
([internal/trash/LICENSE-TRASH](internal/trash/LICENSE-TRASH)). The pairing
kit's check words are BIP-39's English word list with 17 words replaced,
MIT-licensed ([internal/kit/LICENSE-BIP39](internal/kit/LICENSE-BIP39)). The
licence texts are in the image under `/licenses`.
