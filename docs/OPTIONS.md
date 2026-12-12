# Options: every config key and UI setting, by tier

This applies the rule of
[ADR 0004 §6](adr/0004-ui-tiers.md#6-option-tiers) to every key of `config.example.toml` /
`internal/config` (including the adapter tables) and to every setting the web UI or the API stores
in the database. Keep this file up to date when an option is added, moved or removed.

## The rule

Asked in this order (ADR 0004 §6):

1. **Essential (E):** the setup is broken or does the wrong thing for this household unless the
   user decides it, and the user can answer it in their own terms. Shown in Settings (and the
   wizard, when it is one of the required pieces).
2. **Advanced (A):** some setups have a real reason to change it, its effect fits in one sentence in
   the user's terms, and a wrong value is noticed and recoverable. Shown in a collapsed block or
   behind the diagnostics hub (Settings → System, or a "Custom" editor), still in the config file and the API.
3. **Internal (I):** everything else. A fixed value in code, not an option: not in the example
   config or the UI, and a config that sets one fails to load with the unknown-key error.

One attribute is recorded next to the tier:

- **Set in:** `file` (config file or `MIMAMORI_*` environment variable), `UI+file` (the UI stores an
  override over the file, or the reverse for `base_url`), or `UI` (database only). Every file key
  can also be set through its `MIMAMORI_<SECTION>_<KEY>` variable. Bootstrap and security keys
  (`listen`, `data_dir`, `[auth]`, `cookie_secure`, `[api] mcp`) stay file only
  and are never internal.

Three readings of the rule, used throughout:

- **Integrations.** The keys that add an optional integration (its table, `type`, `name`,
  `enabled`, address and credential) are essential for the household that uses it: without them
  the integration does not work, and the Connections page shows them in the default UI.
  The integration's tuning keys are judged on their own.
- **Secrets** are never internal (ADR §6). They count as essential when the integration needs them
  and as advanced when only a variant of it does (for example the AniList client secret, which only
  the callback flow uses). `*_file` keys have the tier of their secret and are file only.
- **Seed keys.** `[preferences]` seeds the rules, the group list and the ranking once per database
  (`rules.Seed`); after that the database decides. A seed key whose only effect is the first seed is
  internal when the UI edits what it seeds.

## Summary

| Tier | Config keys | UI/API settings (rows below) |
|---|---|---|
| Essential | 43 | 11, plus 2 split rows (credentials; the language choice) |
| Advanced | 106 | 13 |
| Internal (fixed in code) | 21 | 0 |

Counted from the tables below: a secret and its `*_file` key count once, a key that several
adapters have counts once per adapter, `[api]` and the built-in client's keys are counted.

## Fixed values (internal)

These 21 values are not options: they are not in the config struct, `config.example.toml`, the UI or
the stored settings. They live in code as named constants: `internal/config/fixed.go`
(`MinSeeders`, `UpgradeVersionsAfterCutoff`, `UpgradeMaxPerEpisode`, `VideoExtensions`), the
`planner.Default*` constants, `recognition.DefaultThreshold`, `library.DefaultMaxRemovedPercent`,
`gates.DefaultOrder` (the ledger gate is always on, with all five states), the torznab and Kitsu
adapters' own defaults.

A config file that sets one is an unknown key: `config.Load` fails with "unknown keys: ..."
naming it, so `serve` and `config check` stop. The adapter keys below fail the same way, with
"unknown setting" from the adapter, in `config check` and at the start. The mode is `mode`
(`dry_run`, `approve` or `auto`); `GET /api/status` reports a derived `dry_run`.

| Key | Set in | Fixed value | Why fixing it is safe |
|---|---|---|---|
| `preferences.min_seeders` | file | `1` | Only seeds the value of the "below min seeders" rule on first start; changing it later has no effect, which is the confusing part. The rule itself stays editable (rules editor, under Diagnostics). |
| `planner.feed_users` | file | the global group priority list | The feeds to poll follow from the groups the user prefers; an uploader outside the list is still found by the category feed and the backfill searches. |
| `planner.query_budget` | UI+file | `20` | A politeness and rate-limit constant toward nyaa, split between feeds and backfill by the planner. Backoff and the next runs pick up what one run leaves; the right value depends on the planner, not on the household. |
| `planner.queries_per_series` | UI+file | `4` | How many query variants (titles, aliases, season forms) the planner tries for one series per run: a property of the query builder. |
| `planner.batch_min_coverage` | UI+file | `0.7` | A threshold of the batch-versus-singles choice; its right value depends on how batches are recognised. |
| `planner.batch_max_group_rank` | UI+file | `0` (any listed group) | Same; the group ranking already orders the candidates. ADR 0004 names it as internal. |
| `planner.backoff_base` | UI+file | `6h` | The backoff curve after fruitless searches; manual search covers the case where waiting is wrong. ADR 0004 names it as internal. |
| `planner.backoff_max` | UI+file | `72h` | Same curve. |
| `dispatch.keep_stalled_files` | UI+file | `false` | The partial files of a download that was removed for having no seeds are of no use to the service (nothing resumes them) and only take space. |
| `recognition.min_confidence` | file | `0.8` | A constant of the identification scorer; lowering it trades wrong downloads for fewer "unidentified" files, which the user fixes with aliases instead. |
| `library.video_extensions` | file | `mkv mp4 avi m4v webm ts m2ts wmv mov ogm flv` | Covers every container anime releases use; anything else is not an episode. |
| `library.max_removed_percent` | file | `50` | The guard that takes a mass disappearance for an unmounted share; the user confirms real removals on the series page. |
| `upgrades.versions_after_cutoff` | file | `true` | A higher version (v2) of the same group and resolution is a fixed release; nobody wants the broken v1. |
| `upgrades.max_per_episode` | file | `2` | A loop guard against replacing an episode again and again. |
| `gates.order` | UI+file | `ledger, list_status, format, list_progress, air_date, look_ahead` | The gates all have to agree, so the order only changes which reason is shown, except that the look-ahead limit must count only what no other gate keeps out; the default order is the one that is right for that. |
| `gates.ledger.enabled` | UI+file | `true` | With the ledger off the service fetches again what the user removed, watched, skipped or blocked; "re-download" on the series page is the per-episode way back. |
| `gates.ledger.states` | UI+file | `acquired_removed, watched, skipped, blocked, unavailable` | The ledger states are the engine's; each user action that should hold sets one of them. |
| `[[sources]] type = "torznab"` `limit` | file | `100` | Results per request: a property of the Torznab API, not of the household. |
| `[[sources]] type = "torznab"` `query_share` | file | `10` | Requests per run to one indexer; ADR 0004 names it as internal. `min_interval` stays advanced for slow indexers. |
| `[[lists]] type = "kitsu"` `min_interval` | file | `500ms` | Kitsu's rate limit; nobody runs their own Kitsu. |
| `[[metadata]] type = "offline"` `max_age` | file | `168h` | The upstream database is released weekly. `path` stays for those who keep the file themselves. |

## Config file

Durations are written in Go form (`168h0m0s`, `15m`); a hand-written `7d` or `1d12h` is also accepted. The settings pages show and accept the short form (`7d`, `48h`, `1h30m`, "7 days", "15 min"); the file, the JSON API and the stored values keep the Go form.

### Top level

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `listen` | E | file | `0.0.0.0:8085` | Bootstrap: reachable from the LAN without a config. `auth.mode = none` needs a loopback listen. Never internal. |
| `data_dir` | A | file | per user: `$XDG_DATA_HOME/mimamori` or `~/.local/share/mimamori` (Linux/BSD), `~/Library/Application Support/mimamori` (macOS), `%LOCALAPPDATA%\mimamori` (Windows) | Bootstrap; created with mode 0700. The image and the packaged services set `MIMAMORI_DATA_DIR`. Never internal. |
| `library_root` | E | UI+file | none (required) | The library folder: a runtime setting (ADR 0004 §5), asked by the setup wizard. |
| `folder_template` | A | UI+file | `{title_romaji}` | Folder name of new series; placeholders `{title_romaji}`, `{title_english}`, `{title_native}`, `{title}`, `{id}`, `{year}`, any other `{...}` is refused. Settings → Library. |
| `download_dir` | A | file | empty (off) | Local folder for incomplete downloads. |
| `archive_root` | A | UI+file | empty (off) | Folder that shows marked COMPLETED move to from the library. Outside `library_root` and `download_dir`. |
| `min_free_space` | A | UI+file | `0` (off) | Pauses new downloads below this free space. Settings → Library. |
| `mode` | E | UI+file | empty → `dry_run` | Dry run / approve / auto. The example config sets `mode = "dry_run"`. |
| `base_url` | E | UI (file seeds it once) | empty | "This service" address: the AniList callback flow and the ntfy approval buttons need it, and a wrong one breaks both. Shown on Settings → System, "This service". |

### `[approval]`, `[upgrades]`, `[household]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `approval.expire` | A | UI+file | `168h` | How long a pick waits for a decision; form under Settings → What to download, "Waiting and stalled downloads" (`POST /settings/downloads/timing`). |
| `upgrades.enabled` | A | UI+file | `false` | Optional, advanced feature (review §2.4); form under Settings → Quality (`POST /settings/upgrades`). |
| `upgrades.cutoff_resolution` | A | UI+file | empty → first preferred resolution | |
| `upgrades.cutoff_group_rank` | A | UI+file | `1` | |
| `upgrades.skip_watched` | A | UI+file | `true` | Rewatchers have a reason to turn it off. |
| `household.progress` | A | file | `min` | Only with several list accounts. |

### `[anilist]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `anilist.client_id` | E | UI+file | empty | Part of connecting the list account. |
| `anilist.token`, `anilist.token_file` | E | UI (secret store) + file | empty | Secret. The UI connects it (pin or callback flow). |
| `anilist.client_secret`, `anilist.client_secret_file` | A | UI (secret store) + file | empty | Secret; only the callback flow needs it. |
| `anilist.statuses` | A | file | `CURRENT, REPEATING, PLANNING` | Which list statuses keep a series monitored; every status is synced and shown. Read-only in the settings API. |

### `[qbittorrent]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `qbittorrent.url` | E | UI+file | empty (no client yet) | Download client address. |
| `qbittorrent.username` | E | UI+file | empty | |
| `qbittorrent.password`, `qbittorrent.password_file` | E | UI (secret store) + file | empty | Secret. |
| `qbittorrent.category` | A | file | `anime` | |
| `qbittorrent.path_map` | E | file | none | Broken downloads when the client sees other paths; the doctor checks it. Shown on Connections. |

### `[client]` (another download client instead of qBittorrent)

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `client.type` | E | file | none | `transmission`, `deluge` (and `embedded`). |
| `client.name` | A | file | the type | Names the instance and its secrets; keep it stable. |
| `client.url` | E | file | none | |
| `client.username` (transmission) | E | file | empty | |
| `client.<type>.password` | E | UI (secret store) + env/`_FILE` | empty | Declared credential, secret. |
| `client.category` | A | file | empty | Becomes a label. |
| `client.path_map` | E | file | none | As `qbittorrent.path_map`. |
| `client.daemon` (deluge) | A | file | empty → first host | Only when the Web UI is not connected to a daemon. |
| `client.listen_port` (embedded) | A | file | `6881` | Another port when 6881 is taken or the router forwards another one. |
| `client.ratio`, `client.seed_time` (embedded) | A | file | `1.0`, `168h` | When seeding ends, whichever first; 0 is no limit of that kind. |
| `client.seed_action` (embedded) | A | file | `remove` | `stop` keeps finished torrents listed (and their `download_dir` copy). |
| `client.max_active` (embedded) | A | file | `5` | Torrents downloading at once, for a slow line. |
| `client.download_limit`, `client.upload_limit` (embedded) | A | file | `0` (unlimited) | Global rates per second, to leave bandwidth for the household. |
| `client.encryption` (embedded) | A | file | `prefer` | `require` against ISP throttling, `off` for plain peers. |
| `client.upnp` (embedded) | A | file | `false` | Lets the router forward the port by itself (multicasts on the LAN). |
| `client.dht` (embedded) | A | file | `true` | Off for a household that wants no DHT traffic; magnets without trackers then do not resolve. |
| `client.proxy` (embedded) | A | file | none | SOCKS5; every connection through it, no inbound, DHT or UDP trackers. |
| `client.embedded.proxy_password` | A | UI (secret store) + env/`_FILE` | empty | Secret of the proxy variant only. |
| `client.bind_address`, `client.bind_interface` (embedded) | A | file | none | Every socket from a VPN's address or interface (`bind_interface`: Linux, `CAP_NET_RAW`). |
| `client.category` (embedded) | A | file | empty | As above; listed by the built-in client. |
| `pex`, `utp` (embedded) | – | – | on, off | Not options: fixed in code (PEX on, uTP off). |

### `[nyaa]`, `[animetosho]`, `[[sources]]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `nyaa.base_url` | A | UI+file | `https://nyaa.si` | A mirror or proxy when nyaa.si is blocked. Settings → Release sources. |
| `nyaa.min_interval` | A | UI+file | `3s` | ADR 0004 names a source's `min_interval` as advanced. Settings → Release sources. |
| `nyaa.filter` | A | UI+file | `0` | "Trusted only" is a real household choice. Settings → Release sources. |
| `animetosho.enabled` | E | file | `false` | Integration switch (Connections). |
| `animetosho.base_url` | A | UI+file | `https://animetosho.org` | Settings → Release sources. |
| `animetosho.min_interval` | A | UI+file | `5s` | Settings → Release sources. |
| `sources.type`, `sources.name`, `sources.enabled` | E | file | – / the type / `true` | Integration keys of every `[[sources]]` table. |
| subsplease `resolution` | A | file | `1080` | |
| subsplease `base_url` | A | file | `https://subsplease.org` | |
| subsplease `min_interval` | A | file | `5s` | |
| torznab `url` | E | file | none | |
| torznab `api_key` (`sources.<name>.api_key`) | E | UI (secret store) + env/`_FILE` | empty | Secret. |
| torznab `categories` | A | file | the indexer's anime categories, else `5070` | |
| torznab `min_interval` | A | file | `2s` | |

### `[[metadata]]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `metadata.type`, `metadata.name`, `metadata.enabled` | A | file | none | Optional recognition helper with no UI; adds names for series. |
| offline `url` | A | file | the latest upstream release | Pin or mirror the database. |
| offline `path` | A | file | empty | A file someone else keeps up to date. |
| anilist `url` | A | file | AniList's endpoint | Proxies (and tests). |

### `[[lists]]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `lists.type`, `lists.name`, `lists.enabled` | E | file | – / the type / `true` | A second account or another list service. |
| anilist `client_id` | E | file | empty | Per account. |
| anilist, kitsu, mal `statuses` | A | file | the `[anilist]` statuses | |
| anilist, kitsu, mal `url` | A | file | the service's API | Proxies (and tests). |
| kitsu `token_url` | A | file | Kitsu's token endpoint | Goes with `url`. |
| list tokens, MAL client id and secret (`lists.<name>.*`) | E | UI (secret store) + env/`_FILE` | empty | Secrets; connected under Settings, Lists (Connections). |

### `[[media_servers]]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `media_servers.type`, `name`, `enabled` | E | file | – / the type / `true` | Integration keys. |
| jellyfin `url` | E | UI (Connections) or file | none | |
| jellyfin `user` | E | UI (Connections) or file | empty → off | Jellyfin user (by name, case-insensitive) whose played episodes raise your AniList progress; empty turns it off. |
| jellyfin `path_map` | A | UI (Connections) or file | none | Only when the server sees other paths. |
| jellyfin `api_key` (`media_servers.<name>.*`) | E | UI (secret store) + `*_file` | empty | Secrets. |

### `[preferences]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `preferences.groups` | A | file (seed) | empty | Seeds the global group list once; the UI edits the list afterwards. Kept for installs provisioned from the file. |
| `preferences.resolution` | A | file (seed) | `1080p, 720p` | Seeds the ranking's resolutions; also the default upgrade cutoff. The quality preset is the essential choice. |

### `[planner]`, `[dispatch]`, `[schedule]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `planner.feed_interval` | A | UI+file | `15m` | A job interval, at least `1m`. |
| `planner.category` | A | UI+file | `1_2` | Raw or non-English releases are a real household choice. A nyaa category such as `1_2` (`<digits>_<digits>`). Settings → Release sources. |
| `dispatch.stall_timeout` | A | UI+file | `6h` | ADR 0004 names it as advanced. |
| `schedule.anilist_sync` | A | UI+file | `1h` | |
| `schedule.backfill` | A | UI+file | `6h` | |
| `schedule.track` | A | UI+file | `1m` | |

### `[gates]`

The preset question ("What to download") is the essential setting; it writes these keys.
The gates themselves are the "Custom" editor, reached from the diagnostics hub.

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `gates.list_status.enabled`, `statuses`, `planning_only_airing` | A | UI+file | `false`, `CURRENT REPEATING PLANNING`, `true` | |
| `gates.format.enabled`, `specials`, `ova`, `movies` | A | UI+file | `false`, `true`, `true`, `true` | |
| `gates.list_progress.enabled`, `offset` | A | UI+file | `false`, `0` | Set by the presets. |
| `gates.air_date.enabled`, `days` | A | UI+file | `false`, `14` | Set by the "only new episodes" preset. |
| `gates.look_ahead.enabled`, `max` | A | UI+file | `false`, `3` | Set by the "keep pace" preset. |
| `gates.run_caps.enabled`, `per_day` | E | UI+file | `false`, `0` | "The cap" of ADR 0004 §6, shown next to the presets. |
| `gates.run_caps.per_run` | A | UI+file | `0` | |

### `[backup]`, `[organise]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `backup.enabled` | A | file | `false` | |
| `backup.dir` | A | file | `<data_dir>/backups` | |
| `backup.interval` | A | file | `24h` | |
| `backup.keep` | A | file | `7` | |
| `backup.include_secrets` | A | file | `false` | |
| `organise.mode` | A | UI+file | `off` | Optional, advanced feature (review §2.4); form under Settings → Library (`POST /settings/organise`). |
| `organise.template` | A | UI+file | `{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}` | |
| `organise.move_remove_torrent` | A | UI+file | `false` | |
| `organise.layout` | A | UI+file | `""` | `""` (off) or `jellyfin`: new downloads go to `<Show> (<Year>)/Season NN` and finished files are renamed into the layout through qBittorrent (§4.2.6). |

### `[recognition]`, `[library]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|

### `[auth]` (security: never internal)

`auth.mode` is a bootstrap key (file only); in mode `none`, Settings → System, "Require a login" switches the login on for good through the marker file `login-required` in the data folder, which only deleting it on the server undoes. The four others are settings with a form on Settings → System, "Login"; they apply after a restart.

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `auth.mode` | A | file | `password` | `none` only on a loopback listen (e.g. a proxy on the same host), otherwise `password`. Any other value fails to load. |
| `auth.session_ttl` | A | file | `168h` | |
| `auth.cookie_secure` | A | file | `auto` | `auto`: Secure over TLS or with an `https://` `base_url`. |
| `auth.login_max_failures` | A | file | `5` | Would be internal by the rule; security keys never are. |
| `auth.login_window` | A | file | `15m` | Same. |

### `[notify]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `notify.on_added`, `on_completed`, `on_stalled`, `on_failed`, `on_attention`, `on_unidentified`, `on_token_expiry`, `on_approval`, `on_disk_space`, `on_group_wait`, `on_problem` | A | file | `true` each | Eleven event switches. |
| `notify.ntfy.url`, `url_file` | E | UI (secret store) + file | empty | Secret; the integration's address. |
| `notify.ntfy.token`, `token_file` | A | UI (secret store) + file | empty | Secret; only protected topics. |
| `notify.discord.url`, `url_file` | E | UI (secret store) + file | empty | Secret. |
| `notify.webhook.url`, `url_file` | E | UI (secret store) + file | empty | Secret. |
| `notify.webhook.token`, `token_file` | A | UI (secret store) + file | empty | Secret; only when the receiver wants one. |

### `[api]`

| Key | Tier | Set in | Default | Notes |
|---|---|---|---|---|
| `api.mcp` | A | file | `true` | Serves the MCP endpoint `/mcp` (streamable HTTP, bearer token in every auth mode; the token's scope limits the tools). When off, `/mcp` answers 404 and `doctor` says so. Read at startup; switched on Settings → System, "API tokens and agent access". |

## Settings stored by the UI and the API

The gate chain editor (`/settings/gates`) is "Custom"; the rules editor (`/rules`) and the group priority editor (`/groups`; its language and format form is on Quality) are in the diagnostics hub
next to the quality presets. The tuning values on Settings → System
and the series page's gates, folder, aliases, pins, IDs and decisions sit in collapsed blocks.

| Setting | Where | Tier | Set in | Default | Notes |
|---|---|---|---|---|---|
| mode | setting `mode` | E | UI | `dry_run` | Every non-bootstrap key is a setting row (`internal/settings`); the file's value seeds it once. |
| job intervals (`schedule.anilist_sync`, `planner.feed_interval`, `schedule.backfill`, `schedule.track`) | settings | A | UI | `1h`, `15m`, `6h`, `1m` | |
| `dispatch.stall_timeout` | setting | A | UI | `6h` | |
| qBittorrent URL and user, AniList client id | settings `qbittorrent.url`, `qbittorrent.username`, `anilist.client_id` | E | UI | empty | Connections. |
| `base_url` | setting `base_url` | E | UI | – | Settings, System → General. |
| credentials | secret store | E / A | UI+file | – | As the secret keys above. |
| AniList flow (pin or callback) | `anilist.flow` | E | UI | none chosen | Part of connecting the account. |
| archive grace | `wanted.grace` | A | UI | `48h` | ADR 0004 names it as advanced. |
| wanted policy preset | `wanted.gates` (`PUT /api/settings` `wanted_policy`) | A | UI | – | The API form of the "What to download" question. |
| "What to download" preset | writes `gates.list_progress`, `gates.air_date`, `gates.look_ahead` in `wanted.gates` | E | UI | `all_missing` | `all_missing`, `new_only`, `keep_pace`; any other combination of the three gates is shown as Custom and kept. |
| "Download for this series" | the series' `gates` patch (`list_progress`, `air_date`, `look_ahead`, `list_status` fields) | E | UI | follow the global setting | like the others / everything missing / nothing / only new. "Nothing" is `list_status` on with no statuses. |
| global gate overrides | `wanted.gates` | A, `order` and `ledger` **I** | UI+file | – | `doctor` warns while `order` or `ledger` is stored. |
| per-series gates and policy | `series` gate overrides (`PATCH /api/series/{id}` `gates`, `policy`) | A, `order` and `ledger` **I** | UI | follow the global gates | `doctor` counts the series that store `order` or `ledger`. |
| quality preset | `quality.preset` | E | UI | Best available | Only breaks a tie: the stored rules and ranking decide (`rules.DetectPreset`); anything else shows as "Custom". |
| ranking resolutions | `rules.ranking` `resolutions` | E | UI | `preferences.resolution` | Through the quality preset; a setup with other resolutions is "Custom". |
| ranking criteria order | `rules.ranking` `criteria` | A | UI | all twelve criteria in default order | "Custom" editor. |
| audio and subtitle policies (`sub`, `dual`, `dub`, `hardsub`) | `rules.ranking` `media.global` | E as one language choice, A each | UI | prefer, allow, avoid, allow | One language choice on Settings → Quality (subs, dual audio, dub) sets `sub`, `dual` and `dub`; its "Custom" choice edits every policy and list. |
| cinema recordings (CAM, TS) (`cinema`) | `rules.ranking` `media.global` | A | UI | reject | `reject` or `allow`; under "Custom" in "Language and audio" on Settings → Quality. |
| codec, bit depth and source preferences | `rules.ranking` `media.global` | A | UI | empty (off) | Under "Custom" in "Language and audio" on Settings → Quality. |
| per-series media preferences | `rules.ranking` `media.series` | A | API | follow the global ones | `PUT /api/media` with `series_id`; the UI form left Group priority. |
| rules (name, enabled, priority, action, match, scope, conditions) | `rules` table | A | UI | six seeded rules | "Custom" editor (diagnostics); a preset only changes the size limit rule, and a changed rule set shows as "Custom". |
| global group priority | `group_priority` (series 0) | E | UI | `preferences.groups` | Settings → Quality, one ordered list. |
| per-series group priority | `group_priority` (series id) | A | UI | the global list | |
| series monitored | `series.monitored` | E | UI | `true` | Ignore / monitor is core (review §2.4). |
| ignore, skip, block, re-download, keep | episode ledger, `keep` | E | UI | – | Core actions on the series page. |
| series folder and folder lock | `series.folder_path`, `folder_locked` | A | UI | from the scan | The folder editor moves behind diagnostics. |
| aliases | `aliases` | A | UI | none | The guided "fix a wrong match" is the essential path. |
| release pins | `pins` | A | UI | none | |
| external IDs (detach), merge, conflicts | identity tables | A | UI | – | Diagnostics (series page "IDs"). |

## Where the tiers show in the UI

- **What to download:** the presets write `gates.list_progress` (`enabled`, `offset`),
  `gates.air_date` (`enabled`, `days`), `gates.look_ahead` (`enabled`, `max`); "the cap" is
  `gates.run_caps.enabled` + `per_day`. Everything else of `[gates]` is the "Custom" editor
  (advanced). The gate order and the ledger gate are fixed (above).
- **Quality:** essential: the quality preset, `rules.ranking.resolutions`, the global group
  list, one language choice over `media.global` `sub`/`dual`/`dub`/`hardsub`. Advanced ("Custom"):
  ranking criteria, codecs, bit depths, sources, per-series media and group priority, the rules
  editor. `preferences.groups`/`resolution` are file seeds.
- **Settings → System:** in a collapsed block, the four job intervals (advanced UI+file values).
  The quality upgrades form (`[upgrades]`, `POST /settings/upgrades`) is on Settings → Quality,
  `wanted.grace` and `stall_timeout` on Settings → What to download, `[organise]` on Settings →
  Library.
