# More integrations (not actively developed)

These integrations are **frozen** (docs/adr/0006-simple-to-run.md §6, "Integration tiers"):

- They stay in the repository and compiled in, with their conformance suites in `make test`.
  There are no build tags, because a tag would make a build nobody runs or tests.
- They are not offered in the setup wizard, and they are not in the README, DESIGN.md §1,
  DEPLOY.md or the quick start. Their docs live here.
- They are listed under **Settings, Lists → "More integrations (not actively developed)"**,
  in a collapsed section. An existing instance of one keeps working there.
- They get no new features. A refactor of ours that breaks their conformance tests is fixed as
  part of that refactor: their interfaces move with the core.
- When an upstream change breaks one (an API change, a removed endpoint), it is deleted, not
  fixed: an issue, the removal, a migration that disables stored instances, and a decision record.
  A stored instance of a deleted adapter shows on Connections as "removed integration" and is
  used by no run (fail closed).

The core integrations (AniList, qBittorrent, the built-in client, SubsPlease, nyaa and Torznab)
are the ones offered in setup and documented in the main docs. Everything below is kept for
someone who already runs it, not recommended for a new setup.

Add one in the web UI: on its Settings page (Lists for Kitsu and MyAnimeList, Download client for
Transmission and Deluge), open "More integrations", then "Add <name>", fill in its form and save; it
applies after a restart. The card that appears has Edit, Test and Remove. AnimeTosho is switched
on in its own panel on Release sources. The TOML below shows the
keys each one stores, for reference and for the config file a first start imports.

---

## Anime lists

### Kitsu list

A second list besides AniList. Entries of both lists that are the same show become one series
(Kitsu gives the show's MyAnimeList, AniList and AniDB IDs with every entry; see DESIGN 4.3.1),
and AniList's status and progress win when a show is on both. Only anime are read.

```toml
[[lists]]
type = "kitsu"
statuses = ["CURRENT", "PLANNING"]   # monitored statuses (all are synced); default: the statuses of [anilist]
```

Store it and restart, then open **Settings, Lists → Kitsu account** and
sign in with your Kitsu email and password. They are sent to Kitsu once for a token and are not
stored; the token set (valid for 30 days) is kept encrypted and refreshed automatically before it
expires. The **Test** button, `doctor` ("list kitsu") and the sync all use it. If the refresh token
stops working (you changed your password), the page and `doctor` ask you to sign in again. Pasting
a token works too. Kitsu has no client to register: its public client is used.

Other settings of the instance: `url` and `token_url` (for a proxy). The list is read 100 entries
per request, including each anime's mappings; a profile with a private library needs the signed-in
account, which is the one used.

### MyAnimeList login

The `myanimelist` list adapter (`type = "myanimelist"`, MyAnimeList API v2) reads the animelist of
one MyAnimeList account. Its credentials are on **Settings, Lists** like any adapter's.

Add the list (a show on both lists is one series; see
"Several accounts" in DEPLOY.md for how their status and progress combine):

```toml
[[lists]]
type = "myanimelist"
statuses = ["CURRENT", "PLANNING"]   # monitored statuses (all are synced); default: as [anilist]
```

To connect:

1. Register an API client at <https://myanimelist.net/apiconfig> (create an API ID). **App Type:**
   `web` (it gets a client secret) or `other` (no secret; also works). **App Redirect URL:** your
   `base_url` plus `/settings/oauth/callback`, for example
   `https://anime.example.org/settings/oauth/callback`. It must match exactly. The other fields
   (name, homepage, description, purpose) are yours to fill in.
2. Enter the **Client ID** (and the **Client secret**, if the client has one) and save.
3. Press **Connect** on the access token. MyAnimeList asks you to allow the app; it redirects back
   and the token is stored encrypted. MyAnimeList supports only the `plain` PKCE challenge method,
   which the adapter uses. If your browser cannot reach `base_url`, paste the address it was
   redirected to (or just its `code`) into the paste field.
4. Press **Test**: it asks MyAnimeList for your user name.

The access token lasts about a month; the adapter renews it with the refresh token shortly before
it ends and stores the new token set, so it keeps working without you. If the refresh token is
rejected (revoked, or unused for a long time), the sync reports the credentials as rejected and you
press **Connect** again. `base_url` must be set for the browser flow.

---

## Download clients

The default client is qBittorrent; the built-in engine (`type = "embedded"`) needs no external
service. Transmission and Deluge are kept but not recommended for a new setup: a second service to
install and secure is the most common reason a single user's setup breaks. Configure one with a
`[client]` table; its password is a credential on **Settings, Download client**.

### Transmission (`type = "transmission"`)

```toml
[client]
type = "transmission"
url = "http://10.0.0.7:9091"
username = ""                       # only when the daemon has rpc-authentication-required
category = "anime"                  # optional default category
path_map = { "/downloads/anime" = "/srv/media/anime" }
```

The password is the credential `client.transmission.password` (web UI,
`MIMAMORI_CLIENT_TRANSMISSION_PASSWORD`), read on every call. The full RPC design (session id,
labels-as-tags, stopped adds, status mapping) is in DESIGN.md §3, "Transmission RPC".

### Deluge (`type = "deluge"`)

```toml
[client]
type = "deluge"
daemon = ""                         # empty: the first host the Web UI reports
```

The password is the Web UI password, the credential `client.deluge.password`; Deluge has no user
name. Deluge has no tags, so the tags live in the **Label** plugin (one label per torrent); without
it, adds with tags and tag-listed finds fail with `ErrNoLabelPlugin` and `doctor` says why. The
worked adapter walkthrough in ADAPTERS.md ("Deluge") is the detailed reference.

---

## Release sources

nyaa is the primary source and SubsPlease the default airing source. AnimeTosho is a kept
fallback for text (backfill) queries only.

### AnimeTosho (`[animetosho]`, fallback)

```toml
[animetosho]
enabled = true
base_url = "https://animetosho.org"
min_interval = "5s"
```

It mirrors nyaa through `https://animetosho.org/feed/json?q=<query>&only_tor=1` (an array of
releases with `title`, `info_hash`, `torrent_url`, `magnet_uri`, `nyaa_id`, `total_size`, `seeders`,
`leechers`, `timestamp`), has no uploader feeds and no trusted/remake flags, so it is only used for
text (backfill) queries. The planner asks it for a backfill query when nyaa errors or is blocked,
or answered a series' queries with nothing (one such request per series and run). A hash both
sources list is one candidate and keeps the nyaa copy. Its requests count against
`planner.query_budget`. The full design is in DESIGN.md §3, "AnimeTosho JSON feed (fallback)".
