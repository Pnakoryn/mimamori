# ADR 0006: Simple to run

- **Status:** accepted

## Context

mimamori is a personal service: one user, one home server. Two things make such a service hard to
run:

1. **Integrations and options for setups a single user does not have.** Reverse-proxy header auth, a
   Prometheus endpoint, several rate-limit buckets, a diagnostics mode switch or a media-server
   watched gate each add a layer to configure and test, for a need a household does not have.
2. **A setting that can live in several layers.** Defaults, a config file, `MIMAMORI_*` env and values
   stored by the UI, each winning in a different order, make it unclear where a value comes from, and
   force the UI to say "set in the config file" for what it cannot edit. A first start should not need
   a file at all.

The building blocks: `serve` starts without a config file when `--config` is not given
(`loadConfig` in `cmd/mimamori/main.go`); a setup code (`internal/web/setup.go`) guards the
unclaimed instance; secrets live in an AES-GCM vault in the database under `data_dir/secret.key`,
and a secret set by the configuration (`*_file` key, inline value or env) wins and locks the UI
field.

## Decision summary

| Topic | Decision |
|---|---|
| Zero config | No file is needed. data_dir defaults per platform, listen defaults to `0.0.0.0:8085`, and the library folder is a setup step (§1). |
| Setup code | Kept in memory and in `data_dir/setup-code` (0600). There is one code per process start, and it is valid until the admin password is set or the process exits. It is required on every listen address, loopback included (§2). |
| Bootstrap keys | Only `data_dir`, `listen` and `auth.mode` come from env or the file. Secrets may come from env or `*_file` for Docker. Every other setting lives in the database (§3). |
| Settings store | One typed settings store in the database (§3.3). |
| Seeding from the file | The non-bootstrap keys a file or env sets are stored once, when a command first opens the database. The file is never rewritten; later edits of a seeded key in the file are ignored with a warning (§4). |
| Restart | `POST /api/restart`. The service shuts down gracefully, then re-execs itself on Unix. On Windows, or when exec fails, it exits with code **75** (§5). |
| Integrations | Core: AniList, qBittorrent, built-in client, SubsPlease, nyaa, Torznab. Frozen under "More integrations": MAL, Kitsu, Transmission, Deluge, AnimeTosho. There are no build tags (§6). |
| Sources | SubsPlease is on by default and asked first. nyaa is the fallback for everything else (§7). |
| Out of scope | `/metrics`, a media-server watched gate, Plex, auth mode `header`, read and write rate-limit buckets, a diagnostics toggle (§8). |
| Deployment | Local binary, Docker image and Proxmox LXC are all first-class, documented in that order. Release CI publishes the image (§9). |
| Keep it simple | A review checklist item: every new option, layer or integration needs a reason a single user on a home server has (§10). |

## 1. Zero config

`mimamori serve` with no flag, no env and no file starts, serves the setup wizard, and does
nothing else until setup is complete.

### 1.1 data_dir

The first match wins:

1. `MIMAMORI_DATA_DIR`, then `data_dir` in the config file.
2. **Container image:** the image sets `MIMAMORI_DATA_DIR=/data`. The binary does not try to detect
   containers; the image's env is the default.
3. **System service:** `$STATE_DIRECTORY` when set (systemd sets it from
   `StateDirectory=mimamori`, which gives `/var/lib/mimamori`). Otherwise
   `/var/lib/mimamori` when the process runs as root. The OpenRC script exports
   `MIMAMORI_DATA_DIR=/var/lib/mimamori`, because the service does not run as root.
4. **Otherwise** (a user running the binary): `$XDG_DATA_HOME/mimamori`, or
   `~/.local/share/mimamori` when `XDG_DATA_HOME` is unset. On Windows:
   `%LOCALAPPDATA%\mimamori`.

The directory is created with mode 0750 if it is missing. The log names the chosen directory and the
rule that picked it ("data folder /home/u/.local/share/mimamori (default for a user)").

### 1.2 listen

The default is `0.0.0.0:8085`, so the UI can be reached from the LAN without a config. Behind a
loopback-only listen the setup code (§2) and auth mode `none` (§3.2) work as described there.

### 1.3 The config file

It is optional. It is read from `--config`, then `MIMAMORI_CONFIG`, then
`/etc/mimamori/config.toml` if that file exists, so a packaged service finds it without a flag. A
missing file is an error only when it was named explicitly with `--config` or `MIMAMORI_CONFIG`.

### 1.4 The library folder

`library_root` is not needed to start. The setup wizard asks for it, with a preview of the folders it
finds, and stores it in the database. Until it is set, setup is not complete, so no run is scheduled.

## 2. The setup code

- **When:** at the start of `serve`, if `auth.mode = password` and no admin password is stored. With
  mode `none` there is no code and no password.
- **Where:** in memory, and in `data_dir/setup-code` (mode 0600, one line). It is printed in a `WARN`
  log line and on stdout, so it shows up in `journalctl`, in `docker logs` and on a terminal. The file
  is there for a headless install where the log has rotated.
- **Lifetime:** one code per process start. A restart makes a new one and overwrites the file. The
  code has no time limit: it only matters while the instance is unclaimed, and a time limit would
  force a restart on anyone who comes back to finish setup later. Setting the admin password (in the
  wizard or with `mimamori user set-password`) invalidates it at once and deletes the file. A
  start with a password stored makes no code.
- **What it guards:** while no admin password exists, only `GET /setup` and the step-1 `POST` answer
  without a session. That step needs the code. `GET /setup` shows step 1 only, whatever `?step=`
  says. A step-1 post without a session that finds a password set meanwhile answers 409 and
  stores nothing, `base_url` included. Every other page redirects to `/setup`, and `/api/*`
  answers 401. `/mcp` needs a bearer token, as always (ADR 0005 §4).
- **Wrong code:** 403. It counts towards the login lockout of the client address (5 failures in 15
  minutes, as for logins). The code is compared in constant time. 60 random bits plus the lockout put
  guessing out of reach.
- **Loopback listens:** the code is required there too. A reverse proxy on the same host makes a
  loopback port reachable from anywhere, and other local users can reach it as well, so "only
  loopback" says nothing about who is asking. Anyone who wants no login at all on a loopback-only
  instance sets `auth.mode = none` (`make dev` does that).
- **Password reset**: a forgotten password is reset in the browser with a fresh setup code,
  the same proof of access as the first password. "Forgot the password?" on the login page leads
  to `/login/reset`; "Make a setup code" writes a new code to the log and the file, never to the
  page. That code works for 30 minutes; while it does, asking again makes no new one, so a stranger
  cannot replace the owner's code. The right code with the new password twice stores it, ends
  every session, spends the code and signs the browser in. Wrong codes count towards the same
  lockout; the reset is same-origin only. The reset code is only accepted while a password exists
  and the wizard's only while none does, so one code never serves both. `user set-password` stays
  as the server-side alternative.

## 3. One home per setting

### 3.1 The classes

| Class | Keys | Where it is set | Applies |
|---|---|---|---|
| Bootstrap | `data_dir` | env, file | at start (§5) |
| Bootstrap | `auth.mode` | env, file | at start |
| Bootstrap with a stored value | `listen` | env or file override the value stored in the UI | at start (§5) |
| Secret | every vault credential (`[anilist] token`, `[qbittorrent] password`, notify URLs and tokens, list and source keys) | the UI (vault), or env/inline/`*_file` for Docker | live |
| Setting read at start | the restart keys (`restartKeys` in `internal/config/settings.go`): `[client]`, `[[sources]]`, `[metadata]`, `[[lists]]`, `[[media_servers]]`, `[nyaa]`, `[animetosho]`, `[api]`, `[auth]` (session TTL, cookie and lockout values), `[backup]`, `qbittorrent.path_map`, `qbittorrent.category` | the UI (and the `settings` CLI) only | after a restart (§5) |
| Setting | everything else: `library_root`, `folder_template`, `download_dir`, `min_free_space`, `mode`, `base_url`, `[anilist]` client ID and statuses, `[qbittorrent]` URL and username, `[household]`, `[preferences]`, `[planner]`, `[dispatch]`, `[schedule]`, `[organise]`, `[notify]` switches, `[approval]`, `[upgrades]`, `[gates]` | the UI (and the `settings` CLI) only | live |

Why these three bootstrap keys:

- `data_dir` holds the database, so it cannot be stored in it.
- `listen` is stored like other settings, so the UI can change it. An env or file value wins, so
  a container can pin it and a wrong value can be fixed without a working UI. The UI then shows the
  field locked with its source, as it does for secrets.
- `auth.mode` stays out of the UI on purpose. Turning the login off must need access to the host, not
  one click from someone holding a session. Turning it **on** is allowed in the UI: Settings,
  System, "Require a login" sets the password and writes the marker `login-required` into
  `data_dir`; while it exists the mode is `password` whatever `auth.mode` says. Off is a host
  step: delete the marker, `auth.mode = "none"`, restart.

A secret from env or `*_file` wins and locks its UI field. That is the Docker-secrets path, and it is
the one exception to "one home", for secrets only.

### 3.2 Auth mode `none`

`none` is for loopback-only instances (`make dev`, or a reverse proxy on the same host that does its
own login). `serve` refuses to start with `auth.mode = none` on a non-loopback listen and says to use
`password` (fail closed). "Loopback" means every address `listen` resolves to is in `127.0.0.0/8` or
is `::1`. `0.0.0.0` and `::` are not loopback. The only modes are `password` and `none`; any other
value fails to load.

### 3.3 The settings store

- One row per key in the `settings` table, holding the JSON value. A key without a row has its
  built-in default, so a later change of a default reaches every install that never set that key.
- One Go table lists every key with its type, default, validation and whether it applies live or
  needs a restart. The web forms, the `settings` CLI, the MCP admin tools and the seeding (§4) all go
  through it. That is one parser per key, so there is no second path that skips validation.
- Runs and the scheduler read the store at the start of each job, so a change applies at the next job
  without a restart.
- `config.Config` keeps only the bootstrap keys and the secret sources. The settings are a
  `settings.Values` read from the store.

### 3.4 Env and file keys after seeding

A file or `MIMAMORI_*` value of a non-bootstrap, non-secret key is never applied after seeding
(§4). At each start, `serve` logs one `WARN` naming every such key ("config.toml sets download_dir,
qbittorrent.path_map; these are stored in the database and set in Settings; remove them from the
file"). `doctor` and `config check` show the same list as a warning, not a failure. An unknown key
fails to load.

## 4. Seeding settings from the file or env

A file or env can preset settings, which suits Docker and scripted installs.

- **When:** the first time any command opens the database read-write, before it reads a setting.
  That covers `serve` and also `scan` or `doctor`, so every command sees the same values. It runs in
  one transaction with the marker. If a value fails validation, the whole seeding is rolled back and
  the command stops with the key and the reason. A half-seeded database is never stored, and the next
  start tries again.
- **Which keys:** every non-bootstrap, non-secret key that the file or the env sets explicitly
  (TOML `MetaData.IsDefined`, and the env keys `applyEnv` touched). Keys left at their defaults are
  not stored (§3.3).
- **Once per database:** the marker is the settings row `config.imported`, holding `{at, source (path
  or "env"), sha256 of the file, keys}`. If the marker exists, nothing is seeded. A start with no file
  also writes the marker, with no keys.
- **Never touches the file.** The file is left as it was, so `restore --with-config` stays
  meaningful.
- **Reported:** one `INFO` log line listing the stored keys, never their values. One `audit_log`
  entry (action `config.import`, actor `system`, argument: the key names). A dashboard notice
  ("Imported 9 settings from /etc/mimamori/config.toml. They are set in Settings; you can
  remove them from the file"), which goes away once dismissed or once the file no longer sets them.
- **Later edits:** a later change of a seeded key in the file or the env is ignored, with the
  warning of §3.4. The owner edits the key in Settings.

## 5. Restart from the UI

`listen`, a changed bootstrap key in the file or env, and the restart keys of §3.1 (`restartKeys` in
`internal/config/settings.go` is the source of truth) need a restart: the pipeline, its adapters and
the HTTP server are built from them at start. Every other setting applies live. The download client
(`client`) stays a restart key on purpose: the built-in client is a torrent engine in this process,
and swapping engines in a running service is risky for little gain.

- **Route:** `POST /api/restart`, admin scope, audited (`service.restart`). It answers `202` and then
  starts the restart. The Settings → Server card shows a Restart button. While the
  `listen` in force differs from the stored one, or a restart setting differs from the one in force
  (the file is read again when the page loads), every Settings page shows an `info` notice with
  "Restart now". After a confirmed click, the UI polls `/healthz` and reloads, at the new address if
  `listen` changed. The setup wizard's last step shows the same Restart button while a restart is
  pending ("The download client you chose starts after a restart." when the client changed), and no
  button otherwise.
- **data_dir is not edited in the UI.** Changing it means moving the database and the key file. That
  is done on the host: stop, move, set `MIMAMORI_DATA_DIR` or the file key, start. The card shows the
  directory in force and the rule or source that set it.
- **Before it restarts,** a new `listen` is test-bound (`net.Listen`, then close). If the address
  cannot be bound, the request answers 400 and nothing restarts, so the UI cannot lock itself out.
- **Sequence:** the same graceful shutdown as on SIGTERM: stop the scheduler, let a running run finish
  within the grace period, shut the HTTP server down, close the built-in client (its torrents
  pause) and the database. Then, on Unix, `syscall.Exec(os.Executable(), os.Args, os.Environ())`.
  Go opens descriptors close-on-exec, so the listener and the database do not leak into the new
  process. The PID stays the same, which suits systemd (`Type=simple`) and PID 1 in Docker. If the
  binary was replaced on disk (an upgrade), the new one starts. That is intended.
- **Exit code 75** (`EX_TEMPFAIL`): on Windows, and on Unix when `os.Executable` or `Exec` fails, the
  process exits with 75 after the shutdown, and the supervisor starts it again. systemd
  `Restart=on-failure`, Docker `restart: unless-stopped` and Windows service wrappers set to "restart
  on exit" all do. DEPLOY.md documents the code. No Windows binary is shipped; the code is defined so
  that a Windows build behaves.
- **Tests** inject the exec function and assert the shutdown path and the arguments.

## 6. Integration tiers

- **Core:** AniList (list, OAuth and list write), qBittorrent, the built-in client, SubsPlease, nyaa and
  Torznab. These are offered in setup, documented in the main docs, tested live where a live test
  exists, and developed.
- **More integrations (frozen):** MyAnimeList, Kitsu, Transmission, Deluge and AnimeTosho.
  - They stay in the repository and compiled in, with their conformance suites in `make test`. There
    are no build tags, because a tag would make a build nobody runs.
  - They are not offered in setup, and they are not in the README, DESIGN.md §1, DEPLOY.md or the
    quick start. Their docs are in `docs/MORE-INTEGRATIONS.md`, which states this policy.
  - They are listed under Settings, Lists → "More integrations (not actively developed)", in a
    collapsed section.
  - They get no new features. A refactor that breaks their conformance tests is fixed as part
    of that refactor: their interfaces move with the core.
  - When an upstream change breaks one (an API change, a removed endpoint), it is deleted, not fixed:
    an issue, the removal, a migration that disables stored instances, and a decision record. A stored
    instance of a deleted adapter shows on Connections as "removed integration" and is used by no run
    (fail closed).

## 7. Sources: SubsPlease first, nyaa as fallback

- A fresh install (no sources stored or seeded) has two sources: **SubsPlease (1080p)**, asked
  first in the feeds stage, and **nyaa**.
- nyaa serves everything SubsPlease cannot. SubsPlease only has a latest-releases feed and no search,
  so nyaa covers backfill and batches, other groups, dubs and every text query.
- Sources that are stored or seeded are used as they are.
- Torznab is a core source that the user adds. AnimeTosho is frozen (§6).

## 8. Out of scope

A key for any of these is an unknown key and fails to load (`config check` and `serve` name it).

| What | Why | Notes |
|---|---|---|
| A Prometheus `/metrics` endpoint | A personal service has no Prometheus. The Activity page shows the runs. | |
| A media-server watched gate, Plex | Jellyfin's own AniList plugin updates the list, which drives what is wanted. | A file deleted without updating the list is downloaded again; that is accepted. `upgrades.skip_watched` reads the list progress, not a media server. A Jellyfin server (`[[media_servers]]` `type = "jellyfin"` with its API key) is supported for two things: the library refresh after a download, because Jellyfin's real-time monitoring misses new files on SMB/NFS, and raising the list progress from what its configured `user` played (DESIGN §1); it never holds a download back. |
| Auth mode `header`, `trusted_proxies`, `user_header` | One user needs one password. | `X-Forwarded-*` is not read. The client address is the connection's, so behind a proxy every client shares one lockout. `cookie_secure = "auto"` sets `Secure` when the connection is TLS or `base_url` is `https://`. |
| Read and write rate-limit buckets | Tokens belong to the owner. Only outbound calls (searches that hit nyaa and other sites) need a limit, to protect the sources. | The outbound bucket: 6/min per token. |
| A diagnostics toggle | A toggle would hide pages that are needed exactly when something goes wrong. | Diagnostics is a section reached from the footer. Engine details on normal pages sit in collapsed `<details>`. `/api/debug/*` is always served, with admin scope (ADR 0004 §2, §3). |
| A separate smoke script or CT backup script | `mimamori smoke` and `pct snapshot` do it. | Where the storage has no snapshots, `mimamori backup`. |

## 9. Deployment

- **Local binary, Docker image and Proxmox LXC are all first-class.** The docs present them in that
  order: local first, as the quick start (download, run, open the URL in the log, enter the code),
  then Docker, then Proxmox.
- **Docker:** the image needs no config file. `CMD` is `serve`, the `/config` volume is optional
  (only for `*_file` secrets), and `compose.yaml` sets only bootstrap keys and secrets in its env. The
  release workflow builds and pushes a multi-arch image (amd64 and arm64) with the version tag and
  `latest`.
- **Proxmox:** `install.sh` and the deploy scripts write no settings into a config file; only
  bootstrap keys belong there.

## 10. Keep it simple

`CONTRIBUTING.md` has a review checklist with a "Keep it simple" item: a new option, layer or
integration needs a reason a single user on a home server has. "Someone might want it" is not a
reason, and neither is "a larger deployment would need it". A setting that a good default can replace
is replaced by the default.

## Consequences

- A fresh install is one binary or one `docker run` plus a browser: no file to write, and every setting
  is in the UI.
- The config file holds three keys and optional secrets. A file that presets more is seeded once, and
  the file is never rewritten.
- Header auth, Prometheus, Plex and a watched gate are not available. That is accepted for a personal
  service.
- The frozen integrations are deleted one by one as upstreams change. Their users get an issue and
  a decision record each time, not a silent break.
- ADR 0005 §4.2 (rate classes) is reduced to the outbound class.
