# Deploying

The sections below run it locally, in Docker, and in a Proxmox LXC, in that order. mimamori is one static binary and one SQLite file, so a tiny
unprivileged container is enough (1 vCPU, 256 MB RAM, 4 GB disk).

The Proxmox LXC part (from [Proxmox LXC](#proxmox-lxc) on) goes from nothing to a running service on
Debian 12; Alpine works the same way (see [Alpine](#alpine)). It was run end to end on a fresh
unprivileged Debian 12 LXC (1 vCPU, 256 MB, `nesting=0`) on Proxmox VE, using the binaries from
`make cross` and `mode = "dry_run"`.

## Quick start (local binary)

```sh
make build
./mimamori serve
```

No config file is needed. Open `http://localhost:8085/setup`; the setup code is in the start log. See the
[README](../README.md#quick-start-local-binary) for where the data folder lives.


## Docker

For a container host, `deploy/compose.yaml` uses the published image
`ghcr.io/pnakoryn/mimamori:latest` (pin a version tag by editing the commented line). The repository's `Dockerfile` builds a static image on `gcr.io/distroless/static-debian12:nonroot` (no shell, runs as uid 65532).
It declares `/data` (the SQLite database) as a volume, needs no config file, and `serve` is the default
command. `/config` is only an optional mount for `*_file` secrets. `deploy/compose.yaml` runs it next to a
`linuxserver/qbittorrent` container with the library shared between them:

```sh
cd deploy
docker compose up -d
docker compose exec mimamori mimamori doctor
```

A fresh instance opens at `http://<host>:8085/setup`. The one-time setup code is in the container log
(`docker compose logs mimamori`); enter it there to set the admin password. To build the image
yourself instead, run `docker build -t mimamori:local .` in the repository root and point `image:` at it.

The compose file mounts `/srv/anime` (change it to your library) at `/library` in the downloader and
at `/downloads/anime` in qBittorrent. In the web UI set the library folder to `/library`, the qBittorrent
URL to `http://qbittorrent:8080` (the service name on the compose network) and the path map to
`/library=/downloads/anime`.

`MIMAMORI_LISTEN` and `MIMAMORI_DATA_DIR` are set in the image. The
image listens on `0.0.0.0:8085`; the compose example publishes that port, so either firewall it or
change the mapping to `127.0.0.1:8085:8085` and put a reverse proxy in front (section 6). Authentication
works as in the LXC setup. Run `user set-password` and `token create` through
`docker compose exec mimamori mimamori ...`.
Then set the qBittorrent password (and the AniList and notification credentials) under **Settings →
Credentials**. The key of the secret store is `/data/secret.key`, in the data volume next to the database;
a `password_file` under `/config` still works and takes precedence.

`deploy/compose.yaml` has a `healthcheck` that runs `mimamori healthcheck` (v0.2.0 or newer), so
`docker compose ps` shows `healthy`, or `unhealthy` when `/healthz` does not answer 200. It takes the address from
`MIMAMORI_LISTEN` or the config file at its default place (`MIMAMORI_CONFIG`); if the service runs
with `--config`, set `MIMAMORI_CONFIG` to that file instead. Docker does not restart an unhealthy
container: when the scheduler is stuck, mimamori exits by itself and the restart policy starts it
again (the systemd unit's `Restart=on-failure` does the same). The published image has no
`HEALTHCHECK` of its own (crane, which builds it, cannot set one); an image built from the `Dockerfile` has.

## Proxmox LXC

## Scripted deploy (library on a host folder or an SMB share)

`deploy/proxmox/` does steps 1-5 from your workstation over SSH, and can be re-run at any time (re-run with
a newer `RELEASE` to upgrade). The library is a folder on the Proxmox host that is bind-mounted into the CT.
Two ways to provide it, both set in `deploy.env` (see `deploy.env.example`):

- **`LIB_HOST_PATH`**: a folder that already exists on the host (local disk, ZFS dataset, a mount you made
  yourself). No `SMB_*` variable is needed.
- **`SMB_SHARE`** (optional): the deploy mounts a NAS share (TrueNAS, Synology, ...) on the host and the
  library is `HOST_MNT/SMB_SUBDIR`. An unprivileged CT cannot mount SMB itself, hence the host mount. On the
  host, create the credentials first; the password never goes into the repo:
  ```sh
  install -m 600 /dev/null /root/.smb-anime.cred   # then add: username=...  password=...
  ```

Then, on your workstation:
```sh
cp deploy/proxmox/deploy.env.example deploy/proxmox/deploy.env   # git-ignored; set CTID and the library
deploy/proxmox/deploy.sh             # --dry-run prints the remote script instead
```

What it does:
- with `SMB_SHARE`: adds one tagged CIFS entry to the host's `/etc/fstab` (after a backup), with uid/gid
  mapped to the CT's `mimamori` user (`100000 + APP_UID`), `nofail`, and ordering before `pve-guests.service`;
- creates the unprivileged CT, or updates it (it refuses to touch a CT whose hostname differs);
- installs the release with `install.sh` (binary and unit, checked against `SHA256SUMS`). It **never writes
  or edits `config.toml`**: the binary starts on its defaults and every setting, the qBittorrent URL and
  `path_map` included, is set in the web UI;
- before replacing a *different* installed version, takes a rollback point (see
  [Backup and rollback](#backup-and-rollback-scripted-deploy)); re-running the same `RELEASE` says
  "no rollback point needed";
- checks the service, `/healthz`, write access to the library, and runs `doctor`; when the checks fail after
  an upgrade it rolls back by itself;
- `deploy.sh --verify` then runs `mimamori smoke --quick` against `SMOKE_URL`.

After that, set the web password (`mimamori user set-password`), open the web UI and set the
credentials under **Settings, Lists** (see [Credentials in the web UI](#credentials-in-the-web-ui));
no restart and no re-run are needed. Then continue with [Configure](#4-configure) for `path_map` and the
rest.

Hardlinks do not work over SMB, so use `organise.mode = "copy"` if you enable organising.

### Backup and rollback (scripted deploy)

When the installed version differs from `RELEASE`, `deploy.sh` first runs
`pct snapshot <CTID> pre-upgrade-<old-version>` (dots in the version become `-`). The whole CT, binary,
database and config, is then one `pct rollback` away. If the checks after the upgrade (service, `/healthz`)
fail, or the install itself fails, the script runs `pct rollback` to that snapshot and starts the CT again.
The newest `BACKUP_KEEP` (default 3) pre-upgrade snapshots are kept.

```sh
deploy/proxmox/deploy.sh --list-backups   # snapshots, file backups and the recorded rollback point
deploy/proxmox/deploy.sh --rollback       # roll back to the point of the last upgrade
```

**When the CT cannot be snapshotted** (`pct snapshot` fails: "snapshot feature is not available"), it falls
back to a file backup. That is the usual case: Proxmox does not snapshot a CT with a bind mount, `backup=0` or
not, and the library is one (every CT the script creates). The fallback is
`mimamori backup --include-secrets --to /var/lib/mimamori-backups/pre-upgrade-<version>-<UTC time>`
inside the CT (a consistent copy of the database and `secret.key` while the service runs) plus a copy of the
previous binary next to it. On failure it stops the service, puts the previous binary back, runs its
`mimamori restore` of that backup and starts the service (the previous binary first: the new one may
not run at all). The newest `BACKUP_KEEP` are kept.

The rollback point of the last upgrade is recorded on the host in `/var/lib/mimamori-deploy/ct-<CTID>.last`.
Snapshots and file backups live with the CT, so `teardown.sh` destroys them together with it. They are not
a replacement for backing up the library.

#### Testing a deploy change on a test CT

Never on a live instance. Copy `deploy.env` to `test.env`, set `CTID=299`, `CT_HOSTNAME=anime-test`, `CT_IP`, a
test `LIB_HOST_PATH` (or none of the `SMB_*` variables), `LISTEN`, and two release tags `OLD` and `NEW`:

```sh
D=deploy/proxmox
# 1. create: first install, no rollback point, no config written
$D/deploy.sh --env $D/test.env                       # with RELEASE=$OLD
ssh proxmox "pct exec 299 -- cat /etc/mimamori/config.toml"   # only data_dir
# 2. upgrade: takes a rollback point pre-upgrade-<old>. Proxmox cannot snapshot a CT with a bind mount
#    (the library), so this is the file fallback: an application backup plus the previous binary.
#    --verify runs `smoke --quick` with a local binary (MIMAMORI_BIN, else mimamori on PATH);
#    it fails until AniList and the client are set up, since doctor then reports failed checks.
sed -i "s|^RELEASE=.*|RELEASE=$NEW|" $D/test.env && $D/deploy.sh --env $D/test.env --verify
$D/deploy.sh --env $D/test.env --list-backups        # shows pre-upgrade-<old>
# 3. failed upgrade rolls back: deploy a tag whose service cannot start. A broken config does not test
#    this: the pre-upgrade backup reads the config too and stops the deploy before anything changes.
$D/deploy.sh --env $D/test.env                       # ends "upgrade ... failed and was rolled back"
ssh proxmox "pct exec 299 -- /usr/local/bin/mimamori version"   # the old version again
# 4. manual rollback
$D/deploy.sh --env $D/test.env --rollback
# 5. clean up
$D/teardown.sh --env $D/test.env
```

`deploy/proxmox/teardown.sh` removes the CT (its disk, database, config, snapshots and backups) and, when `SMB_SHARE` is set, the fstab entry and the
mount. It asks you to type the CT id and checks the hostname first. Files on the NAS are never
touched, and the credentials file is kept unless you pass `--remove-creds`.

## 1. Create the container

An optional second volume for incomplete downloads (see
[`download_dir`](#incomplete-downloads-on-a-local-disk-download_dir-optional)) is one more mount
point on the CT; the scripted deploy does this when `DL_DISK_GB` is set:

```sh
pct set 200 --mp1 local-lvm:50,mp=/srv/anime-downloads,backup=0   # 50 GB, then chown it to the service user
```

In the Proxmox UI (or `pct`), create an **unprivileged** CT from the `debian-12-standard`
template. Keep `nesting` off; the shipped unit works without it.

```sh
pveam update && pveam download local debian-12-standard_12.12-1_amd64.tar.zst
pct create 200 local:vztmpl/debian-12-standard_12.12-1_amd64.tar.zst \
  --hostname mimamori --unprivileged 1 \
  --cores 1 --memory 256 --swap 512 --rootfs local-lvm:4 \
  --net0 name=eth0,bridge=vmbr0,ip=dhcp \
  --mp0 /tank/anime,mp=/mnt/anime \
  --onboot 1
```

`/tank/anime` is your library on the Proxmox host; replace it. The CT id (200) is an example.
Do not start the container yet: the library needs to be writable from inside it first.

## 2. Library access (`mp0`, UID/GID mapping)

In an unprivileged CT, container uid/gid `N` is host uid/gid `100000 + N`. The service runs as
`mimamori` inside the CT, so it can only create series folders if the **host** side of the bind
mount is writable for the mapped id. Pick one.

### A. Give the library to the mapped id (simplest)

Create `mimamori` with a known id inside the CT (this guide uses `1000`, see step 3) and make the
host directory belong to `100000 + 1000`:

```sh
chown -R 101000:101000 /tank/anime        # on the Proxmox host
```

Tested. The catch is that the library is now owned by an id that nothing else on the host
knows; qBittorrent and your media server need group access (`chmod -R g+rwX`, `g+s` on
directories) or the same mapping.

### B. Map one real host id into the CT (when qBittorrent runs on the same host or shares the library)

If the library is owned by an existing host user/group, say uid/gid `1000`, pass exactly that id
through instead of shifting it. On the Proxmox host:

```sh
echo 'root:1000:1' >> /etc/subuid
echo 'root:1000:1' >> /etc/subgid
```

Add to `/etc/pve/lxc/200.conf`:

```
lxc.idmap: u 0 100000 1000
lxc.idmap: g 0 100000 1000
lxc.idmap: u 1000 1000 1
lxc.idmap: g 1000 1000 1
lxc.idmap: u 1001 101001 64535
lxc.idmap: g 1001 101001 64535
```

Install with `--uid 1000 --gid 1000` (step 3). Files the service creates are then owned by the
real host id 1000. This is the standard Proxmox recipe; it was not exercised in the
verification run.

New folders and files are created with `UMask=0002`, so they are group-writable. If
qBittorrent writes into the same tree as a different user, put both in a shared group.

## 3. Install

Copy a binary and the `deploy/` directory into the CT (or clone the repo there) and run the
installer as root:

```sh
make cross                                   # on your workstation
pct start 200
pct push 200 dist/mimamori-linux-amd64 /root/mimamori
for f in install.sh mimamori.service mimamori.openrc; do
  pct push 200 deploy/$f /root/$f
done
pct exec <ctid> -- sh /root/install.sh --binary /root/mimamori --uid 1000 --gid 1000
```

Or let the CT download a release binary. Every `v*` tag publishes a release with
`mimamori-linux-amd64`, `mimamori-linux-arm64` and `SHA256SUMS` (see
[Releases](#releases)). This picks the asset for the container's architecture and checks its hash:

```sh
TAG=v0.2.0
BASE=https://github.com/Pnakoryn/mimamori/releases/download/$TAG
case $(uname -m) in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
SHA=$(curl -fsSL "$BASE/SHA256SUMS" | awk -v f="mimamori-linux-$arch" '$2 == f { print $1 }')
sh install.sh --url "$BASE/mimamori-linux-$arch" --sha256 "$SHA"
```

The installer:

- creates the `mimamori` user and group (`--uid`/`--gid` pick the numeric ids, first install only);
- installs the binary to `/usr/local/bin/mimamori`;
- creates `/etc/mimamori/` (`root:mimamori`, 0750) and, when none exists, writes a one-line `config.toml` holding only `data_dir = "/var/lib/mimamori"` so the CLI run as the service user opens the service's database (an existing `config.toml` is left alone and imported once on the first start);
- creates `/var/lib/mimamori/` (the SQLite database) owned by `mimamori`;
- installs and enables the hardened systemd unit and (re)starts it.

If the library is not at `/mnt/anime`, pass `--library /path`. That adds a `ReadWritePaths=` drop-in so
the sandboxed service may write there; the library folder itself is set in the web UI.

`--no-start` installs without starting.

## 4. Configure

Open the web UI (`http://<host>:8085`) and set the library folder, qBittorrent and AniList there; no
config file is needed. Bootstrap settings can also come from `MIMAMORI_*` variables or an optional
`/etc/mimamori/config.toml` (reference: [`config.example.toml`](../config.example.toml)).
The mode stays `dry_run` until `doctor` is happy.

To let an AI agent (Claude Desktop or Code) use the service over MCP, see [AGENTS.md](AGENTS.md).

### Credentials in the web UI

After the first login, **Settings, Download client** takes the qBittorrent URL, user name and password,
the AniList client id (and client secret for the redirect flow) and the notification URLs and tokens.
Each section has a **Test** button that runs the matching `doctor` checks (qBittorrent login, AniList
`Viewer`, a test notification). Changes apply to the next run, except the fields marked "applies after
a restart" (the release sources, the download client and its path map, among others): those show
"Restart now" under the Settings tabs (see [Restart from the UI](#5-check-and-start)).

Secrets are stored encrypted (AES-256-GCM) in the database under a key in
`/var/lib/mimamori/secret.key` (mode 0600, created on the first start). They are never shown
again, not even to the admin. **Back up `secret.key` with the database** (see [Backup](#7-backup-and-restore)):
without it the stored credentials cannot be read and have to be set again.

A credential set by the configuration takes precedence and is read-only in the UI, which says where it
comes from. To keep secrets out of the database, use the `*_file` keys, readable by the service only:

```sh
install -m 0640 -o root -g mimamori /dev/null /etc/mimamori/qbit.pass
printf '%s\n' 'your-qbittorrent-password' > /etc/mimamori/qbit.pass
```

then uncomment `password_file` in `[qbittorrent]` and restart. Environment variables
(`MIMAMORI_QBITTORRENT_PASSWORD`, ...) work the same way.

### Provisioning from a script

`secrets` and `settings` do what the **Settings** pages do, without a browser, for automation
(the deploy workflow calls them through `pct exec`). Run them as the service user, like every CLI
command. They write the same encrypted store, so a running service applies the change to its next run
without a restart.

```sh
mimamori secrets status [--json]
mimamori secrets set <key> --stdin | --file PATH [--if-missing] [--no-verify]
mimamori secrets clear <key>
mimamori settings get [<key>]
mimamori settings set <key> <value> [--if-missing] [--allow-mode-change]
```

- **Values never come from arguments** (they would show in `ps` and shell history): `secrets set` reads
  standard input or a file (one line; a trailing newline is dropped). Nothing prints a value, not
  `status`, not an error. `status` shows each key, set or unset, its source (`env`, `file`, `config`,
  `store`) and when and by whom it was last changed (`cli` for these commands, the user name for the UI).
- The checks are those of the UI: URL credentials must be http(s) URLs, values are one line of at most
  8 KiB, and an AniList token is verified with AniList and stored with its owner (`--no-verify` skips the
  network call). Every change is written to the audit log with `by: cli`.
- **Ensure semantics:** a re-run prints `unchanged` and exits 0. `--if-missing` never replaces anything
  already set; a credential that the configuration sets (environment, `*_file`, config file) counts as
  set and is reported `unchanged`, and so does a setting that is stored or, for a text, not empty.
  Without `--if-missing`, setting a credential that the configuration provides is an error, as in the UI.
- `settings` takes every setting by its dotted config-file key (`settings get` lists them with their
  value, `stored` or `default`, and whether it applies only after a restart): for example `base_url`,
  `library_root`, `download_dir`, `qbittorrent.url`, `qbittorrent.path_map` (`local=remote,...`),
  `anilist.client_id`, `schedule.track`. Scalars are written as in the environment (`15m`, `20GiB`,
  `true`), lists of strings comma-separated, tables and lists of tables (`client`, `sources`, `lists`)
  as JSON. Values are validated as the config file is, and a table is also checked as the start reads
  it: an unknown adapter type, a repeated name, a download client without a `url` are refused (exit 1,
  nothing stored). `settings get` prints the value the service uses ("(not set)" for an empty one); a key that the download preset
  (`gates.*`) or the ranking saved in the web UI (`preferences.*`) masks says so and names the page
  where it is changed, and `settings set` of such a key is refused with the same words (`--if-missing`
  leaves it). One stored row that does not decode never blocks the other keys: `settings get` flags it
  and `settings set <key> <value>` replaces it. `mode` is refused unless you pass
  `--allow-mode-change`. Settings live in the database (docs/adr/0006-simple-to-run.md §3): the config
  file holds only `data_dir`, `listen`, `auth.mode` and secrets; the first start imports any other key
  it sets once, and afterwards those keys are ignored with a warning (`doctor`, `config check`).

Pipe the value in, so that it never appears in a command line, also through `pct exec`:

```sh
printf '%s' "$QBIT_PASSWORD" | pct exec <ctid> -- su -s /bin/sh mimamori -c   '/usr/local/bin/mimamori secrets set qbittorrent.password --stdin --if-missing --config /etc/mimamori/config.toml'
```

Run CLI commands as the service user so files and the database get the right owner. Debian's
`su` resets `PATH`, so use the full path:

```sh
su -s /bin/sh mimamori -c '/usr/local/bin/mimamori config check'
```

### AniList login

Register an API client at <https://anilist.co/settings/developer> with the redirect URL
`https://anilist.co/api/v2/oauth/pin`, enter its id under **Settings, Lists**, then open
**Settings → AniList**, follow the authorize link and paste the token. It is checked with AniList and
stored encrypted; the token expiry is shown there. From the shell, a script can store a token with
`mimamori secrets set anilist.token --stdin`.
Alternatively point `anilist.token_file` at a file containing the token; it then takes precedence.

### Other list sites (frozen)

The Kitsu and MyAnimeList list adapters are kept and still work, but they are not actively
developed and not offered in setup (docs/adr/0006-simple-to-run.md §6). Their setup is documented
in [MORE-INTEGRATIONS.md](MORE-INTEGRATIONS.md), and an instance you already run keeps working on
**Settings, Lists → More integrations**.

### Several accounts (optional)

Any number of list accounts can feed one library, for example two AniList accounts, or AniList and
MyAnimeList. A show on several lists is one series and is downloaded once. A second AniList account is
a `[[lists]]` table with its own name and client ID; connect its token under **Settings, Lists**
(it is stored as `lists.<name>.token`, separately from the `[anilist]` account's):

```toml
[[lists]]
type = "anilist"
name = "partner"
client_id = "12345"
statuses = ["CURRENT", "PLANNING"]

[household]
progress = "min"   # "min": skip an episode only when every account has watched it; "max": when any has
```

When the accounts disagree, a show takes the status of the account that wants it most (watching, then
rewatching, planning, paused, completed, dropped), and the progress is the minimum (or maximum) over the
accounts with that status. An account that finished a show does not hold back one that is still watching
it. The series page shows each account's status and progress.

### Jellyfin (optional)

Refreshes Jellyfin's library when downloads complete. With `user` set (Settings, Library), what that
Jellyfin user played raises the AniList progress of the follow target at every list sync, forward only
([DESIGN.md](DESIGN.md) §1, "Media-server integration").

```toml
[[media_servers]]
type = "jellyfin"
url = "http://10.0.0.60:8096"
path_map = [{ local = "/mnt/anime", remote = "/media/anime" }]   # only if Jellyfin sees other paths
```

Create an API key in Jellyfin (Dashboard, API Keys) and enter it under **Settings, Library**
(`media_servers.jellyfin.api_key`), or set `api_key_file`. `doctor` ("media server jellyfin") tests it.

### Notifications

To be told what was downloaded or what needs attention, set one or more channels under
**Settings, Notifications** (and press its Test button), or as secrets from files (`notify.*_file`, see `config.example.toml`):
ntfy (`[notify.ntfy] url`), a Discord webhook (`[notify.discord] url`) or a generic JSON webhook
(`[notify.webhook] url`). The URLs are secrets, so in the config they can be put in files with
`url_file` (mode 0640, group `mimamori`). Send a test with the Test button on Settings, Notifications
(`/settings/notifications`).

The `on_*` switches choose the events: download added, completed, stalled or failed, series
needing attention, unidentified library files, and an AniList token that expires within 14
days. Delivery is asynchronous with retries; a failing channel is logged and never stops a run.
Dry runs send only the attention, unidentified and token events.

### SubsPlease feed (default, faster airing episodes)

SubsPlease publishes its own RSS feed a little before the episode shows up in nyaa's search, so
it is asked first in airing mode. An install with no `[[sources]]` has it on at 1080p, with nyaa
as the fallback; nothing needs to be set. To change the resolution or the request gap, configure
the sources yourself. An install that lists `[[sources]]` uses exactly those, so include a
SubsPlease table to keep it:

```toml
[[sources]]
type = "subsplease"
# resolution = "1080"        # 480, 720 or 1080: the feed is per resolution
# min_interval = "5s"        # gap between requests; the feed is also cached for 5 minutes
```

It has no credentials. It only lists the latest ~50
releases of the group, so it never replaces nyaa: backfill searches, other groups and the
seeder counts still come from nyaa (the feed has none, so the minimum-seeders rule does not apply to its
releases). A torrent both list is one candidate, the SubsPlease copy is kept and the pick's
reason reads `source: subsplease (airing feed, preferred over nyaa)`. If the feed fails, the
error is in the plan and nyaa's feeds are polled. `doctor` does not check it.

### Torznab indexers (Prowlarr / Jackett)

Prowlarr and Jackett turn the indexers you configured there, public sites and private trackers
with your own account, into Torznab endpoints. One `[[sources]]` table with `type = "torznab"`
per endpoint adds it to the search. You can add several: one per Prowlarr indexer, or Prowlarr's
or Jackett's aggregate endpoint. Nothing here needs Prowlarr unless you add a table.

**Add an instance.**

1. In Prowlarr, open the indexer and use *Copy Torznab Feed* (the URL looks like
   `http://prowlarr:9696/1/`; the number is the indexer's id). In Jackett use the *Copy Torznab
   Feed* button of the indexer, or the aggregate `…/api/v2.0/indexers/all/results/torznab/`.
   Copy the API key from Prowlarr (Settings, General) or the Jackett dashboard. The URL has no
   key and no query string; the service adds `/api` if it is missing.
2. Add the table to `config.toml` and restart the service (the list of sources is read at
   startup):

   ```toml
   [[sources]]
   type = "torznab"
   name = "prowlarr_nyaa"                 # stored with the releases; also the key's name
   url = "http://10.0.0.60:9696/1/"
   # categories = [5070]                  # default: what the indexer reports as anime, else 5070
   # min_interval = "2s"
   ```

3. Give it the API key. Under *Settings, Library* the instance appears as
   `sources.prowlarr_nyaa.api_key` (write-only, with the source shown, and a *Test* button), or
   set it from the environment of the service: `MIMAMORI_SOURCES_PROWLARR_NYAA_API_KEY=…` or
   `MIMAMORI_SOURCES_PROWLARR_NYAA_API_KEY_FILE=/etc/mimamori/prowlarr.key`. The key is read
   for every request, so a new one applies at once.
4. Press *Test*. It asks the indexer for its capabilities (`t=caps`: search modes, categories) and
   for one release with the key, so a wrong key or URL shows here.

**What it does.** The capabilities are discovered on the first request and again on *Test*. If the
indexer cannot do text search, only its latest feed is used. The planner asks an indexer when
nyaa (and AnimeTosho) leave a series' wanted episodes uncovered, and polls its latest feed
with the other feeds. Each instance has its own rate limit (`min_interval`) and its own share of
requests per run (fixed at 10), which does not use up the planner's query budget. Releases without
an info hash are skipped (the indexer's `infohash` attribute or its magnet link must give one).
A torrent more than one source lists is one candidate; the order is nyaa, AnimeTosho, then the
indexers, and the pick's reason names the source (`source: prowlarr_nyaa (indexer: …)`).

**The API key stays out of storage.** Prowlarr's and Jackett's download links are proxies that
carry the key. The stored link has it removed, and so has every link shown in the web UI or
written to the log. A release with a magnet link is added by it. For the others the service
fetches the torrent through the indexer with the key, when the release is added, and uploads
the file to qBittorrent. The key is sent to the URL configured above only. If the
indexer's URL changes, change it in `config.toml`: stored links work with the new one.

Troubleshooting: `credentials rejected` is a wrong or missing key (also when Prowlarr answers
HTTP 401); `blocked` is an HTML page where the feed should be (a login page, a reverse proxy);
a private tracker that Prowlarr cannot reach shows as an error of that indexer in the plan.
`doctor` does not check Torznab instances.

### qBittorrent on another host and `path_map`

mimamori checks for existing episodes on its own filesystem (`library_root`) but tells
qBittorrent where to save in **qBittorrent's** filesystem. `path_map` translates between them:
`local` is the path as seen in this CT, `remote` the same location as seen by qBittorrent.

```toml
[qbittorrent]
url = "http://10.0.0.50:8080"

# qBittorrent runs in Docker on 10.0.0.50 with /tank/anime mounted at /downloads/anime,
# and this CT has the same dataset at /mnt/anime:
path_map = [{ local = "/mnt/anime", remote = "/downloads/anime" }]

# qBittorrent on a Windows box that sees the share as a drive letter:
# path_map = [{ local = "/mnt/anime", remote = 'Z:\anime' }]

# qBittorrent in another LXC with the library mounted at /srv/anime:
# path_map = [{ local = "/mnt/anime", remote = "/srv/anime" }]

# Several mounts (the longest matching prefix wins):
# path_map = [
#   { local = "/mnt/anime",  remote = "/downloads/anime" },
#   { local = "/mnt/movies", remote = "/downloads/movies" },
# ]
```

If qBittorrent and this CT use the same path, leave `path_map` unset. Both sides must really
share the storage (same bind mount, NFS or SMB); `doctor` checks the mapping.

The `remote` side may use qBittorrent's own path syntax: POSIX (`/downloads/anime`), a Windows
drive (`Z:\Anime` or `Z:/Anime`) or UNC (`\\nas\media\anime`). Write Windows paths as TOML
literal strings in single quotes so the backslash needs no escaping (`'Z:\Anime'`, or `"Z:\\Anime"`
in double quotes). A drive-relative path such as `Z:Anime` is rejected. If qBittorrent reports a
Windows-style default save path but `remote` is POSIX-style (or the other way round), `doctor`
warns: that is almost always a wrong `path_map`.

### Incomplete downloads on a local disk (`download_dir`, optional)

Downloading a torrent straight onto an SMB/NFS library is slow and fragile: thousands of small
random writes, piece verification over the network, and a half-written file in the library if
anything stalls. With `download_dir` set, the client keeps the **incomplete** download on a local
disk and only the finished files reach the library:

```toml
download_dir = "/srv/anime-downloads"   # absolute; must not be inside library_root
```

What it means depends on who runs the download:

- **qBittorrent (the supported client).** Each torrent is added with `savepath` = the series folder
  (as now) plus `useDownloadPath=true` and `downloadPath` = `download_dir`, both translated through
  `path_map`. qBittorrent downloads into `download_dir` and moves the finished files to the series
  folder itself, so mimamori needs no access to `download_dir` at all and seeding continues
  from the library. This needs qBittorrent 4.4 or newer.
- **Another host (the usual setup, e.g. qBittorrent in its own LXC seeing the library as
  `/mnt/downloads`).** `download_dir` is then **qBittorrent's own local incomplete folder**, in
  qBittorrent's terms. If this CT cannot see that folder, give the path as qBittorrent knows it and
  leave it out of `path_map`: it is passed through unchanged.

  ```toml
  library_root = "/mnt/anime"
  download_dir = "/downloads/incoming"                       # a local disk of the qBittorrent host
  [qbittorrent]
  path_map = [{ local = "/mnt/anime", remote = "/mnt/downloads" }]
  ```

  `doctor` then warns that it cannot check the folder from here; that is expected. If the folder is
  shared with the CT (a mount) or mapped by a `path_map` entry, `doctor` checks permissions and free
  space. Make sure the folder exists and is writable for qBittorrent's user.
- **A client that cannot move finished files itself.** The torrent is added with `download_dir` as
  its save path, and once it completes mimamori copies the files into the series folder
  (written under a temporary name, size checked, renamed into place; nothing is overwritten; a
  failed copy is retried on the next pass). Here the folder must be visible to mimamori. The
  originals stay, so the torrent keeps seeding from the local disk; let the client remove finished
  torrents together with their files (ratio or time limit).

`doctor` creates a scratch file in `download_dir` to prove it is writable and warns below 20 GiB
free (fails below 1 GiB). A season batch can be 20 GB or more; size the disk for the downloads that
run at once.

**Interplay with `[organise]`.** The download folder is normally another file system than the
library, and a hard link cannot cross file systems. With `download_dir` set, `mode = "hardlink"`
therefore falls back to a copy (reported as "copied instead of linked") instead of failing. When
qBittorrent moves the finished files into the series folder first (the cases above), organise
works on the files in the library and hard links work.

With the Proxmox script you can give the CT a second volume for this: set `DL_DISK_GB` in
`deploy.env` (see [the scripted deploy](#scripted-deploy-library-on-a-host-folder-or-an-smb-share)). That helps only
if qBittorrent can use the folder (it runs in this CT, or shares the volume).

### Built-in torrent client (optional, instead of qBittorrent)

Without a torrent client of your own, mimamori can download itself: a `[client]` table with
`type = "embedded"` (see [OPTIONS.md](OPTIONS.md) for the options). It runs inside the service, so there
is nothing else to install. qBittorrent stays the better choice for a large seeding library.
It fits a CT sized like the one here (512 MB): 20 torrents at once took 55 MiB RSS (30 MiB anonymous) with no
OOM ([ADR 0003](adr/0003-embedded-torrent-engine.md#measured-in-a-512-mb-lxc)).

```toml
download_dir = "/srv/anime-downloads"   # recommended: downloads on a local disk, copied into the library
[client]
type = "embedded"
listen_port = 6881
```

- Torrents download into `download_dir` and are copied into the series folder when they finish; they
  seed from `download_dir` until `ratio` (1.0) or `seed_time` (a week) is reached, then are removed with
  their `download_dir` copy. Without `download_dir` they download straight into the series folder and
  the files stay when seeding ends.
- Peers on the internet reach the CT only if your router forwards TCP `listen_port` to it. Downloads
  work without, more slowly. `upnp = true` asks the router instead.
- The torrent list is in the database (backed up with it), the engine's piece database in
  `data_dir/embedded`. After a crash the torrents are verified once, which reads their data.
- The **Torrents** page (linked from the dashboard) shows what it is doing; `doctor` checks the data
  folder, the port and, when set, the proxy or the bound address.
- `run` while the service runs fails with "in use": the service owns the engine.
- `bind_interface` (every socket on a VPN interface) needs `CAP_NET_RAW`, which the unit drops. Add a
  drop-in (`systemctl edit mimamori`) with `CapabilityBoundingSet=CAP_NET_RAW` and
  `AmbientCapabilities=CAP_NET_RAW`, or use `bind_address` alone.

### Organising downloaded files (optional)

qBittorrent saves a release under its original name, for example
`[SubsPlease] Bocchi the Rock! - 05 (1080p) [ABCD1234].mkv`. To get consistent names in the library
without breaking seeding, turn on `[organise]`:

```toml
[organise]
mode = "hardlink"     # off (default) | hardlink | copy | move
template = "{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}"
```

When a download finishes, each episode file gets a second name from the template in the series
folder, e.g. `Bocchi the Rock! - S01E05 [SubsPlease][1080p].mkv`. Placeholders: `{title}`,
`{title_romaji}`, `{title_english}`, `{year}`, `{season}`, `{episode}` (or `{ep}`), `{group}`, `{res}`,
`{version}` and `{ext}`; `{season:02}` pads to a width. Empty values drop their brackets. The template
must contain an episode and `{ext}` and is a file name only (no `/`).

| Mode | What it does | Seeding |
|---|---|---|
| `hardlink` | A second name for the same data. No extra space. | Keeps working. |
| `copy` | A full second copy (written under a temporary name, then renamed). | Keeps working; uses twice the space. |
| `move` | Renames the file. | Would break it, so it is **refused** while the torrent is in qBittorrent. `move_remove_torrent = true` removes the torrent (files kept) first. |

**Hard links need the same file system and the same mount.** qBittorrent's download folder and the
library must be one file system seen through one mount: a hard link cannot cross file systems, bind
mounts of different datasets, or a network share boundary. The simplest layout is the one this
guide uses, where qBittorrent saves straight into the series folders under `library_root`
(the `path_map` above). If the link fails you get a `different file systems` error in the log and
the run report, the file keeps its original name, and the library still counts it; switch to
`mode = "copy"` or put both on one dataset. Network shares (NFS/SMB) and some FUSE file systems do not
support hard links at all.

Nothing is ever overwritten: if the target name belongs to a different file it is reported and
skipped. The scanner counts the two names of one file once (the original shows as ignored,
"hard link of …"), so episodes are not counted twice. Deleting one name leaves the other.

## 5. Check and start

```sh
su -s /bin/sh mimamori -c '/usr/local/bin/mimamori doctor'
```

`doctor` verifies the config, database, AniList token, nyaa.si, qBittorrent login, category,
path mapping and library access, and prints a fix for each failure. A fresh install with fake
credentials passes the config, database, nyaa and library checks and fails the AniList and
qBittorrent ones, which is expected until you fill them in. `doctor --json` prints the same
structure as `GET /api/doctor`; the exit code is non-zero when a check fails. Fix everything it flags, then:

```sh
systemctl restart mimamori
systemctl status mimamori
journalctl -u mimamori -f          # JSON logs
```

Check what would be downloaded with "Preview" on `/plan`. When the plan looks right, set `mode = "approve"` or `"auto"` and restart the service.

The unit restarts on failure (`Restart=on-failure`, 10 s delay) and is enabled for boot, so it
survives restarts, crashes and CT reboots. This was checked by `systemctl restart`, `kill -9`
and `pct reboot`.

**Restart from the UI.** A setting that applies after a restart (the download client, for one) shows
"Restart now" under the Settings tabs and under "Needs you" on the dashboard; "Finish setup" in the
setup wizard restarts by itself when one is pending, so the built-in client chosen there runs
without a manual restart. All of them use `POST /api/restart` (admin scope), which shuts the service down gracefully
and executes the binary again with the same arguments and environment. Where that is not possible
(Windows, or the executable cannot be found or started) the process exits with code `75`
(`EX_TEMPFAIL`) after the shutdown. A non-zero exit is a failure to systemd, so
`Restart=on-failure` brings the service back; a Docker restart policy (`restart: unless-stopped`,
`on-failure`) does the same.

### Unit hardening

`deploy/mimamori.service` runs as `mimamori` with `NoNewPrivileges`,
`ProtectSystem=strict` (only the state directory and the library are writable), `ProtectHome`,
`PrivateTmp`, `PrivateDevices`, an empty capability set, a syscall filter and restricted address
families. `systemd-analyze security` rates it 1.8 OK.

`ProtectKernelTunables` and `ProtectControlGroups` are deliberately left out: they remount
`/proc` and `/sys`, which an unprivileged CT without `nesting=1` refuses
(`status=226/NAMESPACE`). With nesting enabled you may add them in a drop-in.

### Functional smoke suite

`mimamori smoke` goes beyond `doctor`: it checks through the instance's API that the deployment
actually works on the real setup, and is what the deploy workflow runs after each release. It can run
from any machine that reaches the instance (the deploy runner, your desktop); it needs no access to the CT.

| Check | Passes when |
|---|---|
| connections | every `doctor` check passes (a WARN or SKIP warns unless `--allow`ed; a FAIL fails) |
| list | AniList's own list (asked directly with your AniList token, for `anilist.statuses`) equals the series of the app; no series of the last successful run is gone |
| library | after the plan's incremental scan, the identified ratio is at least the baseline's minus `--tolerance`, the episodes on disk did not drop by more than 10 %, and no more than `--max-growth` new series need attention or folders are unmapped (the new ones are listed) |
| plan | a dry plan preview (with an AniList sync) finishes within `--plan-timeout` and scanned; no pick covers an episode that is on disk, downloading, removed, skipped or blocked, or held by a gate; at most `--max-wanted` episodes are wanted; picks follow the gates and the group priority; the query budget holds |
| pages | the main pages and the busiest series page load (5 loads each, median): fails above 2× the baseline time and 300 ms, warns above 1.5×; with no baseline time a page fails above 1 s |
| canary | the self-generated tracker-less test torrent (real picks are disabled until they are proven to add stopped) goes through the dispatcher **stopped** (uploaded as a `.torrent`, stopped explicitly and verified), tagged and categorised `mimamori-canary`, into `<library>/.mimamori-canary/<series folder>` through `path_map`; qBittorrent lists it there, stopped, with nothing downloaded; it is removed with its data in the same request |
| idempotency | a second canary passes, and downloads, approvals, the library counts and the mode are unchanged |

**It never changes `mode`**, writes no download, ledger or approval rows, and leaves no torrent or
file. The plan preview is recorded in the run history like any preview. qBittorrent keeps the category and the
tag `mimamori-canary` (empty) after the first run; it cannot delete categories by itself.

1. Create an API token named `smoke` with scope `admin` under **API tokens and agent access** on Settings, System (`/settings/system`). It is shown
   once; only its hash is stored. Save it to `~/.config/mimamori/smoke.token` with mode `600`.

2. Optionally put an AniList token of the list's user in a second 0600 file, so the list check counts the
   list on AniList itself (without it the list is only compared with the baseline, and the check warns).

3. Run it. The baseline is a file on the runner side; `--update-baseline` rewrites it only when nothing
   failed:

   ```sh
   SMOKE_TOKEN_FILE=~/.config/mimamori/smoke.token \
   SMOKE_ANILIST_TOKEN_FILE=~/.config/mimamori/anilist.token \
   mimamori smoke --baseline ~/.local/state/mimamori/smoke-baseline.json --update-baseline \
     --json smoke-report.json --qbit-root /mnt/downloads http://192.0.2.23:8085
   ```

It prints a pass/warn/fail table with the details of every check that did not pass, writes the report to
`--json`, and exits 1 when a check failed. `--qbit-root` is the library root as qBittorrent sees it; the
canary's save path must lie below it. `--allow 'free space'` lets a doctor check warn, `--no-canary` skips the
canary. The canary uses `POST /api/debug/canary`. Revoke the token on the page that
created it. `mimamori smoke --quick <url>` runs only `GET /healthz`,
`GET /api/status` and `GET /api/doctor` (same `--token-file` / `SMOKE_TOKEN`): it exits 0 when all three answer and
the doctor reports no failed check, else 1 with a one-line reason naming the endpoint; use it as a fast post-deploy
probe. The plan, decisions and canary checks use the debug API and fail (not skip) when the instance does not
answer them.

## 6. Reverse proxy (optional)

The service listens on `listen` (default `0.0.0.0:8085`). Set `listen` to a loopback address and put TLS
in front, or set `listen = "0.0.0.0:8085"` only on a trusted LAN. The threat model
([DESIGN.md](DESIGN.md#threat-model)) assumes a LAN-only instance; a proxy that reaches it from the
internet needs at least auth mode `password` and TLS.

The API needs authentication (`[auth]`, [API.md](API.md#authentication)). Set the admin password
once and, for scripts, create a token under **API tokens and agent access** on Settings, System (`/settings/system`). A new token may only read
unless you give it more: scope `act` (search, grab, approve) or `admin` (settings, credentials, tokens):

```sh
su -s /bin/sh mimamori -c '/usr/local/bin/mimamori user set-password'
```

A known password is changed in the web UI: Settings, System, **Change password** (the current
password, then the new one twice). It signs out every other browser. A forgotten password: see
[Forgotten password](#forgotten-password).

Behind a proxy:

- **Login.** Keep `mode = "password"`. Set `base_url` to the proxy's `https://` address so that
  the session cookie gets `Secure`; forwarded headers are not read, so login rate limiting sees
  every client as the proxy and they share one lockout. The proxy must pass the original `Host`
  (the snippets below do), since requests whose `Origin` differs from `Host` are refused. A proxy
  that signs users in itself (Authelia, Authentik, ...) can sit in front; the service still asks
  for its own password.
- **`mode = "none"`** only on a loopback `listen` (e.g. a proxy on the same host); it is refused
  otherwise. Use `password` when the proxy is on another host. In this mode a request whose
  `Host` is not a loopback name or address, the listen address or the host of `base_url` is
  refused (403), so set `base_url` to the proxy's address; a browser's cross-origin POST is
  refused too. Settings, System, "Require a login" switches such an instance to `password`: it
  sets the admin password and writes the file `login-required` into the data folder, which keeps
  the login on across restarts whatever the config file says. To switch it off again, on the
  server: delete `login-required`, keep `auth.mode = "none"` (loopback `listen` only) and restart
  the service. The web UI cannot switch it off.

Caddy:

```
anime.example.lan {
	reverse_proxy 127.0.0.1:8085
}
```

nginx:

```nginx
server {
    listen 443 ssl;
    server_name anime.example.lan;
    # ssl_certificate / ssl_certificate_key ...

    location / {
        proxy_pass http://127.0.0.1:8085;
        proxy_set_header Host $http_host;
    }
}
```

If the proxy runs on another host, change `listen` to the CT's LAN address and restrict access
there.

### Forgotten password

Choose "Forgot the password?" on the login page (`/login/reset`), then "Make a setup code". The
code is written to the service's log (a `WARN` line: `journalctl -u mimamori`, `docker
logs`) and to the file `setup-code` in `data_dir`, never to the page; it works for 30 minutes. Enter
it with the new password twice. Every other browser is signed out, and the code is spent. While a
code still works, asking again makes no new one.

On the server, `user set-password` (as above, as the service user; on Docker through `docker exec`)
does the same without the browser. It also ends every session.

## 7. Backup and restore

State is the config directory, one SQLite database in `data_dir` (WAL mode) and the key of the
secret store, `data_dir/secret.key`: the credentials set in the web UI cannot be read without it.
The application makes consistent backups itself, while the service keeps running. In the web UI,
Settings, System, Backup has **Back up now** (with or without secrets) and lists the backups in the backup
folder (name, time, size, path, whether it holds secrets); backups are not downloadable through the browser.
On the command line:

```sh
mimamori backup                       # to <data_dir>/backups/<version>-<UTC time>/
mimamori backup --to /mnt/nas/anime-backups
mimamori backup --include-secrets     # also secret.key and the *_file secrets
```

The database is copied with SQLite's `VACUUM INTO` (a consistent snapshot even while the service writes),
the config file is copied next to it, and `meta.json` records the app version, the schema version and the
time. The layout follows `deploy.sh`'s backups (`data/`, `etc/`), without the binary.

**Without `--include-secrets`, `secret.key` and the `*_file` secrets are not copied**, and inline secrets
(`password = ...`, `token = ...`, the notification URLs, and any key named or ending in `_password`,
`_token`, `_secret` or `_key`, such as `api_key` or `proxy_password`) are removed from the config copy. Such a backup is
safe to keep anywhere, but the credentials stored by the web UI cannot be restored from it: enter them
again (or keep `secret.key` safe separately). With `--include-secrets` the backup holds everything and must
be protected like the config itself (the directory is mode 0700). Settings that come from `MIMAMORI_*`
environment variables are not part of a backup.

Restoring stays on the command line: it replaces the database the service has open. To restore, stop
the service first:

```sh
systemctl stop mimamori
mimamori restore /var/lib/mimamori/backups/v0.1.0-20261101T030000Z
systemctl start mimamori
```

`restore` refuses while something answers on `listen`, while the database has a leftover write-ahead log
(the service is running, or it crashed: `--force` accepts the latter), and when the backup's schema is newer
than the binary supports. Before it changes anything it keeps the current state in a
`pre-restore-<version>-<time>` backup next to the others (restorable the same way): the database with
every committed row (also those only in the write-ahead log), `secret.key` and the secret files the restore
replaces. When the current database is damaged and cannot be read, the restore still runs: that backup then
holds a raw copy of the database files (with `-wal` and `-shm`) instead of a restorable snapshot, and
`restore` prints a warning saying so. Restored files keep the owner of the file they replace (of `data_dir` when there was none); run as
root to change owners, otherwise `restore` refuses with the user to run as. It restores the
database, `secret.key` and the `*_file` secrets if the backup has them (otherwise the current `secret.key` is
kept), and leaves the config file alone unless you pass `--with-config`. To move to a new machine, install,
then `restore --with-config` and add any secrets the backup does not hold.

Scheduled backups run inside `serve` and are off by default (Settings, System, Backup, or the config file):

```toml
[backup]
enabled = true
dir = "/var/lib/mimamori-backups"   # default <data_dir>/backups; a different disk is better
interval = "24h"
keep = 7                                    # only scheduled backups are removed, never those made by hand
include_secrets = false
```

The first scheduled backup comes one `interval` after the newest scheduled one, so a restart does not add
one. The systemd unit can write to `data_dir`, so the default directory works; for another `dir` it must be
writable by the service user (and listed in `ReadWritePaths`).

### Proxmox `vzdump`

The library bind mount of the scripted deploy is not part of a snapshot or `vzdump` (the script creates it with `backup=0`), see [Backup and rollback](#backup-and-rollback-scripted-deploy). Use the commands
above from the host instead, and let `vzdump` or your file backup pick the result up:

```sh
pct exec <ctid> -- su -s /bin/sh mimamori -c '/usr/local/bin/mimamori backup --to /var/lib/mimamori/backups'
```

On a CT without the bind mount, `vzdump` of the CT covers config, database and key too; the application
backup is the one that is consistent while the service runs. The library itself is not part of any of this; back it up on the host. Alternatively,
stop the service and copy the `.db` file with its `-wal`/`-shm` files, `secret.key` and
`/etc/mimamori`.

## 8. Upgrade

Re-run the installer with the new binary. It replaces the binary atomically, refreshes the unit,
keeps your config and data, and restarts the service:

```sh
pct push 200 dist/mimamori-linux-amd64 /root/mimamori
pct exec <ctid> -- sh /root/install.sh --binary /root/mimamori
```

It prints `Upgraded: <old> -> <new>`. Database migrations run automatically at startup. Take a
backup first when crossing a release that mentions a schema change. Roll back by installing the
previous binary the same way. The scripted deploy does both for you: see
[Backup and rollback](#backup-and-rollback-scripted-deploy).

## 9. Uninstall

Take a backup first if you may want the instance back (section 7): keep the backup directory (it holds
the database, the config and, with `--include-secrets`, the secret key) somewhere outside the folders
removed below. A later install restores it with `mimamori restore DIR --with-config`, `DIR` being
the dated folder the backup created (`<version>-<time>`). The library and the
torrents in the download client are not touched by any of these steps.

**systemd (LXC install script).** As root in the CT:

```sh
mimamori backup --to /root/mimamori-backup --include-secrets   # optional, see above
systemctl disable --now mimamori
rm -f /etc/systemd/system/mimamori.service
rm -rf /etc/systemd/system/mimamori.service.d
systemctl daemon-reload
rm -f /usr/local/bin/mimamori
rm -rf /etc/mimamori          # config.toml and *_file secrets
rm -rf /var/lib/mimamori      # database, secret.key, backups/ (unless backup.dir is elsewhere)
userdel mimamori; groupdel mimamori     # if nothing else uses them
```

On Alpine (OpenRC) the service lines are `rc-service mimamori stop`,
`rc-update del mimamori default` and `rm -f /etc/init.d/mimamori`; the rest is the same
(`deluser mimamori`, `delgroup mimamori`). The whole CT can also go: `pct destroy 200` on the host removes
it with its data, but not the library on the host's bind mount.

**Docker compose.** In `deploy/`:

```sh
docker compose exec mimamori mimamori backup --to /data/backup-keep --include-secrets
docker compose cp mimamori:/data/backup-keep ./mimamori-backup   # optional, see above
docker compose down                   # stops and removes the containers, keeps the volumes
docker volume rm deploy_adl-data      # the database and secret key: only once the backup is safe
docker image rm ghcr.io/pnakoryn/mimamori:latest
```

`docker compose down -v` removes the volumes of the compose file in one step, qBittorrent's
`qbit-config` too. The volume names carry the compose project name (the folder, `deploy` by default):
`docker volume ls` shows them.

## Releases

Pushing a `v*` tag runs `.github/workflows/release.yml`. It tests, builds the linux amd64 and arm64
binaries with the tag as version, writes `SHA256SUMS`, and publishes a GitHub release. Its notes are the
tag's section of `CHANGELOG.md`, followed by the commits since the previous tag. The assets are:

- `mimamori-linux-amd64`, `mimamori-linux-arm64`
- `SHA256SUMS` (`sha256sum` format, so `sha256sum -c SHA256SUMS` works after download)

**From a release PR (normal case).** A `release/vX.Y.Z` PR updates the changelog. Merging it
runs `.github/workflows/release-tag.yml`: it tags `vX.Y.Z` on the merge commit and starts
`release.yml` for that tag (a dispatch, because GitHub runs no workflow for a tag pushed with
`GITHUB_TOKEN`). It checks out no code. Merging the release PR is the decision to
ship. Check the Dockerfile build (below) before merging it.

The same workflow's last step builds the container image without Docker (crane, pinned by version and
sha256) and pushes `ghcr.io/pnakoryn/mimamori:<tag>` (a linux/amd64 + linux/arm64 index) and
`:latest`, logged in as the workflow's actor with `GITHUB_TOKEN` (`packages: write`). Release checklist: the
owner checks the first tag run's image step and makes the new `mimamori` package public (GitHub creates a
package private).

**By hand.** To cut a release (maintainers), from an up-to-date `main` whose CI is green:

CI does not build the image from the Dockerfile, so first check that it builds, on a host with Docker:

```sh
docker build -t mimamori:release .
```

Add the tag's section to `CHANGELOG.md` (the release notes come from it), then tag:

```sh
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

The workflow uses the built-in `GITHUB_TOKEN` with the job's `permissions:` (`contents: write` for the
release and its assets, `packages: write` for the image). No
personal access token is needed.

If the workflow fails after the release was created, delete that release on GitHub (Releases, or
`gh release delete <tag>`) before re-running, because a second create for the same tag fails.

## Alpine

`install.sh` detects Alpine and installs an OpenRC service (`deploy/mimamori.openrc`
-> `/etc/init.d/mimamori`, logs in `/var/log/mimamori.log`). Everything else is
identical, except that you use `rc-service mimamori status|restart` instead of
`systemctl`. The Alpine path is checked with `shellcheck` and `sh -n` but was not run on a live
Alpine CT.

## Troubleshooting

| Symptom | Fix |
|---|---|
| `status=226/NAMESPACE` | A sandbox option needs `nesting=1`; do not add `ProtectKernelTunables`/`ProtectControlGroups` without it. |
| `library_root ... is not an existing directory` | The `mp0` bind mount is missing or the CT was not restarted after adding it. |
| `permission denied` creating folders | Fix the host-side ownership (step 2); `doctor` reports whether the library is writable. |
| Service writes to a library outside `/mnt/anime` fails with `read-only file system` | Install with `--library /path` or add `ReadWritePaths=/path` in `/etc/systemd/system/mimamori.service.d/`. |
| `mimamori: not found` under `su` | Use `/usr/local/bin/mimamori`. |
