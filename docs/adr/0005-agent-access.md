# ADR 0005: Agent access over MCP

- **Status:** accepted
- **Prototype:** a throwaway prototype outside the repository (go-sdk v1.8.0, Go 1.26): a scope-filtered
  server over streamable HTTP, a bearer check, and the stdio bridge as a message relay.

## Context

Local AI agents (Claude Desktop or Code, or any other MCP client) should be able to configure and
use mimamori: "use 1080p", "why is nothing downloading?", "download Frieren season 2", "approve the
queued episodes". A JSON API alone does not make that safe:

- **a token without a scope** could do everything the admin can;
- **without an audit log** nothing records who changed a setting or grabbed a release;
- **a show that is on no list** could not be followed without a local follow list, a second source of
  truth next to the list site;
- **a manual grab in mode `approve`** is right to add at once for a person on the series page (the
  user's choice is the approval), and wrong for an agent;
- **settings that exist only as UI forms** (the mode, the download and quality presets, the
  per-series download choice) are out of an agent's reach unless their logic is callable outside
  the form handlers.

The decisions:

1. **Transports:** streamable HTTP at `/mcp` on the service **and** an `mimamori mcp` stdio
   bridge that forwards to the running service.
2. **Auth:** scoped bearer tokens (`read`, `act`, `admin`). OAuth 2.1 can be added on the same hook.
3. **Following a show not on a list writes it to the list site,** AniList first. There is no local
   follow list. MAL and Kitsu can be written too.
4. **Agents may configure** presets, the mode (switching to `auto` needs a confirm), connections and
   write-only credentials, all with the `admin` scope.

This ADR fixes the library, the transports, the scopes of every route
and tool, the safety rails, the audit log, the list-write capability, and the tool catalogue.

## Decision summary

| Topic | Decision |
|---|---|
| MCP library | `github.com/modelcontextprotocol/go-sdk` **v1.9.1** (Apache-2.0 / MIT, CGO-free, streamable HTTP and stdio). It needs Go 1.25; the module targets **`go 1.27.4`** (§1). |
| HTTP transport | `/mcp` on the existing listener, **stateless** streamable HTTP, SSE responses, 1 MiB request bodies, the SDK's DNS-rebinding and cross-origin protection on (§2.1). |
| stdio transport | `mimamori mcp`: a JSON-RPC message relay between stdin/stdout and the service's `/mcp`. It never opens the database or reads secrets beyond its own token (§2.2). |
| Code layout | MCP lives in `internal/web` (`mcp*.go`) beside the API, and calls the same functions. One route table and one tool table declare the scope of each entry (§2.3). |
| Scopes | `read` ⊂ `act` ⊂ `admin`, hierarchical. New tokens default to `read`. Sessions have every right (§3). |
| `/mcp` auth | A bearer token, always, in every `auth.mode`. Cookies do not count there (§4). |
| Rate limit | Per token, in memory: outbound calls 6/min with a small burst (ADR 0006 §8). 429 with `Retry-After`; for MCP, a tool error the model can read (§4.2). |
| Approve mode | Every grab by a token (API or MCP) in mode `approve` is **queued**. No token can approve an entry it queued itself (§5.1). |
| Grab | Two steps: `plan_download` returns a preview with an ID, and `grab` takes only that ID (§5.2). |
| Audit | An `audit_log` table for every write through the UI, API and MCP. Arguments are allowlisted per action, never secrets. Kept 90 days. Shown as "Agent activity" (§6). |
| Following | An optional `animelist.ListWriter` interface (`SaveEntry`, `DeleteEntry`). AniList implements it with `SaveMediaListEntry` and `DeleteMediaListEntry`. A follow target account per instance. The written entry goes into the catalog at once (§7). |
| Tools | 31 tools in three scopes, 3 resources, 3 prompts. Each tool has a JSON API route, so OpenAPI covers the same capability (§8). |

## 1. The Go MCP SDK

### Candidates

| Module | Latest | Licence | Go | Transports | Maintenance |
|---|---|---|---|---|---|
| **`github.com/modelcontextprotocol/go-sdk`** | v1.8.0 (2026-09-04) | Apache-2.0 for new code, MIT for older contributions | 1.25.0 | stdio, streamable HTTP (client and server, stateful and stateless), SSE, in-memory, command | The official SDK, maintained by the MCP project together with the Go team. v1 since 2025-09-30, a minor release about every month. Supports protocol versions up to 2026-07-28. |
| `github.com/mark3labs/mcp-go` | v1.5.0 (2026-10-30) | MIT | 1.25.5 | stdio, streamable HTTP, SSE | Community project, active. Pulls in `testify`, `spf13/cast` and a second JSON Schema library. |
| `github.com/metoro-io/mcp-golang` | v0.16.1 (2026-02-25) | MIT | – | stdio, HTTP, SSE | No release for eight months, still v0. Ruled out. |

### Findings for the official SDK (from the prototype)

- **Licence: compatible.** The SDK's `LICENSE` puts new code under Apache-2.0 and keeps older
  contributions under MIT while it changes licence. Both are GPL-3.0-compatible. Its documentation is
  CC-BY-4.0, which is not linked into the binary. The modules linked into the prototype are all permissive:
  `google/jsonschema-go`, `segmentio/encoding` and `segmentio/asm` (MIT), `yosida95/uritemplate`
  (BSD-3-Clause), and `golang.org/x/{oauth2,sync,sys,time}` (BSD-3-Clause). `golang-jwt` is required
  by the SDK's `auth` package, but only for its JWT helpers, which we do not import, so it is not in
  the binary.
- **CGO-free: yes.** `CGO_ENABLED=0` builds for linux/amd64 and linux/arm64 succeed. The binary grows
  by about 3.4 MB over a bare `net/http` program, and by less in ours, which links most of the standard
  library already.
- **Streamable HTTP and stdio: both work.** The prototype checked these:
  - an HTTP client with a `read` token lists only `get_status`, and an `act` token also lists `grab`;
  - an unlisted tool is refused ("unknown tool");
  - no token gives `401` before any MCP handling;
  - the stdio bridge (about 40 lines, see §2.2) gives the same results as a direct client;
  - in stateless mode, restarting the server between two tool calls goes unnoticed by a client
    behind the bridge.
- **What it gives us:**
  - typed tools (`mcp.AddTool[In, Out]`) that derive the input and output JSON Schema from Go structs
    and validate input;
  - `NewStreamableHTTPHandler(getServer func(*http.Request) *Server, …)`, which can pick one server per
    scope (§2.3);
  - `auth.RequireBearerToken` with a `TokenVerifier`, the same hook OAuth would need;
  - a body limit and `http.CrossOriginProtection`.

### Decision

- **Adopt `github.com/modelcontextprotocol/go-sdk`** (v1.8.0 when decided, now v1.9.1). It is the official SDK with the
  smallest dependency tree, and the prototype covered what is needed. `mcp-go` would work too. It offers
  nothing we miss, and it pulls in more dependencies.
- **The module targets `go 1.27.4`,** which `anacrolix/torrent` v1.66.0 requires (it was `go 1.26.0`
  when this was decided). Every SDK release since v1.4.1 (2026-03) needs Go 1.25, because it uses
  `http.CrossOriginProtection`. v1.4.0 is the last that builds with 1.24, and pinning it would mean
  eight months without fixes. The Dockerfile builds with `golang:1.27-bookworm`, and golangci-lint must be a release built
  with Go 1.27 or newer (an older one refuses a module that targets a newer Go). CI picks the
  version from `go.mod` (`go-version-file`).
- **Upgrades:** minor SDK releases are taken like other dependencies, in a PR whose tests include the
  MCP client tests. A new protocol version is adopted once the clients we document
  support it.

## 2. Transports and code layout

### 2.1 Streamable HTTP at `/mcp`

- **One endpoint, `/mcp`, on the existing listener.** POST carries JSON-RPC. GET and DELETE answer 405,
  because the server is stateless.
- **Stateless** (`StreamableHTTPOptions.Stateless = true`). Every POST is handled on its own, with no
  session to keep, expire or lose in a restart, and nothing in memory per client. We give up
  server-initiated messages outside a request (sampling, elicitation, `list_changed`), which none of
  our tools need. Progress notifications of a long call (a release search) can still stream on that
  call's own SSE response.
- **The SDK's DNS-rebinding protection stays on.** On a loopback listener, a `Host` that is not loopback
  is refused. `CrossOriginProtection` is set to `http.NewCrossOriginProtection()`, so browsers on other
  origins are refused. Request bodies are limited to 1 MiB (`MaxRequestBodyBytes`), as in the API.
- **`[api] mcp`** (default `true`, read from the config file at startup only, like `[api] debug`)
  switches the endpoint off. Then `/mcp` answers 404 `{"error": "MCP is off ([api] mcp)"}`, and the
  bridge says so. This is the one new option. It belongs in the `[api]` table and in OPTIONS.md. Doctor
  reports `mcp: on` or `off`, and with a token it also reports that `/mcp` answers.

### 2.2 `mimamori mcp` (stdio bridge)

- **What it is:** a process an MCP client starts (Claude Desktop, Claude Code). It relays JSON-RPC
  messages between its stdin/stdout (`mcp.StdioTransport`) and the service's `/mcp`: one HTTP POST
  per message, each in its own goroutine and bounded by a 120 s timeout, its answer (JSON or an event
  stream) written back whole, one message at a time. It has no tools of its own. The
  tool list and every rule come from the service.
- **It never opens the database,** never reads `secret.key`, and needs no config file. That keeps one
  writer, one set of rules and one audit trail, and the bridge can run on another machine than the
  service.
- **Flags and environment:**
  - `--url` (default `http://127.0.0.1:8085`; with `--config` it is derived from `listen`);
  - the token from `--token-file <path>`, or else from `MIMAMORI_MCP_TOKEN`. There is deliberately no
    `--token` flag, because it would show up in process lists and client config files;
  - `MIMAMORI_MCP_URL` as an alternative to `--url`.
- **Errors go to stderr in one line,** for example "the service answered 401: the token is unknown or
  revoked", "MCP is off ([api] mcp)", or "cannot reach http://…: connection refused". A call the
  service refuses (401, 403, 429, 5xx), cannot be asked or does not answer in time gets a JSON-RPC
  error for its id, a notification is dropped, and the bridge keeps running. It exits at EOF on stdin
  (after the calls in flight), non-zero only when stdin fails. Because the server is stateless, a
  service that was down or a token that was replaced needs no re-initialisation afterwards.
- **No TLS options of its own.** It uses the system's roots for an `https://` URL, which is the case
  behind a reverse proxy (DEPLOY.md).

### 2.3 Where the code lives

- **`internal/web/mcp`.** The tools need the same things the
  routes do: the principal, the scope check, the store, `manual.Service`, `approval.Service`, the
  credentials code and the setup checker. The package reaches those through `mcp.Deps` and
  `mcp.Backend`. The `/api` handlers are in `internal/web/api`; the route table is in `internal/web/server.go`. The bridge is `internal/mcpbridge` plus `cmd/mimamori/mcpcmd.go`.
- **One route table.** The routes in `server.go` are entries
  `{pattern, scope, handler}`. Registration wraps each handler with its scope check, and the matrix
  test walks the table. A route without a scope does not compile, because the field has no
  usable zero value.
- **One tool table:** `{name, scope, class (read | write | outbound), annotations, register}`. For each
  scope, `/mcp` builds one `*mcp.Server` holding the tools that scope allows, at startup: three
  servers. `getServer` picks the server by the token's scope, so a tool outside the scope is neither
  listed nor callable.
- **Tools do not call the HTTP routes.** A tool and its route call the same Go function. Where that
  logic belongs to a form, it is a method both call:
  - `setMode` (with the confirm rule of §5.3);
  - the download preset (`gates.ApplyDownloadPreset` plus storing it);
  - the quality preset (the body of `formQualityPreset`);
  - the per-series download choice (`formSeriesGates`, `choice=`);
  - the fix flow (`formFix`).

## 3. Scopes

### 3.1 The model

- **Three scopes, each including the ones before it:**
  - `read`: see everything except secrets;
  - `act`: use the app, which covers search, grab, approve, follow, ignore, fix a match and run now;
  - `admin`: configure it, which covers settings, presets, the mode, connections, credentials and
    tokens.

  A token has exactly one. `token create <name> --scope read,act` is accepted and stores the highest
  scope named (`act`). The list form exists only so that the documented spelling works.
- **Sessions** (`via` `session`) have every right. So does
  `auth.mode = "none"` (`via` `none`) on `/api`. They are the admin. Scopes limit tokens only.
- **The scope is stored** in `api_tokens.scope`, with a `CHECK` on the three values.
- **New tokens default to `read`,** in the CLI and in the UI. The token commands in the docs
  name a scope:
  - the smoke token of DEPLOY.md and CONTRIBUTING.md needs `admin`, because it runs the canary;
  - the backup script needs whatever its calls require.
- **A wrong scope gets `403 {"error": "this token's scope is read; POST /api/series/{id}/grab needs
  act"}`.** Over MCP, the tool is not listed at all.
- **UI pages and forms** (everything outside `/api`, `/mcp` and `/healthz`) need `admin`
  for a token. A browser never uses a token, and the forms can change anything.
- **Token management:** `token list` and Settings → System → "API tokens and agent access" show the name, scope,
  creation time, last use and latest audit entry. Creating a token there shows the value once.
  Revoking deletes the row. A token cannot be changed in place: revoke it and create a new one.

### 3.2 Every route

Scope for a token.

| Route | Scope | Note |
|---|---|---|
| `GET /healthz` | public | |
| `POST /api/auth/login`, `POST /approval-link/{token}` and its `GET` | public | The signed link is its own credential (DESIGN §4.2.9). |
| `POST /api/auth/logout`, `GET /api/auth/session` | any | A token's `/session` shows `via: token`, `user` and `scope`. |
| `GET /api/status`, `GET /api/doctor` | read | Doctor contacts outside systems: outbound class (§4.2). |
| `GET /api/series`, `GET /api/series/{id}` | read | |
| `PATCH /api/series/{id}` | act | Monitoring, the folder mapping (library-relative only), the per-series download choice, gates and groups. These are per-series use, not global configuration. |
| `POST /api/series/{id}/redownload`, `/skip`, `/block`, `/keep`, `/unkeep` | act | |
| `POST /api/ignore/{action}` | act | Still needs `confirm`. |
| `POST /api/series/{id}/confirm-removal` | act | |
| `GET /api/library`, `GET /api/library/problems` | read | |
| `GET /api/series/{id}/search` | read | Re-judges a stored search and contacts nobody. |
| `POST /api/series/{id}/search` | act | Outbound. |
| `POST /api/series/{id}/grab` | act | Queued in mode `approve` when a token sends it (§5.1). |
| `GET /api/series/{id}/aliases`, `/pins`, `/ids` | read | |
| `POST`, `DELETE /api/series/{id}/aliases` and `/pins` | act | The fix-match flow. |
| `DELETE /api/series/{id}/ids/{namespace}/{external_id}`, `POST /api/series/{id}/merge` | act | The fix-match flow. Recorded in the audit log. |
| `GET /api/conflicts` | read | |
| `POST /api/conflicts/{id}/merge`, `/dismiss` | act | |
| `POST /api/runs` | act | Outbound. |
| `GET /api/runs`, `GET /api/runs/{id}` | read | |
| `GET /api/downloads` | read | |
| `DELETE /api/downloads/{id}` | act | **`?delete_files=true` needs `admin`.** No agent tool deletes files (§5.4). |
| `GET /api/approvals` | read | |
| `POST /api/approvals/{id}/approve`, `/reject`, `/approve-all`, `/reject-all` | act | Not the token's own entries (§5.1). |
| `GET /api/gates`, `GET /api/settings`, `GET /api/rules`, `GET /api/rules/fields`, `GET /api/groups`, `GET /api/media` | read | Contain no secrets. |
| `PUT`, `DELETE /api/gates`; `PUT /api/settings`; `POST`, `PUT`, `DELETE /api/rules…`; `PUT /api/groups`; `PUT /api/media` | admin | Global configuration. |
| `GET /api/credentials` | admin | Status only, but it names URLs, users and where each value comes from. `get_settings` (read) gives a summary without them. |
| `PUT`, `DELETE /api/credentials/{key}`, `PATCH /api/credentials`, `POST /api/credentials/test/{group}` | admin | The test is outbound. |
| `GET /api/debug/plan`, `GET /api/debug/decisions` | read | |
| `POST /api/debug/plan` | act | Outbound. A dry run. |
| `POST /api/debug/canary` | admin | Touches the download client. |
| UI pages and forms | admin | §3.1. |
| `/mcp` | read | Further limited per tool (§8). |

Routes that exist for the tools (one per tool that has no other route, §8):

| Route | Scope | Note |
|---|---|---|
| `GET /api/tokens`, `POST /api/tokens`, `DELETE /api/tokens/{name}` | admin | |
| `GET /api/audit?actor=&via=&since=&limit=` | admin | |
| `GET /api/catalog/search?q=` | read | Outbound (AniList). |
| `GET /api/wanted`, `GET /api/calendar?from=&to=` | read | |
| `GET /api/explain?series=&episode=&infohash=` | read | |
| `GET /api/lists` (accounts, `writable`, `follow_target`) | read | |
| `PUT /api/lists/follow-target` | admin | |
| `POST /api/follow`, `POST /api/series/{id}/unfollow` | act | |
| `POST /api/series/{id}/plan`, `POST /api/grab` | act | §5.2. |
| `PUT /api/mode` (`{"mode", "confirm"}`) | admin | Today the mode can only be set through the UI. |
| `PUT /api/presets/download`, `PUT /api/presets/quality` | admin | |
| `PATCH /api/series/{id}` gains `download` (`follow`, `all_missing`, `new_only`, `nothing`) | act | The series page's choice. |
| `GET /api/openapi.json` | read | |

## 4. Authentication of `/mcp`

### 4.1 Always a bearer token

- **`/mcp` needs `Authorization: Bearer mmr_…` in every `auth.mode`,** `none` included. A
  session cookie is ignored there. That gives two guarantees:
  - an agent always acts as a named token with a scope, so its actions can be attributed and revoked;
  - a browser cannot be tricked into calling `/mcp` with its cookie.
- **Implementation:** `auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})`
  in front of the SDK handler. The verifier hashes the token, calls `APITokenByHash` (which records its
  use), and returns `TokenInfo{Scopes: [scope], UserID: "token:<name>"}`. It runs instead of `withAuth`
  for this one path. Without a token, or with an unknown one, the answer is `401` with
  `WWW-Authenticate: Bearer realm="mimamori"`.
- **OAuth 2.1** would add the protected-resource metadata
  (`auth.ProtectedResourceMetadataHandler`) and a second verifier for OAuth access tokens, in the same
  place. Local clients do not need it: Claude Desktop and Code send a static bearer header or use the
  stdio bridge. It is not built.

### 4.2 Per-token rate limit

- **Where:** in memory, keyed by token ID, applied to `/api` and `/mcp` alike, so the same agent cannot
  get around it through the other door. Sessions are not limited. They are
  people, and the login limiter already guards the password.
- **One class, outbound,** with a token bucket from `golang.org/x/time/rate`: 6/min, burst 3. It
  covers calls that contact a source, AniList or the client: release search, `plan_download` when it searches, `run_now`, `test_connection`, doctor, `search_catalog`, the debug plan. Reads and writes are not limited: tokens belong to the owner (ADR 0006 §8). The numbers are constants. A user who needs more
  can use the UI or a second token. They are not options (OPTIONS.md, "simple by default"). The
  sources' own rate limiters still apply below them.
- **When exceeded:** `/api` answers `429 {"error": "rate limit: retry in 12s"}` with `Retry-After`. A tool
  answers with a tool result `isError: true` and the same text, not a JSON-RPC error, so the model
  reads it and waits instead of retrying blindly. Each refusal is an audit entry with result
  `limited`, at most one per token per minute.

## 5. Safety rails

### 5.1 Approve mode is never bypassed

- **A grab by a token is queued in mode `approve`,** through `POST /api/series/{id}/grab`, `POST
  /api/grab` or the `grab` tool. `manual.Service.Grab` gets a `Queue` option that is set for token
  principals: `dispatch` with `Queue = true`, the action is `queued`, and the answer has the approval's ID.
  A person's grab from the series page (a session) counts as approved and is
  added at once. Grabs in `dry_run` stay `would-add`, and in `auto` they are added.
- **No token can approve or reject an approval entry it queued itself.** `approvals.created_by` records the actor that queued an entry: `run`, `user` or `token:<name>`. An entry
  with `created_by = token:<name>` is refused for that token with 409 "a person or another token has
  to approve what this token queued". It still works for the user (UI, signed link) and for any other
  token. `approve-all` with that token skips those entries and lists them in `failed`. Picks that runs
  queued (`created_by = run`) can be approved by any `act` token. That is the "approve the queued
  episodes" use case.
- **Switching the mode** needs `admin`. Leaving `dry_run` or `approve` for `auto` also needs a confirm
  (§5.3).

### 5.2 Two steps for a grab

- **Step 1, `plan_download`:**
  - It takes a series and optionally episodes or one `infohash` from `search_releases`.
  - It uses the series' last manual search if it is under an hour old, and searches otherwise.
  - It chooses the releases that cover the wanted (or asked-for) episodes. These are the picks the
    planner would make (verdict `picked`), or the one release named by `infohash`.
  - It returns a preview: `preview_id`, `expires_at`, the mode, what `grab` would do (`queue`, `add` or
    `nothing (dry run)`), the picks (release, group, resolution, size, seeders, episodes, confidence,
    reasons), the episodes no pick covers and why, the total size, and `needs_confirm` when a pick
    covers skipped or blocked episodes.
- **Step 2, `grab`,** takes **only** `{preview_id, confirm?, only?: [infohash]}`. There is no tool that grabs
  by info hash directly. That makes the agent show the user what it is about to do.
- **Previews** are kept in memory for 15 minutes, at most 20 per token. A preview is bound to the token
  that made it, and is used once. When `grab` runs, it checks again:
  - the mode is still the preview's mode, else "the mode changed since the preview; plan again";
  - each release is still in the stored search;
  - `confirm` is set when `needs_confirm` was.

  Then it calls the same `manual.Service.Grab` as the API, once per pick.
- **The JSON API gets the same pair** (`POST /api/series/{id}/plan`, `POST /api/grab`). `POST
  /api/series/{id}/grab` with an info hash is for scripts and the UI.

### 5.3 Confirm for `auto`

- **`set_mode` and `PUT /api/mode`** with `mode: "auto"` and without `confirm: true` change nothing.
  They answer what `auto` would do: "runs add releases to the download client without asking; N picks
  are waiting in the queue". Over the API that is a 400 `confirmation required`, as for ignore. Over
  MCP it is a tool result with `needs_confirm: true`.
- `dry_run` and `approve` need no confirm, because they are safer than the current mode.

### 5.4 Secrets, files and shell

- **Write-only secrets:**
  - `set_credential` sets a value and answers with the credential's status (`set`, `source`,
    `updated_at`). No tool, resource or prompt ever contains a value.
  - The audit log records the key, never the value.
  - Errors never repeat a value. That is already the rule in `credentials.go`, and the tool tests check
    it.
  - `get_settings` gives each connection a name, type, state and "credentials set: yes/no". It shows
    no URLs with user info and no notification URLs, because those carry tokens.
- **No filesystem or shell tools.** No tool takes an absolute path, runs a command or reads a file. The
  only path an agent can set is a series' folder mapping, which is library-relative and rejects `..`,
  as in `PATCH /api/series/{id}`. No tool deletes files. Removing a download with its files stays a
  UI action, or `admin` over the API. `add_connection` adds an integration through the generic
  form's save, as the "Add an integration" menu does (§8.3); a type with a form of its own is
  added on its Settings page, which the answer names.
- **No tool reads the logs, the database or the backups.** `explain` and `get_status` read what the
  diagnostics pages show.

## 6. Audit log

- **What is recorded:** every write through the UI, the API and MCP, meaning every unsafe-method request
  that reaches a handler, and every act or admin tool call. Also refusals for tokens: a wrong scope (403)
  and the rate limit (429). Reads are not recorded. A token's `last_used_at` covers them.
- **One row** in the table `audit_log`:

  | Column | Content |
  |---|---|
  | `at` | Time (UTC). |
  | `actor` | `token:<name>`, `admin` (session), `anonymous` (`auth.mode = none`), `link` (signed approval link), `system` (migrations, setup). |
  | `via` | `ui`, `api`, `mcp`, `cli` or `link`. |
  | `action` | A stable name: `grab`, `approval.approve`, `series.follow`, `series.patch`, `settings.mode`, `credential.set`, `token.create`, … The route or tool table declares it. |
  | `target` | `series:130003`, `approval:42`, `credential:anilist.token`, `token:ci`, or empty. |
  | `args` | JSON of the **allowlisted** arguments of the action, for example `{"episodes": "6-12", "confirm": true}`. |
  | `result` | `ok`, `error`, `denied` or `limited`. |
  | `detail` | One line: "queued for approval", the error message, or "scope read, needs act". |

- **Redaction is an allowlist, not a filter.** Each route and tool entry names the argument fields it
  records. Anything not named is dropped, so a new secret field can never leak into the log by default.
  Credential actions record the key only. Free text (a search query, an alias) is recorded cut to 200
  characters. A test walks every route and tool that takes a secret, and checks that no stored row
  contains the value.
- **Credential changes** are `credential.set` and `credential.clear` entries. The diagnostics
  "credential audit" reads `audit_log` filtered by `credential.*`.
- **Retention: 90 days.** The scheduler prunes the table where it prunes runs and decisions
  (`orchestrator.RunRetention`, 30 days), with its own 90-day cutoff. The table is small: a busy agent
  writes some hundred rows a day.
- **Where it shows:**
  - **Diagnostics → "Agent activity"** (`/diagnostics/activity`): newest first, filters by actor and
    via, 50 a page.
  - **The dashboard:** a "Recent agent actions" line with the latest five token actions of the last 24
    hours, when there are any. Hidden otherwise.
  - **Settings → System → API tokens:** each token's latest action.
  - **`GET /api/audit`** (admin) and the resource `mimamori://activity` (§8.4).
  - **slog:** one `info` line per token write, with `actor`, `action`, `target` and `result`, so the
    journal has it too. Never the args.

## 7. List-write capability: following means writing to the list

### 7.1 The interface

In `internal/animelist`, next to `ProgressWriter`. This is optional, so `APIVersion` stays 1:

```go
// Capabilities gains:
//   WriteList: the provider implements ListWriter.
WriteList bool `json:"write_list"`

// ListWriter is implemented by providers with the WriteList capability: it adds, changes and
// removes entries of the account's list. Afterwards List shows the change.
type ListWriter interface {
	// SaveEntry adds the anime to the list, or updates its entry: the status, and the progress
	// when it is not nil. It returns the entry as the list now has it.
	SaveEntry(ctx context.Context, id provider.ExternalID, u EntryUpdate) (Entry, error)
	// DeleteEntry removes the anime from the list; no entry is not an error.
	DeleteEntry(ctx context.Context, id provider.ExternalID) error
}

type EntryUpdate struct {
	Status   Status // required
	Progress *int   // nil keeps it
	// nil keeps each. Only AniList writes them: other providers reject
	// an update that sets one instead of dropping it.
	Score                  *float64   // in the account's score format, 0 = no score
	StartedAt, CompletedAt *time.Time // the local calendar day is sent
}
```

- **The contract in `animelisttest`:**
  - `SaveEntry`, then `List`, shows the entry with that status and progress;
  - saving twice is idempotent;
  - `DeleteEntry`, then `List`, no longer shows it, and deleting again is no error;
  - an ID of another namespace or an unknown anime matches `provider.ErrNotFound`;
  - rejected credentials match `provider.ErrUnauthorized`;
  - the capability matches the interface.

  The fake gets a writable list.
- **`ProgressWriter` stays.** A provider with `WriteList` implements both. AniList's `SetProgress` is
  `SaveEntry` with a progress.

### 7.2 AniList

- **Save:** `SaveMediaListEntry(mediaId: Int, status: MediaListStatus, progress: Int)` returns
  `{id status progress media{id}}`. **Remove:** `DeleteMediaListEntry(id: Int)` takes the *entry* ID,
  so `DeleteEntry` first reads `MediaList(userId, mediaId){id}` (one request), or uses the ID that sync
  stored in `list_entries`.
- **Both go through the existing `Client.Do`,** with its limiter and its 429/`Retry-After` handling. The
  limiter is shared with sync, so writes and reads together stay within AniList's 90/min (30/min while
  degraded).
- **Errors:**
  - "Invalid token" or 401 → `provider.ErrUnauthorized`, with "reconnect AniList";
  - "Not Found." for the media → `provider.ErrNotFound`;
  - a validation error → a plain error with AniList's message.
- **Permission:** AniList tokens have no scopes. A token from the pin flow or the code flow may edit the
  list, so a connected account can write without being reconnected. `Capabilities().WriteList = true`.
  The Connections card says "can add shows to your list".
- **MAL** and **Kitsu** implement the same interface; their `WriteList` is true.

### 7.3 The follow target with several accounts

- **`GET /api/lists`** lists the list instances with `writable` (the capability, and a connected
  credential) and `follow_target`.
- **The target is a stored setting:** `lists.follow_target = "<instance name>"` in the settings table.
  It is set on the account's Connections card ("Add new shows to this account") or with `PUT
  /api/lists/follow-target` (admin).
- **Which account a follow goes to:**
  1. the `account` argument of the call, if given (it must be writable);
  2. else the follow target, if set and writable;
  3. else the only writable account, if there is exactly one;
  4. else **no follow:** "several accounts can add shows (anilist, anilist-partner); choose one with
     `account` or set the follow target under Settings, Lists".

  A household never gets a show on the wrong person's list by accident.

### 7.4 Follow, unfollow, and the catalog right after a write

- **`follow_series`:**
  - It takes `{anilist_id | series_id, status: CURRENT | PLANNING (default CURRENT), download?:
    follow | all_missing | new_only | nothing, account?, check_now?: false}`. The `anilist_id` comes
    from `search_catalog`.
  - It calls `SaveEntry` on the target account. The progress is left alone for an existing entry, and
    is 0 for a new one.
  - **Then it writes the entry into the catalog at once** with a new `listsync.Follow`. That takes the
    same path as a sync for one entry:
    - it adds or updates the series with its media (looked up through the metadata provider) and its
      IDs (the cross-provider mapping);
    - it adds or replaces that account's `list_entries` row;
    - it sets `monitored = true`, because a follow is an explicit wish, even for a series the user had
      unmonitored.

    It **never unmonitors anything,** unlike a sync. A partial sync through `Apply` would unmonitor
    every series missing from the batch, so `Follow` is not an `Apply`. The next scheduled sync
    reconciles as usual.
  - `download` sets the series' own download choice, the same as the series page.
  - The answer has the series, its wanted episodes after the gates, what the next check does in the
    current mode, and when that check is due.
  - With `check_now`, it also starts a run, the same as `run_now`. A run in progress answers "a check
    is running; the series is included in the next one".
  - Done when: the series is in the catalog and its wanted list without waiting
    for a sync.
- **`unfollow_series`:**
  - It takes `{series_id, how: pause | drop | remove (default pause), account?, confirm?}`.
  - `pause` and `drop` set the target account's entry to PAUSED or DROPPED. `remove` deletes it, and
    needs `confirm`, because it loses the entry's history on the list site.
  - Then it applies the same change to the catalog: that account's `list_entries` row changes. When no
    account still has the series in an imported status, it is unmonitored, as the next sync would do.
  - The answer says whether another account still wants the show ("still on anilist-partner's list:
    still downloaded").
  - Stopping downloads without touching the list is `set_series_download` with `nothing`.
- **When no account can write:**
  - `follow_series` is still listed, so the agent can explain the situation;
  - it answers with a tool error: "no list connection can add shows. Connect AniList, MyAnimeList or Kitsu
    under Settings, Lists";
  - nothing is stored, and there is no local fallback;
  - `get_status` shows `can_follow: false` with the same reason.

## 8. Tool catalogue

### 8.1 Conventions

- **Output:**
  - every tool has a typed output (`structuredContent`, with its JSON Schema from the Go struct)
    **and** one or two plain sentences as text content ("Queued 2 releases for approval: …");
  - series are always `{series_id, title}`;
  - episodes are numbers plus a range string (`"6-12"`);
  - times are RFC 3339, plus a relative phrase in the text.
- **Size:** list tools take `limit` (default 20, max 100) and `cursor`, and answer `next_cursor`. Every
  list says its total, and nothing returns a whole table by default.
- **Errors:** invalid input, a refusal by a rail (confirm, self-approval, no writable list) and rate
  limits are tool results with `isError: true` and a sentence that says what to do. Unknown tools and
  malformed calls are JSON-RPC errors. An internal error is "internal error (see the service log)",
  and the log has the details.
- **Annotations:**
  - `readOnlyHint` on read tools;
  - `destructiveHint` on `unfollow_series`, `reject`, `set_mode`, `set_credential` and
    `ignore_episode`;
  - `idempotentHint` where it holds;
  - `openWorldHint` on tools that contact outside systems.

  Clients use them to decide when to ask the user before a call.
- **Each tool has a JSON API route** (§3.2) and calls the same function. Most map to an existing
  route: `set_language` to `PUT /api/media`, `set_diagnostics` to `PUT /api/settings`,
  `clear_credential` to `DELETE /api/credentials/{key}`, `list_connections` to `GET /api/credentials`,
  and `fix_match` to the alias, pin and `PATCH` routes.

### 8.2 Tools

Read (`read`):

| Tool | Input | Output |
|---|---|---|
| `get_status` | – | `version`, `mode`, `setup {complete, missing}`, `running`, `next_runs`, `approvals_pending`, `needs_attention` (what the dashboard's "Needs you" lists, counted with one example each), `health` (failed doctor checks from the cached report), `can_follow` with reason |
| `search_catalog` | `query`, `limit?` | `[{anilist_id, title, title_english, format, season_year, episodes, airing_status, in_library: series_id \| null, followed_by: [account]}]`. Metadata search (`metadata.Searcher`, AniList), not only the library. Outbound. |
| `get_series` | `series_id` | Titles, format, episodes and airing, monitoring, `download` (the series' choice), the episodes by state (`present`, `in_flight`, `wanted`, `skipped`, `removed`, `unavailable`, as ranges), `held` (gate and reason), `next` (the series page's "Next:" sentence), `lists` (account, status, progress), `attention` |
| `list_unmatched` | `kind?: folder \| file`, `limit?`, `cursor?` | Library folders no series is mapped to (suggestion, candidates, notes, some file names) and unknown files in mapped folders. Paged. |
| `list_unidentified` | `limit?`, `cursor?` | Names of the releases of the last 2 days that matched no show: `[{name, season?, part?, count, releases: [{infohash, title}], candidates: [{series_id, title, confidence}], notes}]`, the best guess first. Paged. |
| `show_layout` | `series_id` | The series' franchise in the Jellyfin layout: per series `mapping {show_title, season, episode_offset, source}` and `files [{path, parsed_season, episode, group, resolution, target, in_place, skip_reason}]`, and `layout_on`. |
| `list_wanted` | `series_id?`, `limit?`, `cursor?` | `[{series, episodes, ranges, held: [{gate, reason, ranges}]}]` |
| `list_downloads` | `state?`, `limit?`, `cursor?` | `[{id, series, episodes, state, progress?, added_at, finished_at, error}]` |
| `list_approvals` | `status?` (default `pending`), `limit?`, `cursor?` | `[{id, series, release, group, resolution, size, episodes, reasons, created_by, expires_at}]` |
| `get_calendar` | `from?`, `to?` (default now−1d to now+7d, at most 6 weeks) | `[{date, series, episode, state, source}]` |
| `explain` | `series_id`, `episode?`, `infohash?` | Why an episode is or is not downloaded: its ledger state, the gates that hold it, and the latest decisions about releases for it (verdict, reasons, run), in plain sentences plus the records |
| `get_settings` | – | `mode`, the download preset and per-day cap, the quality preset, the language preferences, `connections: [{group, type, name, state, credentials_set, can_follow?}]` and `diagnostics`. No secrets and no URLs. |

Act (`act`):

| Tool | Input | Output |
|---|---|---|
| `follow_series` | §7.4 | `{series, account, list_status, created (bool), wanted, next_check}` |
| `unfollow_series` | §7.4 | `{series, account, how, still_wanted_by: [account], monitored}` |
| `set_series_download` | `series_id`, `choice: follow \| all_missing \| new_only \| nothing` | `{series, choice, wanted}` |
| `search_releases` | `series_id`, `query?` | The judged manual search, shortened: `[{infohash, title, group, resolution, size, seeders, episodes, verdict, reasons, grabbable, have}]`, at most 30, accepted ones first. Outbound. |
| `plan_download` | `series_id`, `episodes?` (list or range), `infohash?` | The preview of §5.2. Outbound when it searches. |
| `grab` | `preview_id`, `confirm?`, `only?` | `[{infohash, action: queued \| added \| adopted \| skipped \| would-add, approval_id?, error?}]` |
| `approve` | `approval_id` or `all: true` | `{decided: [{id, action}], failed: [{id, error}]}` |
| `reject` | `approval_id` or `all: true` | Same shape as `approve`. |
| `ignore_episode` | `series_id`, `episodes`, `how: skip \| block \| redownload`, `confirm?` | `{series, changed, episodes}`. `all` is not offered. Whole-series ignores stay in the UI. |
| `fix_match` | `series_id`, `problem: folder \| name \| unidentified \| release`, then the matching fields: `folder` (library-relative) or `clear`, `title`, `infohash`/`prefix` (for `release` with `other_series_id`) | `{series, done, next}`. The guided flow. |
| `add_library_series` | `anilist_id` | The series, unmonitored: no list write, nothing downloaded; one already in the catalog is returned unchanged. For a show only in the library. Outbound. |
| `set_show_mapping` | `series_id`, `show_title`, `season?` (0 = specials, 1..99, omitted for a movie), `episode_offset?`; or `reset: true` | `{series_id, mapping}`. Sets the mapping by hand (`manual`); `reset` clears it and derives it again. |
| `reorganise` | `series_ids` (preview) or `preview_id` (apply) | Two steps like `grab`: the preview has the moves of `layout.Plan`, the skips with reasons and a `preview_id` (15 minutes, bound to the token, used once); apply re-plans and refuses when the plan or a file changed. Refused while `organise.layout` is off. |
| `run_now` | `dry_run?`, `scan_only?` | `{accepted, kind, dry_run}`, or "a check is running". `scan_only` runs only the library scan (kind `scan`). Outbound. |

Admin (`admin`):

| Tool | Input | Output |
|---|---|---|
| `set_download_preset` | `preset: all_missing \| new_only \| keep_pace`, `per_day?` | `{preset, per_day, would_look_for: {episodes, series}}` |
| `set_quality_preset` | `preset: best \| 1080p \| small` (the names of the quality presets) | `{preset}` |
| `set_language` | `audio: sub \| dual \| dub`, `hardsub?: allow \| avoid \| reject` | `{effective}`. The default-tier part of Settings → Quality. |
| `set_mode` | `mode`, `confirm?` | `{mode, previous}`, or `{needs_confirm: true, effect}` (§5.3) |
| `list_connections` | – | The Connections cards: `[{group, type, name, state, credentials: [{key, label, set, source, read_only}], settings: {…without secrets}, can_follow?, follow_target?}]`, plus the integrations that can be added: `not_configured: [{type, title, note, fields: [{key, label, required}], page}]` |
| `test_connection` | `group` | `{group, failed, results: [{name, status, detail, hint}]}`. Outbound. |
| `set_credential` | `key`, `value` | The credential's status. **Never the value.** `anilist.token` is checked with `Viewer` first, as in the API. |
| `clear_credential` | `key` | The status. |
| `add_connection` | `group`, `name`, `settings` (for example `qbittorrent_url`, `qbittorrent_username`, `anilist_client_id`, or a type's declared `fields`) | qBittorrent's and AniList's connection settings are stored as `PATCH /api/credentials` does. A type with the generic form is added with its declared fields, or a configured one's fields are changed, through the form's save; a refused value is a 400 naming the field. For a type with a form of its own, `{configured: false, note}` names the Settings page to add it on. |
| `set_follow_target` | `account` | `{account}` (§7.3) |
| `set_diagnostics` | `on` | `{diagnostics}` |
| `create_token`, `revoke_token` | **Not offered.** An agent cannot mint itself a wider token. Tokens are made in the CLI or the UI. | – |

That is 9 read, 11 act and 11 admin tools. The acceptance criterion "an agent can take a fresh install through the setup
the wizard does, except the admin password" works with the admin tools:

- connections and credentials through `add_connection` and `set_credential`;
- the library folder stays a config-file setting, so the agent reports the line to add;
- what to download through `set_download_preset`;
- the mode through `set_mode`.

### 8.3 Notes on single tools

- **`search_catalog` versus `search_releases`:** the first finds a *show* (metadata), the second
  finds *torrents* for a show in the library. An agent following "download Frieren season 2" calls
  `search_catalog`, `follow_series`, and then `plan_download` and `grab` (or waits for the next check).
- **`explain`** reads the decisions log, which is kept for the last 2 days, and the gates. For an episode
  with no decision, it says what is missing: "no release found in the last search", "held by the
  air-date window until …".
- **`fix_match`** never merges series. Merging and detaching IDs stay in the UI and the API (act).
  This keeps the tool's choices small enough to describe.

### 8.4 Resources

| URI | Scope | Content |
|---|---|---|
| `mimamori://docs/options` | read | `docs/OPTIONS.md`, embedded at build time (`text/markdown`). A `docs/embed.go` package embeds it, because `go:embed` cannot reach a parent directory. |
| `mimamori://settings` | read | The `get_settings` output as JSON. |
| `mimamori://activity` | read | The calling token's own latest 50 audit entries. With `admin`, everyone's. |

### 8.5 Prompts

| Name | Arguments | What it asks the model to do |
|---|---|---|
| `setup` | – | Read `get_status` (`setup.missing`) and `list_connections`, then walk the missing steps with the admin tools, in the wizard's order. Confirm before `set_mode` to `auto`, and say what cannot be done without the config file or the admin password. |
| `why_not_downloaded` | `series` (title or ID), `episode?` | Find the series (`search_catalog` or `get_series`), then `explain`, and answer in two or three sentences with the one action that would fix it. |
| `catch_up` | `series` (title or ID) | Follow the series if needed, `plan_download` the missing episodes, show the preview, and `grab` only after the user agrees. |
| `match_library` | `limit?` (default 10) | `list_unmatched`, then per item `search_catalog` with several titles, compare with `get_series`, and when exactly one show fits `add_library_series` (if new) and `fix_match`; skip and report when unsure; end with `run_now scan_only` and `list_unmatched`. |
| `match_releases` | `limit?` (default 20) | `list_wanted`, then `list_unidentified`; for a name that can be a show with missing episodes `get_series` or `search_catalog`, and when exactly one fits `fix_match` (`name`, or `unidentified` for one release); skip and report when unsure. |
| `normalize_library` | `limit?` (default 5) | Per franchise with layout problems `show_layout`, `set_show_mapping` where the rules got it wrong (split cours, recaps, absolute numbering), a `reorganise` preview shown to the user, and the apply only after they agree; skip and report what is unclear. |

## 9. Consequences

- **Agents get a narrow, attributable door.** Every agent action goes through a named token with a
  scope, the same rules, gates and approval mode as the UI, and an audit row. Revoking the token
  closes the door.
- **A token's manual grab in mode `approve` is queued,** where a person's is added (§5.1). API.md
  says so.
- **Toolchain:** Go 1.27.4 or newer (§1).
- **Schema:** `api_tokens.scope`, `approvals.created_by` and `audit_log`. One option: `[api] mcp`.
- **Every tool has a JSON API route** (§3.2). The OpenAPI document describes them with their scopes.
- **Known limit:** an `act` token can approve the picks of runs. In approve mode, that is the point of
  giving an agent `act`. An owner who wants every download approved by a person gives the agent `read`
  only.

