# Install Queue Goblin on Portainer, Dockhand, Cosmos or Runtipi

Each takes about five minutes and ends the same way: open Queue Goblin, enter the
setup code from its log, choose a password, and add your apps under
**Settings**. Plain Linux or Docker Compose: see [install.md](install.md).

## What every platform gets

- **Image:** `ghcr.io/unixdaemon12/queue-goblin:latest` by default, with optional
  fixed release or digest. No image is published yet: publication is on
  hold, and the image workflow refuses to publish. Until the hold is lifted
  this default cannot be pulled; build from a checkout instead (see
  [install.md](install.md#b-docker-container)).
- **Published stack:** optional `QUEUE_GOBLIN_IMAGE_REF=:1.2.3` or
  `QUEUE_GOBLIN_IMAGE_REF=@sha256:<64 lowercase hex characters>`. It binds loopback
  only; use a host TLS reverse proxy. Review networking for container-only
  proxies. Manual Cosmos/Runtipi templates below are alternative deployments.
- **Updates:** latest is a selection, not an automatic updater. Explicitly
  pull and recreate when ready; preserve data/key backups and previous image
  digest. Image rollback alone cannot undo schema migrations.
- **Two Docker volumes:** `gluarr-data` for `/data` and `gluarr-keys` for
  `/keys`, the master key that seals what you save in Settings. Use
  volumes, not host folders: Queue Goblin runs as user 65532 and refuses a master
  key that other users can read.
- **Setup code:** printed in Queue Goblin's log at start and again every hour,
  each valid for 60 minutes; take the newest line.
- **Signing in** needs one of:
  - HTTPS through a reverse proxy Queue Goblin trusts. Open Queue Goblin through the
    proxy once: if it is not trusted yet, the page says so and Queue Goblin's log
    names the address. Set `QUEUE_GOBLIN_TRUSTED_PROXIES` to it.
  - For a separately reviewed network arrangement only, `QUEUE_GOBLIN_ALLOW_HTTP=1`
    permits plain HTTP. It does not expose the loopback-only published stack
    to remote browsers; prefer the TLS proxy route.

## Portainer

1. **Stacks → Add stack**. Name it `queue-goblin`.
2. Choose **Web editor** and paste [packaging/stack.yaml](../packaging/stack.yaml).
   Or choose **Repository** with `https://github.com/UnixDaemon12/queue-goblin`
   and **Compose path** `packaging/stack.yaml`.
3. Under **Environment variables**, optionally set `QUEUE_GOBLIN_IMAGE_REF`,
   and set `QUEUE_GOBLIN_TRUSTED_PROXIES` = your host TLS proxy's address.
4. **Deploy the stack**.
5. **Containers → queue-goblin-queue-goblin-1 → Logs**: type `setup code` in
   **Search**.

To update, open the stack's **Editor** tab, click **Update the stack**,
select latest or the intended fixed image, then turn on **Re-pull image and redeploy** and click **Update** (a Git stack:
**Pull and redeploy**).

## Dockhand

Dockhand starts with its own sign-in switched off. Turn it on first: it
controls Docker.

1. **Stacks → Create**. Name it `queue-goblin` and paste
   [packaging/stack.yaml](../packaging/stack.yaml). Or use **Stacks → From
   Git** with `https://github.com/UnixDaemon12/queue-goblin`, branch `main` and
   **Compose file path** `packaging/stack.yaml`, with **Build images on
   deploy** off.
2. Under **Environment variables**, optionally set `QUEUE_GOBLIN_IMAGE_REF`,
   and set `QUEUE_GOBLIN_TRUSTED_PROXIES` = your host TLS proxy's address.
3. Click **Create & Start** (from Git: tick **Deploy now**, then
   **Deploy**).
4. In **Containers**, click **Open logs** on the queue-goblin-queue-goblin-1 row: find
   the setup code.

To update, select latest or the intended fixed image, then click the stack's **Redeploy** icon, keep **Pull images** ticked
and click **Deploy**. An amber arrow on the stack means a newer image is
out.

## Cosmos

1. **ServApps → Import Compose File**, and paste:

   ```yaml
   services:
     queue-goblin:
       image: ghcr.io/unixdaemon12/queue-goblin:latest
       container_name: queue-goblin
       restart: unless-stopped
       user: "65532:65532"
       cap_drop: [ALL]
       security_opt: ["no-new-privileges:true"]
       mem_limit: 128m
       cpus: 0.5
       stop_grace_period: 40  # whole seconds: Cosmos refuses "40s"
       environment:
         - TZ=Etc/UTC
         - GOMEMLIMIT=100MiB
       volumes:
         - gluarr-data:/data
         - gluarr-keys:/keys
   volumes:
     gluarr-data: {}
     gluarr-keys: {}
   ```

2. **URLs → Create**. Leave **Mode** on **ServApp - Docker Container**,
   pick `queue-goblin` (port 8484 fills in) and give it a host name. Cosmos serves
   it over HTTPS only.
3. Open `https://<that host name>`. Queue Goblin says the proxy is not trusted
   yet.
4. **ServApps → queue-goblin → Logs**: copy the address after
   `QUEUE_GOBLIN_TRUSTED_PROXIES=`, and the setup code.
5. On queue-goblin's **Docker** tab, under **Environment Variables**, add
   `QUEUE_GOBLIN_TRUSTED_PROXIES` with that address and click **Update
   Container**. Cosmos recreates Queue Goblin; open the address again.

Cosmos does not apply `read_only`, `tmpfs` or `pids_limit`, so the file
leaves them out: on Cosmos, Queue Goblin's own files are writable and its
processes unlimited. It still runs as an unprivileged user with every
capability dropped.

This platform does not apply tmpfs, so `queue-goblin pairs` is not available
here; pair in the web UI over HTTPS.

## Runtipi

Runtipi 4.8.2 or newer.

1. **My Apps → Add Custom App**. Enter **App Name** `queue-goblin`, choose
   **YAML Editor**, paste the file below, click **Save YAML**, then **Save
   all**.

   ```yaml
   services:
     queue-goblin:
       image: ghcr.io/unixdaemon12/queue-goblin:latest
       user: "65532:65532"
       read_only: true
       cap_drop: [ALL]
       security_opt: ["no-new-privileges:true"]
       stop_grace_period: 40s
       deploy:
         resources:
           limits:
             cpus: "0.5"
             memory: 128M
             pids: 64
       environment:
         QUEUE_GOBLIN_ALLOW_HTTP: "0"
         TZ: Etc/UTC
         GOMEMLIMIT: 100MiB
       volumes:
         - gluarr-data:/data
         - gluarr-keys:/keys
       x-runtipi:
         is_main: true
         internal_port: 8484
   volumes:
     gluarr-data: {}
     gluarr-keys: {}
   x-runtipi:
     schema_version: 2
   ```

2. Open the app and click **Install**. In the dialog:
   - **Open port** is on by default: plain HTTP on port 8484. Switch it
     off for HTTPS only. (Keeping it means also setting
     `QUEUE_GOBLIN_ALLOW_HTTP` to `1` in step 4.)
   - For HTTPS, switch on **Expose app on local network**
     (`https://queue-goblin-_user.tipi.local` by default, with Runtipi's own
     certificate authority), or **Expose app on the internet** with a domain
     whose DNS points at the Runtipi host.
3. Open the address once, then the app's **Logs** (under **More**): copy
   the address after `QUEUE_GOBLIN_TRUSTED_PROXIES=`, and the setup code.
4. **Stop** the app and open **… → Advanced Configuration** (it works only
   while the app is stopped). Add `QUEUE_GOBLIN_TRUSTED_PROXIES` with that address
   under **Environment**, click **Save all**, then **Start**. If Runtipi
   ever recreates its proxy, Queue Goblin names the new address in its log.

Runtipi refuses empty values, does not apply `tmpfs`, and takes limits only
under `deploy`; the file above is written for that. It uses volumes rather
than Runtipi's app-data folder because each time an app starts, Runtipi
makes every file in that folder readable and writable by all users, and
Queue Goblin would then refuse its own master key.

This platform does not apply tmpfs, so `queue-goblin pairs` is not available
here; pair in the web UI over HTTPS.

## Where apps run (optional)

To see which container each app runs in, add the `socket-proxy` service from
[install.md](install.md) (Docker) to the stack, with the same pinned image,
and set Docker's address in Settings to `http://socket-proxy:2375`. Never give
Queue Goblin the Docker socket itself.

## Back up

Back up both volumes, and keep the `gluarr-keys` backup apart from the
data: together they unlock every key you saved. Without `gluarr-keys`, the
saved settings cannot be opened: Settings says how to start again, and you
enter your apps once more.

`docker volume ls` lists them. Portainer and Dockhand put the stack's name
in front (`queue-goblin_gluarr-data` and `queue-goblin_gluarr-keys` for a
stack named queue-goblin), Runtipi its app's (`<app>__user_gluarr-data`
and `<app>__user_gluarr-keys`), and Cosmos keeps `gluarr-data` and
`gluarr-keys`. The volume names did not change with the rename to Queue
Goblin, so a stack that keeps its name keeps its data. Runtipi's own app backup does not include
them. Commands that work with the image (it has no shell or `tar`) are in
[Back up and restore (Docker)](install.md#back-up-and-restore-docker).
