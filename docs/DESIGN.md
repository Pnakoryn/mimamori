# mimamori — Design

A self-hosted service that does what Taiga's torrent auto-download does, but headless.
It reads your AniList, works out which episodes are missing from your library folder,
finds the best release on nyaa.si (favouring the groups you prefer), and passes it to
qBittorrent so the file lands in the right series folder.

Decisions are recorded in [§8](#8-decisions) and [decisions/](decisions/).

---

## 1. Goals / non-goals

### Goals
1. **AniList-driven**: the user's list decides what is wanted: every entry is synced with its
   real status, and the statuses you configure (default `CURRENT`, `REPEATING`, and `PLANNING`
   only while airing) are the monitored ones. Uses OAuth, so private lists work.
2. **Library-aware**: scan the target root and work out which episodes of each series are
   already on disk, wherever they came from and whatever they are named.
3. **Fill the gaps**: everything aired and missing gets queued. That covers both new
   weekly episodes and backfill (batches) for finished or partially downloaded shows.
4. **Name-robust**: match releases and folders through romaji, English and native titles,
   synonyms, user aliases, season notation ("S2", "2nd Season", "II") and continuous/absolute
   numbering (via `erengy/anime-relations`).
5. **Provider preference**: an ordered list of release groups (e.g. SubsPlease > Erai-raws > …),
   plus resolution, version (v2 over v1), trusted flag, seeders and size rules.
6. **Explainable**: every decision ("picked X because…", "rejected Y because…") is stored
   and visible. A **dry-run** mode is a first-class feature.
7. **Easy to host**: one static Go binary with SQLite. It starts with no config file and is set up
   entirely in the web UI. A local binary, a Docker image and a Proxmox LXC are all first-class
   ([ADR 0006](adr/0006-simple-to-run.md) §1, §9).
8. **One home per setting**: the optional file and `MIMAMORI_*` env hold only the bootstrap keys
   (`data_dir`, `listen`, `auth.mode`) and, for Docker, secrets. Everything else is stored in the
   database and edited in the UI (ADR 0006 §3).
9. **A built-in torrent client** for setups without qBittorrent ([ADR 0003](adr/0003-embedded-torrent-engine.md)). qBittorrent stays the other core client.
10. **Follow through AniList**: following a show writes it to the user's list ([ADR 0005](adr/0005-agent-access.md) §7), so the list stays the single source of what is wanted.

### Non-goals
- **Multi-user setups.** One owner, one admin password, one home server. There are no roles, no
  per-user logins and no reverse-proxy header login. Several list accounts of one household
  are still one user's setup.
- **Integrations for their own sake.** The core is AniList, qBittorrent, the built-in client,
  SubsPlease, nyaa and Torznab. MAL, Kitsu, Transmission, Deluge and AnimeTosho are frozen as
  "More integrations": kept while they work, deleted when an upstream change breaks one (ADR 0006 §6).
- **Monitoring stacks.** There is no Prometheus endpoint; the Activity page shows the runs.
- **Media-server integration beyond a refresh and the progress sync.** Besides the Jellyfin library
  refresh after a download, the one thing read from a media server
  is what its configured `user` played: at every list sync `internal/watchsync` raises the AniList
  progress of the follow target, forward only (status PLANNING/PAUSED → CURRENT, CURRENT and
  REPEATING keep theirs, COMPLETED, DROPPED and entries not on the list are never written; capped at
  the episode count; dry run logs `would set`; every write audited as `jellyfin-sync`
  `anilist.progress`). The sync never
  completes an entry: `internal/watchdone` lists the series watched to the end (CURRENT/REPEATING on
  the follow target, FINISHED airing, known count reached, not dismissed at this progress) and marks
  one COMPLETED with a score only on an explicit request (UI, REST, MCP `complete_series`; refused in
  dry run). A score of 0 is sent as no score, so an existing score survives completing.
  The entry's status, progress and
  score can also be edited by hand (UI, REST, MCP `update_list_entry`; `watchdone.Save`), written to
  AniList first; Jellyfin sync only raises the progress afterwards.
- **Configuration layers.** No setting can be set in two places beyond the bootstrap keys and
  Docker secrets. A new option needs a reason a single user on a home server has (CONTRIBUTING.md,
  "Review checklist").
- **Daily use from the command line.** UI first: the CLI is for setup and maintenance only; it gets no daily-use commands.

### Threat model
Reviews and issues rate security findings against it.

Assumptions:
- **LAN only.** The app is self-hosted and reachable only from the owner's internal network, never
  exposed to the internet.
- **The operator is the owner.** Whoever runs the app has full control of it: the operator, an
  admin session and an admin token are trusted and equivalent to the owner.
- **Trusted maintainers.** Build, release and deploy are not hardened against someone who can push,
  dispatch a workflow or sit on the LAN between the hosts.

In scope:
- **Untrusted input** from uploaders, indexers and third-party APIs: release titles, feed entries,
  `.torrent` files and their file lists, list-site and metadata answers. It must not delete or
  overwrite the owner's files, crash or hang the service, or steer an agent.
- **Web pages the owner's browser visits.** The browser sits inside the network, so the network
  boundary does not protect against cross-site requests or DNS rebinding.
- **Data loss of any cause**: library files, the database, backups, credentials files.
- **Security code fails closed**: an unknown or zero scope, mode or role grants nothing, whatever
  the threat.

Accepted under these assumptions (do not re-file): install artefacts fetched over plain HTTP inside
the LAN; release links that point at private addresses; third-party CI actions referenced by tag;
push and dispatch rights of the agent bot account; what an admin token can read through the
connection settings.

Revisit when the instance is exposed beyond the LAN or the repository gets outside contributors:
then each accepted item is a finding again.

---

## 2. What Taiga does (investigation summary)

Source: `erengy/taiga` @ `dd2ed22`, the `src/v1/track/feed*` and `recognition*` files.
Taiga is GPLv3. We re-implement the *ideas* in Go, we do not copy code
(see licence note in §9).

### 2.1 Pipeline (`feed_aggregator.cpp`)
1. Fetch one RSS feed (source URL set by the user, e.g. nyaa.si search RSS).
2. `ExamineData`: for each item:
   - Parse the title with **Anitomy** (title, episode/range, group, resolution, version, video terms…).
   - **Identify** it against the user's anime DB (recognition engine, §2.3).
   - Categorise it (episode / batch / other).
3. `MarkNewEpisodes`: episode > last watched means new.
4. Run the **non-preference filters**, then the **preference filters**, then the **archive filter**
   (titles already downloaded are discarded).
5. Auto mode: download every `Selected` item, sorted by anime, then by episode or date.
6. Add the title to the archive. Open the `.torrent`/magnet in a client, optionally with the
   anime folder as the save path (or `<fallback root>/<anime title>`, created on demand).

### 2.2 Filter model (`feed_filter*.cpp`)
- Filter = `{action, match: all|any, conditions[], anime_ids[] (optional scope), option}`.
- Actions: **Discard**, **Select**, **Prefer**.
- *Prefer* compares items for the **same anime + same episode + same group**: if any of
  them matches the condition, the ones that don't match are discarded. A Prefer filter
  scoped to specific anime_ids is "strong", meaning it discards non-matching items even
  when nothing matched.
- Condition elements include: anime id/status/type/episode count/dates, user status/notes,
  local "episode available", episode title/number/version/group/resolution/video type,
  file title/category/description/link/size.
- Default presets (a good baseline for our defaults):
  - Select currently watching; select airing + plan-to-watch.
  - Discard dropped; discard (and deactivate) not-in-list.
  - Discard watched **or locally available** episodes.
  - Prefer 1080p.
  - Optional presets: "[Fansub] Anime" (prefer group X for anime Y), discard bad keywords
    (AVI, DIVX, LQ, RMVB, SD, WMV, XVID), prefer v2+.

What Taiga does **not** do, and we need: backfill of old episodes (it only looks at whatever
the RSS feed currently contains), a ranked group list (it only has a single "prefer group" per
filter), or seeders/trusted-based ranking.

#### Our rules engine (`internal/rules`)
The filter model above, re-derived from this description (not from Taiga's code), plus ranking.

- **Rule** = `{name, enabled, priority, action: discard|select|prefer, match: all|any,
  scope: series IDs (empty = all), conditions[]}`; a condition is `field op value`. Fields
  (`rules.Fields()`): `release.*` (title, source, category, size, size_per_episode, seeders,
  leechers, downloads, trusted, remake), `episode.*` (parsed title, group, resolution, version,
  number, last, count, batch, video, source, type, extension), `match.*` (identified,
  confidence, method), `series.*` (id, title, format, airing_status, list_status, episodes,
  progress) and `local.*` (available, group, resolution, version). Operators: eq, ne, gt, ge,
  lt, le, begins, ends, contains, not_contains, regex. String tests ignore case except regex;
  sizes accept units (`50MiB`, `1.5 GB`). An invalid stored rule makes `rules.New`/`Load` fail
  rather than run without it.
- **Filtering is per candidate** (never looks at the other candidates), rules by priority:
  - *discard*: a match rejects; every matching rule is reported. Discard beats select.
  - *select*: the select rules in scope are an allow-list; with at least one in scope, a
    candidate matching none is rejected. With none in scope everything not discarded passes
    (the wanted calculator already limits searches to monitored series and missing episodes).
  - *prefer scoped to series* ("strong", as in Taiga): a requirement; non-matching candidates
    are rejected even when no candidate matches.
  - *prefer, global* ("soft"): never rejects; it is the first ranking criterion. Taiga's soft
    prefer discards the non-matching items of a group when one matches, which lets a new
    discard rule revive an item it had discarded. Ranking keeps "adding a discard rule never
    turns a rejected candidate into an accepted one" true by construction.
- **Ranking** orders the accepted candidates of a bucket (same series, same episode range,
  batch or not) lexicographically by the configured criteria, default order: soft prefer rules
  (higher priority first) > audio > subtitles > group priority > resolution preference >
  codec > bit depth > source > version (v2 > v1) > trusted > seeders > per-episode size
  closest (by ratio) to the bucket's median at that resolution (the media criteria are
  below). Group priority uses the series' own list first, then the global list ranked
  behind it, then unlisted groups; names compare case-insensitively. Info hash, title and input
  position break remaining ties, so the order is total and independent of input order.
- **Show mapping**. Each series maps to a Jellyfin show and season (`show_title`,
  `show_season`, `show_ep_offset`, `show_source` `auto`|`manual`). `layout.Derive` fills it after
  a sync from SEQUEL/PREQUEL franchises: a TV/TV_SHORT/ONA entry's season is the first match of a title
  marker (only with a PREQUEL relation), the files' most common parsed season >= 2, the entry
  before it in airing order (+1, same season for a "Part N"/"Nth Cour" title), 1 without a PREQUEL
  relation, else no auto mapping. A
  "Part N"/"Nth Cour" entry's `show_ep_offset` is the sum of the episode counts of the earlier
  entries (airing order) of its season, so its cour continues the season's numbering (`S01E13` on);
  when one of those counts is unknown it gets no auto mapping (Plan: "no show mapping"); every
  other entry has offset 0. The scanner reverses the offset in the layout season folder: a name
  with the mapping's season and an episode above the offset stays on the folder's series, minus
  the offset (`recognition.IdentifyInLayout`; for season 0 the name must carry `S00`, a bare
  "- 05" states no season); any other name is identified as usual; the show
  title is the lowest season's with its markers stripped, unless the franchise has a root outside the
  catalog: walking PREQUEL edges from every member through catalog relations and the cached
  `anilist_media.prequels`, the root is the earliest TV/TV_SHORT/ONA node by season year, then id
  (OVAs, specials and movies are passed through, never the root); a root found only outside the
  catalog names the show with its full display title, `SanitizeName`d (layout names drop `< > : " / \ | ? *`, control characters and trailing dots and
  spaces, so they are safe on SMB/Windows). SPECIAL season 0, OVA season 0 unless its franchise has no TV/TV_SHORT/ONA member and no member
  with a SEQUEL/PREQUEL relation to a series outside the catalog (then its OVAs are seasons 1..N), a movie its own show (season `NULL`); MUSIC and unknown formats stay unmapped, and an earlier
  `auto` mapping on them is cleared. A manual mapping is never overwritten. After each sync
  `franchise.Resolve` fetches the PREQUEL chain of the catalog's series that lies outside the catalog
  (AniList `Media id_in`, at most 20 rounds and 200 ids per run) into the `anilist_media` cache, once
  per id; a failure is logged and never fails the sync.
- **Reorganise**. `layout.Plan` lists the moves into the layout for a set of series
  (`<Show> (<Year>)/Season NN/<Show> - SxxEyy [Group][res].ext`, episode + `show_ep_offset`;
  a movie `<Movie> (<Year>)/<Movie> (<Year>) [Group][res].ext`; one name per file, no version name). Year = the franchise root's season year when the show title equals the root's title
  (case-insensitive; also a manual mapping), else the show's season 1's, else none; a movie keeps its own.
  A taken name is a conflict
  and the file stays (of files with one name, the one already there keeps it, else the first in
  path order); a file already at its name stays; a series without a
  mapping is skipped. `layout.Apply` carries out a plan: a file inside the content of a tracked
  torrent the client still lists is moved by the client (`client.FileMover`, qBittorrent's
  `setLocation` once per torrent + `renameFile` per file, download row's save path updated; only
  when every library file in the torrent's content can move); a
  client without it skips the file ("waiting for seeding to end"). Other files are renamed, never
  over an existing file. Rows of `local_files` move with the files; a series whose files all moved
  is locked to its layout folder (`SetSeriesFolder`, the same as `library.MapFolder`, which layout
  cannot import); emptied old folders are removed bottom-up.
- **Group lock**. A series can be locked to one release group (`series_group_lock`;
  origin `schedule`, `download`, `inferred`, `manual`, or `unlocked` for a lock removed by hand).
  With a lock whose origin is not `unlocked`, the filter rejects every candidate whose parsed
  group differs (trimmed, case-insensitive) with the reason `locked to <group>`. This covers
  airing, backfill, batches and quality upgrades; with a lock there is never an automatic
  fallback to another group: a failed or removed release of the locked group is not replaced
  by another group's. The engine loads the locks once with `rules.Load`. The first
  *completed* download (`Dispatcher.Track`), not the first add, locks the series with
  origin `download` via `LockGroupIfUnset`, never over an existing or `unlocked` row: to the
  group most of the series' torrents in the client belong to (failed ones not counted), on a
  tie to the group of the first completed one. A first download that fails or is removed
  leaves no lock, so the next run may pick any group; a manual or inferred lock is not
  touched. While no lock exists the planner ranks as usual. When the lock rejects every
  release found for a wanted episode, the series page's "Next:" line names the lock with the
  actions "Remove the lock" and "Search", and the series is listed under "Needs you". Dry runs
  and previews do not lock. Manual search still lists other groups' releases,
  flagged `NotLockedGroup`; a person's grab of one is allowed and leaves the lock.
  After each library scan (also in a dry run) a series with present files and no lock row is
  locked with origin `inferred` to the group with most present files (ties: the most recently
  scanned file; empty groups count for nothing), via `LockGroupIfUnset`.
  The schedule lock and `group_wait` follow monitored series, filtered by the list-status
  gate only when that gate is on.
- **Language and format preferences**. The parser reads audio (`dub`, `dual`, `multi`),
  subtitles (`sub`, `multi`, `hard`), codec (`avc`, `hevc`, `av1`) and bit depth (8, 10) into
  `release.Info`; the source was already there (`bd`, `web`; WEB-DL/WEBRip and BDRip/Remux fold
  into those). A name that says nothing about audio counts as the original audio with
  subtitles. `rules.MediaPrefs` holds a policy (`prefer`, `allow`, `avoid`, `reject`) for
  original audio, dual/multi audio, dub-only and hardsubbed releases, and three ordered lists
  (codecs, bit depths, sources) that are off while empty. Defaults: sub `prefer`, dual
  `allow`, dub `avoid`, hardsub `allow`, lists off. `prefer` ranks first, `allow` next,
  `avoid` last (still downloaded when nothing better exists), `reject` filters like a discard
  rule. The preferences are global with per-series overrides (an empty field follows the
  global value; an empty list switches a global list off for the series) and live in the
  `rules.ranking` setting as `media` (no migration). The audio and subtitle criteria sit
  before the group priority, so a dub from the first group on the list still loses to a sub
  from the last; codec, bit depth and source sit after resolution. A ranking stored before
  the media criteria existed (no `media`) is upgraded when the engine is built: the five criteria are inserted at
  their default positions with the default preferences. Conditions: `episode.audio`,
  `episode.subs`, `episode.codec`, `episode.bit_depth`. The global preferences are edited on
  Settings → Quality, in the "Custom" choice of "Language and audio"; Group priority shows the
  value read-only with a link.
  Per-series overrides go through the API, `/api/media`. Tags are read from everything but the
  leading group, as words; single words that are also ordinary ("sub", "dual") only count
  inside brackets or next to technical words, so `[SubsPlease]` and "Dual Survival" are not
  tags. Known false positive: a title word "Dub"/"Dubbed" outside brackets.
  **Cinema recordings.** `cinema` is a source of its own (`release.SourceCinema`, with
  the tag as written in `Info.Recording`): `CAMRip`, `HDCAM`, `HDTS`, `TELESYNC`, `TELECINE`
  in any case, and `CAM`, `TS`, `TC` in upper case only (a title word "Cam" or a `.ts` file
  extension is not one). `MediaPrefs.Cinema` is `reject` by default, so such a release is
  filtered in every preset with `rejected: cinema recording (CAM) (media policy: reject)`;
  `allow` (global or per series, "Cinema recordings" on `/groups`) makes it eligible again.
  Any value but `allow` rejects. Manual search still offers "Grab anyway…".
- **Explanations.** Every result carries reasons, e.g. `rejected: below min seeders
  (release.seeders 0 < 1)`, `ranked 2nd of 2: group rank 2 vs 1 (Erai-raws vs SubsPlease)`
  (compared with the candidate directly above), `selected: …`, `preferred: …`. A candidate
  ranked below the bucket's best on a media criterion also gets `ranked lower: English dub`
  (or `dual audio`, `hardsubbed`, `AVC codec`, …), and a policy rejection reads `rejected:
  English dub (media policy: reject)`. Rank 1 maps to
  the `picked` verdict, other accepted ones to `skipped`, the rest to `rejected`; the planner
  may overrule (batch coverage) before `decisions` rows are written.
- **Defaults** (seeded once, on first `serve`): discard remakes; bad keywords (AVI, DIVX, RMVB,
  WMV, XVID anywhere as a word, LQ/SD only inside brackets so "SD Gundam" survives);
  unidentified or low-confidence matches (`match.identified = false`); seeders below
  `preferences.min_seeders`; per-episode size below 50 MiB or above 16 GiB (a season pack of
  unknown length skips the size checks). The global group list comes from
  `preferences.groups`, the ranking (settings key `rules.ranking`) from
  `preferences.resolution`.

### 2.3 Recognition (`recognition*.cpp`)
- **Title index** per anime: main titles (romaji, English, Japanese), alternatives
  (synonyms, "Title (Year)"), user synonyms. Each one is stored at several normalisation levels.
- **Normalisation**: Roman numerals → digits (II–XIII, skipping I/X), ordinal words → "1st",
  "season 2"/"2nd season"/"s2" → "2", a few transliterations (ō→ou, ū→uu, @→a, ×→x),
  NFKC + strip marks + casefold, "&"→"and", drop "the"/"episode"/"(tv)", "oad/oav"→"ova",
  "specials"→"sp", then strip punctuation and whitespace.
  Implemented in `internal/recognition` as four levels: minimal (rules only, punctuation kept),
  trigrams (punctuation → spaces), lookup (no whitespace), full (also strips trailing brackets/punctuation).
- **Identify** steps:
  1. Try "title + episode number + episode title" and "title + episode number" as merged
     titles (handles titles that end in numbers, e.g. "86", "Steins;Gate 0").
  2. Exact lookup in the normalised index: user titles first, then main, then alternatives.
  3. Validate candidates (episode number within count, airing date, type), applying
     **anime-relations redirection** (e.g. "S1 ep 14–26" → "S2 ep 1–13").
  4. If several candidates remain: **fuzzy score** = mean of Jaro-Winkler (×1.0), custom
     prefix/substring/LCS score (^0.66 ×0.5), Levenshtein (^0.8 ×0.3), trigram similarity
     (^0.8 ×0.2), plus +0.1 bonus each for a matching year and a matching type.
  5. Post-process: no episode number → episode 1 for single files, or the whole range for
     a batch of a finished/airing show.
- `ExtendAnimeTitle`: if the parser found season N > 1, add "Season N" to the title (it then
  normalises to "… 2") so it matches the sequel's entry, e.g. "Title 2nd Season".

#### Our identification engine (`recognition.Engine`)
The ideas above, re-derived and extended where real nyaa names needed it. The engine works on
an in-memory index of the catalog (`LoadCatalog` reads `series`, `series_titles` and the
SEQUEL/PREQUEL/PARENT rows of `series_relations`); `Upsert`/`Remove` update it per series.

- **Index.** Every title at the lookup and full levels, ranked user > main > synonym > folder;
  a generated "Title (Year)" alternative; and the parts of "Franchise: Subtitle" titles (split at
  `: `, ` -`, ` ~`): the franchise prefix ("Mushoku Tensei" of "Mushoku Tensei: Isekai Ittara
  Honki Dasu") and the subtitle. Trigrams of the real titles feed the fuzzy prefilter.
- **Lookups, most specific first:** title + episode title (`release.Info.EpisodeTitle`, e.g.
  "Kaiju No. 8 - Hoshina's Day Off"); title + type ("Title OVA", "Title Season 3 Specials",
  "Title Movie 1"); title + episode number (merged); title + season/part; the plain title and
  "Title (Year)". Alternative titles from the name are looked up too, at a small penalty; the
  parts of a "Franchise - Subtitle" name only when nothing else reaches the threshold.
- **Seasons.** A season N > 1 tries "Title Season N" (and "Part P"/"Cour P"), then follows SEQUEL
  links from the matched entry: films/OVAs between seasons are stepped over, split-cour
  continuations ("Season 3 Part 2", a title of the previous entry plus a part marker > 1) do not
  start a season. A stated season N > 1 is counted from the franchise root first: when it lands on
  the matched entry, that entry is the season ("Mob Psycho 100 II - S02E05", the organise
  template's name, is season II). Otherwise counting starts at the matched entry ("Bleach:
  Sennen Kessen-hen" S4 is its fourth cour). A part marker without a season above 1 counts from the
  matched entry first and from the root only when that fails ("Stardust Crusaders Part 2" is the
  cour after Stardust Crusaders). When AniList calls cours parts that groups call seasons, cours
  are counted as a last resort, but not when the season walk stopped at a sequel the catalog does
  not have (that untracked entry may be the season the name means). Long-running single entries
  (100+ episodes) accept a group's own season split when the absolute episode fits ("Case Closed
  S25E1216").
- **A stated season is never another season**. Only tracked entries are walked, so a
  season that is not on the list breaks the chain and the release is disqualified rather than
  moved onto a listed entry. Three lookups respect the season too: the
  merged reading is not tried when the name states a season or part ("SPY x FAMILY Season 3 -
  02" is not "SPY x FAMILY 2"), and a merged match onto an entry with a prequel is disqualified
  ("SPY x FAMILY - 02" against "SPY x FAMILY Season 2"); a whole-word title prefix
  ("SPY x FAMILY" of "SPY x FAMILY Cour 2") counts the stated season from its entry like any
  base title, and a prefix whose rest is only a season/part/cour marker is not a subtitle; and
  "Title Season N" hitting an entry whose own title is "Title Season N Part P > 1" (through a
  synonym) is disqualified when the name gives no later part. `TestCorpusSingleEntry` tracks each
  corpus entry alone against its franchise's releases and requires zero wrong IDs for names that
  state a season or part > 1.
- **Episodes.** anime-relations first (also from the franchise's first entry: when the entry's own
  rule lands past the end of its destination, it is dropped and the first entry's rules get the
  original entry and number; the first entry's rules may keep the episodes in the matched
  entry or move them to a later one, a destination before the matched entry disqualifies the
  candidate), then the rules
  that lead *into* the entry (below), then renumbering along the SEQUEL chain for absolute
  numbers; ".5" episodes follow the episode before them. A batch that runs on into the next
  season keeps its first entry with only that entry's episodes. Episode limits: the count when
  finished, the next airing episode when airing.
- **Continuous numbering from an untracked entry**. Users often list only the airing
  season, so the rule's source is not in the catalog ("Re:Zero - 80" with only the 4th season
  listed; rule `21355:67-85 -> 189046:1-19!`). An episode past the end of an entry is looked up
  in reverse: the rules whose destination is that entry and whose source range holds the
  episode (`relations.Table.Into`; for each source the rule `Redirect` would pick, self-redirects
  left out). Exactly one source must lead there, else the episodes stay out of range ("needs
  attention"); the placement keeps its confidence less 0.05. A name gets there in two ways: a
  library folder mapped to the entry (`IdentifyIn`), or, when nothing exact reaches the threshold,
  its title equalling the source title that the rule's `# Source -> Destination` comment names,
  with the source untracked (method `relations`, 0.97 less 0.05). A name that states a season or
  part > 1 is never read this way, and "Re:Zero - 14" (season 1's own episode) still does
  not match the 4th season.
- **Confidence (0..1).** Exact matches start at 1.00 (user), 0.97 (main), 0.95 (synonym), 0.92
  (folder); a trailing-bracket-only match loses 0.05, an alternative title 0.03. A generated
  franchise prefix or subtitle is only 0.75 unless something corroborates it: both halves of the
  name, two different names in the release, a SEQUEL chain from a fully tracked first season, the
  season number in the prefix itself, or the prefix naming exactly one aired TV series whose
  prequels and parents are all tracked. Checks that fail *disqualify*: the season or part is
  missing, the episode does not exist, the type contradicts the format (movie/OVA/special vs TV),
  a stated season on a non-series entry, a year more than one off, an unreleased entry, an
  episode title that matched nothing, only an alternative title matched. A disqualified candidate
  is capped at 0.75 whatever bonuses it has. Ties within 0.03 are capped at 0.70 unless only
  punctuation separates them ("Maou-sama!!" vs "Maou-sama!"). A tie that alone kept a match
  below the threshold lists the tied entries in `Match.Tied`; `Engine.Settle` tells them apart
  for a library folder from what it holds (§4.2.1). Fuzzy scores (DESIGN weights above,
  × 0.8) are always disqualified: fuzzy matches are suggestions that need a user alias.
- **User overrides**. `alias add <id> <title>` stores a `series_titles` row of kind `user`
  and upserts the series into the index at once, so the name matches at 1.00. `pin add --hash H`
  / `--prefix P <id>` forces a release (by info hash, or by the start of its normalised title on
  word boundaries) to a series at confidence 1.00 with method `pin`; the parsed episodes are kept
  as they are. Ignore patterns (case-insensitive regexes on the release name, global or per
  series) turn a match into `Ignored`. Order in `IdentifyRelease`: info hash pin, prefix pin,
  global ignore, fuzzy pipeline, per-series ignore. Extra search queries per series live in
  `series_queries` for the search stage. All changes go through `recognition.Editor`, which
  writes the store and updates the engine in the same call.
- **Learning from fixes** (opt-in). `corpus export [--out file]` prints the user's
  corrections as golden-corpus candidates (`recognition.ExportLearnedCases`, the schema of
  `testdata/releases`): each user alias (the alias text), each pin (the prefix, or the release
  title stored under the pinned info hash; a hash whose release is gone is skipped) and each
  locked folder mapping (the folder's base name) with the AniList ID the user chose. Title,
  group, season and episodes are a draft from `release.Parse`. Info hashes, paths and the
  user's list are never exported. Nothing is written or sent unless the user runs the command;
  the maintainer checks the JSON by hand, adds the series to `testdata/catalog` and the cases
  to `testdata/releases`, and recognition is then gated against them.
- **Threshold.** `recognition.min_confidence`, default 0.8. Below it a match is unidentified and
  never downloaded automatically.
- **Accuracy** (501-case corpus against the 1,000-entry fixture catalog, `testdata/catalog`,
  unchanged by the latest changes): 97.6 % correct with ambiguous names allowed to be declined, 95.0 % exactly as labelled, **0**
  wrong IDs above the threshold; the highest confidence any wrong series gets is 0.75. With each
  corpus franchise removed from the catalog in turn (the user does not track it), 0 of 494
  releases are identified as something else. 1,000 identifications against 1,000 series take
  about 0.1 s.

### 2.4 Episode relations (`erengy/anime-relations`, public domain)
Rule format: `MAL|Kitsu|AniList:range -> MAL|Kitsu|AniList:range[!]`, with `~` = same
as source and `!` = also redirect the destination to itself. We fetch and cache this file and
redirect by the AniList ID column; the engine translates series IDs to AniList IDs and back
(§4.3.1), so a series from another list is redirected once its AniList ID is known. The three
columns of a rule side name one entry, so they are also cross references for the ID mapping
(§4.3.1). The comment line above a rule (`# Source -> ~ 2nd Season`) is
kept as the rule's source title, for the reverse lookup of §2.3.

---

## 3. External interfaces

### AniList GraphQL — `https://graphql.anilist.co`
- Rate limit is currently **30 req/min** (`X-RateLimit-Limit: 30`; normally 90). On 429 it
  sends `Retry-After`. One `MediaListCollection(userId, type: ANIME, status_in: [...])` call
  returns the whole list, so a full sync is only a handful of requests.
- Fields we need: `id idMal title{romaji english native} synonyms format status episodes
  nextAiringEpisode{episode airingAt} startDate{year} season seasonYear
  relations{edges{relationType node{id format}}}` and list fields `status progress`.
- **OAuth**: the user registers an API client at `anilist.co/settings/developer` with
  redirect URL `https://anilist.co/api/v2/oauth/pin` and pastes the token (valid for 1 year)
  into the UI or CLI. This "pin" flow needs no public callback URL, which suits an LXC on a LAN.
  "Connect with AniList" on Settings, Lists shows the authorize URL (needs `anilist.client_id`), validates the pasted
  token with `Viewer { id name mediaListOptions { scoreFormat } }` (the score format validates a score
  before it is written) and stores it in `settings` (`anilist.token`). A token from config
  (`token`/`token_file`) takes precedence over the stored one. The client waits on `X-RateLimit-Reset`
  when `Remaining` hits 0, honours `Retry-After` on 429 and retries 5xx with backoff.
  We also support the normal authorization-code flow when the instance has a reachable base URL:
  with `base_url`, `anilist.client_id` and `anilist.client_secret` set, the web UI's "Connect with AniList"
  sends the browser to AniList and receives the code at `base_url` + `/auth/anilist/callback`
  (a random single-use `state`, valid 10 minutes, ties the answer to the click). The UI also accepts a pasted
  token (the pin flow). Either way the token is checked with `Viewer`, and the stored record keeps the user
  and the expiry (the JWT's `exp`, or AniList's `expires_in`).
  The AniList card (Settings, Lists) leads with the pin flow, which needs no public address, and keeps the
  callback flow (the redirect URL of the API client decides which one works) under "other ways to connect". The
  card has one Save (client id, client secret, pasted token) that verifies the token in force with `Viewer`.
  Setup step 2 is this card, its forms carrying `return=/setup?step=2`: a save, a refused save and the
  callback come back to the step. The stored `state` also keeps the page to
  return to and the redirect URI that was sent, so the callback comes back to the wizard and exchanges the code
  with the same URI; nothing of it, and never the token, travels on a URL. A LAN
  address is fine as `base_url`: the browser follows AniList's redirect, AniList never connects here.
  `base_url` is a setting (Settings, System; stored in the settings store, §4.4) like the others: a
  config file or `MIMAMORI_BASE_URL` value is imported once and then ignored. The page suggests the address
  of the current request.
  OAuth errors on the callback and failed code exchanges are explained (redirect-URL mismatch or wrong
  flow, with the URL that was sent); `doctor` names the chosen flow in the AniList token check.

### nyaa.si RSS
- `https://nyaa.si/?page=rss&q=<query>&c=1_2&f=<0|1|2>[&u=<user>]`
  (`c=1_2` = Anime – English-translated; `f=2` = trusted only; `u=` = uploader feed).
- Each item has `title`, `link` (.torrent), `guid` (view URL), `pubDate`, and
  `nyaa:{seeders,leechers,downloads,infoHash,categoryId,category,size,comments,trusted,remake}`.
- The feed only returns the newest ~75 results per query, so backfill needs **specific**
  queries (title + group, or title + "batch").
- Be polite: global rate limiter (default 1 req / 3 s), a real User-Agent, cache
  responses, back off on 429/5xx, and detect DDoS-protection pages like Taiga does.

### AnimeTosho JSON feed (fallback)
- `https://animetosho.org/feed/json?q=<query>&only_tor=1`: an array of releases with `title`,
  `info_hash`, `torrent_url`, `magnet_uri`, `nyaa_id`, `total_size`, `seeders`, `leechers`,
  `timestamp`. It mirrors nyaa, has no uploader feeds and no trusted/remake flags, so it is only
  used for text (backfill) queries. Enabled by `[animetosho] enabled`, off by default.
- Same politeness as nyaa (own limiter, default 1 req / 5 s, cache, backoff, protection page
  detection). A release nyaa already stored keeps its nyaa row.
- The planner asks it for a backfill query when nyaa errors or is blocked, or answered a
  series' queries with nothing (one such request per series and run). Once nyaa failed in a
  run, the remaining backfill queries go to AnimeTosho alone; feeds are not repeated there.
  Its requests count against `planner.query_budget`. A hash both sources list is one
  candidate and keeps the nyaa copy; picks record `source: …` in their reasons.

### SubsPlease RSS (default airing source)
- Group lock: the lock is about the group, not the source. A series locked to
  Erai-raws plans an `[Erai-raws]` release from nyaa, AnimeTosho or an indexer alike, and
  rejects a SubsPlease release from any of them.
- Recorded 2026-10-24: `GET https://subsplease.org/rss/?t&r=1080` (the `.torrent` variant; without
  `t` the links are magnets) is RSS 2.0, 50 items, newest first, one feed per resolution (`r=480|720|1080`).
  An item has `title` (`[SubsPlease] Show - 04 (1080p) [3EE7F85E].mkv`), `link`
  (`https://nyaa.si/view/<id>/torrent`), `guid` (the info hash in **base32**, 32 characters;
  the magnet variant repeats it as `btih` and adds the exact size as `xl=`), `pubDate` (RFC 1123Z),
  `category` and `subsplease:size` (`1.35 GiB`, two digits, so sizes are approximate).
  No seeders, uploader, page URL or flags. Capabilities: `LatestFeed` and `InfoHash` only.
- Enabled by a `[[sources]] type = "subsplease"` instance (settings `resolution`,
  `min_interval`, `base_url`). A fresh install with no explicit `[[sources]]` gets it on by
  default at 1080p as the default airing source, prepended to `Options.Airing` so it is polled
  first in the feeds stage; nyaa stays the fallback for other groups, backfill, dubs and text
  queries. An install that already lists its sources keeps exactly those. Same politeness as the
  other sources (own limiter, 5 s, real
  User-Agent, 5 minute cache in `kv_cache`, backoff, protection page detection). A release another
  source stored keeps that source's row.
- Planner: sources that have `LatestFeed` and `InfoHash` but no `TextSearch` are *airing sources*
  (`Options.Airing`; a decision by capabilities, not by name). In the feeds stage each is polled
  first (one request of the budget, purpose `airing`), then the uploader feeds, except that of a
  group the airing source delivered releases of this run. The same torrent from nyaa is merged into
  the airing copy (seeders, flags) and the airing copy stays the candidate; a source without
  `Seeders` makes `release.seeders` match no condition (so `min_seeders` does not discard it). Reasons:
  `source: subsplease (airing feed[, preferred over nyaa])`. A failed airing poll is only an error in the plan.

### Torznab (optional indexer source)
- Spec-based, not recorded: no Prowlarr or Jackett was at hand, so the fixtures in
  `internal/source/torznab/testdata` follow the Torznab specification and the answers of both
  projects as documented (see the README there); re-record when one is. `GET <endpoint>/api?t=caps&apikey=KEY`
  answers `<caps>` with `searching` (`search`, `tv-search` with `supportedParams` such as `q,season,ep`)
  and `categories` (5000 TV, 5070 TV/Anime, or an indexer's own, e.g. 100xxx). `t=search` and
  `t=tvsearch` (`q`, `cat`, `limit`, `season`, `ep`, `extended=1`) answer RSS 2.0 whose items carry
  `title`, `guid`, `comments`, `pubDate`, `size`, `link`, `enclosure` and `torznab:attr` for
  `seeders`, `leechers`, `peers`, `infohash`, `magneturl`, `category`, `grabs`. A failure is
  `<error code="100" description="…"/>`: Jackett answers a wrong key with HTTP 200, Prowlarr with 401.
  Prowlarr's `link` is a download proxy `/<id>/download?apikey=KEY&link=…`, Jackett's
  `/dl/<indexer>/?jackett_apikey=KEY&path=…`.
- `type = "torznab"` is the first multi-instance source (`Singleton` false): one `[[sources]]`
  table per endpoint, `name` stored as `Release.Source`. Settings `url` (the endpoint, `/api`
  appended when missing, no key or query), `categories`, `limit`, `query_share`, `min_interval`;
  credential `api_key` (required, kind `api_key`, secret `sources.<name>.api_key`, read per request).
  Own rate limiter per instance. Capabilities: `TextSearch`, `LatestFeed`, `Category`, `InfoHash`,
  `Seeders`; `t=caps` (first request, `Check`, then every 6 h) can only switch `TextSearch` off. An
  item without an info hash (`infohash` attribute or the magnet link's `btih`) is skipped. Query
  gained `Season`/`Episode` (→ `t=tvsearch` when the indexer takes them; the planner does not set
  them yet).
- **The key never reaches storage or logs.** `apikey`, `jackett_apikey` and any other occurrence
  of the key's value are removed from every stored link and page; errors drop net/http's URL and
  redact the key from indexer messages. A release's `Link` is its magnet link when the indexer
  gives one; otherwise it is the proxy link without the key, and the dispatcher asks the release's
  source to resolve it when it adds the torrent (`source.LinkResolver`, registered per built
  source with `source.RegisterLinkResolver`): the torrent is fetched from the configured host with
  the key (the host inside the link may be another name for the same server; redirects to other
  hosts get no key; a redirect to a magnet link is followed) and handed to the client as a file.
- Planner: sources from `[[sources]]` with `TextSearch` are *indexers* (`Options.Indexers`). A
  backfill query that leaves the series' wanted episodes uncovered after nyaa and AnimeTosho is
  repeated at each indexer in order (with the indexer's own categories, not nyaa's `c=`/`f=`); the
  latest feed of each is polled with the feeds. Each indexer has its own share of requests per
  run (`source.Budgeted`, `query_share`, default 10) that does not count against `query_budget`; an
  indexer that fails is left alone for the rest of the run and the failure is in the plan. A hash
  several sources list is one candidate: nyaa's copy, else AnimeTosho's, else the indexer's
  (`isFallback`/`rank`); picks say `source: <name> (indexer: …)`. Manual search asks the
  indexers too.

### qBittorrent WebUI API v2
- `POST /api/v2/auth/login` (SID cookie), `POST /api/v2/torrents/add`
  (`urls` or a `torrents` file upload, `savepath`, `category`, `tags`, `paused` + `stopped`),
  `GET /api/v2/torrents/info?tag=…|hashes=…`, `POST /api/v2/torrents/stop` (WebUI API ≥ 2.11,
  qBittorrent 5) or `/torrents/pause` (4.x).
- **Stopped adds.** 4.x reads only `paused`, 5.x only `stopped`; we send both. A newly added
  torrent can show `checkingResumeData` for a moment even when it was added stopped, and one whose flag
  was ignored shows `queuedDL`/`downloading`. So `Add` with `Paused` does not trust the flag: it uploads
  the `.torrent` itself (fetching a link first; the add is then complete in the request, with
  metadata), refuses a file whose info hash is not the release's, stops the torrent through the
  version's endpoint (falling back to the other one on 404) as soon as it is listed, and returns only
  once it is listed `stoppedDL`/`pausedDL` (`pausedUP`/`stoppedUP`), else `client.ErrNotStopped`
  after 15 s; the caller removes the torrent. Only those four states count as stopped; `queuedDL`/
  `queuedUP` start by themselves.
- We tag every torrent we add (`mimamori`, `mimamori-<anilistId>`) so we can find our
  in-flight downloads and count them as "present".
- **Path mapping**: the path we see (e.g. `/mnt/anime`) can differ from the path qBittorrent
  sees (e.g. `/downloads/anime`), so mapping is configurable, the same way Sonarr does it.

### Transmission RPC
- One endpoint, `POST <url>/transmission/rpc` (the path is added unless `url` already ends in `/rpc`),
  JSON `{"method", "arguments"}`, basic auth when the daemon has `rpc-authentication-required`.
- **Session id.** The daemon answers a request without a valid `X-Transmission-Session-Id` with 409 and
  the id in the same header. The client keeps one id for all requests (under a mutex), stores the one
  from a 409 and repeats the request (up to 4 tries, since the daemon may change the id). Concurrent first
  requests therefore share the handshake instead of each starting their own. 401 is `provider.ErrUnauthorized`.
- `torrent-add` (`filename` for a link or magnet, `metainfo` base64 for a `.torrent` file, `download-dir`,
  `labels`, `paused`), `torrent-get` (all fields in one call, filtered by tag on our side), `torrent-stop`,
  `torrent-remove` (`delete-local-data`), `session-get` for the connection test.
- **Tags and category are labels** (RPC 16, Transmission 3.00+): tags are plain labels, the category is the label
  `category:<name>`; `List` splits them again. The `category` setting is the default category.
- **Stopped adds.** `paused` is sent, then `Add` checks the info hash in the add result against the release
  (a mismatch removes the torrent) and polls `torrent-get` until the status is 0 (stopped), sending `torrent-stop`
  while it is not, else `client.ErrNotStopped` after 15 s. No `.torrent` upload is needed: unlike qBittorrent
  the add is synchronous and returns the hash.
- Status mapping: 0 stopped, 1 to 3 checking/queued → `queued`, 4 → `downloading` (`stalled` when `isStalled`), 5 and 6
  → `completed`; `percentDone` 1 is `completed` whatever the status, a local error (3) is `failed`, tracker errors are not.
- No incomplete-dir support (Transmission's `incomplete-dir` is session-wide): with `download_dir` set the dispatcher
  copies finished files, as for any client without `IncompleteDirClient`.

### Built-in torrent client
`[client] type = "embedded"` runs a BitTorrent engine ([anacrolix/torrent](https://github.com/anacrolix/torrent)
v1.61.0, MPL-2.0, pinned) inside the service, so a household needs no second service. qBittorrent stays the
default and the recommendation for large seeding libraries. [ADR 0003](adr/0003-embedded-torrent-engine.md) has
the evaluation; `internal/client/embedded` is built around it:
- **Storage.** Our own plain-file storage (read and write calls, no memory mapping, no part files): files are
  written under their final names below the add's save path (`<save>/<name>` for one file, `<save>/<name>/…` for a
  folder), and fsynced once all of a file's pieces are complete. A piece the completion database claims but whose
  file is missing or short counts as incomplete. Piece completion is a bbolt database in `data_dir/<instance>`
  (`data_dir/embedded`), shared by all torrents. A path component that is empty, `.`, `..` or holds a separator
  is refused, not cleaned. A torrent touches only its own files: an add, and a magnet's metadata when it
  arrives, are refused when one of the torrent's files already exists (folders may: a torrent named `Season 01`
  lands in that folder); a restored row that has its `.torrent` passed that check and resumes its files. Remove
  with files deletes the files the torrent lists, then the folders left empty, bottom-up, never the save path.
  Remove without files records each file left on disk in `embedded_kept`: path, info hash,
  size and modification time, one record per path. The same info hash added again ("download again") is accepted
  over a file that still matches its record; a file that changed, or that something else created at that path,
  is refused like any other. The records go when the info hash is a torrent again and when it is removed with its
  files. Such a torrent has `verify` set in `embedded_torrents`: its piece completion is dropped, it is listed
  `queued` ("checking"), downloads and uploads nothing, and every piece is hashed; `verify` is cleared when that
  is done, and a restart before starts it over. A refused magnet (or a stored torrent with an unsafe path) is
  dropped from the engine and stays listed as `failed` ("refused") with the reason, which the tracker stores as
  the download's error; adding the info hash again is a new try. The dispatcher does not adopt such a
  refused entry (it removes it and adds the release anew); every other failed torrent is left as it is. A grab
  or approval of a failed download retries it: a torrent that recovered in the client is adopted, not removed.
  A scheduled run never retries a refused download. Its series' cause (`api.Causes.Of`, kind `refused`,
  placed with the failed download) names the file in the way and says nothing was written over it, on the
  series page, the dashboard's "Needs you", `explain` and `get_series` (an agent gets the file in `in_the_way`,
  not in the text). The series page's "Try again" (`POST /series/{id}/retry`, `manual.Service.Retry`) takes the
  grab path above while the file is gone, and answers "Refused again" without adding anything while it is there.
- **State.** The torrent list is the table `embedded_torrents`: the `.torrent` (a magnet's metadata
  once it arrived), save path, tags, category, stopped, "done seeding", the upload and download totals of all
  sessions, added and completed times. At start every row is added to the engine again. `Close` writes a
  clean-shutdown marker; without it (a crash) every torrent is verified in the background and listed `queued`
  ("checking") until then, so the tracker never copies a file the crash corrupted.
- **Add.** A `.torrent` file, a magnet, or a link (fetched with `torrentfile.Fetch`). The info hash must be the
  release's. A Paused add is stopped (`DisallowDataDownload`/`Upload`) in the same call, before the engine knows any
  peer, and its trackers are added only when it is resumed, so there is nothing to poll. Capabilities: magnet,
  link, file, tags, category, stopped add; not incomplete-dir (with `download_dir` the dispatcher downloads there and
  copies), no per-torrent speed limits.
- **States.** No metadata yet or stopped → `queued`; held back by `max_active` → `queued` ("queued"); complete →
  `completed` ("seeding", or "complete" once stopped); no active peer → `stalled`; else `downloading`, with an ETA
  from a smoothed rate.
- **Rules on a one-second ticker** (the engine has none): the queue (the oldest `max_active` unfinished torrents
  download), the seeding limits (`ratio` of uploaded to size, `seed_time` since completion, whichever first) and the
  stall re-announce (after `StallAfter`, a minute, without peers the known peers are offered again and the trackers
  asked at once). A torrent done seeding waits until the dispatcher is done with it: its `downloads` row is no longer
  active (or there is none). Then `seed_action = "stop"` stops its upload, `"remove"` removes it, deleting its files
  only when the dispatcher copied them elsewhere (the row's save path is not the torrent's: the `download_dir` copy).
  Without `download_dir` the files are the library's and stay. Transfer totals are saved every 30 s when they changed.
- **Network.** Direct by default: listens on `listen_port` (TCP; uTP off by default), DHT and PEX on, UPnP off (it
  multicasts on the LAN), encryption preferred. `proxy = "socks5://[user@]host:port"` carries every peer, tracker
  and web-seed connection through the proxy (`AddDialer`, `TrackerDialContext`, `HTTPDialContext`) and switches off
  what cannot go through it: listening (`DisableTCP`), uTP, the DHT, UDP trackers, UPnP and WebRTC.
  `bind_address`/`bind_interface` give every socket that source address (and on Linux bind it to the interface,
  `SO_BINDTODEVICE`, which needs `CAP_NET_RAW`), including UDP trackers; UPnP is off then. WebRTC peers are always off.
- **Lifecycle.** Building the client starts nothing. One engine per data folder per process serves every client built
  for it; it starts on first use or when `serve` starts (a failure is logged and tried again on the next use),
  and `serve` closes it after the API and scheduler stopped. `run` closes it before it exits; while `serve` runs, a
  second process gets "in use" after a second (the bbolt lock). doctor and the connection test run the probes
  (data folder writable, the port free or in use by the service, the proxy's SOCKS5 login, the bind address)
  without starting it. `GET /torrents` lists the engine's torrents with state, rates, peers and ratio (linked from the
  dashboard and from `/downloads` when the built-in client is the client). `/downloads` lists every download of
  any client from the `downloads` table and removes unfinished ones. The engine registers debug handlers on `http.DefaultServeMux`;
  the web server never serves that mux (a test checks it).
- **Options and tiers** ([OPTIONS.md](OPTIONS.md)). `type = "embedded"` is the only essential key; the defaults
  suit most setups, so every other key is advanced: `listen_port` (6881), `ratio` (1.0), `seed_time` (168 h),
  `seed_action` (`remove`), `max_active` (5), `download_limit`/`upload_limit` (global, per second, 0 unlimited),
  `encryption` (`prefer`/`require`/`off`), `upnp`, `dht`, `proxy` (+ `proxy_password`), `bind_address`,
  `bind_interface`, `category`. PEX (on) and uTP (off) are fixed in code, not options. No `path_map`: the engine
  sees our paths.
- **From the web UI.** The client's card on Settings, Download client has a form for the download folder
  (`download_dir`, checked by `setup.CheckFolder`, in force at once), `listen_port` (1-65535), `download_limit`,
  `upload_limit` (a size per second, not negative) and `proxy` (`ParseProxy`); an empty field removes its key. It
  writes the keys `settings set` writes (`download_dir` and the `client` table, in one `settings.Store`, so a
  refused save stores nothing; the adapter's own checks run there too). The port, limits and proxy apply after a
  restart; the card then says so and offers "Restart now". Choosing the built-in client in the wizard stores
  `client` and starts nothing: "Finish setup" restarts the service (below, setup step 6). The engine is not swapped
  in at runtime: the orchestrator, the manual search, the dispatcher's canary and the web server each hold the
  client built at start, and the engine's data folder lock and listen port belong to one process.

---

## 4. Architecture

```
            ┌─────────────┐   ┌──────────────┐   ┌──────────────┐
            │ AniList API │   │  nyaa.si RSS │   │ qBittorrent  │
            └──────┬──────┘   └──────┬───────┘   └──────▲───────┘
                   │                 │                  │
┌──────────────────┼─────────────────┼──────────────────┼───────────────┐
│ mimamori │                 │                  │               │
│   ┌──────────────▼──┐   ┌──────────▼───────┐   ┌──────┴──────────┐    │
│   │ anilist (sync)  │   │ source (nyaa)    │   │ client (qbit)   │    │
│   └───────┬─────────┘   └──────────┬───────┘   └──────▲──────────┘    │
│           │                        │ releases         │ add/poll     │
│   ┌───────▼────────┐   ┌───────────▼────────┐  ┌──────┴──────────┐    │
│   │ catalog (DB)   │◄──┤ recognition engine │  │ dispatcher      │    │
│   │ series, titles │   │ parse → identify   │  └──────▲──────────┘    │
│   └───────┬────────┘   └───────────▲────────┘         │               │
│           │                        │                  │               │
│   ┌───────▼────────┐   ┌───────────┴────────┐  ┌──────┴──────────┐    │
│   │ library scanner├──►│ wanted calculator  ├─►│ planner+ranker  │    │
│   └────────────────┘   └────────────────────┘  └─────────────────┘    │
│                                                                        │
│   orchestrator/scheduler · SQLite · HTTP API + web UI · CLI            │
└────────────────────────────────────────────────────────────────────────┘
```

### 4.1 Packages (Go, `internal/…`)
| Package | Responsibility |
|---|---|
| `config` | Load TOML file + env overrides; secrets from `*_FILE`; validation. |
| `provider` | What every adapter shares ([ADR 0002](adr/0002-provider-adapters.md)): kinds, instance config (`type = "..."`), descriptors with declared credentials, the compile-time registry, external IDs, `ErrUnauthorized`; `providertest`. |
| `adapters` | The list of compiled-in adapters (one registry per kind) and the single-section config form (`[anilist]`, `[nyaa]`, `[qbittorrent]`) read as instances. |
| `animelist` | `animelist.Provider`: a user's list (AniList, MyAnimeList, Kitsu); `animelisttest` contract suite and fake. |
| `metadata` | `metadata.Provider`: the lookup library (titles, episodes, airing, relations by ID); `metadatatest` contract suite and fake. |
| `mediaserver` | `mediaserver.Server`: library refresh (Jellyfin); `mediaservertest` contract suite and fake. |
| `watchsync` | The progress sync: raises the follow target's AniList progress from the media server user's played episodes, forward only. |
| `watchdone` | The "finished watching" rule and the Complete action: series watched to the end on the AniList follow target, marked COMPLETED with a score on request. |
| `secrets` | Credentials set in the web UI: AES-256-GCM sealed in SQLite under `data_dir/secret.key`, declared fields, precedence config > store (§4.5). |
| `store` | SQLite (modernc.org/sqlite, CGO-free), embedded migrations, repositories. |
| `anilist` | GraphQL client, OAuth token handling, rate limiting; the AniList list and metadata adapters. |
| `listsync` | Writes the list providers' entries into the catalog through the ID mapping (several lists, metadata lookups for entries without media). |
| `metadata/offline` | The `offline` metadata adapter over manami-project's anime-offline-database: downloaded JSON Lines file in `data_dir/offline/`, streamed into a small index, lines read on demand (§4.3.2). |
| `idmap` | Cross-provider ID mapping (§4.3.1): puts external IDs onto series, records conflicts, the offline mapping database (embedded snapshot + weekly refresh). |
| `relations` | Fetch/parse/cache anime-relations; `Redirect(anilistID, ep) → (id, ep)`, `Into(destID, ep)` in reverse; `Refs()` cross references. |
| `release` | Release-name parsing (our own Anitomy-style parser, ADR 0001) → `release.Info`. |
| `recognition` | Normalisation, title index, identify + fuzzy scoring, confidence. |
| `library` | Folder ↔ series mapping, file scanning, local episode inventory. |
| `ledger` | Persistent per-episode state machine with history (§4.2.7): reconciles facts, user actions. |
| `upgrade` | The quality upgrade decision (§4.2.13): eligibility, cutoff, strictly-better comparison over the ranking's quality criteria. |
| `wanted` | Expected vs present vs in-flight vs archived vs the ledger, giving wanted episodes. |
| `source` | `Source` interface and capabilities; `nyaa`, `animetosho`, `subsplease` and `torznab` implementations (rate limiter, cache); `sourcetest` contract suite. |
| `rules` | Filter/rank engine (discard / prefer / group priority), explanations. |
| `planner` | Search strategy per series (feed polling vs targeted, batch vs single). |
| `client` | `DownloadClient` interface and capabilities; `qbittorrent`, `deluge`, `transmission` implementations and the built-in `embedded` engine; `torrentfile` (info hash, fetching a .torrent); path mapping; `clienttest` contract suite. |
| `dispatch` | Submit, track, retry/fallback, archive, completion → rescan. |
| `manual` | Manual search of the sources for one series and grab by hand, outside the pipeline (§4.2.10). |
| `organise` | Optional post-download naming: template, hardlink / copy / move, never overwrites. |
| `notify` | Push notifications (ntfy, Discord, generic webhook): async queue, retry with backoff, repeat suppression. |
| `orchestrator` | Run pipeline, scheduler, single-flight, run history, dry-run. |
| `web` | `net/http` JSON API + embedded UI (Go templates + htmx), auth (`auth.go`). Auth mode `none` (loopback listen only, ADR 0006 §3.2) has no credential, so it refuses a `Host` that is not loopback, the `base_url` host, the listen address or the local address of the connection (DNS rebinding), and an unsafe request a browser marks cross-origin (`Origin`/`Sec-Fetch-Site`); `/api` bodies must be JSON (415 otherwise). Settings, System switches mode `none` to `password` at runtime and for good (the marker `login-required` in `data_dir`); off is only a host step. The route table and wrappers are in `web` and `web/route`; the `/api` handlers in `web/api`, the MCP server in `web/mcp`. UI tiers, navigation, first run and option tiers: [ADR 0004](adr/0004-ui-tiers.md); Settings is nine pages in two labelled groups (Connections, Behaviour), Overview first; the diagnostics section (footer link, engine details in collapsed `<details>`) and `/api/debug`: [ADR 0006](adr/0006-simple-to-run.md) §8. The look ("Graphite": dark first, a navigation rail on the left from 40rem and the burger bar below, system fonts and an embedded icon sprite, three token layers in `ui/static/app.css` sent minified from `ui/min`, a 60 KB page budget, the dev-only `/styleguide`): [UI.md](UI.md). Agent access (MCP at `/mcp`, the `mcp` stdio bridge, token scopes, audit log): [ADR 0005](adr/0005-agent-access.md). |
| `cmd/mimamori` | CLI: `serve`, `config check`, `corpus export`, `user set-password`, `secrets`, `settings`, `mcp`, `doctor`, `healthcheck`, `smoke`, `backup`, `restore`, `version`. |

**Cached views.** A page renders from the database and memory only: no request waits on
AniList, a source or the download client. The store keeps a **write generation** in memory
(`store.Generation`), bumped after every statement through the writer that changed a row and
every `WithTx` commit. The web server keeps its computed views (the series list with the wanted results,
the dashboard's "Needs you" lists, the week guide, the live panel's rows) keyed by that generation
and a hash of the effective configuration (`internal/web/viewcache.go`), so a write (the owner's own
action or a run's) invalidates them at once; a 30 s age bound covers the clock (an episode airs) and
writes by another process. The download progress is a shared snapshot fetched in the background
(at most every 10 s, 3 s timeout); `/doctor` reuses the shared doctor report while it is younger
than 2 min and nothing was written (`?run=1` runs it again). Every HTML `GET` answered with
`Cache-Control: no-cache` carries an `ETag` of its body, so an unchanged htmx poll (`/ui/live`,
`/ui/health`) is a 304.

### 4.2 Core flow (one run)
1. **Sync the lists** → put every entry on its series through the ID mapping (§4.3.1), then
   upsert `series`, `series_titles`, list status/progress.
2. **Scan library** → for each series, resolve its folder (manual mapping, else auto-match
   folder names through the recognition engine, else plan to create one from a template)
   and parse the files inside → `local_files`. See §4.2.1.
3. **Compute wanted** per series:
   - expected = `1..episodes` if FINISHED; `1..nextAiringEpisode.episode-1` if RELEASING;
     none if NOT_YET_RELEASED. If `episodes` is unknown and the show has finished, use what
     releases report and mark it as uncertain.
   - wanted = expected − local − in-flight (qBit tags) − archived-and-recent (grace period),
     then whatever the **download gates** keep out (§4.2.8): the episode ledger (downloaded or on
     disk once and gone, watched, skipped, blocked, unavailable; §4.2.7), list status, format,
     list progress, air-date window, look-ahead limit (there is no media-server gate, ADR 0006 §8). Episodes the user asked
     for again are wanted.
   - A series that **needs attention** (its episodes may be on disk in files the scan could not
     place, §4.2.1) wants nothing until the user maps the folder; the plan reports it.
   - List progress is one gate among these: "only episodes after AniList `progress`" is the
     `after_progress` preset of the list-progress gate.
   - Implemented in `internal/wanted`, details in §4.2.2.
4. **Plan searches**:
   - *Airing*: poll the preferred groups' uploader feeds (`u=SubsPlease`, …) plus a general
     category feed every N minutes. This is cheap, one query covers every show (Taiga's way).
   - *Backfill*: targeted queries per series, using the best few aliases, optionally with group
     names and "batch". Each series is backed off when nothing is found (exponential, up to days).
5. **Parse + identify** every candidate, then apply relations redirection, giving
   `(anilistId, episodes[], group, res, version, batch, …)`.
6. **Filter & rank** with rules, then pick the minimal set that covers the wanted episodes.
   A batch beats N singles when it covers ≥ X% of the missing episodes (configurable) and
   the series is finished.
7. **Dispatch** (unless dry-run): add to qBit with save path = series folder (mapped),
   tags, category. Record a `download` row and add the infohash to the archive.
8. **Track**: poll qBit. When a download finishes, rescan that series. If it stalls
   (no progress for T), drop it; the next run picks another candidate unless the series is locked to a group (§2.2).
   After 3 dead releases of an episode (failed, or removed before completing) since its last
   "Download again", the planner picks none for it any more: the series shows in "Needs you"
   (cause `gave_up`) and one attention notification is sent.

#### 4.2.1 Library scanner (`internal/library`)
- **Walk.** `library_root` recursively; hidden entries, NAS housekeeping folders (`@eaDir`,
  `#recycle`, `$RECYCLE.BIN`, …) and partial downloads (`.!qB`, `.part`) are skipped; only
  `library.video_extensions` count. Symlinked folders are not followed. Paths in the DB are
  relative to `library_root`, slash-separated (also `series.folder_path`).
- **Top-level folders**, in priority order: a locked manual mapping (`series.folder_locked`,
  set with `library.MapFolder`); a folder mimamori created (`library_folders.method =
  created`); an auto-match of the name through the engine (`IdentifyTitle`, then the name parsed
  as a release for batch folders), stored with its confidence; else **unmapped**, with the best
  guess (≥ 0.5) for the UI. A folder the owner marked as not anime (setting
  `library.ignored_folders`, library-relative paths; `/folders`) and its sub-folders are not
  reported as unmapped; the scanner still records them. A clean-name match (not a parsed batch name) becomes the series'
  `folder_path` when it has none, and a manual or clean auto-matched name is added as a `folder`
  title unless a title normalises to the same text.
- **Subfolders** refine the parent: `Season N`/`SNN`/`Nth Season` → the season counted from
  the franchise's first entry (an unresolvable season makes the files inside inherit that season,
  so they stay unknown instead of landing in season 1); `Specials`/`SP`/`Season 0` → special,
  `OVA`/`OAD` → OVA, `Movies` → movie (the files take that type); `Extras`/`NCOP`/`Menu`/… →
  ignored; anything else is parsed as a release name (batch folders) and identified with the
  parent as a hint. A subfolder that maps elsewhere gets its own `library_folders` row.
- **Show folders** (the Jellyfin layout): a top-level folder with at least one `Season NN`
  subfolder. Each `Season NN` (`Season 00`/`Specials` = 0) is mapped like a top-level folder: a
  locked mapping (`series.folder_path` = `<Show>/Season NN`), then the one series whose show mapping
  has that title (case-insensitive, after the layout's character cleaning; a `(<Year>)` in the folder
  name picks the franchise whose season 1 has that year) and season, then the show folder's
  identification plus the season (as for `Season N` subfolders); no match → an unmapped
  `<Show>/Season NN` row. A season 0 folder no mapping names is a Specials folder as above. Files
  directly in the show folder belong to its season-1 series (show mapping season 1, else the
  top-level rules). The removal guard counts per series, so each season folder (one series) is
  held on its own. A locked `Season NN`/`Specials` path adds no `folder` title.
- **Files.** Parsed with the release parser plus fallbacks for renamed files (`01.mkv`,
  `SP01.mkv`, `Show - OVA 2.mkv`); a single file is never a batch unless it has a range.
  Identified twice: by its own name, and with the folder's series as a hint
  (`Engine.IdentifyIn`: the title is ignored, the stated season/part counts from the franchise
  root, a movie/OVA/special type moves to the franchise's only entry of that format, episodes are
  redirected as usual, the folder's confidence is the base). The name wins when it names another
  franchise (misplaced file; not in a folder the user mapped by hand) or a later entry by that
  entry's own title (not a merged "Title N" reading); then the folder wins when the episodes fit
  its series as they are; then the name when it identifies the folder's series; then the hint
  after redirection (absolute numbering); then the name.
- **Status.** `present` only when identified above `recognition.min_confidence` *and* the
  episodes are known. Everything else is `unknown` with the reason and a suggestion, never
  counted; extras and creditless OP/ED are `ignored`, and so is a special (season 0, a Specials
  folder, OVA/OAD, a fractional episode) the scan ties to the folder's series or franchise but
  has no entry for ("a special of <title>, kept as an extra"; another franchise stays `unknown`).
- **Rescans.** Incremental by default: a file with unchanged size and mtime keeps its result
  if it was ignored (except a special kept as an extra, identified again every scan) or placed with the same folder hint and folder context
  (`local_files.ident_context`: the layout season and episode offset, the folder's release type
  and stated season), so an edited show mapping re-identifies its files at layout names on the
  next scan; unknown files are identified again
  every scan (aliases or the catalog may have changed). `--full` re-identifies everything.
  `ScanSeries` rescans only the top-level folders that hold a series (its mapped folders, its
  `folder_path`, the folders of its files), for after a download finishes. Rows of vanished
  files are deleted. Scans never create folders: `library.EnsureFolder` renders
  `folder_template` (`{title_romaji}`, `{title_english}`, `{title_native}`, `{title}`, `{id}`,
  `{year}`, sanitised to one path element; the series ID is appended when the name belongs to
  another series' folder) and is called by the dispatcher only.
- **Tied folder names**. Punctuation does not count in a title, and a folder cannot
  carry all of it anyway (`?` and `:` are not allowed on Windows or SMB shares), so
  "Kaguya-sama Love is War" fits season 1 ("Love is War") and season 2 ("Love is War?")
  equally. A top-level folder whose name ties (`Match.Tied`) is settled after every top-level
  folder is identified, by `Engine.Settle` over its parsed files (subfolders that say nothing
  of their own included). Each rule keeps the candidates that do best on it; the first that
  leaves one decides (confidence 0.88): the folder's year is the entry's season year; the most
  files fit the entry as the folder's series (`IdentifyIn`: stated season counted along the
  SEQUEL chain, type, episodes against the count); most files (over half) are identified as
  the entry by their own names; season subfolders make it the franchise's first entry; most
  files carry the entry's title with its punctuation ("Maou-sama!!"), where a missing
  character that file names cannot hold does not count. Then the other folders: when every
  candidate but one has a folder of its own, it is that one (0.85). Otherwise the folder stays
  unmapped with the remaining candidates in `library_folders.candidates`.
- **Attention** (`library.FindAttention`). A series needs attention when unknown episode
  files outside any mapped folder may be its own: they are in a folder whose candidates
  include it, in an unmapped folder whose best guess is it at ≥ 0.70 (the confidence of a tie),
  or their own best guess is it at ≥ 0.70. Weaker guesses (fuzzy, numbers that do not fit) and
  files inside mapped folders do not count. The wanted calculator excludes every missing
  episode of such a series (`attention`), the plan lists it under "Needs attention", and
  `scan`, the run summary and the API (`series[].attention`) report the reasons. Guessing would
  risk downloading again what is on disk, and declining leaves the series fully wanted, which
  does the same.
- **Entries outside the catalog.** An unknown file in a mapped folder may have an
  AniList entry the catalog lacks as its best guess (a negative `Suggestion`: an
  anime-relations redirect, or the folder's untracked next season). After a full scan (not a
  series-scoped one) the orchestrator adds the distinct such entries (sorted, at most 5 per
  run) with `follow.AddLibrary`: library-only, unmonitored, nothing written to the list
  account. A failed add is logged and the next is tried. When one was added the run reloads
  the engine and scans once more, so the files are placed in the same run; the summary says
  "added N library-only series (titles)". In a dry run nothing is added: "would add N
  library-only series".

#### 4.2.2 Wanted calculator (`internal/wanted`)
- **Expected.** FINISHED: `1..episodes`. RELEASING/HIATUS: `1..nextAiringEp-1`, capped by a known
  `episodes`. NOT_YET_RELEASED and unknown statuses: none. When the count is unknown (FINISHED
  without `episodes`, RELEASING without a next-airing episode) or the show was CANCELLED
  (fewer episodes may have aired than planned), the upper bound is the highest episode any
  recognised release reports (`store.MaxReleaseEpisode`, capped by a known total) and the result
  is flagged `UncertainUpperBound`; `UpperBound` names the cause (`count_unknown`, `airing_unknown`,
  `cancelled`), and the series grid uses it as the `why` of the episodes past Expected, so a
  RELEASING series with a count is never "count unknown". `episodes = 0` counts as unknown.
- **Subtracted**, in this order, first match wins, each recorded as an `Exclusion{Episode, Reason}`:
  `local` (whole episodes of `present` files); for a series that is not monitored, `in_flight` and
  `archived` (below), then `unmonitored` for the rest (the grid reports what is on disk or on
  the way even when nothing is downloaded); then `attention`
  (the series needs attention, §4.2.1: every missing episode), `in_flight` (downloads in state
  queued/downloading/stalled). An episode the user asked for again (ledger state `wanted` set by a
  person, `ledger.IsRequest`) is wanted from here on, whatever the gates say, and listed in
  `Result.Requested`, with one exception: a series whose gates download nothing (the choice
  "Nothing": list-status gate on with no status, `gates.Config.DownloadsNothing`) treats a request
  and a replacement like any missing episode, so the list-status gate keeps it out.
  "Download again" of a skipped or rejected episode is not a request: it undoes the skip (actor
  `undo`, `ledger.Unskip`) and the episode is plain missing, decided by the download choice and the
  gates like any other. The series grid marks a request (`requested` in the API grid, a mark, a
  word and a legend entry on the page) so the owner sees why an episode ignores "Only new" or
  "Keep pace". Then
  `archived` (completed downloads finished within the grace period, default 48 h). What is left
  goes through the gate chain (§4.2.8): each veto is an exclusion with `Gate`, a short `Reason`
  (the ledger state for the ledger gate, else the gate's name: `list_progress` for episodes ≤
  AniList progress, …) and a `Detail` in words. Failed and removed (stalled) downloads do not
  exclude anything, so they are wanted again. A completed download whose episode is not in the
  library becomes `acquired_removed` in the ledger as soon as the dispatcher or a scan sees it, so
  the grace period only bridges the time until then and no longer decides anything for good.
- **In-flight source.** The `downloads` table gives each torrent's episodes; the client's torrents
  (`DownloadClient.List` by tag `mimamori`) override the recorded state by info hash. A failing
  listing aborts the calculation rather than risking duplicate downloads. Torrents carrying our
  tag without a `downloads` row have no known episodes and are not counted.
- **Settings.** The gates (§4.2.8); grace period in `wanted.grace` (Go duration); `series.monitored`
  stays the on/off switch. `all_missing` and `after_progress` are presets
  (`Policy.Preset`, `Result.Policy` names the one in force or `custom`).
- **API.** `wanted.New(store, client).All/Series/Wanted(ctx)` → `Result{Expected, Wanted, Excluded,
  UncertainUpperBound, UpperBound, Notes, Policy, Gates, Attention, Requested}`; `Compute(Input)` is the pure core
  (`Input.Gates` the series' gate configuration, `Input.Ledger` the episodes' ledger records,
  `Input.Requested` the user's requests). `Calculator.SetGates` gives the config file's `[gates]`.

#### 4.2.3 Search planner (`internal/planner`)
- **Run.** `planner.New(store, source, recognition engine, rules engine, Options).Plan(ctx,
  Request{Wanted, Mode, ForceFeeds, IgnoreBackoff})` → `Plan{Picks, Unresolved, Attention,
  Queries, States, Errors}` (`Attention`: the wanted results that need attention, not planned); `Plan.Write` prints it for dry runs, `Plan.Decisions(runID)` gives the decision rows
  with the planner's verdicts, `Planner.Save` stores the backoff states and the feed poll time
  (a scheduled run saves; an interactive `plan` may not). Only series with wanted episodes are
  considered; with none, nothing is requested.
- **Stages.** (1) *Known releases*: releases a source reported within the last 72 h that were
  identified as a wanted series are candidates again without a request (seeders as last seen;
  stored releases carry no category or download count). (2) *Airing mode* (`ModeFeeds`), when
  `feed_interval` (15 min) has passed since the last poll (kv_cache `planner:feeds_polled_at`):
  one uploader feed per `planner.feed_users` entry (default: the global group priority list),
  then one category feed. (3) *Backfill mode* (`ModeBackfill`): series whose wanted episodes are
  still not covered, never-searched first, then most overdue. Search texts: the user's extra
  queries as written, romaji, English, user aliases, the shortest synonym with Latin
  letters; texts that normalise alike are dropped, nyaa operators (`"`, `|`, brackets, `*`,
  leading `-`/`+`) are stripped. A text whose answer is full (75 items, probably cut off) is
  refined with `+ batch` (finished series, more than one episode missing) and `+ <group>` for
  the series' two best groups. A series stops when its wanted episodes are covered or after
  `queries_per_series` (4) queries.
- **Budget.** Every request (feeds and backfill) counts against `query_budget` (20 per run);
  series left over are reported as "query budget exhausted" and come first next time. A source
  failure (blocked page, HTTP error) ends all requests for the run and is listed in
  `Plan.Errors`; the plan is built from what was found before.
- **Backoff** (`search_state`): a backfill search that adds no covered episode counts
  as fruitless; the next search waits `backoff_base` (6 h) doubling per fruitless search up to
  `backoff_max` (72 h): 6, 12, 24, 48, 72, 72 h. A search that covers more episodes resets it.
  An episode that was not wanted at the last search (a new one aired) makes the series
  searchable at once and restarts the count. A search interrupted by a source failure changes
  nothing. Feeds and known releases are not subject to backoff.
- **Candidates.** Every release a request returns is identified (`IdentifyRelease`, with pins
  and ignore patterns) and its match is stored on the `releases` row (`series_id` only when
  identified; this feeds `MaxReleaseEpisode`). Releases of wanted series are evaluated by the
  rules engine. A candidate is pickable when it is accepted, identified (a safety net in case
  the default discard rule was removed), not already in `downloads` (any state, so a stalled or
  failed torrent falls back to the next candidate only while the series has no group lock: with a lock (§2.2) no other group's release replaces it; the one exception is a *completed* download
  holding an episode the user asked for again, `Result.Requested`, picked with "downloaded before;
  requested again"), and covers a wanted episode (the series page button "Download the missing episodes" / "Download the whole series", `POST /series/{id}/fetch-missing`, asks for episodes again this way, then starts a `series` run); per rules
  bucket the best-ranked pickable one stands. Episodes come from the match (series numbering)
  only, never from the name: a match without episodes whose name has numbers means
  identification decided they are not this series' episodes, so the candidate is skipped
  ("episodes unknown; the name's episode 2 is not an episode of this series") and the episode's
  unresolved reason counts it. A season pack without numbers covers `1..episodes` when
  the count is known; a release without numbers is episode 1 of a one-episode entry.
- **Episodes from the file list** (`filelist.go`). A candidate that is accepted, identified, not
  in `downloads`, has no numbers in its name and still no episodes (mostly a pack of a series
  with an unknown count) gets them from its torrent, before the selection (which makes no
  network calls): the `.torrent` file is fetched through the source's link resolver, else from
  the link, its info hash must be the release's, and `torrentfile.Files` reads the v1 file list
  (bounded; unsafe paths refused). Each video file, samples and extras left out, is parsed and
  identified like a release name. The result counts only when every file is this series', has
  whole episodes, and together they are one gap-free range; that range becomes the match's
  episodes, so selection, dispatch and the ledger see it, and the reason says where it came
  from. Otherwise the candidate stays "episodes unknown" with why (magnet-only releases too).
  At most 5 torrent files are fetched per run, best-ranked first, at least 3 s apart per host
  (nyaa: the source's own limiter); after a failure other than 404/410 the host is left alone
  for the run. These requests do not count against `query_budget`. File lists are cached by
  info hash (30 days), failures for 6 h. Manual search does not read file lists.
- **Coverage selection**, per series, never two picks sharing an episode: (1) *finished
  series*: batches whose episodes are at least `batch_min_coverage` (70 %) wanted and whose
  group is acceptable (`batch_max_group_rank`, 0 = any listed group, or any group when no list
  exists) are taken greedily (most new wanted episodes, then group rank, fewer unwanted
  episodes, rules rank, seeders); together they must cover ≥ 70 % of the wanted episodes, else
  none is taken. (2) The best single of each wanted episode still uncovered (stated numbers,
  then group rank, between buckets). (3) *Gap fill*, any airing status: batches that cover
  wanted episodes no pick covers, greedily; singles inside them are dropped. So a library with
  1–5 present gets singles 6–12 rather than a 1–12 batch (only 58 % of the batch is wanted),
  unless some of 6–12 have no single, or the client can download the batch in part. Rank-1 candidates the planner does not pick become
  `skipped` with the reason ("episode 4 is covered by a picked batch", "only 7 of its 12
  episodes are wanted (58%, need 70%)", "downloaded before (stalled)", …).
- **Part of a batch** (`filelist.go`, `Pick.Files`). When the client can select files
  (`client.SelectorOf`: qBittorrent) and only some episodes of a batch are wanted, its file list is
  read as above (same limit of 5 fetches per run, releases with unknown episodes first). When every
  video file maps to the series and together they are exactly the batch's episodes, the 70 % share of
  *its own* episodes no longer applies; the group rule, the airing status and the 70 % of the
  *wanted* episodes stay. The pick names the files to keep and to leave out: only a video or
  subtitle that surely belongs to an unwanted episode is left out, fonts and extras stay. Without a
  usable list the batch is judged as a whole, and the reason says why; when a later run may get the
  part (fetch limit, host down, a selection that failed) it waits instead. A completed partial download
  is picked again for wanted episodes it left out. A manual grab planned for some episodes of a
  batch selects their files too, when the list is usable.
- **Unresolved** wanted episodes carry one reason: searched without result (with the next
  search time), backed off until, budget exhausted, source failed, or waiting for a backfill
  run; plus how many releases for them the rules rejected.
- **Held**: `Plan.Held` lists what the download gates keep back, so a dry run shows it: the
  gate vetoes of the wanted results grouped by series, gate and reason, and the picks the **run
  caps** (`Options.RunCaps`, §4.2.8) hold back. Picks over the cap are dropped in plan order with
  picks for re-requested episodes first; they become `skipped` decisions with the cap as reason and
  are not unresolved (they come in a later run). The per-24-hours cap counts the `downloads` rows
  added in the 24 hours before the run.
- **Replacing an episode on disk**. "Download again" of a named episode whose file is on disk
  changes nothing and says "Episode N is on disk. Nothing is downloaded while the file exists." (409 over
  the API); the series page then offers "Replace with another release" (a danger confirmation), the API
  and the `ignore_episode` tool take `replace: true`. Replacing blocks the release that produced the file
  (the ledger's download, else the newest completed download covering the episode; none for a file put
  there by hand) in `blocked_releases` and stores `episode_replacements` (series, episode, old file id
  and path, blocked hash, who, when). It refuses a series that is not monitored, an
  episode that is upgrading, a file of several episodes and a file from a batch download (replacing it
  would break the batch's seeding, the upgrade rule). While the request's file is present and holds the
  episode, the wanted calculator wants the episode as requested (`Result.Replace`, gates bypassed) unless
  a download of it is in flight or its ledger state is `upgrading` (the replacement is downloaded but
  the old file is not moved away yet: no second replacement of the same file); the grid shows it `in_flight` with why `replacing`. The planner picks
  for it only a single-episode release that was never downloaded (no batch, no "requested again") and
  attaches `Pick.Upgrade` (old file, qualities, reason "replacement of … asked for by you"), so the
  dispatcher records an upgrade and replaces the file as in §4.2.13 only after the new file was
  downloaded, scanned and identified as that episode: the old torrent leaves the client with files kept,
  the old file (and its hard-linked names) moves to the recycle folder. The request ends when that
  upgrade ends (replaced or failed: a failed, stalled or removed download keeps the old file and the
  episode on disk), its approval is rejected or the user skips or blocks the episode (which also
  cancels a running replacement, §4.2.13 "Cancelling"; the calculator
  also ignores a request for a skipped or blocked episode; asking to replace one lifts the skip or
  block). Run caps keep replacements with the requested episodes.
  Every file moved out of the library, upgrades included, must be a regular file inside `library_root`
  (no folder, no symbolic link, not through a linked folder), else the upgrade fails with the file kept.

#### 4.2.4 Download dispatcher (`internal/dispatch`)
- **`download_dir`.** Optional local folder for incomplete downloads. A client implementing
  `client.IncompleteDirClient` (qBittorrent) gets `AddRequest.DownloadDir` (`useDownloadPath` +
  `downloadPath`) next to `SavePath` = the series folder, both through `path_map`, and moves the
  finished files itself. For any other client the dispatcher sets `SavePath` = `download_dir` and
  `Track` copies the files of a completed torrent into the series folder (`move.go`: temp name, size
  check, rename; an existing file of the same size counts as done, a different one is an error;
  retried next pass) before organising and rescanning. The source stays so seeding continues.
  Organise runs with `CopyAcrossDevices`, so hardlink mode copies on EXDEV when a download dir is set.
- **Folders card.** `library_root` and `download_dir` are set together on Settings, Library →
  Folders (one Save); setup step 4 is the same form (template `folderform`). Both go through `saveFolders`: each folder must
  exist and pass `setup.CheckFolder` (listed, a temporary file created and removed), then `settings.SetMany`
  applies `internal/config`'s rules (absolute paths, `download_dir` outside `library_root` and not containing
  it). Nothing is stored unless all of it holds; an empty `download_dir` clears it. A successful save shows the
  library preview.
- **Cover art.** `series.cover_url` (AniList `coverImage`) and `series.cover_file` (name under
  `<data_dir>/covers/`); `UpsertSeries` clears `cover_file` when the URL changes. After
  `List.Sync`, `covers.Fetch` downloads the missing covers, in dry run too. Fail closed: https, host exactly
  `s4.anilist.co`, no redirects, image types only, 2 MiB, 15 s; anything else is never fetched. `GET /covers/{id}`
  serves the file (404 without one); `?size=small` a cached JPEG that fits 80×112 for the dashboard's
  thumbnails (`covers.Small`). Merging series
  deletes the merged-away cover file. The Season page (`/season`, `internal/season`) lists one AniList season with Follow or an "on your list" badge per entry; its covers are fetched in the background into `covers/anilist/`. Each season is fetched from AniList at most once a day (kv_cache `season:<year>-<name>`, TTL 24 h); "New seasons of shows you watched" are the entries with a PREQUEL relation to a catalog series whose list status is COMPLETED, CURRENT or REPEATING.
- **Archive folder.** `archive_root` (empty: off) is the card's third folder, saved the same way; it must
  not be inside `library_root` or `download_dir` nor contain either. Shows marked COMPLETED move there from the
  library. `series.archived_at`/`archive_path` record a move, `archive_note` why one was skipped; `UpsertSeries`
  never writes them. Episodes moved there leave the ledger with reason `archived` (`ledger.ReasonArchived`).
  `library.Archive` moves one series folder: check every file first (same size in the archive = done, another
  size = `ErrArchiveConflict`, nothing moved), rename or copy-verify each, delete the library copies only after
  all arrived, then remove the empty directories up to the series folder and its emptied parents.
- **Setup wizard.** The steps are the forms of the Settings pages in a fixed order, each passing on
  a passed test: 1 admin and address; 2 the
  list cards of Lists (AniList's with its connect and paste forms, no Add menu, a link to Settings, Lists for the
  other lists); 3 the client choice and the client's card; 4 the Folders form of Library and the library
  preview; 5 the presets and the mode choice of What to download (approve or dry run, auto only under Settings),
  one Save; 6 a first preview (`POST /plan/preview` with `return=/setup?step=6`, the `planpanel` polling
  `/plan/panel?setup=1`, which reloads the step once the preview ended) and "Finish setup". `wizardStatus` is
  what the steps pass: `setup.Live` (not the latch), plus a list card whose last test passed (state "working"),
  a passed test of an external client (`setup.client_tested`; the built-in one needs none), a library folder
  that passes `setup.CheckFolder`, and step 5 saved. A step's Continue shows only once it passes, the step list
  marks it done then; jumping ahead by URL works but Finish stays disabled.
- **Setup step 6.** "Finish setup" is disabled, and `POST /setup/6` answers 409 changing nothing,
  while a step is open (the step links each one) or no preview has finished without an error since the start
  (none is needed when the pipeline does not run in this process). Finishing latches the readiness.
  "Continue" on a step with unsaved input asks first
  (`static/unsaved.js`, comparing each other form's fields to their loaded values; the CSP allows no inline script).
  A card the wizard embeds has one form and one Save that stores the typed credentials and tests
  (`POST /setup/{step}/card`).
  Step 3: the client choice saves on change and answers with step 3 again; the qBittorrent card
  posts to `/setup/3/card` too, a refused save renders step 3 (200), a saved one redirects to it. With the
  built-in client chosen, step 3 links to its card on Connections.
  "Finish setup" while a restart is pending (the client chosen in step 3, or any other restart setting) and
  the service can restart itself: the listen check of `POST /api/restart` runs
  (`api.RestartCheck`), step 6 answers with a status that `restart.js` turns into a wait for `/healthz` and then
  opens the dashboard, and the service restarts. If the check fails the answer is the dashboard with the error,
  and the restart stays pending there.
- **Free-space guard (`internal/diskguard`).** `min_free_space` (a size such as `"20GiB"`, 0 = off) applies to `library_root` and `download_dir`. `diskguard.Observe` runs at the start of every run's dispatch step: below the threshold `Dispatch` adds and queues nothing (picks are `paused`, recorded as skipped decisions with the reason; the planner proposes them again later), `Approve` refuses (the pick stays pending) and a manual grab (§4.2.11) is refused with `manual.ErrLowSpace` before any run row is written, and the dashboard shows a banner. The state (`disk_space.low`, settings table, no migration) yields one `disk_space` notification (`notify.on_disk_space`) per crossing and one when space recovers. A folder that cannot be measured (not mounted, on another host) keeps the previous low state: while the guard was low and no measured folder is low, it stays low (the unreadable folder may be the low one), and it is not low when it was not low before. `doctor` reports the free space of both folders against the threshold. Free space is read by `internal/diskspace` (Linux `statfs`; other platforms report it unknown).
- **Dispatch.** `dispatch.New(store, client, library scanner, OptionsFrom(cfg)).Dispatch(ctx, runID,
  plan)` stores `Plan.Decisions(runID)` and then, per pick: skips it when its info hash has a
  `downloads` row (any state but completed: a completed release is only picked again for episodes
  the user asked for again, and is then removed from the client if it is still there, files kept,
  added anew and its row reset with `RedownloadDownload`); adopts it (row only, no `Add`) when the client already lists the hash
  under our tag; otherwise creates the series folder (`library.EnsureFolder`), calls `Add` with
  save path = folder, category and tags `mimamori` / `mimamori-<anilistId>`, and writes the row
  (`queued`, episode range: the wanted episodes of a single, the whole range of a batch). A
  failed pick is reported, its decision becomes `skipped` with the reason, and it is retried by the
  next run. If the client cannot be listed nothing is added.
- **Crash safety.** `Add` comes before the row, so a crash in between leaves a tagged torrent
  without a row. `Dispatch` adopts it when it is picked again; `Track` adopts every torrent with
  an `mimamori-<id>` tag of a known series and no row (episodes read from the torrent name).
- **Partial downloads** (`partial.go`, `client.FileSelector`). The torrent is added stopped with only
  the tag `mimamori-pending`, its files are matched by path (never by position), selected and read
  back, then the row is written (`downloads.partial`, `episodes` = the selected ones), the torrent
  started and the tag swapped for the real ones. Before the row, any failure removes the torrent and
  the pick fails: never the whole batch instead. When the client did not apply the selection the
  planner leaves the torrent alone for a day. A left-out file that is on disk already stays selected:
  qBittorrent's ".unwanted" option would move it out of the library. `recoverPending` runs before every listing: a pending torrent with an active row is started
  and tagged, one without is removed. A torrent the client holds without our tags is not touched.
  For a partial row the ledger and the wanted calculation count `episodes`, not the range
  (`Download.HeldEpisodes`). More episodes of a finished torrent still in the client are selected in
  place, deselecting nothing (the range then spans all its files); when the client has the file
  already (it was deleted since) the torrent is removed, files kept, and the part added anew.
  Clients delete **every** file of a torrent, left-out ones too, so a torrent that never started is
  removed with files kept, and a stalled or hand-removed partial download that shares its torrent with
  library files of other episodes loses only its unfinished files (`dispatch.RemoveUnfinished`).
- **Track.** `Track(ctx)` lists the client by tag and updates the active rows (queued /
  downloading / stalled): completed torrents rescan their series (`ScanSeries`) and become
  `completed`; a failed rescan keeps the row active so it is retried; client errors become
  `failed`; torrents gone from the client (after 2 min) become `removed`. A download that is
  downloading or stalled and making no progress is timed (`downloads.stalled_since`, schema
  v6); seeds do not reset the timer, only progress does. After `dispatch.stall_timeout` (6 h) without
  progress it is removed from the client (partial
  files deleted unless `dispatch.keep_stalled_files`) and the row becomes `removed` with
  `error = "stalled: no progress for …"`. `removed` does not count as in flight, so the episodes are
  wanted again, while the hash stays in the table so the planner picks another release.
- **Ledger.** After adding or adopting anything, and after a tracking pass that changed a row,
  the dispatcher reconciles the episode ledger (§4.2.7; `Report.Ledger`, `TrackReport.Ledger`).
- **Dry run.** `dry_run` makes `Dispatch` write the decisions and report "would add … -> path"; it
  makes no client call, creates no folder and no row. `Track` is a no-op.
- **Approve mode.** With `Options.Queue` (`mode = "approve"`, §4.2.9) `Dispatch` makes no client call
  either: it queues each pick in the approval queue (`ActionQueued`), and `Approve` adds one that
  was approved.

#### 4.2.5 Orchestrator and scheduler (`internal/orchestrator`)
- **Run.** `orchestrator.New(cfg, Deps{Store, AniList, Source, Client, Relations}).Run(ctx, Options)`
  runs the selected steps in this order, each timed: `sync` (AniList), `catalog` (anime-relations
  when stale, recognition index reloaded from the store via `Editor.Reload`, rules seeded once
  and loaded), `scan` (library), `track` (dispatcher), `wanted`, `plan` (then `Planner.Save` when
  the run keeps search state), `dispatch`. `wanted` first reconciles the episode ledger (§4.2.7), so
  the list progress just synced is in it; `stats.ledger_changes` counts the run's transitions. The
  engine and the scanner live as long as the orchestrator; the index is reloaded every run, so aliases, pins and syncs made by another process
  are seen.
- **Graceful degradation.** `sync`, `scan` and `track` only refresh stored data: when they fail the
  step is `degraded` and the run goes on with the stored catalog / inventory / download states
  (AniList down or no token yet, library root unreadable, qBittorrent down). `catalog`, `wanted`,
  `plan` and `dispatch` are `failed` and end the run. In a live run a failing client listing in
  `wanted` therefore stops the run before anything is searched. Source failures stay inside the plan
  (`Plan.Errors`). A library root that is **empty while present files are on record** is not
  scanned (it is almost always a missing bind mount, and the scan would make every episode wanted
  again); the stored inventory is kept.
- **Fresh inventory.** The library scanner records when it finished and a fingerprint of the
  catalog it matched against (`library:scan` in the cache table; ids and titles of the series).
  The inventory is *stale* when the fingerprint differs from the current catalog or none was ever
  recorded. A run that searches never works out `wanted` from a stale inventory: it scans
  (incrementally) first even when its kind does not, and if that scan fails it ends with an error
  instead. A sync that adds series scans right away (also the scheduled `sync` run), so files are
  placed before the next feeds run. `doctor` says "rescan needed" for a stale inventory. Settings
  stored through the UI are read with a context that ignores cancellation, so a cancelled request
  never makes them look broken.
- **Plan preview in the background.** The web UI and `POST /api/debug/plan` start a `plan` run on the
  server's lifetime context, not the request's: a plan scans, queries nyaa at its rate limit and can
  take minutes. The latest preview (state, finished steps via `Options.Progress`, result) is kept in
  memory and read with `GET /api/debug/plan` or the Plan page, which polls while it runs. Single-flight is
  the orchestrator's; a second preview or run gets 409.
- **Approve mode** (§4.2.9): picks are queued instead of added; the client is not contacted (not even
  resolved) while no download we added is in flight.
- **Dry run** (`dry_run`, default true, or `run --dry-run`, or `plan`): the download client is never
  contacted, not even listed. `wanted` takes in-flight episodes from the `downloads` table alone,
  `dispatch` stores the decisions and reports "would add", `track` is skipped. A first start with a
  placeholder qBittorrent password thus never fails a login (qBittorrent bans an IP after repeated
  failures), and nothing is written to the library or the client.
- **Single flight.** `Run` holds a mutex (`TryLock`); a second caller gets `ErrBusy`. This is per
  process: a `run` started while `serve` runs relies on the dispatcher's idempotency (hash in
  `downloads`, torrents listed by tag).
- **History.** Every run is a `runs` row (`kind` run / plan / sync / feeds / backfill / track / scan / series,
  `dry_run`, `error` = the error that ended it) with `stats_json`: the steps (name, status ok /
  degraded / failed / skipped, ms, summary, error), series synced, files scanned, wanted
  series/episodes, `queries`, `releases_seen` (results of all queries), `candidates`, `picks`,
  `unresolved`, dispatch and tracking counts, and `errors` (problems the run went on despite). A
  tracking run that changed nothing leaves no row. The planner's decisions belong to the run.
  The run's status is derived, not stored: `running` (no finish), `failed` (`error` set),
  `degraded` (a degraded step, or a `plan:` entry in `errors`: a source did not answer; the
  steps are named) else `ok`.
- **Kinds.** `run`: every step, all planner modes, feeds forced, keeps search state. `plan`: the same
  as a dry run that keeps no search state (no backoff, no feed stamp). Scheduled: `sync` (sync only),
  `feeds` (scan, track, wanted, `ModeFeeds` forced, dispatch), `backfill` (same with `ModeBackfill`),
  `track` (tracking only). `scan`: only the library scan (no sync, search, add or tracking); MCP
  `run_now` `scan_only` starts it. `series`: a `backfill` limited to `Options.SeriesIDs` (required),
  started by hand for one series; it ignores backoff, keeps mode, dry run, caps and budget, and never
  counts as a scheduled run.
- **Scheduler** (`serve`). One goroutine runs the jobs one after another, so they never overlap:
  `sync` every `schedule.anilist_sync` (1 h), `feeds` every `planner.feed_interval` (15 min),
  `backfill` every `schedule.backfill` (6 h), `track` every `schedule.track` (1 min); when several
  are due the order is sync, backfill, feeds, track. A job is due its interval after its last start;
  at startup that start comes from `runs` (a `run` counts for sync, feeds and backfill), so a
  restart does not repeat work that just ran. Runs left without `finished_at` by a dead process are
  marked interrupted at startup; after each sync, runs older than 30 days are deleted, and the
  decisions of runs older than 2 days (`orchestrator.DecisionRetention`), except those of each
  series' latest run, which the blocking cause reads (`store.PruneDecisions`, 5000 rows per
  statement so writers wait at most one batch; a prune of 100,000 rows or more, the first on an
  instance that kept 30 days, is followed by one `VACUUM` so the file shrinks). Only the run page loads the decision log, and
  only that run's picked decisions (`store.ListRunPicks`, one query by `run_id`); everything else
  is a search (`GET /decisions`, by series, run, episode and title, 50 per page, htmx) that the series
  and run pages and the episode detail link; `explain` reads the same 2 days. A feeds or backfill run pushes the next tracking pass back by one interval (it tracked
  already). On SIGINT/SIGTERM the running job's context is cancelled; its run is finished with the
  error, and `serve` returns once the job stopped.
- **Stuck scheduler.** Jobs have no time limit of their own, so the scheduler records each pass of
  its loop and the start of the job in progress (the pruning after a sync included).
  `Scheduler.Stalled` is true after 2 hours in one job, or 5 minutes without a pass while no job
  runs; a waiting loop passes at least every 30 s. A watchdog in `serve` looks every 30 s and acts
  on the same stall seen twice: it logs the job and its start, cancels `serve` and exits 1, at the
  latest 30 s later even if the job or a deferred close ignores the cancellation. systemd
  (`Restart=on-failure`) or the container restart policy starts it again. The times are monotonic,
  so a changed wall clock or (on Linux) a suspend is not a stall.

#### 4.2.6 Post-download organise (`internal/organise`)
- **What.** Off by default. After `Track` sees a download finish and before it rescans the series,
  every episode file of the torrent (`savePath/name`, a file or a folder walked recursively) gets a
  second name in the series folder from `[organise] template` (default
  `{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}`). Season, episode, group, resolution
  and version come from parsing the file name; the title is the series' romaji title. Files with no
  episode number, or that are not regular episodes (movie, OVA, special, creditless OP/ED), are left alone.
- **Modes.** `hardlink` (recommended): `link(2)`, so qBittorrent keeps seeding the original and no space is used;
  needs the download folder and the library on one file system **and one mount**, else the file fails
  with a clear cross-device error and keeps its original name. `copy`: a second copy, written to a
  hidden `.…mimamori.tmp` file, fsynced, mtime kept, then renamed. `move`: rename; **refused while the torrent
  is in the client** (it always is at completion) because it would silently stop seeding. With
  `move_remove_torrent = true` the torrent is removed from the client first, files kept, with a warning in the log.
- **Safety.** Nothing is ever overwritten: a target name that belongs to another file is reported
  (`ErrExists`) and skipped; one that already is the same inode counts as done, which makes a retry
  (a failed rescan keeps the row active) idempotent. Hard links are created with `link`, which fails with EEXIST instead
  of replacing. Problems never fail the pass: they are logged and returned in `TrackReport.Errors`/`Organised`.
- **Scanner.** Two names of one inode count once: after a scan the library groups its video files that are
  the same file (`os.SameFile`, within equal sizes) and keeps the best name (a placed file, then the shallowest
  path, then path order). The others become `ignored` with the reason `hard link of <kept name>`, and
  are re-identified on every scan so they come back if the kept name disappears. The scanner reads
  organised names with the same parser as release names (a trailing `[Group]` is not read as the group; put
  `[{group}]` first in the template if that matters).
- **Jellyfin layout (`organise.layout = "jellyfin"`).** `""` (default) is off, anything else than
  `"jellyfin"` is a config error. On, a series with a show mapping (§ layout, `layout.Derive`) is handled by
  the layout instead of `mode`/`template`: a new torrent's save path is `library_root/<Show> (<Year>)/Season NN`
  (the movie folder for a movie), created on demand, and the series is locked to it; with no mapping yet,
  or when the series already has files in another folder, the current folder is used. When the download completes,
  `Track` rescans the series, then runs `layout.Plan` for it and `layout.Apply` on the moves inside the finished torrent's content only: files held by the tracked torrent are
  renamed through qBittorrent (`setLocation` + `renameFile`), so seeding continues. Nothing else moves
  automatically; existing files move through the MCP `reorganise` tool. Off: dispatch, organise and tracking are unchanged.

#### 4.2.7 Episode ledger (`internal/ledger`)
- **Why.** Computing wanted from scratch (expected − local − in flight − completed within the
  grace period) makes an episode that was downloaded and then deleted wanted again once the grace
  period ends, and so a download whose file the scan cannot place (a loop). The ledger
  remembers what happened to every episode, so the planner only fetches what is missing for a
  reason.
- **States** (`episode_state`, one row per series and episode; no row = no history, behaves as
  `wanted`): `wanted` (to fetch when expected: re-requested, or its download failed or stalled),
  `downloading` (an active download holds it), `on_disk` (a present file holds it),
  `upgrading` (on disk, and a better release is downloading to replace the file, §4.2.13),
  `acquired_removed` (it was on disk or downloaded, and is gone), `watched` (gone after the list
  progress passed it, or marked), `skipped` (the user does not want it), `blocked` (a rule or the
  user keeps it out), `unavailable` (no source can supply it; set by hand for now). The last five
  keep it out of `wanted` (`ledger.Excludes`). `wanted`, `downloading` and `on_disk` mirror facts the
  wanted calculator reads directly (inventory, downloads, client), so a ledger that lags a moment
  never causes a duplicate download.
- **Transitions** (`ledger.Allowed`), each recorded in `episode_history` with the actor, the reason,
  the time and the download / file ids:
  - *library*: `""`/wanted/downloading/acquired_removed/unavailable → on_disk when a present file
    holds the episode ("in the library: <path>"); on_disk → acquired_removed when the file row is
    gone ("gone from the library: <path>"), on_disk → wanted when the file is still there but no
    longer counts as that episode (re-identified, unknown, needs attention). A
    renamed file (organise, by hand) keeps the episode on disk: the link follows the file, no
    transition. A file does not move a downloading episode to on_disk while its download is active
    (queued, downloading, stalled): a torrent client creates the files at their final names, often
    at full size, before any data arrives. It counts once that download completed.
  - *dispatch*: `""`/wanted/unavailable → downloading when an active download holds it;
    downloading → wanted when the download failed, stalled or vanished from the client ("<release>:
    stalled: no progress for 6h0m0s"); downloading or `""` → acquired_removed when the download completed
    and the library has no file for the episode (downloading it again would bring the same file back).
    A download that failed or was removed (stalled, cancelled, removed by the user) before it
    completed leaves its file uncounted: downloading
    → wanted, linked to the file ("<release>: removed before it finished; <path> is not counted",
    "failed" for a failed one). The episode stays wanted while that file row is unchanged (mtime not
    later than the transition); a file that is new or modified after it counts as usual (on_disk).
    A download that vanished from the client (`store.VanishedError`) counts its file (on_disk) only
    when the tracker last saw it complete (`downloads.progress`, stored on every poll, 1 once
    completed); below that it is uncounted like a removed one ("<release>: gone from the client
    at 40%; <path> is not counted"). Only a downloading episode is judged so: on_disk stays on_disk.
  - *list*: acquired_removed → watched when the list progress is at or past the episode.
  - *upgrades* (§4.2.13): dispatch on_disk → upgrading while an upgrade download of the episode is
    unfinished (also once it completed, until the old file is replaced); library upgrading →
    on_disk ("upgraded: <new> replaced <old>") once replaced, dispatch upgrading → on_disk when the
    upgrade ended with the old file kept; library upgrading → acquired_removed / wanted as for
    on_disk when the file goes meanwhile.
  - *user* (and other non-automatic actors such as approval or a media server): anything →
    wanted ("download again"), watched, skipped, blocked, unavailable.
  - *undo*: skipped → wanted, "download again" of a skipped or rejected episode: plain
    missing again, not a request (§4.2.2).

  Skipped, blocked and watched are never left by an automatic actor. An acquired_removed episode
  does not become downloading when a batch covers it (if the batch then stalled, the episode would
  turn wanted); its file appearing still makes it on_disk.
- **Reconcile** (`ledger.Reconcile(ctx, store, now)`) derives the automatic transitions from the
  stored facts (`local_files`, `downloads`, `series.progress`) and is idempotent. It runs after every
  library scan (`library.Scanner`, `Report.Ledger`), after the dispatcher adds or tracking changes a
  download, and before `wanted` in every run. Transitions are compare-and-set on the old state; when
  a user action races it, it starts over (3 tries).
- **User actions**: `ledger.Set(ctx, store, seriesID, episodes, state, actor, reason, now)` and the
  shorthands `Request`, `Skip`, `Block`; a transition `Allowed` forbids rejects the whole call
  (`ErrNotAllowed`). A request lets the planner pick a release that completed before (§4.2.3) and the
  dispatcher re-add it (§4.2.4).
- **Not covered:** approval rejections as `skipped`. The
  gates over the states are §4.2.8, deletion detection and its guards §4.2.9.

#### Archive (`internal/library/archive.go`, `internal/orchestrator/archive.go`)
- **Trigger**: only when `archive_root` is set (off by default). After a successful sync step the
  orchestrator asks `listsync.Syncer.Completed` for the series that are COMPLETED on any list
  (one extra `List(COMPLETED)` per list; read only, nothing written to the catalog) and archives
  each one that is not archived, has a folder and was tracked. A failed fetch logs `archive: completed fetch
  failed` and skips archiving; the sync result is unchanged. `dry_run` only logs `would archive`;
  `approve` mode does not gate it.
- **Only what finished while tracked**: a series is archived only when `series.tracked` is
  set or a downloads row refers to it. `tracked` is set once the app sees the series monitored
  (after each sync step, `MarkMonitoredTracked`, and by `SetSeriesMonitored(true)`) and never
  cleared. A show already COMPLETED when the sync first added it (every
  status is synced) is added unmonitored, so it is never tracked: it stays in the
  library with the note `finished before it was tracked: not archived automatically`. There is
  no archive action in the UI or API: such a folder is moved by hand.
- **Move** (`library.Archive`): the whole series folder goes to `archive_root/<path relative to
  library_root>`; rename, or copy with size check across file systems; the library copies are deleted
  only after every file arrived. A shared folder moves only when all its series are COMPLETED.
- **Waiting**: a downloads row of the series that is not `removed` and saves into the folder (or
  below) holds it back: note `waiting for N torrents`. Other skips are recorded as the series'
  archive note (`no folder`, the shared-folder message, an error text) and retried every sync.
- **Records**: `series.archived_at`/`archive_path`/`archive_note`; `local_files` rows deleted, the
  ledger moves the episodes to `acquired_removed` with reason `archived`; audit action
  `series.archive` (actor `system`); `stats.archived` and "archived N" in the sync step; after at
  least one move the media servers are refreshed. The series page and `GET /api/series/{id}` show it.
- **Out of scope**: moving back when a show returns to CURRENT/REPEATING, scanning the archive,
  mounting the archive folder.

#### 4.2.9 Deletion detection (`internal/library/removals.go`)
The owner deletes episodes after watching them, so a file that disappears from the library is a
fact worth keeping: its row is deleted by the scan and the ledger moves the episode `on_disk` →
`acquired_removed` with the reason `removed_by_user` (actor `library`; the file's path stays in
the record). It is never downloaded again unless the user asks (`ledger.Request`, "download
again" in the API and on the episode grid). When the list progress passes it, it becomes `watched`.

The library lives on a network share, so a missing mount must never look like a deletion. The
scanner therefore **holds back** the rows of vanished files (they stay in `local_files`, the ledger
keeps the episodes `on_disk`) and records a **library problem** (`kv_cache` key `library:problems`,
`library.LoadProblems`; `GET /api/library/problems`, `library_problems` on the series, the run's
`stats.errors` / `stats.library_problems`, and an `attention` notification keyed per problem and
repeated at most daily) when
- the library root is unreadable, or empty while files are on record (`ProblemRoot`): nothing is
  scanned at all, the run's `scan` step is degraded and the stored inventory is used; both
  `Scan` and `ScanSeries` check it;
- a folder that was listed disappears while it is walked (`ProblemFolder`): the rows under it are kept;
- a folder or file exists but cannot be read, e.g. no permission or an I/O error (`ProblemUnreadable`,
  message with the path and the error): its rows (all rows under a folder) are kept and the rest of
  the scan commits; the doctor's `library scan` check warns and `/folders` lists it;
- more than `library.max_removed_percent` (default 50) of a series' files vanish at once, for series
  of at least 4 files, or the same share of the whole library (at least 10 files) (`ProblemMass`).
  The user confirms a mass deletion they meant (`POST /api/series/{id}/confirm-removal`, the
  button on the series page; stored as `library:confirm:<id>`, 7 days); the next scan then removes
  the rows. A later scan that finds the files again clears the problem.

Other vanished rows (a single deleted file, a short series) are deletions. A file that is renamed
or moved is a new row for the same episode, so the ledger's link follows it and there is no
transition; a rename the engine cannot identify any more is a file that no longer counts as the
episode (wanted again).

#### 4.2.8 Download gates (`internal/gates`)
- **Why.** "Which missing episodes should be downloaded?" has more answers than "all of them" or
  "only after my list progress". The gates generalise those two answers into an ordered,
  composable chain. Each gate looks at the missing episodes the facts leave (not on disk, not in
  flight, not just downloaded, not asked for again) and lets an episode through or vetoes it with a
  reason. List progress stays one gate among the others.
- **Episode gates**, in the default order (`gates.DefaultOrder`; `order` changes it; gates it leaves
  out follow in the default order; each gate sees only what the gates before it let through):
  - `ledger` (on by default): keeps out the ledger states in `states` (default all five:
    `acquired_removed`, `watched`, `skipped`, `blocked`, `unavailable`; §4.2.7). The reason is the state.
  - `list_status`: only series whose list status is in `statuses` (default CURRENT, REPEATING,
    PLANNING) download; with `planning_only_airing` (default on) a PLANNING series only while it is
    RELEASING. A series not on the list ("") is kept out.
  - `format`: `specials`, `ova`, `movies` (AniList formats SPECIAL, OVA, MOVIE) on or off.
  - `list_progress`: episodes ≤ progress − `offset` are kept out (`offset` 1 keeps the last watched
    episode wanted). This is `after_progress`.
  - `air_date`: only episodes that aired within `days` (default 14): "no backfill". The air date is
    estimated from AniList's next airing episode and time, one episode a week, for the episodes
    before it; otherwise it is the earliest upload of a recognised single-episode release
    (`store.EpisodeFirstSeen`, no batches, no remakes). With neither the date is unknown and the
    episode is kept out until a release of it is seen (a finished show is picked one run after
    the feeds first bring its new episode).
  - `look_ahead`: at most `max` (default 3) unwatched episodes (after the list progress) on disk or
    on the way per series, counting files, in-flight downloads and re-requested episodes; the next
    episodes to watch fill the buffer first. It should come last so it counts only what no other
    gate keeps out.
- **Run caps** (`run_caps`, global only): at most `per_run` picks per run and `per_day` downloads
  per 24 hours (0 = no limit), applied by the planner after selection (§4.2.3).
- **Configuration layers.** Defaults (`gates.Default()`: the ledger gate on, the rest off, i.e.
  `all_missing`) ← the config file's `[gates]` ← the global overrides stored through the API or the
  settings UI (settings key `wanted.gates`) ← a series' own overrides (`series_gates`).
  Overrides are JSON merge patches (RFC 7386): `{"look_ahead": {"enabled": true}}` changes one
  field, a null in an API change removes the key so the layer below shows through. Every layer is
  validated when it is written; a stored override that no longer validates stops the wanted step
  instead of being ignored (the gates decide what is downloaded). Run caps cannot be set per series.
- **Presets.** `all_missing` = list progress off, `after_progress` = list progress on with offset 0.
  The API takes `wanted_policy` (settings) and `policy` (series) as preset shortcuts. E2E scenarios 27
  and 28 run the same steps with the gates set in the config file, through the API and per series,
  and expect identical results.
- **Where reasons appear.** `wanted.Exclusion{Gate, Reason, Detail}`; the plan's "Held back by gates"
  section (`Plan.Held`, `/api/debug/plan` `held`); the series API (`held`, the grid's `gate`/`reason`); the
  series page; the run summary (`stats.episodes_held`, `stats.picks_capped`).

#### 4.2.9 Approval mode (`internal/approval`)
- **Mode.** `mode = "dry_run" | "approve" | "auto"` says what a run does with its picks. `Config.DryRun()` is `Mode == "dry_run"`, "the download
  client is never contacted", and `Config.EffectiveMode()` is the mode. The
  settings page (the stored setting `mode`, §4.4) switches it with one button and no confirmation: a mode change is easy to undo, and the page it returns to says what the new mode does and
  offers the way back. `GET /settings/mode` answers 405.
  The API (`PUT /api/mode`) needs `confirm: true` for switching to auto.
- **Queue.** In `approve` the dispatcher (`Options.Queue`) does not call the client: it stores the
  planner's decisions as usual and puts each pick in the `approvals` table as a
  snapshot: the release (title, link, group, size, seeders), the wanted episodes it covers, the range
  the download will record, the planner's reasons, the run, `created_at` and `expires_at`. A pick whose
  hash, or whose episodes (same series), another pending pick already covers is not queued again, so
  the planner may propose the same thing every run. The dashboard, `/approvals` and `/api/approvals`
  show the queue; a notification announces what a run queued.
- **No client call before an approval.** In `approve` the orchestrator takes the in-flight episodes
  from the `downloads` table (as in a dry run), skips tracking and does not even resolve the client
  from its provider, until a download we added (queued, downloading, stalled) exists. That only
  happens after an approval, and then the run behaves as in `auto` for it: it lists the client, tracks
  and adopts. Tests: `TestApproveModeMakesNoClientCallsUntilApproved` (fake client counting every
  call over every run kind) and E2E scenario 32 (`qbit_requests: 0`).
- **Decisions** (`approval.Service`, shared by the UI, the API and the links). *Approve* is a
  compare-and-set from `pending` (and not past `expires_at`) to `approved`, then
  `Dispatcher.Approve` does what `Dispatch` does in `auto` for one pick (adopt a torrent the client holds,
  re-add a completed release for episodes asked for again, create the folder, `Add`, record the
  download, reconcile the ledger). A client error puts the pick back to `pending` with the error in its
  note, so it can be retried; approving is refused in dry run (nothing may be added). *Reject* has two
  modes. **Block** (the default, also for a call without a mode and for the notification link)
  marks the pick `rejected` and stores its info hash in `blocked_releases` (series, hash, title, time,
  who); the episodes stay wanted. The rules engine rejects a blocked release with
  "blocked by you on <date>" (`rules.Engine.WithBlocked`, loaded with the engine), so the next check
  proposes the next-ranked release; the group lock is unaffected, a blocked release does not unlock
  other groups. The series page (Settings tab) lists the blocks with "Unblock" and "Clear all", and
  `GET`/`DELETE /api/series/{id}/blocked` do the same. **Skip** marks the pick `rejected` and its
  episodes `skipped` in one transaction (`ledger.Set`, actor `approval`, reason "rejected in the
  approval queue"), so the ledger gate keeps them out of every later run until the user asks for them
  again (`ledger.Request`); it must be chosen explicitly. A rejected upgrade is recorded as a rejected
  upgrade in both modes. A decision is made once, whoever makes it.
- **Expiry.** Pending picks expire `approval.expire` (default 7 days) after they were queued. The
  wanted step of every run marks the overdue ones `expired` (an overdue pick cannot be approved even
  before that); their episodes are wanted again, so a later run may queue them anew. Decided rows are
  deleted after 90 days.
- **Approving from a notification.** The `approval` notification (`notify.on_approval`, on by
  default) lists what a run queued. With `base_url` set, ntfy gets buttons "Approve this/all",
  "Reject this/all" (HTTP actions that POST) and "Open queue" (`Actions`/`Click` headers; other
  channels get the text only). A button is a signed link `base_url/approval-link/<token>`: the token is
  `base64url({action, ids, expiry}).HMAC-SHA256`, keyed with a random 32-byte key kept in the settings
  (`approval.link_key`), valid until the earliest expiry of its picks, for at most 25 picks. It is
  public (no login, no CSRF: the signature is the credential) and one-time in effect, because a pick is
  decided once; `GET` only shows a confirmation form, so link previews and prefetchers change nothing.
  Anyone who sees the notification can use the link, as with any ntfy action; treat the topic URL as a
  secret. Without `base_url` there are no buttons.

#### 4.2.11 Manual search and grab (`internal/manual`)

What the automation cannot do, the user does from the series page (`/series/{id}/search`, API
`/api/series/{id}/search` and `/grab`): search every enabled source, judge the answers, grab one.

- **Search.** The texts are the planner's (`searchTitles`: extra queries as written, romaji and
  English title, user aliases, the shortest synonym) plus an optional text typed on the page, which
  goes first; at most `Options.ManualQueries` (6) per source. Each text is sent to the primary source
  and, when `[animetosho] enabled`, to the fallback: all enabled sources, not a fallback chain. A
  source that fails is not asked again in that search and its error is shown; the others carry on.
- **Own budget, shared rate limits.** A manual search is not a run: it takes no run lock, never spends
  `QueryBudget` or touches the backoff state (E2E 36 shows the planner's request count unchanged by
  six manual requests), and its requests are logged as purpose `manual`. It calls the same `source`
  objects as the planner, so the sources' rate limiters space both kinds of request.
- **Judgement.** The releases are kept in `kv_cache` (`manual:search:<id>`, one hour, no migration)
  as the sources returned them. Every view and every grab judges them again, with a fresh
  recognition engine and the current rules, so a pin or a rule change shows at once without another
  request. Each hit carries its relation to the series (`series`, `other` = identified as another
  series, `none` = not identified), the rules' verdict with reasons and rank (the planner's
  `rules.Evaluate`), the episodes it covers in the series' numbering, which of them the library has or
  is downloading, and the state of an existing download of the same hash. Order: this series' accepted
  releases (newest episode first, then rules rank), its rejected ones, unidentified, other series'.
- **Grab** (`Dispatcher.Grab`) is the `Dispatch` add path for one release, like `Approve`: tagged
  `mimamori`/`mimamori-<id>`, series folder, `downloads` row, ledger reconcile, a run row of kind
  `manual` with the decision (verdict `picked`, reasons start with "picked manually"). The user's
  choice is the approval, so in `approve` mode it is added at once and the queue is not involved; in
  `dry_run` it stores nothing and contacts nothing, it only reports what would be added and where.
  The rules' verdict does not block it (a rejected release is grabbed on request, the reasons say so).
  A release covering episodes the user skipped or blocked is marked in the results (`held`) and refused until
  the user confirms (`confirm`, a checkbox on the page); the confirmation is the "download again" for them. A release tracked and not completed is not added again; a completed one is added again (the user
  asks for it). Episodes the ledger holds back (skipped, blocked, removed, watched) are set to
  `wanted` with `ledger.Request` (actor `user`) after the add so the download is not at odds with the ledger; the
  dispatcher's facts then move them to `downloading`.
- **Pin.** A release that is not identified as the series cannot be grabbed (its episodes would be
  guesses): the page offers "Pin to this series" (an info hash pin, `recognition.Editor.AddPin`), after
  which the same search re-identifies it, with the episodes of its name.
- **Not done.** Searching for another series' titles, grabbing a release for specific episodes only,
  and a per-source choice are not offered; the extra text is searched at every enabled source.
#### 4.2.10 Ignore controls (`internal/web/ignore.go`, `internal/web/api/ignore.go`)

The user's "no" and "again" on the episode ledger; no state, table or migration of their own.

- **Skip** → ledger `skipped`, **block** → `blocked`, **download again** → `wanted` (`ledger.Request`, the same
  action offered for removed episodes). All are actor `user` with a reason (the user's text, else
  "skipped/blocked in the web UI"). A pick rejected with "skip the episodes" in the approval queue is also `skipped`, actor
  `approval` (the default reject blocks the release and leaves the ledger alone); blocking or skipping over `acquired_removed` or over a reject replaces that state (the
  history keeps the earlier one), and download again lifts any of them. Download again leaves an
  episode whose file is on disk alone unless a replacement is asked for (§4.2.3). On a
  skipped or rejected episode it undoes the skip (actor `undo`): plain missing, so the download
  choice applies; on any other episode it is a request (§4.2.2). On a series set to "Nothing" a
  download again that would request an episode is refused (409, the series page's form error links
  to "Download for this series"); undoing a skip stays allowed. A bulk download again
  leaves such a series' requests out with a note instead; the fetch button is not offered there,
  and its "Download the whole series" requests skipped episodes too.
- **Skip vs block.** Both keep an episode out of `wanted` for good; no automatic actor leaves either. A skip
  is the ledger gate's business: it holds only while the gate is on and lists `skipped`. A **block is
  enforced before the gate chain**, so it holds even when the ledger gate is off, its `states` leave
  `blocked` out, or another gate is first in the order.
- **Reasons.** The ledger veto detail for skipped and blocked episodes reads `skipped (user: not
  interested)` (an `acquired_removed` episode reads "removed from disk; use Download again to fetch it";
  the state's code is in the veto's `code`), so the plan's "Held back by gates", the series API (`held`, grid `reason`) and the series page
  show who decided and why; episodes with the same reason group together. Grid state `blocked` is new.
- **Scopes.** Episodes and ranges of one series (`"3-5, 8"`); a **season** is its own series (AniList entry), so
  a season is a whole-series action; **specials** are the series of the formats SPECIAL, OVA and MOVIE,
  selected by format; a **whole series** is every known episode. Whole-series actions leave episodes that are
  on disk or in flight alone (skip/block), do not downgrade a block to a skip, and "download again" takes
  only episodes the ledger holds out. For a series that is still airing or of unknown length, skip/block also
  stops monitoring it (later episodes are not in the ledger yet) and download again monitors it again.
- **Safety.** A whole-series action (and every bulk one) needs confirmation: the API answers 400
  `confirmation required` until `"confirm": true`, the UI shows a page with the affected series and counts
  first. All routes sit behind the session's CSRF check.

#### 4.2.12 Download canary (`internal/dispatch/canary.go`)

Proof that a release would reach qBittorrent the way `Dispatch` hands it over, without downloading
anything and without touching the mode. `Dispatcher.Canary(ctx, target, opts)` builds the request with
the dispatcher's own `addRequest` (the `.torrent` link, or a magnet, `download_dir` handling) and changes
only what makes it harmless:

- **Only the self-generated test torrent.** Until real releases are proven to add stopped on every
  client version, `Canary` refuses any other target with `ErrCanaryPicksDisabled` (the API answers 409),
  unless `CanaryOptions.AllowPicks` is set, which only tests do. `NewTestTorrent` (a random 1 KiB payload,
  no trackers, no peers anywhere) is uploaded as a `.torrent` file, and only a target built by it counts as
  the test torrent. Even a client that started it could transfer nothing.

- **Stopped**, with tag and category `mimamori-canary` **only**. Without the `mimamori` tag `Track` never
  adopts it and `Dispatch` never sees it.
- **Saved below `<library_root>/.mimamori-canary/<series folder>`** (and `<download_dir>/.mimamori-canary`),
  through `path_map` like a real download. The scanner skips hidden folders, and a torrent there can never
  share a file name with an episode, so removing it with its data cannot delete one. The real series
  folder is reported (`series_folder`) but not created.
- **Removed before `Canary` returns**, whatever happened after the add (also on a failed add, with a
  context that outlives the request), with its data; empty canary folders are removed locally.
- **Refused** (`ErrCanaryConflict`) when the client already holds the hash: its removal would remove the
  user's torrent. Leftovers of an interrupted canary (category and only tag `mimamori-canary`) are removed
  first; a torrent with that tag and anything else is left alone.
- **The store is never written**: no download row, ledger entry or decision. `dry_run` and approve mode are
  ignored, which is safe only because of all the above.
- Checks: listed under the tag, save path (mapped back) equals the canary folder, tags, category, stopped
  (the client's own state name in the detail; a client that could not stop it fails this check with its
  reason, and the torrent is removed), nothing downloaded, removed.

`POST /api/debug/canary` (authenticated like every API route) accepts `{"test_torrent": true}` (and, once picks
are allowed again, `{"infohash"}` of a pick of the latest finished plan preview, whose links the web server
keeps),
one canary at a time and not while a run is in progress. So it cannot add an arbitrary release, a running
torrent or one that stays. The functional smoke suite (§6) drives it.

#### 4.2.13 Quality upgrades (`internal/upgrade`)

Sonarr-style upgrades, **off by default** (`[upgrades] enabled`): when a strictly better release of an
episode on disk shows up, it is downloaded and replaces the old file once it is complete.

- **Better.** `rules.Engine.CompareQuality` compares the release with the file name (parsed as a release
  name) on the ranking's *quality* criteria only, in the configured order: audio, subtitles, group,
  resolution, codec, bit depth, source, version. Prefer rules, trusted, seeders and size describe the
  torrent, not the file, or change by the day, so they do not count. Only strictly better is an upgrade:
  releases that rank the same never replace each other. With the default ranking the group comes before
  the resolution, so a 1080p from a lower-ranked group does not replace a 720p from a higher one.
- **Cutoff.** A file has reached it when its resolution is at or above `cutoff_resolution` in the
  preference order (empty: the first preferred resolution) and its group ranks `cutoff_group_rank` (1)
  or better (0 leaves the group out; without a group list the condition holds). After the cutoff only
  revisions are taken (a higher version of the same group and resolution, `versions_after_cutoff`, on).
- **Decision table** (`upgrade.Decide`, first match wins; `TestDecideTable`): off → no; the user keeps
  the episode (`episode_keep`, `POST /api/series/{id}/keep` and `/unkeep`) → no; the file holds several
  episodes, came with a batch download (replacing it would break the batch's seeding), or its name says
  neither group nor resolution (renamed by hand) → no; upgraded `max_per_episode` (2) times already → no;
  watched (list progress) with `skip_watched` (on) → no; the release has the file's name (the client
  would write over it) → no; not strictly better → no; cutoff met and not a revision → no; else yes.
- **No loops.** Every replacement moves strictly up one fixed order, a hash is never downloaded twice
  (the downloads archive), every hash tried as an upgrade of the series (any outcome, also rejected) is
  never proposed again, and `max_per_episode` caps the rest (a ranking changed between upgrades).
- **Planning.** Candidates are episodes the ledger has `on_disk` (not upgrading, skipped, blocked) of
  monitored series that need no attention, with the file the ledger links. Upgrades never cause a
  search and spend no query budget: they come from the known releases and the feeds, so a series with
  nothing missing takes part in those stages only. Per episode no other pick covers, the best-ranked
  single (not batch) release that was never downloaded or tried is weighed; the decision reason goes into
  the decision row ("picked: upgrade of … (Erai-raws 720p): resolution 1080p vs 720p …"). The pick
  carries `Pick.Upgrade` (episode, old file, both qualities, reason); `plan` shows it as kind `upgrade`.
- **Gates and caps.** The download gates decide about missing episodes and do not apply; run caps do,
  and hold upgrades back first (requested episodes, then missing ones, then upgrades). The free-space
  guard pauses them like any pick.
- **Modes.** `dry_run`: shown in the plan, nothing else. `approve`: queued with the upgrade
  (`approvals.upgrade`); approving records it like `auto`; rejecting records the release as a
  `rejected` upgrade and leaves the episode on disk (it is not skipped). `auto`: added at once.
- **Replacing** (`Dispatcher.Track`, after the completed download was organised and its series
  rescanned): the upgrade's old file must still be the row it was and hold the episode, and another file
  (not the same inode) must now count as the episode, else the upgrade ends `failed` with the old file
  kept. Then the old torrent (a completed single-episode download of ours) leaves the client with its
  files kept, and the old file with its other names (organise hard links the scanner ignores) moves to
  `<library_root>/.mimamori-recycle/<date>/<path>`; their rows are deleted, so the scan sees no deletion
  (no `removed_by_user`, no mass-removal problem). Nothing is deleted; emptying the recycle folder is the
  user's call. The new download is never touched, so it keeps seeding in every organise mode. Configured media servers are asked to rescan after a replacement, as after a completed download. A failed,
  stalled or vanished upgrade download ends the upgrade with the old file kept. A step that may pass (the
  client, the file system) is retried on the next pass.
- **Cancelling** (`Dispatcher.CancelUpgrades`). Skipping or blocking an episode (web UI, REST
  API, agent tool) ends its open upgrade, downloading or downloaded but not yet put in place, as
  `cancelled`: the upgrade's own torrent (nothing else) leaves the client with its data, the
  library files it left (inside its content, also the copy out of `download_dir`, with their hard-linked
  names) are deleted, the download row becomes `removed`, and the old file and its row stay. A pending
  approval of an upgrade of the episode is decided `rejected` with a "cancelled" note. A download that
  another episode's open upgrade still waits for goes on (only this episode's old file is kept); the
  last cancel removes it. The page (and the API's and tool's `notes`) says which happened. In
  `dry_run` or without a reachable client the upgrade is cancelled and the note asks to remove the
  download by hand.
- **History.** `upgrades`: release, old file, qualities, reason, state downloading /
  replaced / failed / rejected / cancelled, note; the ledger history has the upgrading and upgraded transitions;
  the series API lists `kept` and `upgrades`; the run summary counts `upgraded` / `upgrades_failed`.
- **Not covered.** Upgrading batches or files of several episodes, a recycle folder clean-up, notifications
  for upgrades, and UI buttons for keep (the API exists).

### 4.3 Data model (SQLite)
The schema is `internal/store/migrations/0001_init.sql`; a change is a new migration with the next free
number (CONTRIBUTING.md). The main areas: the catalog (`series`, `series_titles`, `series_relations`,
`external_ids`, `id_conflicts`, `list_entries`, §4.3.1), the library (`library_folders`, `local_files`),
releases and decisions, `downloads`, the episode ledger (`episode_state`, `episode_history`, §4.2.7),
gate overrides (`series_gates`, §4.2.8), the approval queue (`approvals`, §4.2.9), quality upgrades
(`upgrades`, `episode_keep`, §4.2.13), the built-in client's torrents (`embedded_torrents`), the web
admin, sessions and API tokens, the secret store (`secrets`, §4.5), `audit_log` and `settings`.
Timestamps are unix seconds, booleans 0/1.
Migrations are embedded and tracked in `schema_migrations(version, name, applied_at)`.
The DB runs in WAL mode with `foreign_keys=ON` and a 5 s `busy_timeout`, through one writer
connection plus a read-only reader pool. `UpsertSeries` never overwrites the user-owned
`folder_path`, `folder_locked` and `monitored` columns. Deviations from the sketch below:
`local_files.group` is `group_name`; `series_relations` has the primary key
`(series_id, namespace, related_id, relation_type)`; `group_priority.scope_series_id` is `0` for global
rules (not NULL, so it can be part of the primary key); `decisions` is keyed `(run_id, infohash)`
and indexed by `(series_id, run_id DESC, infohash)`, because the pages read one series'
decisions per monitored series,
and keeps 2 days plus each series' latest run;
`kv_cache.expires_at` NULL means no expiry. `rules.scope_series_json` is a JSON array of series IDs and
`rules.conditions_json` an array of `{field, op, value}`; `decisions.reasons_json` is an array
of strings. Settings `rules.ranking` (criteria order, preferred resolutions) and `rules.seeded`
belong to the rules engine.
```
series(id PK = internal series ID (v13; was the AniList ID), title_romaji, title_english, title_native, format,
       airing_status, episodes, next_airing_ep, next_airing_at, season_year,
       list_status, progress, folder_path NULL, folder_locked BOOL, monitored BOOL,
       updated_at)
series_titles(series_id, title, kind[main|synonym|user|folder], normalized, PRIMARY(series_id,title))
series_relations(series_id, namespace, related_id, relation_type)    -- v13: target by external ID
external_ids(namespace, external_id, series_id, source, entry BOOL, updated_at,
             PRIMARY(namespace, external_id))                          -- v13, §4.3.1
id_conflicts(id, kind[taken|differs], namespace, external_id, series_id, other_series_id,
             other_id, source, hold BOOL, detail, status[open|resolved|dismissed], resolution,
             created_at, updated_at)                                   -- v13
external_id_rejections(namespace, external_id, series_id, created_at)  -- v13, detached IDs
local_files(id, series_id NULL, path UNIQUE, size, mtime, ep_from, ep_to, group, resolution,
            version, parsed_json, scanned_at,
            status[present|unknown|ignored], confidence, method, reason,
            folder_series_id NULL, suggestion NULL)          -- v3; path relative to library_root
library_folders(path PK, series_id NULL, confidence, method[manual|auto|created|none],
                suggestion NULL, notes, scanned_at,            -- v3
                candidates)    -- v8: comma-separated IDs a tied unmapped folder may be
releases(infohash PK, source, title, link, view_url, size, seeders, leechers, trusted,
         remake, pub_date, parsed_json, series_id NULL, ep_from, ep_to, is_batch,
         confidence, first_seen, last_seen)
decisions(run_id, infohash, series_id, verdict[picked|rejected|skipped], reasons_json)
downloads(id, infohash UNIQUE, series_id, ep_from, ep_to, episodes (JSON, the planned ones when fewer; NULL), partial (only `episodes` are downloaded), client_id, save_path,
          state[queued|downloading|completed|failed|stalled|removed], added_at, finished_at, error)
rules(id, name, enabled, priority, action, match, scope_series_json, conditions_json)
group_priority(group_name, rank, scope_series_id NULL)
runs(id, kind, started_at, finished_at, dry_run, stats_json, error)
settings(key PK, value_json)
kv_cache(key PK, value, expires_at)   -- HTTP caches, relations file, feed poll stamp
search_state(series_id PK, attempts, last_search_at, next_search_at, wanted_json, note)  -- v5
episode_state(series_id, episode, state[wanted|downloading|on_disk|upgrading|acquired_removed|
              watched|skipped|blocked|unavailable], download_id NULL, local_file_id NULL,
              local_path, actor, reason, updated_at, PRIMARY(series_id, episode))  -- v9, upgrading v15
episode_history(id, series_id, episode, from_state, to_state, actor, reason, download_id,
                local_file_id, at)                                          -- v9
secrets(name PK, key_id, nonce, ciphertext, updated_at, updated_by)   -- v10, AES-256-GCM, never plaintext
audit_log(id, at, actor, via, action, target, args, result[ok|error|denied|limited|refused], detail)  -- v20, replaces v10 secret_audit; never a value
series_gates(series_id PK, gates_json, updated_at)                     -- v11, a JSON merge patch
episode_keep(series_id, episode, reason, created_at, PRIMARY(series_id, episode))  -- v15
upgrades(id, series_id, episode, infohash, title, download_id NULL, old_file_id, old_path,
         old_quality, new_quality, reason, state[downloading|replaced|failed|rejected], note,
         created_at, finished_at)                                      -- v15
series_list_entries(series_id, instance, status, progress, updated_at,
                    PRIMARY(series_id, instance))                      -- v16, §4.3.1
```

#### 4.3.1 Cross-provider ID mapping (`internal/idmap`)

Series identity must not depend on which list it came from: the same show on an AniList and
a MyAnimeList list (or on two accounts) is one series and is downloaded once.

- **Internal series ID.** `series.id` is the core's own ID; adapters never see it
  ([ADR 0002](adr/0002-provider-adapters.md) §4). A series takes its AniList ID when it has one and no series has
  that number (`store.NewSeriesID`), otherwise the next ID from 1,000,000,000 on, so for
  AniList users the numbers keep agreeing. No code may rely on that: the AniList ID is
  `external_ids` `anilist:…` (the API reports it as `anilist_id`).
- **External IDs.** `external_ids` maps `namespace:id` (`anilist`, `mal`, `kitsu`, `anidb`,
  ...) onto one series each, with its **source** (`list:<instance>`, `metadata:<instance>`,
  `anime-relations`, `offline-db`, `user`, `migration`) and whether it is the series'
  **entry** at a list (the list's own ID of it) or a cross reference.
- **Sources of mappings**, most trusted first: the user; list and metadata providers (an
  entry's own ID, then the cross references it gives: AniList's `idMal`, Kitsu's mappings);
  anime-relations' `MAL|Kitsu|AniList` columns; the **offline mapping database**: the cross
  references of manami-project's anime-offline-database (ODbL 1.0, contents DbCL 1.0),
  reduced to four columns (`internal/idmap/offline-ids.tsv`, about 23,000 entries, 450 KB,
  embedded, itself under the ODbL: see `offline-ids.LICENSE.md`). The service downloads the
  latest release (the JSON Lines file, about 60 MB) at most once a week at the start of a
  sync, keeps the reduced copy in `kv_cache`, and falls back to the cached copy and then the
  snapshot, like anime-relations. An upstream entry naming two IDs of one site keeps neither,
  and an ID two entries claim maps nothing. Fribb/anime-lists was the other candidate; it has
  no licence, so it cannot be shipped.
- **Resolving an entry** (`idmap.Mapper.Resolve`, in the sync's transaction): (1) the series
  its own ID is mapped to; (2) else the series another of its IDs is mapped to (own IDs before
  the databases'), unless that series has an entry ID (or one the user set) of the entry's own
  namespace, which makes it a different entry of the same site, a different season or cour;
  (3) else a pre-mapping row keyed by its AniList ID, else a new series. Then each ID is put
  with the series. A claim of a higher rank replaces a stored cross reference (AniList's
  `idMal` overrules the offline database), never an entry ID or one the user set.
- **Conflicts are reported, never resolved silently.** A provider's own ID that is mapped to
  another series (`taken`), or another ID of a namespace the series has (`differs`), is an
  `id_conflicts` row; the same claim on later syncs updates that row. A conflict **holds**
  both series (they need attention, so the wanted calculator wants nothing of them, the
  dashboard and the series pages show it) when one show may be tracked twice: a list entry
  says it is another series' entry at a list. Two AniList entries that share a MyAnimeList ID
  are two series and are only reported. IDs a mapping database adds that do not fit are left
  out without a conflict (those databases lag behind the sites). Media a metadata provider
  looked up for an entry (found through the mapping) count as that provider's: the media's
  own ID is reported and holds like one the entry gave (a second series with the same media
  would be planned twice), its cross references only fill gaps.
- **Merge and split** are the user's: merging (`POST /api/conflicts/{id}/merge`, or a series
  into another) moves everything that refers to the series (files, downloads, releases,
  decisions, the ledger and its history, approvals, pins, aliases, queries, ignore patterns,
  rule scopes, group priorities, gate and media overrides, external IDs) onto the one kept,
  where both have a row that can exist once the kept series' wins, and deletes the other
  (`store.MergeSeries`; a test fails when a migration adds a series column it does not know).
  Keeping them apart dismisses the conflict for good. Detaching an ID
  (`DELETE /api/series/{id}/ids/{ns}/{id}`) removes it and records that it does not belong
  there, so the next sync gives its entry a series of its own.
- **Recognition and the library** work on series IDs and do not care where a series came
  from. Relations from a metadata provider name their target by external ID; the catalog
  turns them into series IDs (negative for entries it does not track). anime-relations is
  keyed by AniList IDs; the engine maps a series to its AniList ID and a redirect target back
  through the external IDs, and the golden corpus is run against a catalog whose series IDs
  all differ from their AniList IDs with identical results.
- **Several lists.** `listsync.Syncer` fetches every list before it writes anything (a failed
  list fails the sync, as a short list would unmonitor series), looks up the media of
  entries a list gives without it through the metadata providers by any mapped ID, and
  applies the lists in order: the first list that has a series supplies its catalog fields
  (media), and the lists' states are merged as below. **Every status is fetched**: the
  per-list `statuses` setting (`anilist.statuses`, `[[lists]] statuses`) is the set of
  *monitored* statuses, not a fetch filter. A series that no list has in one of that list's
  monitored statuses is unmonitored (a new one is added unmonitored), so a show finished or
  dropped on the list shows COMPLETED/DROPPED with the list's progress, not its last CURRENT
  state. A series on none of the lists (deleted from the list) is unmonitored and gets list
  status "" and progress 0, the state of a series that is not on the list. Monitoring stays
  user-owned otherwise: the sync never re-monitors a stored series, so an empty list answer
  while series are on a list is refused as an error (`listsync.ErrEmptyList`) and changes
  nothing (the run's sync step is degraded).
- **Several accounts.** Any number of list instances feed one catalog: `[anilist]`, then
  every `[[lists]]` table, including a second AniList account (`type = "anilist"` with a `name`
  other than `anilist`; its token and client secret are `lists.<name>.token` and
  `lists.<name>.client_secret`, so every account connects, refreshes and expires on its own, and the
  token reminder uses the earliest expiry). A series wanted by any account is one series and is
  downloaded once. `series_list_entries` keeps what each instance says about each series
  (rewritten as a whole by every sync, so an account that drops a show leaves no row), and
  `series.list_status` / `series.progress` stay the merged values the gates read, so no gate
  changed. **Merge rules** (`listsync.MergeStates`): the status is the one that wants episodes
  most (CURRENT, REPEATING, PLANNING, PAUSED, COMPLETED, DROPPED), so any account that watches or
  plans the show keeps it downloading under the list-status gate, and an account that finished
  or dropped it does not veto the others; the progress is combined over the accounts that have
  that winning status only, by `[household] progress`: `min` (default) skips an episode as
  watched only when every account that wants the show has watched it, `max` as soon as one has.
  Accounts that completed the show do not hold the progress back. Attribution is per series:
  the series detail (API `lists`, UI header) shows each account's status and progress; no
  episode is attributed to an account. Separate web users mapped to accounts (the issue's
  optional part) are not built: the web UI has a single login (§4.6).
- **Following writes the list (ADR 0005 §7).** A list adapter with the `WriteList`
  capability (`animelist.ListWriter`; AniList) can add, change and remove entries.
  `listsync.Syncer.Follow` saves the entry on the target account (`WriteTarget`: the argument,
  the stored setting `lists.follow_target`, the only writable account) and writes it straight
  into the catalog: series, IDs, that account's `series_list_entries` row, the merged state,
  `monitored = true`. It never unmonitors and starts no sync. `Unfollow` pauses, drops or removes
  the entry (the catalog keeps a paused or dropped entry with that status) and unmonitors the
  series when no account monitors it in its new status; `RecordEntry` (progress sync,
  completing) does the same, so a completed series shows COMPLETED at once. Sync, Follow
  and Unfollow are serialised.

#### 4.3.2 Titles from several metadata providers

- **`[[metadata]]` instances** are built through the metadata registry (`adapters.MetadataProviders`; `enabled = false` switches one off; none is configured by default) and become `Syncer.Metadata`. They serve two purposes: looking up the media of list entries that come without it (§4.3.1), and **title merging**: after every list sync `Syncer.MergeTitles` asks each provider for the monitored series by their external IDs in the provider's namespaces and stores the titles it knows as synonyms of the series.
- **Provenance.** `series_titles.provider` is the list or metadata instance a title came from (empty for the user's titles and folder names). `Tx.ReplaceSynonymsOf` replaces one provider's synonyms and leaves the others, so a provider that is down costs its own titles only. A synonym whose normalised form equals another title of the series (`recognition.MergeNames`) is not stored, so providers do not pile up near-duplicates. Merged titles are plain `synonym` titles for recognition (same score as AniList's synonyms); they can never replace a main or user title.
- **The `offline` adapter** (`type = "offline"`, singleton) reads [anime-offline-database](https://github.com/manami-project/anime-offline-database): titles, synonyms, type, episode count, year, status and the IDs at AniList, MyAnimeList, Kitsu and AniDB (so `Capabilities.Namespaces` has all four; no airing data, no relations, no search). The JSON Lines release (about 62 MB) is downloaded to `data_dir/offline/anime-offline-database.jsonl` when missing or older than `max_age` (default a week; a failed refresh is retried after an hour and the old file keeps serving; a truncated file or one whose header does not name the ODbL never replaces a good copy). It is never held in memory: one streaming pass builds an index (the line offset and IDs of every entry with an AniList ID, a few MB), and lookups read single lines. Memory therefore stays small on a 512 MB container; disk is the file. Entries without an AniList ID, or whose IDs two entries claim, are not served. `path = "..."` uses a file someone else maintains and never downloads.
- **Licence.** The database is ODbL 1.0 with contents under DbCL 1.0. The adapter fetches the file unchanged at run time (nothing of it is shipped with the binary except the derived ID table of §4.3.1); the attribution notice is in `docs/ADAPTERS.md` and `offline.Notice`.
- **Accuracy.** Merged synonyms can make a name ambiguous between series, so a name is only taken when no other series of the catalog has it and the provider does not offer it to another series too (`recognition.MergeCatalogNames`; merging every offline name unfiltered lowered the corpus from 97.6 % to 95.8 %). `TestCorpusWithOfflineTitles` runs the golden corpus against the catalog with the offline titles merged (`testdata/catalog/offline-subset.jsonl`, the database's entries of the fixture catalog, ODbL; `MIMAMORI_OFFLINE_DB` names the full file instead) under the same gate: ≥ 97 %, no wrong ID above the threshold. Result: 97.6 % → 98.4 %, strict 95.0 % → 96.2 %, 0 wrong IDs.

### 4.4 Configuration
Only the bootstrap keys (`data_dir`, `listen`, `auth.mode`) and the secrets come from the file
(`/etc/mimamori/config.toml`, optional) and `MIMAMORI_*` (ADR 0006 §3). Every other key of the
file is a **setting**, stored in the database by `internal/settings`: one row per key in the `settings`
table (the dotted file key, e.g. `qbittorrent.path_map`, holding its JSON value); a key without a row has
its built-in default. The keys, their types and their validation are those of `config.Config`
(`config.SettingKeys`: every leaf key that is not bootstrap or secret; a table or a list of tables is one
key), so the web forms, the `settings` command (`settings get|set <key>`) and the import share one
parser (`config.ParseSetting`) and the same checks as `config.Load` (`Config.SettingProblems`; a change is
refused only for a problem it brings in). `settings.Effective` lays the stored rows over the bootstrap
configuration; every run, scheduler tick and setup check calls it, so a change applies to the next job.
Keys read when the pipeline is built (`client`, `sources`, `lists`, `metadata`, `media_servers`, `nyaa`,
`animetosho`, `api`, `auth`, `backup`, `qbittorrent.category`, `qbittorrent.path_map`) apply after a
restart; `settings get` says so, every Settings page shows one `info` notice under its tabs while one is
pending (the changes in words, "Restart now" behind a neutral confirmation), Settings → Server keeps a
plain Restart, the dashboard lists it under "Needs you" with "Restart now", and the setup wizard's last step
offers the Restart button and restarts on "Finish setup". Rules, group priority, gates overrides and presets keep their own rows
and mask the file's `gates.*` and `preferences.*` keys (`settings get` names the mask; `settings set` refuses
such a key). A stored `client`, `sources`, `lists`, `metadata` or `media_servers` that cannot be used (unknown
type, repeated name) is left off at start with a warning (`settings.WithoutInvalid`) and reported by `doctor`;
an undecodable row is skipped (`settings.UndecodableError`) and `settings set` on it repairs it. `doctor` (also
the web one) runs on `settings.Effective`.

**Seeding (ADR 0006 §4).** The first command that opens the database (`openStore` in `cmd`, and
`doctor`) runs `settings.Import` before it reads a setting: in one transaction it stores every setting
the file or the environment sets explicitly (TOML `IsDefined`, the env keys `applyEnv` touched),
writes the marker row `config.imported` (`{at, source, sha256, keys}`; also with no keys, so it runs once
per database) and one `audit_log` entry `config.import` (actor `system`, the key names). A value that
fails validation rolls everything back and the command stops naming it. The file is never written.
Afterwards a file or env value of a setting is ignored: `serve` logs one warning naming those keys (and
which of them differ from the stored value), `doctor` and `config check` show the same as a warning,
and the dashboard shows a dismissible notice while the file still sets a seeded key.
Every key and UI setting has a tier (essential, advanced, internal; ADR 0004 §6), listed in
[`OPTIONS.md`](OPTIONS.md). Internal values are named constants in code, not options
(`internal/config/fixed.go`, `planner.Default*`, `recognition.DefaultThreshold`,
`library.DefaultMaxRemovedPercent`). A config or environment that sets an unknown key fails `config.Load`
with the unknown-key error. The block below shows every key that exists; `config.example.toml` holds
only the bootstrap keys and the secret files, and docs/OPTIONS.md lists every key with its tier.
```toml
listen = "0.0.0.0:8085"
data_dir = "/var/lib/mimamori"
library_root = "/mnt/anime"
folder_template = "{title_romaji}"   # used when creating new series folders
mode = "dry_run"                     # dry_run | approve | auto (§4.2.9); the default is the safe first start

[approval]
expire = "168h"                      # a pick waits this long for approve/reject in approve mode

[upgrades]                           # quality upgrades, see §4.2.13
enabled = false
cutoff_resolution = ""               # "" = the first preferred resolution
cutoff_group_rank = 1                # 0 = the group is not part of the cutoff
skip_watched = true

[anilist]
client_id = ""                       # for "Connect with AniList" in the web UI
token_file = "/etc/mimamori/anilist.token"
statuses = ["CURRENT", "REPEATING", "PLANNING"]   # monitored; every status is synced

[qbittorrent]
url = "http://10.0.0.50:8080"
username = "admin"
password_file = "/etc/mimamori/qbit.pass"
category = "anime"
path_map = [{ local = "/mnt/anime", remote = "/downloads/anime" }]

[nyaa]
base_url = "https://nyaa.si"
min_interval = "3s"
filter = 0                 # 0 none, 1 no remakes, 2 trusted only

[animetosho]               # fallback source, see §3
enabled = false
base_url = "https://animetosho.org"
min_interval = "5s"

[preferences]
groups = ["SubsPlease", "Erai-raws", "ASW", "Judas"]
resolution = ["1080p", "720p"]

[planner]
feed_interval = "15m"      # uploader + category feed polling
category = "1_2"

[dispatch]
stall_timeout = "6h"        # no progress this long -> remove, planner picks another release

[schedule]                  # jobs of `serve`; feeds run every planner.feed_interval
anilist_sync = "1h"
backfill = "6h"
track = "1m"

[organise]                  # optional, see §4.2.6
mode = "off"                # off | hardlink | copy | move
template = "{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}"
move_remove_torrent = false # move only: remove the torrent (keep files) instead of refusing
layout = ""                 # "" (off) | "jellyfin": new downloads into <Show> (<Year>)/Season NN, files renamed into it

[gates]                     # download gates, see §4.2.8; the UI stores overrides over this
list_status = { enabled = false, statuses = ["CURRENT", "REPEATING", "PLANNING"], planning_only_airing = true }
format = { enabled = false, specials = true, ova = true, movies = true }
list_progress = { enabled = false, offset = 0 }   # enabled = after_progress
air_date = { enabled = false, days = 14 }
look_ahead = { enabled = false, max = 3 }
run_caps = { enabled = false, per_run = 0, per_day = 0 }
```

Credentials can be set in the web UI instead (§4.5), and so can `qbittorrent.url`/`username` and
`anilist.client_id` (settings like the ones above). `qbittorrent.url`
is optional so that a fresh install can be configured entirely in the browser.

### 4.5 Secrets (`internal/secrets`)
Every credential (the qBittorrent password, the AniList token and client secret, the notification URLs
and tokens) is a **declared field** (`secrets.Field`: key, group, label, kind). The key is also the config
key and the name in the store; the group names the doctor checks behind the UI's test button. The same declarations
extend to every adapter: `secrets.FieldsFor` generates the fields of every configured
instance from `Descriptor.Credentials` (key `provider.SecretName`, group `<section>.<instance>`, kinds
`api_key` and `oauth` besides password, token and url), `secrets.Catalog` merges them with the built-in
ones, and the UI, the API and the `secrets` CLI all work on the catalog. A new adapter therefore gets its
settings form, its audit trail and its test button (`provider.Checker`) without UI code. The single-section
`qbittorrent.password` has a short name; its declaration comes from the adapter.
The plain settings an adapter declares (`Descriptor.Fields`: text, URL, folder mapping) make its
**generic form** on Settings: "Add <title>" in the Add menu and Edit, Test and Remove on the
card of each configured instance, saved through `settings.Store` and `setSecret` and checked with
`Descriptor.ParseFields`, which `add_connection` uses too. qBittorrent, the built-in client, Jellyfin,
the sources and AniList's own card keep forms of their own.
There is one download client at a time: adding a client of another type replaces it, and every path that
changes the client type (the generic form and `add_connection`, the "Switch to" form of qBittorrent and the
built-in client, wizard step 3) is refused while downloads are queued, downloading or stalled, because the
tracker lists only the configured client and a download left in the old one would vanish and be wanted
again.
Credentials of adapter instances come from the configuration only through the environment
(`MIMAMORI_SOURCES_PROWLARR_API_KEY`, or the same with `_FILE`), then the store.

**OAuth** (`internal/oauth`, shared by MyAnimeList and Kitsu): an `oauth` credential holds a token
set (JSON: access and refresh token, expiry) under its secret name. The declaration lists the flows
(`pin`, `authorization_code`, `pkce`, `password`) and the endpoints (`provider.OAuthSpec`; the client id and
secret are other credentials of the same instance). The page starts the browser flow
(`POST .../oauth/start`, state and PKCE verifier kept in memory for 10 minutes, callback
`GET /settings/oauth/callback` on `base_url`), takes a pasted code or redirect address for browsers that
cannot reach the service, a pasted token (pin) or a user name and password (exchanged once, never kept),
refreshes on demand and shows when the token expires. Adapters get a `oauth.Source` built on `Deps.Secret`
and `Deps.SetSecret`, which refreshes a minute before expiry and stores the new token set. AniList keeps its
own flows (§4.5) until its adapter switches to the helpers.

- **Precedence** per field: the configuration (an `MIMAMORI_*` variable, a `*_file`, or the value in the
  file) > the secret store > unset. `config.Load` records the origin of every secret (`Config.SecretValue`
  returns it: kind and the variable name or file path, never the value). A field the configuration sets is
  read-only in the UI and shows where it comes from.
- **At rest:** AES-256-GCM with a random 96-bit nonce per write and the field name as additional data (a
  ciphertext cannot be moved to another name). The 32-byte key is `data_dir/secret.key` (hex, mode 0600,
  created with `O_EXCL` on the first `serve`; a key file readable by group or others is refused). Each row
  stores a key id, so a lost or replaced key shows as "cannot be decrypted, set it again" instead of garbage.
  The writer connection runs with `secure_delete`, so replaced values are zeroed in the file. **Back up
  `secret.key` together with the database**; without it the stored credentials are lost (nothing else is).
- **Write-only:** the API and the pages return only `set`, the source, `updated_at`/`updated_by` and
  whether a stored value is readable. Errors never repeat a value (URLs included). Every set and clear is
  logged and written to the audit log (`audit_log`, `credential.set` / `credential.clear`, ADR 0005 §6) with who did it, never the value. Changes need the session's CSRF
  token like every other form.
- **Live reload:** nothing copies a credential at startup. The qBittorrent client is a
  `qbittorrent.Live` that asks a provider (the stored URL/user + the resolved password) and builds
  a new client, which logs in afresh, when the settings differ; the orchestrator takes **one client per run**
  (`client.Provider`), so a run in progress finishes with the client it started with and the next run uses
  the new one. The notification manager rebuilds its channels at the start of every run (`Refresh`). The
  AniList client reads the token through its `TokenFunc` on every request (its rate limiter is kept). All of
  them read the database, so a change by the CLI (`secrets set`) applies the same way. No restart.
- **Doctor** opens the store without creating a key, reports a missing key or unreadable values, and runs
  its checks with the credentials and settings the service uses. The test buttons are doctor runs restricted
  to one group (`Options.Only`: `qbittorrent`, `anilist`, `notify`; the last one sends a test notification
  and is never part of a full run).

---

## 5. Deployment
- One binary (`CGO_ENABLED=0`, linux/amd64 + arm64), with the UI embedded via `embed`.
- Debian 12 / Alpine LXC (unprivileged). The library goes in via a bind mount
  (`mp0: /tank/anime,mp=/mnt/anime`). The UID/GID mapping has to allow writes, or folder
  creation needs a shared group with qBittorrent.
- `install.sh`: creates a system user, `/etc/mimamori`, `/var/lib/mimamori`,
  and a systemd unit (hardened: `ProtectSystem=strict`, `ReadWritePaths=`).
- Optional Dockerfile for people who prefer containers.
- Health endpoint `/healthz` (503 while the scheduler is stuck, §4.2.5) and structured logs (slog
  JSON) to journald. The health check of `deploy/compose.yaml` (and of
  the Dockerfile) runs `mimamori healthcheck`, which asks the local
  `/healthz` at the configured `listen` address; distroless has no shell or HTTP client. Docker does
  not restart an unhealthy container, so the watchdog's exit is what restarts it.
- Credentials are set in the web UI after the first login (§4.5); `*_file` keeps working and wins.
  `data_dir` holds `secret.key`, which a backup must include.

---

## 6. Testing strategy
- **Golden corpus**: 501 real nyaa titles (episodes, batches, v2, multi-season,
  absolute numbering, specials, odd groups), each with its expected parse and AniList ID
  (`testdata/releases`). This is the main quality gate for `release` + `recognition`.
  Identification runs against a fixed 1,000-entry AniList snapshot (`testdata/catalog`), once
  with the full catalog (≥ 97 % correct, zero wrong IDs above the threshold) and once with each
  franchise held out (zero wrong IDs: a show the user does not track must stay unidentified).
- Fake servers (`httptest`) for AniList, nyaa and qBittorrent, recorded from real responses.
- End-to-end harness (`internal/e2e`): YAML scenarios in `internal/e2e/testdata/scenarios`
  (AniList list from the fixture catalog, library tree, nyaa feeds, qBittorrent torrents, then
  one or more pipeline runs with the expected picks, dispatch, tracking and inventory). The real
  clients and the orchestrator run against loopback fakes, with no network. A scenario that
  exposes a bug carries a `skip:` reason until the bug is fixed.
- **Functional smoke suite of a deployment** (`internal/smoke`, `mimamori smoke`): runs from
  the deploy runner against the instance's API with an API token and judges pass/warn/fail per check, as a
  table and a JSON artifact. *Connections*: the doctor. *List*: AniList's own list for `anilist.statuses`
  (fetched with a token of the runner) against the app's series; a series of the baseline that is gone
  fails. *Library*: after the plan's incremental scan, the identified ratio against the baseline minus a
  tolerance, the episodes on disk (a drop of more than 10 % fails), and the growth of series needing
  attention and of unmapped folders (named in the diff). *Plan*: a dry plan preview (`POST /api/debug/plan?sync=true`) finishes within a budget and scanned; no pick covers an episode the grid shows present, in flight,
  removed, skipped or blocked, or one the gates held; the wanted total stays under a cap; the gates the API
  shows (list status, format, list progress, look-ahead, run caps) and the group priority hold (a skipped
  release of the same episodes from a better group fails, unless prefer rules or criteria the decisions do
  not show rank first); queries stay within the budget. *Canary*: §4.2.12 with the test torrent (real picks
  are disabled). *Idempotency*: a second canary, and downloads, approvals, library counts and the mode must
  be unchanged (a change while a scheduled run happened only warns). The baseline (series, library counts,
  attention, episodes on disk, wanted total) is a file on the runner, written only by a run without
  failures (`--update-baseline`); the report names the baseline it compared with (version, time). The
  deploy measures the running version right before an upgrade and compares with that, falling back to the
  baseline stored on the host. Unit tests cover every verdict; `cmd/mimamori/smoke_test.go`
  runs it against a real `serve` with fakes, and with an injected regression (plan previews that do not
  scan) that fails the plan check.

---

## 7. Risks
- **Recognition accuracy** is the core risk. Mitigations: golden corpus, confidence
  thresholds (low confidence = never auto-download, show it in the UI), user aliases and
  manual folder mapping.
- **nyaa availability / rate limits / DDoS pages**: caching, a backoff and a source interface
  so AnimeTosho can be added as a fallback.
- **Path/permission mismatches** between the LXC, qBittorrent and the NAS: path mapping plus a
  "check setup" command that writes a test file and checks that qBit can see the path.
- **AniList rate limit drops** (30/min): one collection query per sync, cache media.

---

## 8. Decisions

Design decisions are recorded one per file in [decisions/](decisions/), named
`YYYY-MM-DD-<issue>-<slug>.md`. A PR that changes a decision adds a new file (or, for a correction of
the same decision, edits the file it corrects) instead of appending to a shared table, so parallel PRs do
not conflict here. See [decisions/README.md](decisions/README.md). Larger, cross-cutting decisions
get an ADR in [adr/](adr/).
