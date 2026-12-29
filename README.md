# mimamori

*見守り, "watching over".* Self-hosted, headless take on Taiga's torrent auto-download: AniList list → library scan → nyaa.si search → qBittorrent.
Single static Go binary (CGO-free SQLite), meant to run in an LXC.
You use it in the web UI, the REST API and the agent endpoint (MCP). The command line is for setup and
maintenance.

- [Design](docs/DESIGN.md)
- [Deploying in a Proxmox LXC](docs/DEPLOY.md)
- [Connecting AI agents (MCP)](docs/AGENTS.md)
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)
- [Writing an adapter](docs/ADAPTERS.md)
- [Licence](LICENSE): GPL-3.0-or-later. The embedded offline ID mapping database is derived from manami-project's anime-offline-database and is available under the ODbL 1.0 ([internal/idmap/offline-ids.LICENSE.md](internal/idmap/offline-ids.LICENSE.md)).

## Build

Requires Go 1.27.4+.

```sh
make build   # ./mimamori with version info injected
make test
make lint    # needs golangci-lint v2
make cross   # static linux amd64 + arm64 binaries in dist/
./mimamori version
./mimamori serve --log-level debug
```

## Quick start (local binary)

`./mimamori serve` needs no config file. It listens on `0.0.0.0:8085` (open
`http://localhost:8085/setup`) and keeps its data in a per-user folder, created on first start and
named in the start log: `~/.local/share/mimamori` (or `$XDG_DATA_HOME/mimamori`) on
Linux, `~/Library/Application Support/mimamori` on macOS, `%LOCALAPPDATA%\mimamori`
on Windows. Set `MIMAMORI_DATA_DIR` (or `data_dir` in a file) to use another folder. The container
image and the packaged services set it to `/data` and `/var/lib/mimamori`.

## Docker

`deploy/compose.yaml` runs the published image (`ghcr.io/pnakoryn/mimamori:latest`)
next to qBittorrent, with a `/data` volume and port 8085, and no config file:

```sh
cd deploy && docker compose up -d
docker compose logs mimamori   # the one-time setup code
```

A fresh instance opens at `http://<host>:8085/setup`; the setup code is in the container log.
Details: [docs/DEPLOY.md](docs/DEPLOY.md#docker).

## Proxmox

A tiny unprivileged LXC is enough: see [Deploying in a Proxmox LXC](docs/DEPLOY.md).

## Try it

Start it without a config file and let the setup wizard do the rest:

```sh
./mimamori serve
```

Open `http://localhost:8085/setup` and enter the one-time setup code from the start log. The wizard
walks through the admin password and address, your anime list (AniList), the download client, the
library folder and what to download, then starts the schedule (sync 1h, feeds 15m, backfill 6h).
Everything it sets is stored in the database and can be changed later under Settings.

A new instance is in dry run: it plans and shows what it would download, and adds nothing to the
download client. The Plan page previews a run with the reasons for every pick. When the picks look
right, switch the mode under Settings, What to download: `approve` queues every pick for you to approve
(in the web UI, the API, or from a button on the ntfy notification), `auto` downloads without asking.

A config file is only needed for the bootstrap keys (`listen`, `data_dir`, `auth.mode`) and secrets
given as files: see [`config.example.toml`](config.example.toml).
