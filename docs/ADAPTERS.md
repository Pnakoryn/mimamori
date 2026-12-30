# Writing an adapter

An adapter is the code that talks to one outside service: a list the user keeps, a metadata
lookup, a torrent site, a download client or a media server. This guide is for someone who
wants to add one. The decisions behind the structure are in
[ADR 0002](adr/0002-provider-adapters.md); read its sections 2 to 9 if you want the reasoning.
The reference adapter is AniList ([internal/anilist](../internal/anilist)), and the smallest
complete example is [internal/source/example](../internal/source/example), which compiles and
runs in CI.

Adapters are Go packages compiled into the binary. There are no runtime plugins. You need a
rebuild to get a new adapter, and that is the trade-off ADR 0002 accepts.

## The five kinds

Each kind has an interface, defined in the package that consumes it, and a contract suite in
a `...test` subpackage. Your adapter's test calls the suite with a harness that builds your
adapter against a fake of the service.

| Kind | Interface (package) | Required methods | Contract suite | Adapters |
|---|---|---|---|---|
| list (`lists`) | `animelist.Provider` ([internal/animelist](../internal/animelist/animelist.go)) | `Name`, `Namespace`, `Capabilities`, `Viewer`, `List` | `animelisttest.Run` | AniList, Kitsu, MyAnimeList |
| list (`lists`) | `animelist.Provider` ([internal/animelist](../internal/animelist/animelist.go)) | `Name`, `Namespace`, `Capabilities`, `Viewer`, `List` | metadata (`metadata`) | `metadata.Provider` ([internal/metadata](../internal/metadata/metadata.go)) | `Name`, `Namespace`, `Capabilities`, `Lookup` | `metadatatest.Run` | AniList, offline database |
| source (`sources`) | `source.Source` ([internal/source](../internal/source/source.go)) | `Name`, `Search` | `sourcetest.Run` | nyaa, AnimeTosho, SubsPlease, Torznab |
| client (`client`) | `client.DownloadClient` ([internal/client](../internal/client/client.go)) | `Add`, `List`, `Remove`, and the rest of the interface | `clienttest.Run` | qBittorrent, Deluge, Transmission, built-in (`embedded`) |
| media server (`media_servers`) | `mediaserver.Server` ([internal/mediaserver](../internal/mediaserver/mediaserver.go)) | `Name`, `Refresh` | `mediaservertest.Run` | Jellyfin |

The interface doc comment of each kind is the contract. Its bullet points are what the
suite checks, so read them before you write code. The common rules, which every kind shares:

- `Name()` is the instance name: stable, and what the core stores.
- A failure of the service is an error. Never return a shorter or partial answer as if it were
  complete. A short list unmonitors series, and a short torrent list re-adds downloads.
- Rejected or missing credentials return an error that matches `provider.ErrUnauthorized`.
  Use `provider.Unauthorized(msg)` to keep your own wording, as `qbittorrent.ErrLogin` does.
- A cancelled context ends the call with an error that wraps `ctx.Err()`.
- Keep the service's rate limits yourself, and be safe for concurrent use.
- No error, log line or formatted value (`%v`, `%+v`, `%#v`) contains a credential.

### Capabilities and optional interfaces

Capabilities are a method of the instance, not part of the descriptor, because some are only
known at runtime (a Torznab indexer reports its own). `Capabilities()` must be cheap and
offline: return the configured or conservative set, and add to it once a request has
discovered more.

- `source.Capable`, `client.Capable`: the optional interface that holds `Capabilities()` for
  sources and clients. The contract suite requires it of every registered adapter. The
  newer kinds have the method in the main interface.
- `animelist.ProgressWriter` (capability `WriteProgress`), `animelist.ListWriter` (capability
  `WriteList`, which needs `ProgressWriter` too; ADR 0005 §7.1), `metadata.Searcher` (capability
  `Search`), `client.IncompleteDirClient` (`SupportsIncompleteDir`), `client.FileSelector` (capability
  `FileSelection`): implement them only with
  the matching capability, and the suite checks the two agree.
- `provider.Checker` (`Check(ctx) error`): the connection test behind the UI's test button and
  `doctor`. It logs in, asks for a version or a viewer, and changes nothing at the service.
- Consumers check a capability before they rely on it. A source ignores query fields it has no
  capability for. A query it cannot answer at all (an empty query without `LatestFeed`) is an
  error.

### IDs (list and metadata adapters)

Adapters speak external IDs only: `provider.ExternalID{Namespace, ID}` (`mal:52991`), with the
namespaces in `provider.NS*`. The core has its own series IDs and never hands one to an
adapter; it maps external IDs onto them itself ([DESIGN §4.3.1](DESIGN.md)).

- `Entry.ID` / `Media.ID` is the entry's ID in your `Namespace()`.
- `Entry.IDs` / `Media.IDs` hold every ID you know for the entry, that one included, at most one
  per namespace: AniList's `idMal`, Kitsu's `mappings`. They are how the same show on two lists
  becomes one series, so give all the service tells you. Do not look IDs up elsewhere: the
  core adds anime-relations' and an offline database's cross references by itself.
- Relations (`Media.Relations`) name their target in any namespace you know it by.
- A list without the `Media` capability is fine: the sync looks media up through the metadata
  providers by the entry's IDs.
- Never invent an ID or put a guess in `IDs`. An ID your entry gives that belongs to another
  series is reported to the user as a conflict, and can put both series on hold.

## Registry and configuration

### Descriptor and factory

Every adapter declares itself with a `provider.Descriptor` and a factory. The descriptor is
data, and the factory builds an instance without contacting anything.

```go
provider.Descriptor{
	Kind:        provider.KindSource, // list, metadata, source, client or mediaserver
	Type:        "examplesite",       // the value of `type = "..."`
	DisplayName: "Example Site",      // how the UI names it
	APIVersion:  source.APIVersion,   // the interface version you were written against
	Singleton:   true,                // one instance, named after the type
	Credentials: nil,                 // see "Credentials and OAuth" below
	Fields: []provider.Field{         // the settings the owner sets: the generic form
		{Key: "url", Label: "Address", Kind: provider.FieldURL, Required: true,
			Help: "For example http://10.0.0.5:8080"},
	},
}
```

- `Fields` declares the plain settings the owner sets. Settings builds the integration's form from
  them ("Add <title>", and Edit on its card), and the agent tool `add_connection` takes the same
  keys; both parse them with `Descriptor.ParseFields`. A field is `provider.FieldText` (any text),
  `provider.FieldURL` (http or https with a host and no user name or password) or
  `provider.FieldPathMap` (rows of absolute local and remote paths, `[{"local", "remote"}]`).
  Each key must be a key your settings struct decodes (`TestDeclaredFieldsAreSettings` builds them);
  it may not be `name`, `type` or a credential key. Leave out test hooks such as an endpoint a test
  points elsewhere: the owner never sets them.

- `Type` must match `^[a-z][a-z0-9_]{0,31}$`.
- `APIVersion` is the version of the kind's interface (`source.APIVersion`, and so on). The
  registry refuses a mismatch.
- `Singleton` means the adapter allows one instance. Use it for public sites whose politeness
  limits are per process: nyaa and AnimeTosho are singletons, because two instances would
  double the request rate.

The factory has the shape `func(inst provider.Instance, deps provider.Deps) (T, error)`. It
decodes its settings and validates them, but it does not connect. `config check` and startup
must not fail because a service is down.

```go
New: func(inst provider.Instance, d provider.Deps) (source.Source, error) {
	var s settings
	if err := inst.Decode(&s); err != nil {
		return nil, err
	}
	return New(Options{BaseURL: s.BaseURL, MinInterval: interval, HTTP: d.HTTP})
},
```

`Instance.Decode` refuses unknown keys, so a typo (`min_intervall`) is an error and not a silent
default. It also skips the declared credential keys and their `_file` variants, which the core
resolves. Factories fall back to defaults for zero `Deps` (an HTTP client, a discarding logger),
so tests can pass `provider.Deps{}`.

### Registering

An adapter reaches the binary through one line in [internal/adapters/adapters.go](../internal/adapters/adapters.go),
in `Builtin()`:

```go
r.Sources.MustRegister(nyaa.Adapter())
```

There is no `init()` self-registration. The list is in one place, and tests build registries
with exactly the adapters they need. `Registry.Validate` checks a kind's instances without
building them: known types, valid and unique names, and singletons named after their type.

### Configuration sections

Each kind has its own section. Lists, metadata providers, sources and media servers can have
several instances, so they are arrays of tables. There is one download client.

```toml
[[sources]]
type = "examplesite"          # name defaults to the type
min_interval = "3s"           # the adapter's own setting

[client]
type = "qbittorrent"
url = "http://10.0.0.50:8080"
```

- `name` (default: the type) identifies the instance. It is what the core stores (the
  `source` of a release), the prefix of its secret names and what logs and the UI show.
  Choose it once and keep it.
- `type` selects the adapter.
- `enabled` (default true) and, for sources, `role` are read by the core and never reach the
  adapter. Everything else belongs to the adapter.
- Order in the file is priority for sources. When two sources list the same info hash, the
  earlier one keeps its row.

**How the sections are built.** `[client]`, `[[lists]]`, `[[sources]]`, `[[metadata]]` and
`[[media_servers]]` are parsed in `internal/adapters` (`adapters.ParseClient` and its siblings), and the
pipeline, the settings UI, the `lists` command, `doctor` and the E2E harness build every adapter through the
registries. The planner takes `[[sources]]` instances as airing sources (a latest feed with info hashes,
such as SubsPlease) or indexers (text search, such as Torznab) by their capabilities;
`mediaserver.Refresh` joins the media servers to the pipeline. A new kind of adapter adds its parsing and
registry wiring in its own step, which does not change behaviour on its own.

The single-section (default) form: `[anilist]`, `[nyaa]`, `[animetosho]` and `[qbittorrent]` are read
as the instances of the same names ([internal/adapters/adapters.go](../internal/adapters/adapters.go)),
so the common setup needs no instance tables. Setting both forms for one kind is an error. Their
secrets have short names (`qbittorrent.password`, `anilist.token`).

Instance credentials can also come from the environment: `MIMAMORI_<SECTION>_<NAME>_<KEY>`, or
the `_FILE` variant. Other settings come from the file or the web UI only.

### Media servers

`[[media_servers]]` instances (Jellyfin) have one job.
After a run's tracking step saw downloads complete, `mediaserver.Refresh` asks every server to
rescan; a failing server is logged and does not fail the run. The adapter applies its own path
mapping, as the download client does. There is no watched-state API (the `media_server` gate was
removed, ADR 0006 §8).

To write one: implement `mediaserver.Server`, declare the credential in the descriptor, pass
`mediaservertest.Run` against an `httptest` server that answers like the real one, add it to
`adapters.Builtin`. Wrap `provider.ErrUnauthorized` for rejected keys.

```toml
[[media_servers]]
type = "jellyfin"
url = "http://10.0.0.60:8096"
path_map = [{ local = "/mnt/anime", remote = "/media/anime" }]
```

### Metadata providers

`[[metadata]]` instances look up entries a list gives without media and contribute titles:
after every sync each provider's titles for the tracked series are stored as synonyms with the
provider's name as provenance (`series_titles.provider`), and recognition reads them like any
other synonym. Nothing is configured by default.

```toml
[[metadata]]
type = "offline"        # anime-offline-database; a singleton, named "offline"
# max_age = "168h"      # fetch the file again when it is older (at least 1h)
# url = "..."           # another release location
# path = "/srv/aod.jsonl"  # a file kept up to date by someone else; never downloaded

[[metadata]]
type = "anilist"        # AniList's API as a metadata provider
# enabled = false
```

The `offline` adapter keeps `anime-offline-database.jsonl` (about 62 MB) in
`<data_dir>/offline/`, indexes it in one pass and reads single lines, so it stays small in
memory. It serves entries that have an AniList ID, under their AniList ID, and resolves AniList,
MyAnimeList, Kitsu and AniDB IDs.

**Attribution (ODbL 1.0).** Contains information from anime-offline-database by manami-project
(<https://github.com/manami-project/anime-offline-database>), made available under the Open
Database License v1.0 (<https://opendatacommons.org/licenses/odbl/1-0/>); its contents under
the Database Contents License v1.0. The file is used unchanged; the CI fixture and the
embedded ID table are derived databases and carry the same licence.

## Credentials and OAuth

### Declaring a credential

A secret an adapter needs is declared in `Descriptor.Credentials`. The core then resolves it
(configuration, `*_file`, environment, then the secret store), and the settings UI draws its
form from the declaration. A new adapter gets its credentials page without any UI code.

```go
Credentials: []provider.Credential{
	{Key: "api_key", Label: "API key", Kind: provider.CredentialAPIKey, Required: true,
		Help: "Create one under Account, API keys."},
},
```

Kinds: `password`, `token` (pasted by the user), `api_key`, `url` (a URL that holds a secret)
and `oauth` (obtained through a flow, never typed in). The full secret name is
`<section>.<instance>.<key>`, for example `sources.prowlarr.api_key`. `Registry.Build` scopes
the resolver to the instance, so `deps.Secret(ctx, "api_key")` refuses any key the adapter did
not declare.

Read credentials **when you connect**, never once in the constructor. The AniList adapter
reads its token on every request through `tokenFrom(deps)` ([internal/anilist/adapter.go](../internal/anilist/adapter.go)),
so a token saved in the web UI applies without a restart. qBittorrent's `Live` client is the
same idea for a connection: it keys its client on the credentials and rebuilds when they change.

Keep a credential in a struct as a `config.Secret`, and give the adapter type `String()` and
`GoString()` methods that mask it. `fmt` does not call `String` on unexported fields, so
without `GoString`, `%+v` prints the value. The contract suite caught exactly that in the
qBittorrent client, and the suite will catch it in yours too.

### OAuth

An `oauth` credential names the flows that can obtain it:

| Flow | What the user does | Needs |
|---|---|---|
| `pin` | Pastes a token the service displays | nothing else |
| `authorization_code` | Authorizes in the browser, the service redirects back here | client ID and secret, `OAuthSpec` |
| `pkce` | As above, protected by a code verifier | client ID, `OAuthSpec` (`PKCEPlain` for MyAnimeList) |
| `password` | Name and password are exchanged for a token once | the service's token endpoint |

```go
{Key: "token", Label: "Access token", Kind: provider.CredentialOAuth, Required: true,
	OAuth: []string{"pin", "authorization_code"},
	OAuthSpec: &provider.OAuthSpec{
		AuthURL:         "https://example.com/oauth/authorize",
		TokenURL:        "https://example.com/oauth/token",
		ClientIDKey:     "client_id",     // another declared credential of this instance
		ClientSecretKey: "client_secret",
	}},
```

`provider.Descriptor.Check` validates the flows and the endpoints, so an incomplete
declaration fails the registry test instead of the first login. The helpers live in
[internal/oauth](../internal/oauth):

- `oauth.Client` builds the authorization URL, exchanges a code, refreshes and does the
  password grant. `PKCEPlain` and `BasicAuth` cover the services that differ.
- `oauth.Flows` remembers started browser flows by their `state` parameter, in memory, for
  ten minutes.
- `oauth.Source` hands out a valid access token. It refreshes shortly before expiry and
  stores the new set through `deps.SetSecret`. Its `Client` callback runs on every refresh, so
  a changed client ID or secret applies at once.
- `oauth.Token` redacts itself in `String`, `GoString` and `LogValue`.

The MyAnimeList adapter ([internal/mal](../internal/mal)) is the example of a list over the
browser `pkce` flow: it declares `client_id`, `client_secret` and `token` with the endpoints, and
builds an `oauth.Source` in its factory (`tokenSource` in [adapter.go](../internal/mal/adapter.go)) so
each request gets a valid token. The Settings page does the rest.

The AniList adapter uses the pin and authorization-code flows ([internal/anilist/oauth.go](../internal/anilist/oauth.go),
[internal/anilist/flow.go](../internal/anilist/flow.go)), started by "Connect with AniList" on
Settings, Lists.

### Registering an OAuth client at the service

The redirect URL you register is `<base_url>/settings/oauth/callback` (the one callback of every
adapter; the `state` parameter tells the flows apart), so set `base_url` first. Per service:

| Service | Where | App type | Notes |
|---|---|---|---|
| MyAnimeList (`myanimelist`) | <https://myanimelist.net/apiconfig> | `web` (client secret) or `other` (none) | `pkce` flow with `PKCEPlain`: MyAnimeList refuses S256. Client ID and secret are credentials of the instance; the client authenticates in the form body (the default of `oauth.Client`). Access tokens last a month and come with a refresh token. |
| AniList | <https://anilist.co/settings/developer> | | pin or authorization-code flow ([internal/anilist/oauth.go](../internal/anilist/oauth.go)) |

### Live reload

Nothing copies a credential or a connection setting at startup:

- Credentials go through `deps.Secret` (or `deps.SecretValue`) on every connection or request.
- Settings changed in the UI (a URL, a user name) take effect when the core rebuilds the
  instance through the registry at the start of the next run. Factories being cheap and
  offline is what makes that safe.

### Keeping secrets out of output

Two helpers in [internal/provider/providertest](../internal/provider/providertest/providertest.go):

- `providertest.NoSecrets(t, secrets, what, values...)` fails when a value, formatted with
  `%v`, `%+v` or `%#v`, contains one of the secrets. Call it on the adapter, on every error,
  and on the account it returns.
- `providertest.Log` captures what the adapter logs. Pass `log.Logger()` as `Deps.Log`, and
  the suite checks the captured output for the secrets through the harness's `Log` field. The
  logger records at debug level, so verbose output is checked too.

Set the harness's `Secrets` field to the values the adapter was built with. The suite then
checks the whole adapter, its errors and its logs.

## Errors

| Situation | Return |
|---|---|
| Credentials missing or rejected | an error matching `provider.ErrUnauthorized` |
| Protection page instead of the feed | `source.ErrBlocked` (sources) |
| HTTP failure after your retries | `*source.StatusError` (sources), or a wrapped error |
| Cancelled context | an error wrapping `ctx.Err()` |
| Something the service did not say | an error, never an empty result |

An HTML page that arrives with a 503 is `ErrBlocked`, not a status error: check for the HTML
first. The nyaa adapter does this, and so does the walkthrough below.

## Running the contract suites

Every adapter's test calls its suite with a harness. The harness builds the adapter for a
scenario, against a fake of the service that serves recorded fixtures (an `httptest` server)
or, for clients, keeps the torrents it is given.

```go
func TestContract(t *testing.T) {
	sourcetest.Run(t, sourcetest.Harness{New: func(t *testing.T, sc sourcetest.Scenario) source.Source {
		c, err := New(Options{BaseURL: fixtureServer(t, sc).URL, MinInterval: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}})
}
```

The scenarios each kind uses:

| Kind | Scenarios |
|---|---|
| source | `Results`, `Empty`, `Blocked`, `Unavailable` |
| list | `Normal`, `Unauthorized` (and `Writable` for `SetProgress`) |
| metadata | `Normal`, `Unavailable` (plus `Known`, `Unknown`, `SearchQuery` in the harness) |
| client | `Normal`, `BadCredentials` (plus `SaveRoot`, a path the client maps; `NoCredentials` skips `BadCredentials` for a client without a login) |

Each suite also checks identity, concurrency (run under `-race` in CI), cancellation, and
secret leaks. `providertest.CheckAdapter` covers the declaration and the factory: it
registers the adapter in a fresh registry, builds an instance, and checks that an unknown
setting and a second singleton instance are refused. Call it from your own test, as the
walkthrough does.

Run the suites for your kind:

```bash
go test ./internal/source/...
go test ./internal/anilist/... ./internal/client/...
make test        # everything
make lint        # golangci-lint v2, config in .golangci.yml
```

CI runs `go vet`, lint, the tests and the cross builds; on `main`, nightly and on demand the
tests run under `make test-race` (`CGO_ENABLED=1 go test -race ./...`), on pull requests without
it. The race detector needs cgo, so it runs in CI and not on every machine.

Each kind has an in-memory fake: `animelisttest.Fake`, `metadatatest.Fake` and
`mediaservertest.Fake`. The fakes pass their own suites. The core's tests use them.

## Recording fixtures

Fixtures are the only network-facing part of the test. Record them politely and keep them
offline:

1. **Verify against the real service first.** Find the endpoint, the parameters and the field
   names by hand with `curl`, before you write the mapping. AnimeTosho's first adapter used an
   endpoint and field names the service did not have. Its tests passed against a fixture that
   was never recorded, and only a real request showed it (commit `ebd3844`). Test
   against the real answer before you trust the fixture.
2. **Record once, through the adapter's own limiter.** Run one request with the adapter's
   client, so the rate limit applies. nyaa's fixtures were recorded at most once per 3 s;
   AnimeTosho's at most once per 5 s. Don't loop or retry against a live site.
3. **Trim.** Keep a handful of items that cover the cases your mapping handles: a
   completed and a pending item, one without a hash, one upper-case hash. A full feed is
   noise.
4. **Strip anything personal.** Remove account names, tokens, passkeys in tracker URLs, IP
   addresses and anything else that identifies a person.
5. **Document it.** Put a `testdata/README.md` next to the fixtures with the date, the query
   and the request, as the nyaa and AnimeTosho READMEs do.
6. **Hand-write the edge cases**, such as a protection page or a magnet-only item, and say in
   the README that they are hand-written.

Tests never touch the network. The live tests in `internal/live` (build tag `live`) are the
only ones that do: they run against the real services when the secrets are set, and apply
the suites' per-item checks (`sourcetest.CheckReleases`, `animelisttest.CheckEntries`, and so
on) to the real answers. See [CONTRIBUTING.md](../CONTRIBUTING.md#live-integration-tests).
They are never run by `go test ./...` or by CI on pull requests.

## Walkthrough: adding a source

This walkthrough adds a made-up torrent site, `examplesite`. The code is in
[internal/source/example](../internal/source/example): `adapter.go` (the declaration and the
factory), `example.go` (the client), `contract_test.go` (the suite and the registry check)
and `testdata/`. Copy the package and replace the service-specific parts.

**1. Find the service's answer.** Ask the site, by hand, for one search:

```bash
curl -sS -A "mimamori (+https://github.com/example/mimamori)" \
  "https://examplesite.example/search?q=frieren" -o search.json
```

Look at the answer. Note the field that holds the info hash and the one that holds the
torrent link. Note whether a protection page can come back, and with which status.

**2. Copy the package and the fixtures.** Create `internal/source/<service>/`, copy the four
files, and record the fixtures from step 1 with the limits above. Name the README with the
date and the query. Keep the hand-written `ddos-challenge.html` if you have no real one.

**3. Map the answer onto `source.Release`.** The parser in `example.go` (`parseFeed`) is the
mapping. It must give every release a title, a link or a page, and a lower-case 40-digit info
hash, and it must not return the same hash twice. Drop what cannot be represented. Set
`Source` to the instance name, not to a constant that differs from it.

**4. Implement the client.** `Name()` is the instance name. `Search()` answers a `Query`:

- An empty query is an error, unless you advertise `LatestFeed`.
- Protection pages (HTML, detected with `source.LooksLikeHTML(body)`) are `source.ErrBlocked`, checked before the status.
- Other non-200 answers are `&source.StatusError{Code: …}`.
- Space the requests with a `source.NewLimiter(source.RealClock{}, interval)` and call `Wait(ctx)` before each one: it keeps the gap across concurrent calls and respects the context.

`Capabilities()` must match what the code really does: `TextSearch`, `InfoHash` and `Seeders`
here, and not `Uploader` or `Category`, since the code does not use them.

**5. Write the declaration.** `Adapter()` returns the `source.Adapter` with its `Descriptor`
(`Singleton: true`, no credentials for this site) and a factory that decodes the settings and
builds the client without contacting the site. If the site needed a key, you would declare
it here and read it with `deps.Secret` (see [Credentials and OAuth](#credentials-and-oauth)).

**6. Write the tests.** `contract_test.go` does two things: it runs `sourcetest.Run` with a
fixture server for each scenario, and it calls `providertest.CheckAdapter` to check the
declaration, the settings and the singleton. Run them:

```bash
go test ./internal/source/<service>/...
```

**7. Register it.** Add one line to `Builtin()` in [internal/adapters/adapters.go](../internal/adapters/adapters.go):

```go
r.Sources.MustRegister(<service>.Adapter())
```

The example package is not registered, so it does not show up in the binary. Your adapter
will: Release sources offers it the generic form built from its declared `Fields`,
unless its type is added to `handMade` in `internal/web/integration_form.go` with a panel of its own.

**8. Wire the configuration if it is the first of its kind.** See [Configuration sections](#configuration-sections).
Keep that step separate from the adapter, and check that the single-section configuration
still builds the same clients.

**9. Update the docs.** If you changed a design decision (a new capability, a new kind of
credential), update [docs/DESIGN.md](DESIGN.md) and add a decision record in
[docs/decisions/](decisions/) in the same pull request. If you changed what an interface means, bump its `APIVersion` (see below).

**10. Open the pull request.** Use a branch `<issue#>-short-slug`, a Conventional Commit
message, and a body with `Closes #<issue#>`. Check the list below first.

### The full adapter

The example is a single source. AniList is a list and a metadata provider at once, and it
shows the parts a bigger adapter needs:

- `Adapter()` and `MetadataAdapter()` return two descriptors over one wire client
  ([internal/anilist/adapter.go](../internal/anilist/adapter.go)). `newClient` builds the client,
  and nothing is contacted.
- `listprovider.go` and `metadataprovider.go` are the two interfaces over the same `Client`.
  `convert.go` maps the service's types onto the shared vocabulary.
- `client.go`, `auth.go`, `oauth.go` and `flow.go` are the service itself: GraphQL, rate
  limits, the token and its flows. The adapter files leave them alone.
- The contract tests are `TestContract` in [internal/anilist/adapter_test.go](../internal/anilist/adapter_test.go)
  (`animelisttest.Run` and `metadatatest.Run`), and the same package has the factory and
  OAuth tests.

## Versioning

Each interface package has an `APIVersion` constant, all of them 1 now. The descriptor states
the version the adapter was written against, and the registry refuses a mismatch.

- **No bump** for additions an adapter may ignore: a new optional interface, a new capability
  (false by default), a new field that may stay zero, a new `Deps` field.
- **Bump** when a method changes, a field's meaning changes, or the contract suite starts
  demanding something existing adapters may not do. The bump updates every in-tree adapter in
  the same pull request, and the pull request says what changed.

## Checklist before you open the pull request

- [ ] The endpoint and answer were checked against the real service by hand.
- [ ] Fixtures are recorded politely, trimmed, anonymised, and named in a README with the date and query.
- [ ] `Descriptor.Type` is unique and `Singleton` is right for the site.
- [ ] The factory builds offline and rejects unknown settings (`Instance.Decode`).
- [ ] Credentials are declared, read on connect, and held as `config.Secret` with `String`/`GoString`.
- [ ] The contract suite runs with the right `Secrets`, and `providertest.CheckAdapter` is called.
- [ ] `Capabilities()` matches the methods, and the optional interfaces agree with their capability.
- [ ] One `MustRegister` line in `internal/adapters`, and the configuration step if it is the first of its kind.
- [ ] `go vet ./...`, `make lint` and `make test` pass, and no test touches the network.
- [ ] Every file has an SPDX header (`// SPDX-License-Identifier: GPL-3.0-or-later`).
- [ ] The pull request body contains `Closes #<issue#>`, and the docs match any design change.

### Deluge (`type = "deluge"`)

[internal/client/deluge](../internal/client/deluge) talks JSON-RPC to the Web UI (`POST /json`, default
port 8112), which forwards `core.*` calls to the daemon. It is a worked example of a client without
tags, categories or a login name:

```toml
[client]
type = "deluge"
url = "http://10.0.0.50:8112"
daemon = ""        # host ID, "host:port" or host name when the Web UI is not connected yet; empty: the first host
path_map = [{ local = "/mnt/anime", remote = "/downloads/anime" }]
```

- The credential `password` is the Web UI password (`client.deluge.password`); Deluge has no user name.
  `auth.login` sets the `_session_id` cookie; a "Not authenticated" answer logs in again, and
  concurrent calls share one login. After login `web.connected` / `web.connect` attach the Web UI to the daemon.
- A torrent has one **label** (the Label plugin must be enabled; `Check` and `doctor` say so when it
  is not). The label is the most specific tag (`mimamori-<id>`, else the only tag, else the category),
  created on demand, and is also what `Torrent.Category` reports. `List` derives the tags from it: a
  series label stands for `mimamori` and `mimamori-<id>`, as the dispatcher adds both.
- Links are fetched here and uploaded (`core.add_torrent_file`), magnets use `core.add_torrent_magnet`,
  both with `add_paused`. A Paused add is verified `Paused`, paused explicitly once if not, else
  `client.ErrNotStopped`. `Recheck` is `core.force_recheck`.
- No incomplete directory: Deluge's `move_completed` changes the reported path of a running torrent.

### Built-in client (`type = "embedded"`)

[internal/client/embedded](../internal/client/embedded) is a BitTorrent engine
([anacrolix/torrent](https://github.com/anacrolix/torrent), pinned) inside the process. It is the worked
example of a client with no remote end; [ADR 0003](adr/0003-embedded-torrent-engine.md) has why it is
built the way it is.

```toml
[client]
type = "embedded"
listen_port = 6881
```

- **Building starts nothing.** The registry builds a `*embedded.Client` holding the options; the engine
  starts on the first `Add`/`List`/`Remove` or on `Start`. One engine runs per data folder
  (`data_dir/<instance name>`) in a process, shared by every client built for it, so the web UI's
  connection test or doctor never start a second one. A second process (`run` while `serve` runs)
  gets `embedded.ErrInUse` within a second instead of waiting on the database lock.
- **Optional interfaces.** `client.Service` (`Start`, `Close`): `serve` starts it at startup and closes
  it after the API and the scheduler stopped; `run` closes it before it exits. `client.Prober`
  (`Probes`): doctor shows its probes (data folder, port, proxy or bind) as steps instead of a login
  test, and `Check` is the first failing probe. Neither starts the engine.
- **No credentials scenario.** The contract test sets `clienttest.Harness.NoCredentials`; the only
  credential is the SOCKS5 proxy's password (`client.embedded.proxy_password`), read on every
  connection to the proxy.
- **State.** The torrent list is the `embedded_torrents` table (keyed by instance and
  info hash), piece completion a bbolt database in the data folder, plus a clean-shutdown marker; see
  DESIGN, "Built-in torrent client".
- **Tests stay on loopback.** Engines listen on 127.0.0.1 without DHT, PEX, UPnP or trackers, torrents
  are made in the test from random data and peers are introduced with `AddPeer`. The swarm tests
  cover add/progress/remove, stopped adds, restart, crash verify, magnets, max_active, the seeding
  rules, a SOCKS5 proxy (with a trap listener that catches any direct dial) and `bind_address`.
  `TestMeasure` (opt-in, `MIMAMORI_MEASURE`) is the memory and CPU measurement for the LXC.
