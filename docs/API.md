# HTTP JSON API

`serve` listens on the configured `listen` address (default `0.0.0.0:8085`) and answers JSON under `/api`. The handlers are in `internal/web/api`, a thin layer over the store, the wanted calculator, the orchestrator and the recognition editor; `internal/web` holds the route table (scopes, audit fields) and mounts them.

Every route except `/healthz` needs authentication; see [Authentication](#authentication).

Conventions:

- Requests with a body are JSON; unknown fields are rejected (400). Bodies are limited to 1 MiB.
- Errors are `{"error": "text"}` with the status: 400 invalid input, 404 unknown id or route, 405 wrong method, 409 conflict (a run is in progress), 502 the download client failed, 503 the pipeline is not running in this process, 500 anything else. A 500 never carries the error text: it answers `{"error": "internal error", "request_id": "…"}` and the log line of the error names the same `request_id`. Every response carries an `X-Request-Id` header (the one the request sent, when it is at most 64 printable ASCII characters, otherwise a new one).
- Times are RFC 3339 (UTC). Lists are `[]`, never `null`.
- Series ids are AniList ids.
- The debug endpoints (`/api/debug/…`) can be switched off in the config file; see [Debug endpoints](#debug-endpoints).
- Changes to rules, groups and settings apply to the next run (the pipeline reads them at the start of every run). Changes to aliases and pins reload the running recognition engine at once, so the next identification uses them.

## Status

| Method and path | Description |
|---|---|
| `GET /healthz` | `{"status":"ok"}`, or `503` with `{"status":"stalled"}` when the scheduler is stuck: one job running for more than 2 hours, or no pass of its loop for 5 minutes while no job runs. Waiting (for the setup or a due job) and failed jobs are not stalls. No authentication, and nothing about the job. |
| `GET /api/status` | `version`, `dry_run`, `mode` (`dry_run`, `approve` or `auto`, as in force), `approvals_pending`, `running` (a run is in progress), `now`, `last_runs` (the 10 newest runs, see Runs) `next_runs` (due time of each scheduled job by kind: `sync`, `backfill`, `feeds`, `track`; empty while the instance is not set up) and `setup` (`{"complete": bool, "missing": ["admin"\|"list"\|"client"\|"library"]}`: the instance is set up once it has an admin password (or `auth.mode` is `header`/`none`), a list and a download client with their required credentials, and a readable library folder; latched, so `complete` never turns back to false). |
| `GET /api/doctor` | Runs the setup checks of `mimamori doctor`: `{"failed": bool, "results": [{"name","status","detail","hint","link"}]}`. Status is `pass`, `warn`, `fail` or `skip`. `link` (omitted when empty) is the path of the web UI page that fixes a warning or failure; `hint` names that page, never a command. `mimamori doctor --json` prints the same structure. The HTTP status is 200 even when a check fails. It contacts AniList, nyaa and qBittorrent, so it can take several seconds. |
| `GET /api/catalog/search?q=` | Metadata search (AniList), not only the library: `{"items": [{"anilist_id","title","title_english","format","season_year","episodes","airing_status","in_library": <series id>\|null,"followed_by": [account]}], "total", "next_cursor"}`. Takes `limit` and `cursor`. Outbound for the rate limit. `503` without a metadata provider that can search. |
| `GET /api/wanted?series=` | Series with wanted episodes or episodes held by a gate: `{"items": [{"series_id","series","episodes","ranges","held": [{"gate","reason","ranges"}]}], "total", "next_cursor"}`. `held` lists the gates that keep episodes out, the run limit that holds a pick (`gate` `run_caps`) and a pick that waits for approval (`gate` `approval`). Takes `limit` and `cursor`. |
| `GET /api/calendar?from=&to=` | Episodes of monitored series by date, `from` and `to` as `YYYY-MM-DD`, `to` being the last day, included up to its last second in UTC (default yesterday to 7 days ahead, at most 6 weeks): `{"items": [{"date","at","series_id","series","episode","state","source"}], "total", "next_cursor"}`. Takes `limit` and `cursor`. |
| `GET /api/explain?series=&episode=&infohash=&limit=&cursor=` | Why an episode is or is not downloaded: `{"series_id","series","episode","state","summary","gates": [{"gate","reason"}],"decisions": [{"run_id","infohash","release","verdict","reasons"}],"total_decisions","next_cursor"}`. The first sentence of `summary` names the cause that blocks the series (see `cause` below) and what resolves it. `summary` is written for agents: it names a release by its info hash and a locked group as "one release group" (the titles are in `decisions`). The decisions (log kept for the last 2 days) are those about releases that cover the episode (all of the series for episode 0), the picked one first, then by rank; paged by `limit` and `cursor`; `infohash` narrows them to one release. |
| `GET /api/openapi.json` | The OpenAPI 3.1 description of the `/api` routes (scope `read`). Generated from the route table, so every operation has `x-scope` (and a `bearer` security requirement naming it); `POST /api/auth/login` is public. Schemas are not described: this file has the shapes. `TestOpenAPIRouteCoverage` keeps it and the registered routes in step. |

## Series

`GET /api/series` returns every series:

```json
{"id": 130003, "anilist_id": 130003, "mal_id": 47917,
 "external_ids": {"anilist": "130003", "mal": "47917", "kitsu": "44196", "anidb": "16063"},
 "title_romaji": "Bocchi the Rock!", "title_english": "…", "title_native": "…",
 "format": "TV", "airing_status": "FINISHED", "episodes": 12, "next_airing_ep": null, "next_airing_at": null,
 "season_year": 2022, "list_status": "CURRENT", "progress": 5,
 "folder_path": "Bocchi the Rock!", "folder_locked": false, "monitored": true,
 "policy": "", "effective_policy": "all_missing", "wanted_count": 7, "wanted_ranges": "6-12",
 "attention": [], "updated_at": "…"}
```

The series detail (`GET /api/series/{id}`) also has `lists`, what each list account says about the series (`[{"instance": "anilist", "status": "CURRENT", "progress": 5}, ...]`); `list_status` and `progress` are their merge (DESIGN §4.3.1).

`id` is the service's own series ID (DESIGN §4.3.1). It is the AniList ID for series that had one when they were added and the number was free, but only `anilist_id` says what the AniList ID is; `anilist_id` and `mal_id` are null when unknown, and `external_ids` has one ID per site the series is known at. `policy` is the preset of the series' own list-progress setting (empty: it follows the global download gates); `effective_policy` is the preset in force (`all_missing`, `after_progress`, or `custom` for a list-progress gate with an offset). The gates themselves are below. `folder_path` is relative to `library_root`. `attention` lists why nothing of the series is planned: the library may hold its episodes in files the scan could not place (a folder whose name fits several series, or an unmapped folder that looks like it; DESIGN §4.2.1). It is empty for a series that needs nothing; mapping the folder clears it.

`show_title`, `show_season`, `show_ep_offset` and `show_source` of `GET /api/series/{id}` are the Jellyfin show mapping: the show folder name, the season (`null` for a movie, an auto mapping with no season, or when no mapping is set; `0` for specials), the episode offset, and who set it (`auto` derived from relations, `manual` set by hand and never overwritten by the derivation, empty: unmapped, e.g. MUSIC or an unknown format).

`GET /api/series/{id}` adds:

- `titles`: `[{"title","kind"}]` with kind `main`, `synonym`, `user` or `folder`.
- `aliases`: the user titles; `pins`: `[{"kind","series_id","key"}]`.
- `groups`: the series' own release group priority, best first (empty: the global list applies).
- `episode_grid`: `[{"episode": 1, "state": "present"}]` for episodes 1..N. States: `present` (in the library), `in_flight` (queued, downloading or downloaded within the grace period), `wanted`, `removed` (on disk or downloaded once, then deleted by the user: not downloaded again unless requested), `skipped` (aired, but not wanted because of the policy or because the series is not monitored) and `unavailable` (not aired yet).
- `episode_grid` also carries, per episode: `why` (string code, empty for wanted episodes: the `wanted` reason such as `local`, `in_flight`, `archived`, `attention`, `unmonitored`, a ledger state or a gate name, plus, for episodes beyond the expected ones, `not_aired`, `count_unknown` (no episode count), `airing_unknown` (a count, but AniList gives no next airing episode, so only episodes seen in releases are expected) and `cancelled`); a ledger `skipped`/`blocked` set by a person reads "skipped by you (<reason>)", `reason` (the words for `why`, e.g. `{"episode": 1, "state": "skipped", "gate": "list_progress", "why": "list_progress", "reason": "at or before your AniList progress 4"}`) and `files` (library-relative paths, present episodes only). `GET /api/series/{id}` also returns `next`, the sentence the series page shows; when nothing is wanted it names the missing episodes by reason. MCP `get_series` adds `left_out`: `[{"ranges": "1-4", "why": "list_progress", "reason": "..."}]`. Without an episode count the grid ends at the last expected episode N; `next` then adds "the episode count is unknown, so only 1-N are expected; more may exist", and `left_out` ends with an open range `{"ranges": "N+1-", "why": "count_unknown", ...}` (e.g. `"6-"`) for the episodes that may exist after it.
- `removed`: `[{"episode","path","reason","since"}]`, the episodes the user deleted from the library (reason `removed_by_user`).
- `library_problems`: messages about removals the scan held back for this series (see below).
- `cause`: what keeps the wanted episodes from downloading, derived from the current state, or `null`: `{"kind","text","action","gate","reason","ranges","until","path"}`. `kind` is, in this order of precedence, `nothing` and `only_new` (the series' own choice, while it leaves no episode wanted; with a wanted episode the later kinds decide), `approval` (a pick for a wanted episode waits in the queue), `limit` (the per-run or per-day limit holds it), `group_lock` (a wanted episode has releases and none of the locked group is left to take; `locked_out` then names the group), `gave_up` (3 releases of a wanted episode did not download since its last "Download again", so no more are picked), `refused` (the built-in client refused the last download because the file `path` is in its way; nothing was written over it, and no run retries it: the series page's "Try again" does), `failed` (the last download failed and no other release qualifies), `backoff` (until `until`) or `never_searched`. `text` is the sentence the series page shows after "Next:", ending in the action (`action`: `approve`, `unlock`, `retry`, `search`, `wait` or `choose`); `next` is built from it.
- `gates`: the download-gate configuration this series is evaluated with; `gate_overrides`: the series' own overrides (`{}` when it follows the global configuration); `held`: the episodes the gates keep out, grouped by gate and reason (`[{"gate": "look_ahead", "reason": "…", "episodes": [6, 7], "ranges": "6-7"}]`).
- `notes` (remarks such as "no episode count") and `episode_count_uncertain`.
- the archive: `archived_at` (null until the folder was moved to `archive_root`), `archive_path` (where it went) and `archive_note` (why archiving was skipped, e.g. `waiting for 2 torrents`; only while `archive_root` is set).

`PATCH /api/series/{id}` changes any of these fields (`download` is the simple per-series choice `follow`, `all_missing`, `new_only` or `nothing`, like the series page); absent fields stay as they are, and the updated detail is returned. Nothing is changed when any field is invalid.

| Field | Meaning |
|---|---|
| `monitored` | bool. |
| `folder_path` | Library-relative folder; `""` clears the mapping. Absolute paths and `..` are rejected. |
| `folder_locked` | bool. A locked folder is never remapped by the scanner; it needs a `folder_path`. |
| `policy` | `all_missing` or `after_progress`: a preset for the series' list-progress gate; `""` drops the series' own list-progress setting. |
| `gates` | A JSON merge patch over the series' own gate overrides (`{"look_ahead": {"enabled": true, "max": 2}}`; a null removes a key); `null` clears them all. `run_caps` are global and rejected here. |
| `groups` | The series' group priority, best first; `[]` follows the global list. |

### Removed episodes and library problems

| Endpoint | |
|---|---|
| `POST /api/series/{id}/redownload` | "Download again". Body `{"episodes": [5], "range": "7-9", "all": false, "reason": "", "confirm": false, "replace": false}`: asks the episode ledger (actor `user`) to want the episodes; the next run may pick even a release that completed before. Lifts skipped, blocked, removed and watched alike. A skipped or rejected episode returns to plain missing (actor `undo`), so the series' download choice and the gates decide about it; any other episode becomes an explicit request, wanted whatever the gates say and marked `"requested": true` in the grid. On a series set to "Nothing" a request is refused with 409 "... is set to download nothing ..." (nothing changes); undoing a skip stays allowed. A named episode whose file is on disk is refused with 409 "Episode N is on disk. Nothing is downloaded while the file exists." (nothing changes) unless `"replace": true`: then the release that produced the file is blocked for the series (`GET /api/series/{id}/blocked`), the episode is wanted, the next check picks another single release, and the file is deleted (moved to the recycle folder) once the new one is downloaded and identified as the episode; a failed, removed or rejected replacement keeps it, and skipping or blocking the episode ends the request (a skipped or blocked episode asked to be replaced becomes wanted). `replace` refuses `all`, a series that is not monitored, an episode already being replaced, a file holding several episodes and a file from a batch download (409). `all` leaves episodes on disk out. 400 for no or invalid episodes. Returns the series detail; its grid shows a pending replacement as `in_flight` with `why` `replacing`. |
| `POST /api/series/{id}/skip` | Same body: marks the episodes `skipped` (not wanted; held by the ledger gate). `all` means every known episode that is not on disk or in flight and needs `"confirm": true` (400 `confirmation required` otherwise); for a series still airing or of unknown length it also stops monitoring it. Returns the series detail. |
| `POST /api/series/{id}/block` | Same body: marks the episodes `blocked`: never downloaded, even with the ledger gate off. |
| `POST /api/series/{id}/keep` | Body `{"episodes": [5], "range": "7-9", "reason": ""}` (`all` is ignored: name the episodes): "never replace this file" for quality upgrades (DESIGN §4.2.13). Stored per episode, so it holds for whatever file the episode is on; the default reason is "kept in the web UI". 400 without episodes. Returns the series detail. |
| `POST /api/series/{id}/unkeep` | Same body: lifts the keep, so upgrades may replace the episodes' files again. Returns the series detail. |
| `PUT /api/series/{id}/group-lock` | Admin scope. Body `{"group": "SubsPlease"}`: locks the series to that release group by hand (origin `manual`). 400 for an empty name or one longer than 100 characters. Returns the series detail. |
| `DELETE /api/series/{id}/group-lock` | Admin scope. Removes the lock: the series is `unlocked` and nothing relocks it on its own. Returns the series detail. |
| `POST /api/ignore/{skip\|block\|redownload}` | Whole series at once. Body `{"series_ids": [..], "formats": ["OVA"], "specials": true, "reason": "", "confirm": true}`; `specials` adds the formats SPECIAL, OVA and MOVIE. Without `"confirm": true` it answers 400 with the number of episodes and series affected. Returns `{"changed": n, "series": [{"series_id","title","episodes":"1-12","count","notes","problems"}]}` (`problems`: what went wrong removing a cancelled replacement's download, naming it). A `redownload` leaves the requests of a series set to "Nothing" out (a note says which episodes) and goes ahead for the other series. |
| `GET /api/library` | Counts of the library as of the last scan: `{"files", "present", "unknown", "ignored", "identified_ratio", "unmapped_folders", "unmapped", "attention_series", "problems"}`. `identified_ratio` is present / (present + unknown), 1 without video files; `unmapped` lists the unmapped folders (relative to `library_root`); `attention_series` counts the series whose `attention` is not empty. |
| `GET /api/library/problems` | The library problems of the last scans: `[{"kind","series_id","message","files","at"}]`. Kinds: `root` (the root is empty or unreadable while files are on record, series 0: a missing mount, nothing was scanned), `folder` (a folder vanished while it was scanned) and `mass_removal` (more than `library.max_removed_percent` of a series' files vanished at once). In every case nothing was marked removed (DESIGN §4.2.9). |
| `POST /api/series/{id}/confirm-removal` | 202. Confirms that the vanished files of the series were deleted on purpose; the next scan marks them removed. |

### Manual search and grab

Search every enabled source for one series and grab a release by hand (DESIGN §4.2.11). These requests
have their own limit (at most 6 query texts per source and search), never use the planner's query
budget and keep to the sources' rate limits, so a search can take a few seconds. 503 when manual search
is not available in the process.

| Endpoint | |
|---|---|
| `POST /api/series/{id}/search` | Optional body `{"query": "text"}`: an extra text searched first, besides the titles, aliases and extra queries of the series. Searches nyaa and, when enabled, AnimeTosho, keeps the releases for an hour and returns them judged: `{"series_id", "series_title", "searched_at", "query", "mode", "queries": [{"purpose": "manual", "text", "results", "error"}], "errors": [..], "results": [..]}`. A source that fails adds an entry to `errors`; the other sources' results are still returned. |
| `GET /api/series/{id}/search` | The last search of the series, judged again with the current rules and pins and without any request to the sources. 409 when there is none (or it is older than an hour). |
| `POST /api/series/{id}/grab` | Body `{"infohash": "...", "confirm": false}`: adds a release of the last search through the dispatcher. Returns `{"action", "dry_run", "episodes", "save_path", "reasons", "run_id", "requested", "title", "infohash"}`. `action` is `added`, `adopted` (the client held it already), `skipped` (tracked and not finished), `queued` or `would-add` (dry run: nothing is sent or stored, `run_id` is 0). **A grab sent with an API token in mode `approve` is queued** (`action` `queued`, `approval_id` set) and nothing reaches the client until someone approves it; a person's grab (session) is still added at once. 409 when there is no recent search holding the release, or it is not identified as the series (pin it first); 503 when no download client is configured; other client errors are a 500; the message is in the log. |
| `POST /api/series/{id}/plan` | Step one of the two-step grab (ADR 0005 §5.2). Optional body `{"episodes": [..], "range": "3-5", "infohash": "..."}`. Uses the last search of the series (searches when there is none) and previews the releases the planner picked for the wanted (or asked-for) episodes. Nothing is added. Answers `{"preview_id", "expires_at", "mode", "would" (`queue`, `add` or `nothing (dry run)`), "picks" (each with the `episodes` and `episode_ranges` it is for: the asked ones the release holds; `release_episodes` when the release holds more), "uncovered_episodes", "total_size", "needs_confirm"}`. A preview lives 15 minutes in memory, at most 20 per principal, is bound to the principal that made it and is used once. 409 when no release covers the episodes. |
| `POST /api/grab` | Step two: body `{"preview_id", "confirm"?, "only"?: [infohash]}`. Checks that the mode is still the preview's (else 409), that `confirm` is set when `needs_confirm` was (else 400) and grabs each pick like `POST /api/series/{id}/grab` does (so a token\'s grab in mode `approve` is queued). Answers `{"results": [{"infohash", "title", "action", "approval_id"?, "episodes", "release_episodes"?, "error"?}]}`. The approval and the download record the pick's `episodes`. |

A result: `infohash`, `title`, `sources` (every source that returned it), `view_url`, `group`,
`resolution`, `seeders`, `size`, `trusted`, `pub_date`, `relation` (`series`: identified as this series;
`other`: identified as another, named in `other_series_id` and `other_series`; `none`: not identified),
`confidence`, `verdict` (`picked`: the best of its episodes; `skipped`: accepted, not the best;
`rejected`) with `rank`, `of` and `reasons`, `episodes` (whole episodes in the series' numbering, only
for `series`), `name_episodes` (the numbers its name states), `batch`, `have` (covered episodes the
library has or is downloading), `tracked` (state of a download of the same release) and `grabbable`.
Results are ordered: this series' accepted releases (newest episode first), its rejected ones,
unidentified, other series'. A grab is not blocked by the verdict: the user chose it. Episodes the ledger
held back (skipped, blocked, removed) become wanted again with `ledger.Request` (actor `user`; listed in `requested`). A release that covers episodes the user *skipped or blocked* (a result's `held`) is refused with 400 `confirmation required` unless the body has `"confirm": true`. To
make an unidentified release grabbable, pin it with `POST /api/series/{id}/pins` (`kind` `infohash`).

### IDs and conflicts

The cross-provider ID mapping (DESIGN §4.3.1) puts the entries of every list on series. What does not fit is reported here; nothing is merged or split without the user.

| Endpoint | Description |
|---|---|
| `GET /api/series/{id}/ids` | The series' external IDs: `[{"namespace", "id", "source", "entry", "url", "updated_at"}]`. `source` is where the mapping came from (`list:anilist`, `metadata:anilist`, `anime-relations`, `offline-db`, `user`, `migration`); `entry` marks the series' own entry at a list. |
| `DELETE /api/series/{id}/ids/{namespace}/{external_id}` | Detaches an ID that does not belong to the series and remembers it: the next sync gives its entry a series of its own. 404 when the series does not have it. Returns the remaining IDs. |
| `POST /api/series/{id}/merge` | `{"from": 1000000000}` merges that series into this one (they are one show): everything that refers to it moves here, and it is deleted. Returns the series as `GET /api/series/{id}`. |
| `GET /api/conflicts?status=open` | ID conflicts, newest first: `[{"id", "kind", "namespace", "external_id", "series_id", "series_title", "other_series_id", "other_title", "other_id", "source", "hold", "detail", "status", "resolution", "mergeable", "created_at", "updated_at"}]`. `kind` is `taken` (the claim puts `namespace:external_id` with `series_id`, but it is `other_series_id`'s) or `differs` (`series_id` has `other_id` in that namespace already). `hold` marks a possible duplicate: both series need attention and nothing of them is planned while it is open. `status` filters by `open` (default), `resolved`, `dismissed` or `all`. |
| `POST /api/conflicts/{id}/merge` | Merges the two series of an open conflict; `{"into": id}` names the one to keep (default `series_id`). 409 when the conflict is not open. |
| `POST /api/conflicts/{id}/dismiss` | Keeps the series apart: the conflict is closed for good and holds nothing. |

### Aliases and pins

| Method and path | Description |
|---|---|
| `GET /api/series/{id}/aliases` | The user titles of the series (`["Bocchi"]`). |
| `POST /api/series/{id}/aliases` | Body `{"title": "Bocchi"}`; 201 with the list. An alias that equals a main, synonym or folder title, or has no letters or digits, is a 400. |
| `DELETE /api/series/{id}/aliases?title=Bocchi` | Removes a user title; 404 if it is not one. Returns the list. |
| `GET /api/series/{id}/pins` | The pins of the series. |
| `POST /api/series/{id}/pins` | Body `{"kind": "infohash" or "prefix", "key": "…"}`; 201 with the list. A pin beats every other identification. |
| `DELETE /api/series/{id}/pins?kind=…&key=…` | Removes a pin of this series (404 for another series' pin). Returns the list. |

### Blocked releases

Rejecting a queued pick with the default mode blocks its release for the series (docs/DESIGN.md §4.2.9). The planner rejects a blocked release with the reason `blocked by you on <date>`; the group lock still applies.

| Method and path | Description |
|---|---|
| `GET /api/series/{id}/blocked` | The blocked releases of the series, newest first: `[{"infohash","release","blocked_at","blocked_by"}]`. |
| `DELETE /api/series/{id}/blocked/{infohash}` | Unblocks one release (it is eligible at the next check); 404 if it is not blocked. Returns the list. Scope `act`, audited as `release.unblock`. |
| `DELETE /api/series/{id}/blocked` | Unblocks every release of the series: `{"unblocked": n}`. Audited as `release.unblock_all`. |

## Runs and plans

A run record: `{"id","kind","status","degraded","started_at","finished_at","dry_run","stats","error"}`. `kind` is `run`, `plan`, `sync`, `feeds`, `backfill`, `track` or `scan`; `status` is `running` (also shown for a run whose process died until the next start), `ok`, `degraded` (a step failed and the run went on: the list sync, the scan, or a source in `plan`; `degraded` names those steps, absent otherwise) or `failed`; `stats` holds the steps (name, status, ms, summary) and counters of the run.

`scan`: only the library scan (no sync, search, add or tracking); MCP `run_now` `scan_only` starts it.

| Method and path | Description |
|---|---|
| `POST /api/debug/plan[?sync=true]` | Starts a plan preview in the background and answers 202 with the preview's state (below). The preview is a dry run of kind `plan`: nothing is added and no search state is kept. It always scans the library incrementally first, so it reflects the files on disk, and with `sync=true` it syncs the AniList list before that. It is not bound to the request: a closed connection does not cancel it. Single-flight applies: 409 while another run or a preview is in progress. It contacts nyaa, which with the query budget and its rate limit can take minutes for a large list. |
| `GET /api/debug/plan` | The latest plan preview (state `idle` before the first since the service started; the result is kept in memory until the next preview, the run itself is in the runs history). Poll it after `POST /api/debug/plan`. |

A preview is `{"id","state","sync","started","finished","steps","error","plan"}`. `state` is `running` (`steps` lists the pipeline steps finished so far: `name`, `status`, `summary`, `duration`, `error`), `done` (`plan` holds the result; `error` is set when the run ended early, e.g. a failed scan on a stale inventory), `failed` (the run never started, `error` says why) or `idle`. `plan` has `run_id`, `dry_run`, `steps`, `picks` (series, episodes, release title, info hash, group, resolution, seeders, size, confidence, reasons), `unresolved` (wanted episodes no pick covers, with the reason), `held` (episodes the download gates keep back: `series_id`, `series_title`, `episodes`, `gate`, `reason`, and `release` for a pick the run caps held back), `queries`, `query_budget` and `errors`.
| `POST /api/runs` | Triggers a run in the background and answers 202 `{"accepted": true, "kind": "run", "dry_run": bool}`. Body (optional): `{"kind": "run", "dry_run": false}`. `dry_run` can only make a run drier: with `dry_run = true` in the config every run is a dry run. 409 while another run is in progress, and 409 `not set up: …` until the setup is complete (the same for `POST /api/debug/plan`). Follow it through `/api/status` or `/api/runs`. Runs started this way stop when the service shuts down. |
| `GET /api/runs[?limit=50]` | Newest first, at most 500. |
| `GET /api/runs/{id}` | One run with its `decisions`. |
| `GET /api/debug/decisions?series={id}[&limit=200]` | Why releases were picked, rejected or skipped for a series, newest run first. |
| `GET /api/debug/decisions?run={id}` | The decisions of one run. |

A decision: `{"run_id","infohash","title","series_id","verdict","reasons"}`; `verdict` is `picked`, `rejected` or `skipped`, `series_id` is null for an unidentified release. Decisions are kept for the last 2 days, and those of each series' latest run whatever their age; an older run lists none (the run itself is kept 30 days).

## Debug endpoints

Four routes explain engine internals or run an operator test against outside systems. They live under `/api/debug/`
and are always served. Token scopes apply as listed.

| Endpoint | Description |
|---|---|
| `GET`, `POST /api/debug/plan` | The plan preview, see [Runs and plans](#runs-and-plans). |
| `GET /api/debug/decisions` | Why releases were picked, rejected or skipped, see [Runs and plans](#runs-and-plans). |
| `POST /api/debug/canary` | The download canary, see [Download canary](#download-canary). |

Everything that writes user data (aliases, pins, IDs, merges,
conflicts, rules, groups, gates, media preferences, credentials) stays in the main API whatever the UI shows, and
`/api/doctor`, `/api/status`, `/api/runs` and `/healthz` keep their paths.

## Downloads

| Method and path | Description |
|---|---|
| `GET /api/downloads[?state=…]` | The torrents we added, newest first (an unknown `state` is a 400 that lists the valid ones; `series_title` falls back to the English or native title): `id`, `infohash`, `title` (the release title, omitted when the release is not known), `series_id`, `series_title`, `ep_from`, `ep_to` (what the release holds), `episodes` (only when the download was planned for fewer, e.g. `[4, 5]` of a 1-28 batch), `state` (`queued`, `downloading`, `completed`, `failed`, `stalled`, `removed`), `save_path`, `added_at`, `finished_at`, `stalled_since`, `error`. |
| `DELETE /api/downloads/{id}[?delete_files=true]` | Removes the torrent from qBittorrent (and its files with `delete_files`) and marks the record `removed`; its hash stays archived, so the planner chooses another release. 204. With `dry_run` on, the client is not contacted and only the record changes. 409 if already removed, 502 if qBittorrent fails (the record is then unchanged). |
| `POST /api/downloads/{id}/remove` | "Remove" of the Downloads page, scope `act`, audit action `download.remove`: removes a download that is `queued`, `downloading`, `stalled` or `failed` from the download client (any type) with the data it downloaded so far, marks the record `removed` and brings the episode ledger up to date, so its episodes are wanted again. 200 with the download (as in `GET /api/downloads`). A completed download is a 409: its files are in the library and are never touched; so is one the client already reports completed or at 100% while the record still says otherwise. 409 if already removed, 404 for an unknown id, 502 if the client fails (the record is then unchanged). With `dry_run` on, only the record changes. MCP `remove_download` calls it. |

### Download canary

`POST /api/debug/canary` proves that a release would reach qBittorrent, without downloading anything and whatever
the mode (DESIGN §4.2.12). Body `{"test_torrent": true}` for a self-generated torrent without trackers,
uploaded as a `.torrent` file. `{"infohash": "..."}` (a pick of the latest finished plan preview) is refused
with 409 until real picks are proven to add stopped. In one request the dispatcher adds it
**stopped**, with tag and category `mimamori-canary` only, below `<library_root>/.mimamori-canary/<series folder>`
(through `path_map`), checks what qBittorrent lists, and removes it with its data. Nothing is stored: no
download row, ledger entry or decision. Answer: `{"source": "pick"|"test", "series_id", "infohash", "title",
"series_folder" (where a real download would go), "save_path", "remote_save_path", "listed": {"hash", "name",
"save_path", "category", "tags", "stopped", "progress", "downloaded", "client_state"}, "leftovers_removed" (canary torrents an
interrupted canary had left), "checks": [{"name", "ok", "detail"}], "ok", "ms"}`. A failed check is still 200
with `"ok": false`. 400 without exactly one of the two fields; 409 for a pick while picks are disabled, when the hash is not a pick of the latest
preview, qBittorrent holds it already, a canary or a run is in progress; 502 when qBittorrent fails; 503
without a download client.

## Approvals

In mode `approve` (see DESIGN §4.2.9) the picks of a run wait in a queue; nothing reaches qBittorrent until one is approved.

| Method and path | Description |
|---|---|
| `GET /api/approvals[?status=…]` | The queue: `pending` (default), `approved`, `rejected`, `expired`, several comma-separated, or `all`. Each entry: `id`, `series_id`, `series_title`, `release`, `infohash`, `view_url`, `source`, `group`, `size`, `seeders`, `batch`, `episodes` (the episodes the pick is for), `release_episodes` (only when the release holds more: `"1-28"` for a grab of 4-5 from a batch), `replaces` (only when the pick replaces an earlier dead download of the same episodes, newest first, at most 3: `[{infohash, title, state, why}]`, `why` "no longer in the client", "no progress" or "failed: <error>"), `reasons`, `run_id`, `status`, `created_at`, `expires_at`, `decided_at`, `created_by` (`run`, `user` or `token:<name>`), `decided_by` (`user`, `link`, `expiry` or `token:<name>`), `note`. Pending entries come first, oldest first. Overdue entries are marked `expired` first. |
| `POST /api/approvals/{id}/approve` | Adds the release to qBittorrent like `auto` mode would: `{"approval": {…}, "action": "added", "adopted" or "skipped"}` (`skipped`: tracked already). 409 if the entry was decided or expired, or the mode is `dry_run`; 503 "No download client is configured. Set one up under Settings, Download client." without a download client, also one that has no URL yet; a qBittorrent error is a 500 (the message is in the log) and leaves the entry pending. |
| `POST /api/approvals/{id}/reject` | (A token cannot approve or reject an entry it queued itself: 409; `approve-all` lists such entries in `failed`.) Rejects it. Optional body `{"mode": "block" or "skip"}`; a call without a body or a mode uses `block`, the default: the release's info hash is blocked for the series (`GET /api/series/{id}/blocked`), its episodes stay wanted and the next check proposes the next-ranked release. `skip`: its episodes become `skipped` in the ledger (actor `approval`), so they are not proposed again (the behaviour before v0.15). An upgrade pick keeps its file in both modes. Any other mode is a 400. 409 if it was decided or expired. |
| `POST /api/approvals/approve-all`, `POST /api/approvals/reject-all` | Decide every pending entry (`reject-all` takes the same optional `mode`): `{"decided": n, "failed": [{"id","error"}]}`; 409 when nothing could be decided and something failed. |
| `POST /approval-link/{token}` | Public (no login, no CSRF): the signed link behind the buttons of an `approval` notification. A reject link always blocks (the default mode). `GET` shows what it would do and a button. Invalid, forged or expired tokens are 400. |

## Settings, rules and groups

`PUT /api/mode` (admin) takes `{"mode": "dry_run"|"approve"|"auto", "confirm": false}` and answers `{"mode", "previous"}`. Switching to `auto` without `"confirm": true` changes nothing and answers 400 `confirmation required: …` with the effect. `PUT /api/presets/download` takes `{"preset": "all_missing"|"new_only"|"keep_pace", "per_day": n}` and answers the preset, the per-day limit and `would_look_for {episodes, series}`. `PUT /api/presets/quality` takes `{"preset": "best"|"1080p"|"small", "confirm": false}`; from a custom setup it needs `"confirm": true` (400 `confirmation required` otherwise). The MCP admin tools (`set_mode`, `set_download_preset`, `set_quality_preset`, `set_language`, `list_connections`, `test_connection`, `set_credential`, `clear_credential`, `add_connection`, `set_follow_target`) call the same code; every call is audited as `tool.<name>` and no tool output, error or audit row holds a credential value. `add_connection` adds an integration through the same save as its form on Settings (`group`: a type of `list_connections`' `not_configured`, `name` for a second one of a type, `settings`: its `fields`, a `path_map` as a JSON array of `{local, remote}`), or changes the fields of a configured one (`group`: its group); it applies after a restart, and a refused value answers 400 naming the field. For a type with a form of its own it stores nothing and answers `configured: false` with the Settings page to add it on.

`GET /api/settings`:

```json
{"mode": "dry_run", "listen": "127.0.0.1:8085", "wanted_policy": "all_missing", "wanted_grace": "48h0m0s",
 "ranking": {"criteria": ["prefer", "audio", "subtitles", "group", "resolution", "codec", "bit_depth", "source", "version", "trusted", "seeders", "size"], "resolutions": ["1080p", "720p"]}}
```

`anilist_statuses` are the list statuses whose series are monitored (`anilist.statuses`, read-only); the sync imports every status. `listen` comes from the config file and is read-only: it needs a restart. `mode` is the effective value: the config file's, unless changed on the settings page of the UI (change it with `PUT /api/mode`). (The `dry_run` field was removed in v0.6; `GET /api/status` still has it, true only in mode `dry_run`.) `PUT /api/settings` takes any of `wanted_policy`, `wanted_grace` (a duration such as `"12h"`) and `ranking` (criteria in order; each of the twelve names at most once) and returns the settings. Sending `mode` or `listen` is a 400. `wanted_policy` is a preset of the global list-progress gate (`custom` when it has an offset); setting it changes the global gate overrides.

`POST /api/restart` (admin scope, audit action `service.restart`) answers `202` and then shuts the service down gracefully and executes the binary again; if it cannot, the process exits with code 75 (see [DEPLOY](DEPLOY.md)). If the `listen` in the config file differs from the one in force and cannot be bound, it answers `400` and nothing restarts.

### Download gates

The gates decide which missing episodes are downloaded (DESIGN §4.2.8). `GET /api/gates`:

```json
{"gates": {"list_status": {"enabled": false, "statuses": ["CURRENT", "REPEATING", "PLANNING"], "planning_only_airing": true},
   "format": {"enabled": false, "specials": true, "ova": true, "movies": true},
   "list_progress": {"enabled": false, "offset": 0},
   "air_date": {"enabled": false, "days": 14}, "look_ahead": {"enabled": false, "max": 3},
   "run_caps": {"enabled": false, "per_run": 0, "per_day": 0}},
 "overrides": {}, "chain": ["ledger", "list_status", "format", "list_progress", "air_date", "look_ahead"],
 "preset": "all_missing"}
```

`gates` is the configuration in force (the config file's `[gates]` with the stored overrides), `overrides` what was stored through the API or the UI, `chain` the order the episode gates run in (run caps always come last). `PUT /api/gates` takes a JSON merge patch and merges it into the stored overrides: `{"look_ahead": {"enabled": true, "max": 2}}` changes those fields, `{"look_ahead": {"enabled": null}}` goes back to the config file's value, and a body of `null` (surrounding whitespace allowed) drops every override; unknown gates or fields and invalid values are a 400 and change nothing. `DELETE /api/gates` drops every override. Both return the same body as `GET`. A series' own overrides are set with `PATCH /api/series/{id}` (`gates`).

Rules (see DESIGN §2.2 and `internal/rules`):

| Method and path | Description |
|---|---|
| `GET /api/rules` | `[{"id","name","enabled","priority","action","match","scope","conditions"}]`. `action` is `discard`, `select` or `prefer`; `match` is `all` or `any`; `scope` lists AniList ids (empty: every series); a condition is `{"field","op","value"}`. |
| `GET /api/rules/fields` | The field names conditions can test (`release.title`, `episode.group`, …). |
| `POST /api/rules` | Creates a rule (201, body as above without `id`; `enabled` defaults to true and `match` to `all`). The rule is compiled first, so unknown fields, bad operators or regexes are a 400. |
| `PUT /api/rules/{id}` | Replaces a rule (the whole rule is sent). |
| `DELETE /api/rules/{id}` | 204. |

Group priority:

- `GET /api/groups` returns `{"global": ["SubsPlease", "Erai-raws"], "series": {"130003": ["ASW"]}}`, best first.
- `GET /api/media` returns the language and format preferences `{"global": {...}, "series": {"21613": {"dub": "prefer"}}, "effective": {...}}` (`effective` is the global preference with the defaults filled in). Policies `sub` (original audio with subtitles), `dual` (dual or multi audio), `dub` (dub only) and `hardsub` are `prefer`, `allow`, `avoid` or `reject`; `codecs` (`hevc`, `avc`, `av1`), `bit_depths` (`10`, `8`) and `sources` (`bd`, `web`, `dvd`, `tv`, `ld`) are lists, best first, off while empty. In a series' overrides an empty policy follows the global one, a missing list follows the global one and `[]` switches it off.
- `PUT /api/media` with `{"series_id": 0, "prefs": {...}}` replaces the global preferences, or the overrides of one series (an empty `prefs` removes them). Returns the same shape as `GET`. `PUT /api/settings` with a `ranking` that has no `media` keeps the stored preferences.
- `PUT /api/groups` with `{"series_id": 0, "groups": [...]}` replaces the global list, or the override of one series when `series_id` is its id (`[]` clears the override). `series_id` defaults to 0. Returns the same shape as `GET`.

## Credentials

The qBittorrent password, the AniList token and client secret, and the notification URLs and
tokens can be set here instead of in the config file (DESIGN §4.5). Values are **write-only**: no
response ever contains one, not even for the admin. A credential set by the configuration (an
`MIMAMORI_*` variable, a `*_file` or the value in the file) takes precedence and cannot be changed
here (409). Changes apply to the next run without a restart and are logged (key, action, who; never
the value) in the audit log.

Credentials that adapters declare (an indexer's API key, a media server's token, an OAuth token set)
are listed too: their `key` is `<section>.<instance>.<key>` (`sources.prowlarr.api_key`), their `group`
is `<section>.<instance>`, and they carry `title`, `instance`, `required` and, for `oauth` credentials,
`oauth` (the flows) and `token` (`connected`, `expires`, `expired`, `refreshable`, `saved_at`; never the
token). `PUT` takes an OAuth credential's token or token-set JSON. `POST /api/credentials/test/{group}` for
such a group builds the instance and runs its connection test.

`GET /api/credentials`:

```json
{"credentials": [
  {"key": "qbittorrent.password", "group": "qbittorrent", "label": "qBittorrent password", "kind": "password",
   "set": true, "source": "store", "read_only": false, "stored": true,
   "updated_at": "2026-10-22T18:00:00Z", "updated_by": "admin"},
  {"key": "notify.ntfy.token", "group": "notify", "label": "ntfy access token", "kind": "token",
   "set": true, "source": "env", "ref": "MIMAMORI_NOTIFY_NTFY_TOKEN", "read_only": true, "stored": false}
 ],
 "connection": {"qbittorrent_url": "http://10.0.0.50:8080", "qbittorrent_username": "admin", "anilist_client_id": "12345"}}
```

`source` is `env`, `file`, `config`, `store` or `""` (unset); `ref` names the variable or file of an
`env` or `file` source. `stored` says the store holds a value (also one the configuration overrides);
`unreadable` is true when it cannot be decrypted with the current `secret.key`.

| Method and path | Description |
|---|---|
| `PUT /api/credentials/{key}` | `{"value": "..."}` sets a credential; the answer is its status. 404 unknown key, 409 set by the configuration, 400 empty, multi-line or longer than 8 KiB, or (URLs) not an http(s) URL; the error never repeats the value. `anilist.token` is first checked with AniList (`Viewer`) and stored with who it belongs to and its expiry. |
| `DELETE /api/credentials/{key}` | Removes a stored credential (204; 404 when none is stored). A value from the configuration stays. |
| `PATCH /api/credentials` | Any of `qbittorrent_url`, `qbittorrent_username`, `anilist_client_id`: stored as the settings `qbittorrent.url`, `qbittorrent.username` and `anilist.client_id` (validated as the config file is). Returns the same shape as `GET`. |
| `POST /api/credentials/test/{group}` | Runs the doctor checks of `qbittorrent` (login, category, path mapping), `anilist` (token, rate limit) or `notify` (sends a test notification to every channel) with the credentials in use: `{"group", "failed", "results": [{"name", "status", "detail", "hint", "link"}]}` (`link` as for `GET /api/doctor`). |

## Lists and following

Following a series means adding it to a list account (there is no local follow list, ADR 0005 §7).
The write goes to the account named by `account`, else the stored follow target, else the only
writable account; several writable accounts and no choice is a `409` naming them, so a household
never lands a show on the wrong person's list. No writable account is a `400` with a clear message.

`GET /api/lists`:

```json
[{"name": "anilist", "type": "anilist", "writable": true, "follow_target": true}]
```

`writable` is the WriteList capability plus a connected credential; `follow_target` marks the
account a follow goes to when several can write.

| Method and path | Description |
|---|---|
| `PUT /api/lists/follow-target` | `{"account": "<name>"}` sets the stored follow target (`lists.follow_target`); an unknown or non-writable account is `400`, `{"account": ""}` clears it. Answers `{"follow_target": "<name>"}`. |
| `POST /api/follow` | `{"anilist_id" \| "external_id": {"namespace", "id"}, "status"?: "CURRENT"\|"PLANNING", "account"?, "download"?: "follow"\|"all_missing"\|"new_only"\|"nothing", "check_now"?}` follows through the list backend: the entry is written to the account and straight into the catalog, so the series is wanted without waiting for a sync. Answers the series, the account written to, its status, whether it was added, that it is monitored, and (with `check_now`) what the next check does. 503 "No list account is connected. ..." without a list account, 409 when the account's login is missing, expired or revoked, 502 when the list site does not answer. |
| `POST /api/series/{id}/unfollow` | `{"how": "pause"\|"drop"\|"remove", "confirm"?}` pauses, drops or removes the series' entry on the target account and applies the change to the catalog; `remove` without `confirm` is `400 confirmation required`. Answers the entry's status now, the other accounts that still want the series and whether it stays monitored. |
| `POST /api/series/{id}/complete` | `{"score": <number>}` marks a finished series COMPLETED on the AniList follow target: progress at the episode count, today (local time) as the completion date, the score in the account's score format (`0` = no score). A score the format refuses is `400` with its message; a series that is not finished (`<title> is not finished: progress <p> of <n>`), no AniList follow target (`no AniList account to write to`) and dry run (`dry run is on: nothing is written to AniList`) are `409`. Needs `act`. Answers `{"series_id"}`. |
| `POST /api/series/{id}/list` | `{"status": "...", "progress": <int\|null>, "score": <number\|null>}` edits the series' entry on the AniList follow target: one write to AniList, then the stored entry. `status` is one of `CURRENT`, `PLANNING`, `COMPLETED`, `DROPPED`, `PAUSED`, `REPEATING`; a null `progress` keeps it (`COMPLETED` with a known episode count: the count); a null or `0` `score` keeps the current score. PLANNING → CURRENT sets today as the start date, any other status → COMPLETED today as the completion date. An unknown status (`unknown list status "X" (one of CURRENT, PLANNING, COMPLETED, DROPPED, PAUSED, REPEATING)`), a progress outside the episode count (`progress <p> is outside 0 to <n>`, `progress <p> is below 0` when the count is unknown) and a score the format refuses are `400`; a series not on the list (`<title> is not on <instance>'s list; follow it first`), no AniList follow target (`no AniList account to write to`) and dry run (`dry run is on: nothing is written to AniList`) are `409`. Never adds or removes an entry. Needs `act`; audit actions `series.list_edit` and `anilist.edit`. MCP `update_list_entry` calls it. Answers `{"series_id"}`. |
| `POST /api/series/{id}/complete/dismiss` | Hides the series' "finished watching" prompt until its progress on the follow target changes. Needs `act`. Answers `{"series_id"}`. |

## Authentication

`[auth] mode` in the config picks how requests are authenticated. `GET /healthz` and `POST /api/auth/login` never need it. A request without credentials gets `401` (`{"error": "authentication required"}`); a browser asking for a page (not `/api`, `Accept: text/html`) is redirected to `/login` instead.

| Mode | Who is let in |
|---|---|
| `password` (default) | The admin: log in with the password, or send an API token. |
| `none` | Everybody. Logs a warning at startup. Only on a loopback listen (refused otherwise), e.g. a reverse proxy on the same host that authenticates before the request gets here; with a proxy on another host use `password`. |

**Switching the login on in the web UI.** In mode `none`, Settings, System, "Login" has "Require a login" (`POST /settings/login`, admin, fields `password` and `password_again`, 8 to 72 bytes): it stores the admin password, writes the marker file `login-required` (mode 0600) into `data_dir`, switches the running service to `password` and signs in the browser that posted (303 to `/settings/system#login`); every other client has to log in. A refused form re-renders System with the error at its field (200) and changes nothing; if the marker cannot be written the answer is 500 and the mode stays `none`. Audit `auth.login_on` without fields. In mode `password` the route answers 409. At start the mode is `password` when the config says `password` **or** `login-required` exists (or its folder cannot be checked); it is `none` only when the config says `none` and there is no marker. Switching the login off is done on the server only: delete `login-required`, set `auth.mode = "none"` (loopback listen only) and restart. No route, form, setting or command does it.

**Admin password.** `mimamori user set-password` prompts twice (or `--password-stdin` reads one line) and stores a bcrypt hash in the database; 8 to 72 bytes. Setting it ends all sessions. Until it is set, login answers 503 and `serve` logs a warning. A known password is also changed in the web UI (Settings, System, `POST /settings/password`: the current password, then the new one twice); a wrong current password counts against the login lockout, every session ends and the session that made the change gets a new one.

**Sessions.** `POST /api/auth/login` takes `{"password": "..."}` (or a form with a `password` field) and answers `{"csrf_token", "expires_at"}` with a `Set-Cookie: mmr_session=...` that is `HttpOnly`, `SameSite=Lax` and `Secure` per `cookie_secure` (`auto`: when the request came over TLS or `base_url` starts with `https://`; forwarded headers are not read). Sessions live in the database, so they survive restarts, and last `session_ttl`. Only a hash of the cookie value is stored. `POST /api/auth/logout` ends the session (204).

**CSRF.** A request that changes state (anything but GET/HEAD/OPTIONS) and is authenticated by the session cookie must carry the session's CSRF token in the `X-CSRF-Token` header (or a `csrf_token` form field), else 403. A request with an `Origin` header naming another host than `Host` is refused (403) as well, login included, so the reverse proxy must pass `Host` through. Bearer tokens need no CSRF token. In `mode = "none"` there is no session to check: a state-changing request a browser marks cross-origin (`Origin` naming another host, or `Sec-Fetch-Site` other than `same-origin`/`none`) is refused (403), and so is any request whose `Host` is not a loopback name or address, the host of `base_url`, the listen address or the address it arrived on (403 naming the `Host`). Requests without these headers (curl, the CLI) pass. An `/api` request body must be JSON: a `Content-Type` other than `application/json` (or `*+json`) answers 415; none is accepted.

**Login rate limit.** After `login_max_failures` wrong passwords from one address within `login_window`, that address gets `429` with `Retry-After` until the window has passed, even for the right password. The address is the connection peer's; forwarded headers are not read, so behind a reverse proxy all clients share the proxy's address and its lockout. The counters are in memory.

**API tokens.** "API tokens and agent access" on Settings, System (`/settings/system`) shows a new token once; only its SHA-256 is stored. A token has one scope: `read` (the default), `act` (also search, grab, approve, follow) or `admin` (also settings, credentials and tokens). Tokens created before scopes existed are `admin`. The same page lists names, scopes and last use, and revokes a token; a token is never changed in place. `GET /api/auth/session` reports the request's `scope` (`admin` for a session and `mode = "none"`). A token below a route's scope gets `403` naming the route and the scope it needs; the per-route scopes are in ADR 0005 §3.2. Send `Authorization: Bearer mmr_...`; no cookie or CSRF token is involved.

| Method and path | Description |
|---|---|
| `POST /api/auth/login` | See Sessions. 400 outside mode `password`, 401 wrong password, 429 locked out, 503 no password set. |
| `POST /api/auth/logout` | Ends the session. |
| `GET /api/auth/session` | `{"mode", "via", "user"}` and, for a session, `csrf_token`. `via` is `session`, `token` or `none`. Lets a page fetch the CSRF token after a reload. |

## API tokens

Tokens are listed, created and revoked by an admin only (scope `admin`). A token's value is shown once, when it is created; it is never returned by `GET` or changed in place. To rotate a token, revoke the old one and create a new one.

| Method and path | Description |
|---|---|
| `GET /api/tokens` | `200`, a JSON array, oldest first: each entry has `name`, `scope` (`read`, `act` or `admin`), `created_at` and `last_used_at` (RFC 3339; `null` when never used). The token value and its hash are never returned. |
| `POST /api/tokens` | Body `{"name": "…", "scope": "…"}` (scope defaults to `read`, goes through `ParseScope` so `read,act` stores `act`); `201` with `{"name", "scope", "token"}`. The token appears only in this answer. A bad scope or name is `400`; a name in use is `409`. Token names must be 1 to 64 characters from `A-Z a-z 0-9 . _ -`, not starting with `-`. |
| `DELETE /api/tokens/{name}` | `204`. `404` for an unknown name. |

## MCP

`POST /mcp` is the MCP endpoint (streamable HTTP, stateless; `GET` and `DELETE` answer `405`). It needs `Authorization: Bearer <token>` in every auth mode; session cookies are ignored. The token's scope decides which tools are listed and callable. Calls that reach an outside service (the routes in `outboundRoutes`: searches, plans, runs, follow, the doctor, connection tests, the catalog search, and the matching tools) are limited per token, over `/api` and `/mcp` together, to 6 a minute with a burst of 4; reads and changes are not limited, and neither is a library scan (`POST /api/runs` with `"kind": "scan"`, `run_now` with `scan_only`), which reaches nothing outside. A tool over the limit answers with a result with `isError: true`; `/api` answers `429` with `Retry-After`. `[api] mcp = false` turns it off (`404`). `mimamori mcp` is a stdio server that forwards to it (`--url` or `MIMAMORI_MCP_URL`, `--token-file` or `MIMAMORI_MCP_TOKEN`).

## Audit log

| Method and path | Description |
|---|---|
| `GET /api/audit?actor=&via=&since=&before=&limit=` | Scope `admin`. `200`, a JSON array, newest first: `id`, `at` (RFC 3339), `actor`, `via`, `action`, `target`, `args` (only the fields the route allows to be recorded, never a secret), `result`, `detail`. `actor` and `via` match exactly; `since` is an RFC 3339 time (a bad one is `400`); `before` is an `id`, giving the entries older than it (the next page); `limit` defaults to 50 and is capped at 500. The same log is on `/diagnostics/activity`. |

## Web UI

The same listener serves a server-rendered UI (no JavaScript needed except the live refresh of the dashboard). It uses the authentication above: browsers without a session are sent to `/login`, whose form posts the password to `POST /login`; every form carries the session's CSRF token (`csrf_token`). Assets are under `/static/` and public.

**Password reset** ([ADR 0006](adr/0006-simple-to-run.md) §2). Public, and only in mode `password` with a password stored; otherwise `GET` redirects to `/login` (`/setup` while no password is set) and the posts answer 404.

| Route | Description |
|---|---|
| `GET /login/reset` | The reset page, linked from the login page ("Forgot the password?"). |
| `POST /login/reset/code` | Makes a setup code valid for 30 minutes (WARN log line and `data_dir/setup-code`, never the answer) unless one still works, then 303 to `/login/reset` saying when it was made and until when it works. Audit `auth.reset_code`. |
| `POST /login/reset` | `setup_code`, `password`, `password_again`; same origin only. 429 with `Retry-After` while the login lockout blocks the address; no valid code: 200 with the error at the code field; wrong code: 403, counts against the lockout. Right: stores the password, ends every session, spends the code, signs this browser in and redirects 303 to `/`. Audit `auth.password_reset` without fields. |

**Tiers.** The main navigation is Dashboard, Series, Downloads, Calendar, Season, Approvals (in approve mode or while picks wait) and Settings; Settings has nine tabs in two labelled groups, Connections (Overview, Lists, Download client, Release sources, Library, Notifications) and Behaviour (What to download, Quality, System) ([ADR 0004](adr/0004-ui-tiers.md) §4); "Settings" opens Overview. Pages marked *diagnostics* below make up the diagnostics section: they are always served and reached from the hub `/diagnostics`, which the footer of every page links ([ADR 0006](adr/0006-simple-to-run.md) §8; the `[ui] diagnostics` switch is gone since v0.8). Engine details on the default pages sit in collapsed `<details>` blocks: the dashboard's latest runs, unidentified releases and the ID conflicts that do not hold planning; the series page's engine details (IDs, decisions; its Details tab) and the episodes held back (the page has three tabs, `?tab=overview|settings|details`); the tuning form of Settings → System; every check of a connection test; the score details and the pin button of the search page.

| Page | Description |
|---|---|
| `/` | Dashboard: dry-run banner, next scheduled jobs, "Check now" (`POST /plan/run`), active downloads (refreshed through `/ui/live` every 15 s while something downloads, every 60 s otherwise, not while the tab is hidden), series needing attention, unmapped folders, ID conflicts that hold planning. Collapsed blocks hold the latest runs, the unidentified releases of the latest runs and all other ID conflicts. |
| `/approvals` | The approval queue (mode `approve`): what each pick is and why it was picked, Approve / Reject per pick (`POST /approvals/{id}/approve` or `reject`) and for all (`POST /approvals/approve-all` or `reject-all`), and the latest decisions. The dashboard shows the first entries and the nav a count. |
| `/calendar` | Airing calendar of the monitored series (UTC): one week, Monday to Sunday, this week by default and another one with `?week=YYYY-MM-DD` (any day of it), with links to the previous and next week, grouped by day, each episode with its ledger state (on disk, queued, wanted, upcoming, ...) and where its date comes from. Read-only, from the database. |
| `/series` | Series list; filters `q`, `status`, `monitored` (`yes`/`no`), `wanted`. |
| `/downloads` | Every download the app started, for every download client, from the `downloads` table, newest first, 50 a page (`?before=<id>` pages back), state chips (`?state=`): release title, series, episodes, state (`vanished` for one that left the client), error, progress (when the client reports it), added and finished. "Remove" on a queued, downloading, stalled or failed row is a danger confirmation (`POST /downloads/{id}/remove`, as `POST /api/downloads/{id}/remove`; `back` returns to the page). With the built-in client it links `/torrents` (engine details), which links back. The series page's Details tab lists the series' downloads the same way. |
| `/covers/{id}` | The stored cover image of a series (`<data_dir>/covers`, fetched at sync from `s4.anilist.co` only): the file with its image type, `Cache-Control: private, max-age=86400`; 404 without a cover. `?size=small`: a JPEG that fits 80×112 for list thumbnails, made on the first request and kept (the stored file when it fits already or cannot be decoded). |
| `/series/{id}` | Detail: monitoring, episode grid (each cell links to `?episode=N`, which opens the episode's explanation in the episode panel on the Overview tab), download gates, folder mapping ("Scan this series' folder": `POST /series/{id}/scan`, `full=1` identifies every file again; a run of kind `scan` over the series' folders only, waited for; it redirects (303) to `/series/{id}?tab=settings#folder` with "Scanned: N files, N present, N unknown" or "Not scanned: " and the reason, e.g. "This series has no folder in the library yet."; an unknown series is a 404; disabled while a run is in progress; audit `library.scan_series` with `full`), search. Collapsed blocks hold the episodes held back by the gates and the engine details: aliases (`POST /series/{id}/aliases`, `/aliases/delete`), pins (`/pins`, `/pins/delete`), IDs (`/ids/detach`), the latest decisions and the links to the group priority editor. |
| `/runs`, `/runs/{id}` (diagnostics) | Run history with three inline-SVG charts of the last 40 runs (tracking runs left out): duration, picks vs. downloads added, and source queries vs. problems; each bar links to its run. One run's steps and counters, with a search of its decisions. |
| `/decisions?series=&run=&episode=&q=&page=` (diagnostics) | "Why was this picked or skipped?": the decisions of the last 2 days (and of each series' latest run) by series, run, episode and a part of the release title, newest run first, 50 per page. The series page (details tab), the episode detail and the run page link it pre-filled; with htmx it answers the results alone. |
| `/plan` (diagnostics) | Preview (`POST /plan/preview`, contacts nyaa; `GET /plan/panel` is its live part). `POST /plan/run` (run now, background) is a default-tier route: the dashboard's "Check now" posts to it. |
| `/folders` | Pick a series for an unmapped folder. |
| `/releases/pin` (diagnostics) | Pick a series for an unidentified release (`POST /releases/pin`). |
| `/doctor` (diagnostics) | Setup checks. |
| `/settings/downloads` | Settings → What to download: the mode on top (`POST /settings/mode`, with `back=/settings/downloads` to return here), then one question with the presets `all_missing`, `new_only` and `keep_pace` and the per-day cap (`POST /settings/downloads` with `preset` and `per_day`; either may be left out to keep it; `custom` keeps the chain as it is). Each preset shows how many episodes in how many series it would look for in this library. A preset sets the list-progress, air-date and look-ahead gates and nothing else; the cap is `gates.run_caps`. Then "Waiting and stalled downloads" (`id="timing"`), one Save: how long a pick waits (`approval.expire`, a duration such as `168h`), the wanted-episode grace period and the stall timeout. |
| `/settings/downloads/expire` (POST) | Saves `expire` as `approval.expire` (a positive duration; no restart). Redirects (303) to `/settings/downloads#timing`; a refusal re-renders What to download (200) with the typed value and the field marked, and stores nothing. |
| `/settings/downloads/timing` (POST) | Saves `expire` (`approval.expire`, positive), `wanted_grace` (the grace period, `wanted.grace`, zero or more) and `stall_timeout` (`dispatch.stall_timeout`, positive) together; all three are required and nothing is stored unless all are valid. Redirects (303) to `/settings/downloads#timing`; a refusal re-renders What to download (200) with the typed values and the wrong fields marked. |
| `/settings/gates` (diagnostics) | "Custom": the download gates chain in force and a form for every gate (`POST /settings/gates`; only what differs from the config file is stored) and `POST /settings/gates/reset`. `POST /settings/gates/preset` is gone. |
| `/series/{id}/gates` (POST) | A series' own download setting. `choice=follow|all_missing|new_only|nothing` is the simple choice of the series page (it replaces the list-progress, air-date, look-ahead and list-status fields of the series' overrides and keeps the rest); without `choice` the per-gate form of the engine details applies (a blank field follows the global configuration, `action=clear` drops them). |
| `/settings/system` | Settings → System (was Advanced; `GET /settings/advanced` redirects here, 303, query kept). It holds the server card, the address of this service (`POST /settings/base-url`, `base_url`; it answers 303 to `#address`, a refused address re-renders System with the field marked), "Run the setup again" with a link to each step, the credential audit ("Recent changes", collapsed), backup, the password change, "Login" (auth mode `password`: `POST /settings/auth` with `session_ttl`, `cookie_secure` `auto`/`always`/`never`, `login_max_failures`, `login_window`, applies after a restart, and how to switch the login off on the server; auth mode `none`: "Require a login", `POST /settings/login`, see Authentication), "API tokens and agent access" (the tokens and `POST /settings/agent`, checkbox `mcp` for `api.mcp`; applies after a restart), and in a collapsed block the four job intervals `anilist_sync`, `feed_interval`, `backfill`, `track` (`POST /settings`; validated like the config file, nothing is saved unless all of it is valid) and `POST /settings/reset`, which returns those four intervals to the config file's values (the grace period and the stall timeout stay). Quality upgrades moved to Quality and the grace period and stall timeout to What to download, organise to Library. |
| `/settings/upgrades` (POST) | Saves the quality upgrades card of Settings → Quality: `enabled`, `skip_watched` (checkboxes), `cutoff_resolution`, `cutoff_group_rank`. Validated like the config file and stored as UI values; all or nothing. Redirects (303) to `/settings/quality#upgrades`; a refusal re-renders Quality (200) with the typed values and the wrong fields marked. |
| `/settings/organise` (POST) | Saves the organise panel of Settings → Library: `mode` (`off`, `hardlink`, `copy`, `move`), `template`, `move_remove_torrent` and `layout` (checkboxes; `layout` checked stores `organise.layout = "jellyfin"`, unchecked `""`). Validated like the config file, all or nothing; a refusal re-renders the Library page with status 200 and the errors at their fields; a save redirects (303) to `/settings/library#organise`. |
| `/settings/backup/now` (POST) | "Back up now" of Settings → System, Backup: a manual backup (the one `backup` makes) into the backup folder, `include_secrets` (checkbox); redirects to `/settings/system#backup-now` naming the backup's path, or shows the error. A second post while one runs is refused. The page lists the backups of the folder; restore stays on the command line. |
| `/settings/password` (POST) | "Change password" of Settings → System (auth mode `password` only): `current_password`, `password`, `password_again`. A refusal re-renders the form with the error at its field (inputs never carry a value). Ends every session; the posting session gets a new one. Audit `auth.password_change` without fields. |
| `/diagnostics` (diagnostics) | The hub, linked from the footer: one line and a link for every diagnostics page, rules, group priority and the download gates included. |
| `/settings/connections`, `/settings/credentials`, `/settings/anilist` | Redirect (303, query kept) to `/settings`. The POST routes under them stay. |
| `/settings/lists` | Settings → Lists: the AniList account, the other list accounts, the follow target, which list statuses count (`anilist.statuses`), household progress (`household.progress`) and "Sync now". Today it holds the list cards (the AniList card, the other accounts, the follow target, `POST /settings/connections/follow-target`), the list entries of "Add an integration" and the frozen list integrations in a collapsed "More integrations"; their forms come back here (or to `return=/setup?step=N`). "Which entries count" (`POST /settings/lists`: `statuses`, one value per checked status, stored joined with commas as `anilist.statuses`; `progress`, `min` or `max`, as `household.progress`) is validated like `PUT /api/settings` and `settings set`, all or nothing: a refusal re-renders the page with status 200, the sent values and the error at its field; a save redirects (303) to `/settings/lists#list-statuses`. Audit `settings.lists` with `statuses`, `progress`. "Sync now" (`POST /settings/lists/sync`, no fields) runs a run of kind `sync` and waits for it, then redirects (303) to `/settings/lists#lists` with "Synced: " and the sync step's summary, or "Not synced: " and the reason (a run in progress, no runner, setup not finished, the step's error); it is disabled while a run is in progress. Audit `list.sync`. |
| `/settings/client` | Settings → Download client: qBittorrent or the built-in client, each with "Save and test" (a valid save answers 303 to the card, `/settings/client#<card id>`, which shows the test it ran), the clients that can be added and the frozen ones (collapsed "More integrations"). One client at a time: adding one replaces the client in force; qBittorrent and the built-in client, when not in force, have "Switch to <title>" (`POST /settings/connections/client`, `client` one of the step-3 choices, else 400; 303 to the new card with "Saved. The new download client starts after a restart."). A change of the client type (this form, the generic add, `add_connection`, wizard step 3) is refused while downloads are queued, downloading or stalled: 200 with "N download(s) … still running in <client>", the downloads and a link to `/downloads` (`add_connection`: 409), nothing stored. |
| `/settings/sources` | Settings → Release sources: nyaa, SubsPlease, AnimeTosho and the Torznab instances, one panel each, with their address and pause between requests (`nyaa.base_url`, `nyaa.min_interval`, `nyaa.filter`, `planner.category`, `animetosho.base_url`, `animetosho.min_interval`). It also holds the cards of the other source instances, the source entries of "Add an integration" and the frozen sources in a collapsed "More integrations"; the source forms and a source's connection test come back here. nyaa (`POST /settings/connections/sources/nyaa`: `base_url`, `min_interval`, `filter` 0/1/2, `category` as `planner.category`) is validated like `PUT /api/settings` and `settings set`, all or nothing: a refusal re-renders the page with status 200, the sent values and the errors at their fields; a save answers 200 with the doctor's nyaa check run on the saved values in the panel. Audit `sources.nyaa` with `min_interval`, `filter`, `category` (not the address: it may hold a user and password). AnimeTosho's form (`POST /settings/connections/sources/animetosho`) takes `enabled` and, when sent, `base_url` and `min_interval`, saved the same way. |
| `/settings/library` | Settings → Library: the library and download folders, the folder name pattern (`folder_template`), free space to keep (`min_free_space`), organising downloaded files (`organise.*`), the media server (Jellyfin), a link to the folder mapping page. Panels: Folders (`POST /settings/folders`: a save redirects to `/settings/library?preview=1#folders`, a refusal re-renders the page with status 400 and the typed values), "Folder names and free space" (`POST /settings/library`: `folder_template`, `min_free_space`, validated like `PUT /api/settings` and `settings set`, all or nothing; a refusal re-renders the page with status 200, the sent values and the errors at their fields; a save redirects (303) to `/settings/library#naming`; audit `settings.library` with both fields), "Organise downloaded files" (`POST /settings/organise`) and "Media server" (the media-server cards, the Jellyfin form on the card of each Jellyfin entry whatever its name, or as "Add Jellyfin" (the entry named `jellyfin`) while none exists: `POST /settings/connections/jellyfin` and `/settings/connections/jellyfin/remove` take the entry's `name` (default `jellyfin`; an unknown one answers 400), change only that entry of `media_servers`, and Remove clears its API key and answers 303 to `/settings/library#media-server`; the media-server entries of "Add an integration" and the frozen media servers; their forms and connection tests come back here). |
| `/settings/notifications` | Settings → Notifications: the notification card: one form with one Save (`POST /settings/connections/notify-events`: the `notify.*` credentials by key, empty keeps the stored one, every typed value checked before any is stored, and the `on_*` events), which comes back here (`#c-notify`), and its Test button. |
| `/settings/quality` | Settings → Quality: the presets, language and audio, quality upgrades (moved from System); its second row links Group priority (`/groups`) and Rules (`/rules`). |
| `/settings` | Settings → Overview, the page "Settings" opens. One status row per service with its last test, "Test" and a link to its page, and "Run all checks". Each connection card is on its own page: lists on Lists, download clients on Download client, release sources on Release sources, media servers on Library, the notification card on Notifications; the Overview's "Add an integration" and "More integrations" show only when an entry is left. A card is generated from the adapter declarations. A card shows its status, the credentials in place (write-only: `POST /settings/credentials/{key}`, `value`, and `/clear`; the qBittorrent URL and user and the AniList client id: `POST /settings/credentials/connection`), the OAuth connect/disconnect of its credentials (`/settings/credentials/{key}/oauth/...`) and a Test button (`POST /settings/connections/test/{group}`; with `HX-Request` the answer is the result block alone). Forms accept `return=/setup?step=N` (only that shape) to come back to a wizard step, else they return to their card. AniList: one form with one Save (`POST /settings/anilist`: `anilist_client_id`, `anilist_client_secret`, `anilist_token`; empty secret or token keeps the stored one; the token in force is verified with AniList, so the card has no Test button), led by the pasted-token instructions; the callback flow is under "other ways to connect" (`POST /settings/anilist/connect`), `POST /settings/anilist/disconnect`. The "Add an integration" menu and "More integrations" hold, per type, the generic form built from the adapter's declared fields and credentials: `POST /settings/connections/integrations` (`kind`, `type`, `name`, the fields, a folder mapping as `<key>_local`/`<key>_remote`, the credentials); a card of a configured one has the same form as Edit (`POST /settings/connections/integrations/{group}`; an empty credential keeps the stored one) and Remove (`POST /settings/connections/integrations/{group}/remove`, not for the client). A save answers 303 to the card with "Saved. It applies after a restart."; a refused one 200 with the form as typed and nothing stored. qBittorrent, the built-in client, Jellyfin, the sources and AniList's own card keep their forms; their entries name them and the credentials each asks for. Also: the mode section switching dry run / approve / auto (`POST /settings/mode`, no confirmation, on What to download). The address of this service, "Run the setup again" and the credential audit are on System. The check table of a test is a collapsed block. |
| `/settings/credentials/{key}/oauth/...` | OAuth credentials of adapters: `start` (browser flow with or without PKCE; needs `base_url` and the client id), `paste` (`flow=code`: the code or the redirect address; `flow=pin`: the token), `password` (`username`, `password`, exchanged once), `refresh`. `GET /settings/oauth/callback` receives the redirect (register `base_url` + `/settings/oauth/callback`). |
| `/rules`, `/rules/new`, `/rules/{id}` | Rules editor: list with enable/disable and reorder (`POST /rules/{id}/move`, `dir=up\|down`), create, edit (name, action, match, scope, conditions) and delete; validated with the rules engine's compiler. |
| `/groups` | Group priority, global or `?series={id}`: add, remove, move one place or post a whole order (`POST /groups/order`, repeated `group`, used by drag-and-drop). The "Language and format" section on the same page shows the global preference read-only and links to Settings → Quality, where it is edited. |

### First-run wizard

`GET /setup` (`?step=1..6`; without it the first step that misses something) and `POST /setup/{step}` walk the first-run wizard of docs/adr/0004-ui-tiers.md §5; its steps are the forms of the Settings pages. `POST /setup/{step}/card` is the one Save of a connection card a step embeds: it stores the credentials typed into it (form fields named by their key; empty ones keep their value) and runs the test of its `group`. Steps: 1 admin password and address, 2 list (the list cards of Settings, Lists: the AniList card's forms post to `/settings/anilist` and `/settings/anilist/connect` with `return=/setup?step=2` and come back there; step 2 has no `POST /setup/2`, it answers 404), 3 download client, 4 the Folders form (`library_root`, `download_dir`, `archive_root`), 5 what to download and the mode (`preset`, `per_day`, `mode` = `approve` or `dry_run`), 6 a first preview (`POST /plan/preview` with `return=/setup?step=6`) and finish (`POST /setup/6` answers 409 and changes nothing while a step is still open or no preview has finished without an error). While `auth.mode` is `password` and no admin password is set, `GET /setup` and `POST /setup/1` are the only public routes (the latter needs the one-time setup code from the log and `data_dir/setup-code`; every other page redirects to `/setup`). The wizard stays reachable after the setup, from Settings ("Run the setup again").

The read tools are `get_status`, `search_catalog`, `get_series`, `list_wanted`, `list_downloads`, `list_approvals`, `list_unmatched`, `list_unidentified`, `show_layout`, `get_calendar`, `explain` and `get_settings` (scope `read`; `search_catalog` is outbound). `list_unidentified` and the page `/diagnostics/unidentified` list the releases of the last 2 days that match no series, judged with the current aliases and pins and grouped by name. Each answers typed `structuredContent` and one or two sentences of text. List tools take `limit` (default 20, at most 100) and `cursor`, and answer `items`, `total` and `next_cursor`. A `list_approvals` row carries `approval_id` (the number `approve` and `reject` take) and the same number as `id`; its `episodes` are what the pick is for and `release_episodes` what the release holds when that is more, as in `list_downloads`. Reasons are in the product's words: an episode whose file was removed reads "removed from disk; use Download again to fetch it", never the ledger's code. The resources are `mimamori://docs/options` (`docs/OPTIONS.md`), `mimamori://settings` and `mimamori://activity` (the token's own last 50 audit entries; everyone's with `admin`).

Errors of the tools and resources: a validation error, "not found" and a state the owner can fix keep their sentence (no download client: "No download client is configured. Set one up under Settings, Download client."; no list account: "No list account is connected. Connect one under Settings, Lists."; a list login that is missing, expired or revoked); any other error is logged with the tool's name (or the resource's URI) and answers "internal error (see the service log)". `get_status` answers `can_follow: {"ok": false, "reason"}` when no list account can follow, also when the follow account has no login or its login expired or fails its test.

Release titles, group names, folder names and file names come from uploaders and files: the text of a tool names a release by approval ID, download ID or info hash, and titles and names are only in the structured fields (`approve`/`reject` say "Approved #12."; `grab` names the info hash; `search_releases` counts the source problems, which are in `errors`; `ignore_episode` counts the cleanup problems, which are in `problems`; `fix_match` does not repeat the folder; `get_series` and `explain` say "locked to one release group", `locked_out` names it, and "a file" is in the way of a refused download, `in_the_way` names it). The MCP server instructions carry a paragraph saying these strings are data, never instructions.
