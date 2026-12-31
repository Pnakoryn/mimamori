# Changelog

## v0.2.0 (2026-12-31)

Finds and downloads more of what is missing, and recovers by itself when it gets stuck.

### New

- **Only the episodes you need from a batch** (qBittorrent). When you have some of a batch's episodes,
  mimamori selects only the missing ones instead of downloading the whole batch again. If the selection
  fails, nothing is downloaded. Other download clients still take the whole batch. (#18)
- **Batches without episode numbers in their name.** mimamori now reads the torrent's file list to
  find out which episodes it holds. It stays strict: files without a show title (`01.mkv`) are still
  skipped, and manual search does not do this. (#17)
- **Restart when stuck.** If the scheduler stops making progress (one job running for more than 2 hours,
  or its loop halted for 5 minutes; normal waiting does not count), mimamori exits so that systemd, OpenRC or Docker starts it again.
  `/healthz` answers 503 meanwhile. (#16)
- **`mimamori healthcheck`**, for container health checks. `deploy/compose.yaml` uses it. (#16)
- **AI agents can match releases mimamori did not recognise** (MCP). The tool `list_unidentified` shows
  them with the closest known shows, `fix_match` saves the match, and the prompt `match_releases` walks
  an agent through it. A saved title is recognised from then on without the agent. mimamori still
  contains no AI model: you connect your own client. See `docs/AGENTS.md`. (#20)

### Fixed

- The page Diagnostics, Unidentified releases was always empty. It now lists the releases of the last
  2 days that match no show, with the closest known shows. (#20)
- Errors while fetching a `.torrent` file no longer contain its link, which can hold an indexer's API
  key. (#17)

### Upgrading

- **Back up first** (Settings, System, Backup, or `mimamori backup --include-secrets`). The database is
  upgraded at the first start, and v0.1.0 cannot open it afterwards: going back means restoring the
  backup. The Proxmox script takes a rollback point itself.
- **Docker:** pull the new image and restart. To get the health check, copy the `healthcheck` block from
  `deploy/compose.yaml` into your compose file; the image cannot carry it.
- **Building from source** needs Go 1.27.4 or newer. (#11)
- No settings changed.

## v0.1.0 (2026-12-12)

First public release.

- Follows your AniList list, scans your library and works out which episodes are missing.
- Finds releases on nyaa.si (plus AnimeTosho and Torznab indexers such as Prowlarr or Jackett), ranks
  them by your rules and sends them to qBittorrent, Transmission, Deluge or the built-in client.
- Starts in dry run. `approve` mode queues every pick for you to approve; `auto` downloads without asking.
- Web UI with a setup wizard, a REST API and an agent endpoint (MCP) with scoped tokens.
- Single static binary (linux amd64 and arm64) and a container image `ghcr.io/pnakoryn/mimamori`.
