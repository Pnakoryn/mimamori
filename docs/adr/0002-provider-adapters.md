# ADR 0002: Provider adapters

- **Status:** accepted

## Context

mimamori talks to five kinds of outside service: the list the user keeps (AniList), the
lookup library for titles and airing data (AniList again), release sources (nyaa.si, AnimeTosho),
the download client (qBittorrent) and media servers (Jellyfin). Wiring each service by hand, with
its own package and no shared interface, does not scale past one implementation per kind.

The project is pluggable: MyAnimeList and Kitsu lists, a Torznab source for anything
Prowlarr or Jackett can reach, SubsPlease, an offline metadata database, Transmission and Deluge,
an embedded engine and Jellyfin. People should be able to
add the site they use without touching the core, and prove their adapter works without the
maintainer's accounts. This ADR fixes how.

## Decisions

### 1. Compile-time adapters, an explicit registry, no runtime plugins

Adapters are Go packages compiled into the single binary. Each kind has a registry
(`provider.Registry[T]`, a generic map from `type` to a factory); `internal/adapters.Builtin()`
fills them with one `MustRegister` line per adapter. There is no `init()` self-registration: the
list is in one place, tests build registries with exactly the adapters they need, and nothing is
registered by a blank import nobody remembers.

Rejected:

- **Go's `plugin` package.** Linux and macOS only, needs CGO (the binary is CGO-free and static),
  and a plugin must be built with the exact toolchain and dependency versions of the host, so a
  third-party `.so` breaks on every release.
- **Out-of-process plugins** (hashicorp/go-plugin over gRPC, or exec'd helpers). A process
  manager, an IPC protocol to version, a larger attack surface and more moving parts in a 512 MB
  LXC, all for adapters that are a few hundred lines of HTTP client. The cost is that a new adapter
  needs a rebuild; for a GPL project that wants adapters upstreamed that is acceptable.
- **Generic "scriptable" adapters** (a DSL or Lua). Every service here has its own auth, paging
  and quirks; a DSL would end up a worse Go.

Two out-of-process escape hatches exist anyway and cover most "my site is not supported" cases
without code: **Torznab** reaches every indexer Prowlarr or Jackett support, private
trackers included, and the generic **webhook** notifier reaches anything that takes JSON.

### 2. One interface per kind, defined by its consumer

| Kind | Package | Interface | Contract suite | Adapters |
|---|---|---|---|---|
| list | `internal/animelist` | `animelist.Provider` (+ `ProgressWriter`) | `animelisttest` | AniList, MyAnimeList, Kitsu |
| metadata | `internal/metadata` | `metadata.Provider` (+ `Searcher`) | `metadatatest` | AniList, offline database |
| source | `internal/source` | `source.Source` (+ `Capable`) | `sourcetest` | nyaa, SubsPlease, Torznab, AnimeTosho |
| client | `internal/client` | `client.DownloadClient` (+ `Capable`, `IncompleteDirClient`, `Provider`) | `clienttest` | qBittorrent, built-in, Transmission, Deluge |
| media server | `internal/mediaserver` | `mediaserver.Server` | `mediaservertest` | Jellyfin |

`internal/provider` holds what they share: `Kind`, `Instance`, `Descriptor`, `Credential`,
`Deps`, `Registry`, the ID model, `ErrUnauthorized` and `Checker`. It depends on nothing but
the store type, so every interface package can import it.

List and metadata providers are separate interfaces although AniList is both: a household may
keep its lists on MyAnimeList and Kitsu while titles come from AniList or an offline database, and the recognition engine must not care which list a series came from. A list adapter
that gets the media with the list anyway (AniList's `MediaListCollection`) hands it out in
`Entry.Media` (capability `Media`) so the sync needs no second round of lookups.

Each interface's doc comment states its contract in bullet points; the contract suite checks
exactly those bullets. The common ones, for every kind:

- `Name()` is the instance name (below), stable, and what the core stores.
- A failure of the service is an error, never a shorter or partial answer presented as
  complete (a short list would unmonitor series; a short torrent list would re-add downloads).
- Rejected or missing credentials give an error matching `provider.ErrUnauthorized`
  (`provider.Unauthorized(msg)` keeps an adapter's own wording and sentinel, as
  `qbittorrent.ErrLogin` does), so the core and the UI can say "fix the credentials" for every
  adapter alike.
- A cancelled context ends a call with an error wrapping `ctx.Err()`.
- Adapters keep their service's rate limits themselves and are safe for concurrent use.
- No error, log line or formatted value (`%v`, `%+v`, `%#v`) contains a credential.

### 3. Configuration: `type = "..."` per instance

Each kind has a configuration section. Lists, metadata providers, sources and media servers can
have several instances, so they are arrays of tables; there is one download client.

```toml
[[lists]]
type = "anilist"             # name defaults to the type
token_file = "/etc/mimamori/anilist.token"
statuses = ["CURRENT", "REPEATING", "PLANNING"]

[[lists]]
name = "partner"             # a second account
type = "mal"

[[metadata]]
type = "anilist"

[[sources]]
type = "nyaa"
min_interval = "3s"

[[sources]]
name = "prowlarr"
type = "torznab"
url = "http://prowlarr.lan:9696/1/api"
api_key_file = "/etc/mimamori/prowlarr.key"
role = "fallback"

[client]
type = "qbittorrent"
url = "http://10.0.0.50:8080"
username = "admin"
path_map = [{ local = "/mnt/anime", remote = "/downloads/anime" }]

[[media_servers]]
name = "jellyfin"
type = "jellyfin"
url = "http://jellyfin.lan:8096"
api_key_file = "/etc/mimamori/jellyfin.key"
```

- **`name`** (default: the type) identifies the instance: it is what the core stores
  (`releases.source` for a source), the prefix of its secrets and what logs and the UI show. It
  matches `^[a-z][a-z0-9_]{0,31}$`, is unique per kind and must stay stable once data refers to
  it. **`type`** selects the adapter.
- **Reserved keys** are read by the core and never reach the adapter: `name`, `type`,
  `enabled` (default true) and, per kind, the core's own (sources: `role`, `primary` by default
  or `fallback`, the planner's existing roles; order in the file is priority, so a hash two
  sources list keeps the earlier source's row, as nyaa wins over AnimeTosho).
- **The rest belongs to the adapter.** Its factory decodes it with `Instance.Decode`, which
  refuses unknown keys (a typo must not silently fall back to a default) and skips the declared
  credential keys and their `_file` variants, which the core resolves.
- **Singleton adapters** allow one instance, named after the type. nyaa and AnimeTosho are
  singletons: their politeness limits are per site, and two instances would double the rate.
- **The single-section (default) form.** `[anilist]`, `[nyaa]`, `[animetosho]` and `[qbittorrent]`
  are read as the instances `anilist`, `nyaa`, `animetosho` (when `enabled`) and `qbittorrent`
  when the instance sections are absent, so the common setup needs no `[[lists]]`, `[[sources]]` or
  `[client]` table. Setting both forms for one kind is a configuration error. Their secrets have
  short names (`qbittorrent.password`, `anilist.token`, see below).
- **Environment:** an instance's credential can be set as `MIMAMORI_<SECTION>_<NAME>_<KEY>`
  (`MIMAMORI_SOURCES_PROWLARR_API_KEY`, or `..._FILE`). Other instance settings come from the
  file or the UI only: arrays of tables do not map onto flat variables.
- **Validation** happens before anything runs: `Registry.Validate` checks types, names and
  singletons, and `Build` decodes the settings. Factories are offline and cheap, so
  `config check` can build every instance without contacting a service.

### 4. ID model

Every external ID is a `provider.ExternalID{Namespace, ID}` (string form `anilist:154587`), with
namespaces `anilist`, `mal`, `kitsu`, `anidb` (per season/cour, like the list sites) and `tvdb`,
`tmdb`, `imdb` (per show, what media servers know). IDs are strings because not all are numbers.

- Adapters speak external IDs only. `Entry.ID`/`Media.ID` is the entry's ID in the adapter's own
  namespace (`Namespace()`), and `IDs` carries every ID the adapter knows for it (AniList's
  `idMal`, an offline database's cross references, Kitsu's mappings). The core never hands its
  own series ID to an adapter.
- The core maps external IDs onto its own series ID (DESIGN §4.3.1): `series.id` is an
  internal ID (the AniList ID where that number is free), and
  `external_ids` maps these `IDs`, anime-relations' columns and an offline mapping database
  onto it, with provenance. The same show from two providers is one series; mappings that
  disagree are reported as conflicts for the user to merge, keep apart or detach, never
  resolved silently.
- The vocabulary is AniList's, because that is what the catalog stores: list statuses
  (`CURRENT`, `PLANNING`, ...), formats (`TV`, `OVA`, ...), airing statuses and relation types.
  Adapters of other services map onto it (MAL `on_hold` is `PAUSED`, a rewatch `REPEATING`).
- Episode numbers are the entry's own, per season or cour, as on every list site. Media servers
  are the exception: they number by TVDB season or absolutely, so `mediaserver.Server` reports
  play state **per file path**, and the library scan, which knows the series and episode of
  every file, does the join. No second numbering mapping.

### 5. Capabilities

Every adapter instance reports a capabilities struct of booleans (JSON-tagged for the API and
UI): `source.Capabilities` (text search, latest feed, uploader, category, filter, info hash,
seeders, trusted flags), `client.Capabilities` (magnet, torrent URL, torrent file, tags,
category, verified stopped adds, incomplete dir, speed limits), `animelist.Capabilities`
(media, progress write-back), `metadata.Capabilities` (search, relations, airing, synonyms,
namespaces resolved), `mediaserver.Capabilities` (refresh, partial refresh, watched).

- They are a **method of the instance**, not part of the descriptor, because some are only known
  at runtime (a Torznab indexer's `t=caps`). `Capabilities()` must still be cheap and offline: an
  adapter that discovers them returns the configured or conservative set until a `Check` or its
  first request has discovered more.
- Consumers check a capability before relying on it (the planner sends uploader feeds only to a
  source with `Uploader`). A source ignores query fields it has no capability for; a query it
  cannot answer at all (an empty query without `LatestFeed`) is an error.
- A capability with a method behind it must agree with the method: `Search` with
  `metadata.Searcher`, `WriteProgress` with `animelist.ProgressWriter`, `IncompleteDir` with
  `client.IncompleteDirClient`. The suites check it.
- For sources and clients `Capabilities()` lives in an optional interface (`source.Capable`,
  `client.Capable`) so that the many small test fakes in the core need not declare any; the
  contract suite requires it of every registered adapter. The newer interfaces have it as a
  method.

### 6. Credentials are declared

`provider.Descriptor.Credentials` lists an adapter's secrets: key (`password`, `api_key`,
`token`), label, kind (`password`, `token`, `api_key`, `url`, or `oauth` with the flows that can
obtain it: `pin`, `authorization_code`, `pkce`, `password`), whether it is required, and help.

- The full name is `<section>.<instance>.<key>` (`sources.prowlarr.api_key`), except for the
  single-section instances, which use `qbittorrent.password`, `anilist.token` and
  `anilist.client_secret`.
- Resolution: configuration (`MIMAMORI_*`, `*_file`, the value in the
  file) wins over the secret store. The core provides one resolver by full name
  (`Deps.Secrets`, i.e. `secrets.Value`); `Registry.Build` scopes it to the instance as
  `Deps.Secret(ctx, key)`, which refuses keys the adapter did not declare. So every secret an
  adapter uses shows up in its declaration, and the settings UI can render the form from it.
- Adapters read credentials **when they connect**, never once at construction, and keep them only
  as long as the connection (qBittorrent's `Live` keys its client on them). A credential held in
  a struct is a `config.Secret`, and an adapter type that holds one implements `String` and
  `GoString`: fmt does not call `String` on unexported fields, and the contract suite caught
  exactly that in `qbittorrent.Client`, whose `%+v` printed the password.
- The test button is `provider.Checker` (`Check(ctx)`: a login, a version call, `Viewer`), which
  must not change anything at the service.

### 7. Live reload

The rule for credentials becomes the rule for every adapter: nothing copies a credential or a
connection setting at startup. Two mechanisms, both already in use:

- **Credentials** go through `Deps.Secret` on every connection (or every request, as AniList's
  `TokenFunc` does).
- **Settings changed in the UI** (a URL, a user name): the core keeps the instance's effective
  settings, and when they differ at the start of a run it rebuilds the instance through the
  registry and swaps it in. Callers take one instance per run (`client.Provider`), so a run never
  switches halfway. `qbittorrent.Live` is this pattern for one adapter; the credentials work generalises it
  (`provider.Live[T]`) for all of them.

Factories being cheap and offline is what makes rebuilding safe.

### 8. Versioning

Each interface package has an `APIVersion` constant (all 1 now), and every descriptor states the
version it was written against; the registry refuses a mismatch. Because adapters are compiled
in, the compiler already catches a changed method signature; the version catches what it cannot:
a changed *meaning* (a field that becomes required, a vocabulary change, a new rule in the
contract) for adapters maintained in a fork or a pending pull request.

- **No bump** for additions an adapter may ignore: a new optional interface, a new capability
  (false by default), a new field that may stay zero, a new `Deps` field.
- **Bump** when a method changes, a field's meaning changes, or the contract suite starts
  demanding something existing adapters may not do. The bump updates every in-tree adapter in
  the same pull request and says in the PR what changed.
- The contract suites live next to the interface and are versioned with it.

### 9. Contract tests

Every kind has a suite (`sourcetest.Run`, `clienttest.Run`, `animelisttest.Run`,
`metadatatest.Run`, `mediaservertest.Run`) that an adapter calls from its own test with a
`Harness`. The harness builds the adapter **for a scenario** (`Results`, `Empty`, `Blocked`,
`Unavailable` for sources; `Normal`, `BadCredentials`/`Unauthorized` for the others) against a
fake of the service: an `httptest` server that serves recorded fixtures or, for clients, keeps
the torrents it is given. No network, no accounts, so anyone can run them and CI does.

- The suites check the bullet points of the interface's contract, the capability/method
  agreement, concurrency (run under `-race` in CI), cancellation, and that secrets leak into
  neither errors nor the formatted adapter (`providertest.NoSecrets`).
- `providertest.CheckAdapter` checks the declaration and the factory: it registers the adapter
  in a fresh registry, builds an instance from settings, and checks that an unknown setting and
  (for singletons) a second instance are refused.
- Each new interface comes with an in-memory reference implementation that passes its suite
  (`animelisttest.Fake`, `metadatatest.Fake`, `mediaservertest.Fake`). It keeps the suite honest
  and is the fake the core's own tests use.
- The suites export their per-item checks (`sourcetest.CheckReleases`, `clienttest.CheckTorrents`,
  `animelisttest.CheckEntries`, `metadatatest.CheckMedia`, `mediaservertest.CheckItems`) so that
  the live tests (`internal/live`) can apply them to real answers.
- Fixtures are recorded politely: one request through the adapter's own rate limiter, trimmed to
  a handful of items, stored in the adapter's `testdata` with a README naming the date and the
  query, and stripped of anything personal (account names, tokens, private tracker passkeys).

Every adapter passes its suite offline: sources with recorded feeds, qBittorrent against a
stateful fake WebUI, both as the plain client and as the `Live` client the registry builds.

## Consequences

- New adapters have one shape: a package with a `Descriptor`, a factory, a `Capabilities` method
  and a contract test, plus one line in `internal/adapters`. The settings form, secret handling,
  live reload and the test button follow from the declaration.
- Contributors can test an adapter completely offline. Live checks against real services remain
  opt-in (`internal/live`).

