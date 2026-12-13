# Changelog

## v0.1.0 (2026-12-12)

First public release.

- Follows your AniList list, scans your library and works out which episodes are missing.
- Finds releases on nyaa.si (plus AnimeTosho and Torznab indexers such as Prowlarr or Jackett), ranks
  them by your rules and sends them to qBittorrent, Transmission, Deluge or the built-in client.
- Starts in dry run. `approve` mode queues every pick for you to approve; `auto` downloads without asking.
- Web UI with a setup wizard, a REST API and an agent endpoint (MCP) with scoped tokens.
- Single static binary (linux amd64 and arm64) and a container image `ghcr.io/pnakoryn/mimamori`.
