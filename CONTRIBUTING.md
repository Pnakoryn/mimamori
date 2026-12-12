# Contributing

Thanks for looking at mimamori. The project is licensed under
[GPL-3.0-or-later](LICENSE). Design lives in [docs/DESIGN.md](docs/DESIGN.md). Work is tracked as
[GitHub issues](https://github.com/Pnakoryn/mimamori/issues).

Want to add a service (a list, a metadata database, a torrent site, a download client)?
Start with [docs/ADAPTERS.md](docs/ADAPTERS.md): the interfaces, the registry, credentials,
the contract tests and a walkthrough with a compiled example.

## Picking up work

1. Pick the lowest-numbered open issue whose dependencies are closed. Check the
   `Depends on` section in the issue body.
2. Look at its `model/*` label (see below) and implement it with that tier in mind. If the
   work turns out harder or easier than labelled, say so on the issue.
3. Create a branch off `main` named `<issue#>-short-slug`, for example
   `5-license-contributing`. One branch per issue.
4. Open a pull request to `main`. The PR body must contain `Closes #<issue#>` so the issue
   closes on merge.

## Labels

| Label | Meaning |
|---|---|
| `model/local` | Default tier: the local agents. Well-specified, routine or mechanical work with a low expected error rate. |
| `model/sonnet` | Escalation: the planner judged the complexity or likelihood of error outrun the local agents; still well-specified work against a documented API or spec. |
| `model/opus` | Highest escalation: ambiguous design, novel algorithms, heavy edge cases or cross-cutting integration. |
| `type/feature` | New functionality. |
| `type/docs` | Documentation. |
| `type/chore` | Tooling, build, housekeeping. |
| `type/spike` | Time-boxed investigation that ends in a decision. |
| `priority/high` | On the critical path to the MVP. |
| `priority/medium` | Needed for a complete v1. |
| `priority/low` | Nice to have. |
| `area/anilist` | AniList integration. |
| `area/client` | Download client (qBittorrent). |
| `area/core` | Skeleton, config, store, orchestrator. |
| `area/deploy` | Packaging, LXC, CI, releases. |
| `area/library` | Library scanning and folder mapping. |
| `area/planner` | Wanted, rules, planning, dispatch. |
| `area/recognition` | Parsing, normalisation, identification. |
| `area/source` | Release sources (nyaa.si, ...). |
| `area/web` | HTTP API and web UI. |

`model/*` says which model tier should implement the issue. `model/local` is the default;
the planner picks `model/sonnet` or `model/opus` only when it expects the local agents to
struggle, because of high complexity or a high likelihood of error. `type/*`, `priority/*`
and `area/*` are for filtering.

## Commit messages

Use [Conventional Commits](https://www.conventionalcommits.org/):

```
<type>(<optional scope>): <short summary in the imperative>
```

Common types: `feat`, `fix`, `docs`, `chore`, `refactor`, `test`, `ci`, `build`. Keep the
summary short and lower-case after the colon, for example `docs: add licence and contributing guide`.

## Design changes

If a change alters a design decision, update [docs/DESIGN.md](docs/DESIGN.md) in the same
pull request, and add a decision record: one new file in [docs/decisions/](docs/decisions/)
(`YYYY-MM-DD-<issue>-<slug>.md`, see its README). Never append to a shared list: parallel PRs
would conflict there.

`make lint-docs` (Vale, own style in `.vale/`) checks `docs/` and `README.md`. Before merging a
branch that edits design docs, run the `semantic-review` skill (`.apm/skills/semantic-review/SKILL.md`)
on it. `harness update` deploys it to `.claude/skills/` with the harness skills.

## Source headers

Every Go file starts with the SPDX identifier, followed by a blank line and the usual
package comment or `package` line:

```go
// SPDX-License-Identifier: GPL-3.0-or-later

// Package example does something useful.
package example
```

## Clean-room rule

Recognition logic is re-derived from Taiga (GPLv3). Reimplement the ideas in Go; do not copy
code from Taiga or from any other project whose licence is incompatible with GPL-3.0-or-later.

## Before you open a PR

```sh
make test
make lint   # golangci-lint v2 (.golangci.yml), ast-grep 0.44.1 rules (lint/ast-grep/), migration check
make build
```

To try UI changes, `make dev` runs a throwaway local instance on `http://127.0.0.1:8099`: loopback
only, no login, dry run, with demo data (series, covers, downloads, approvals, runs) and a fake
library under `./.dev/`; it makes no request to any other host. `make dev-reset` starts over.
`make ui-check` runs the browser checks of every page (overflow on a phone, console errors,
axe-core); it runs on a developer machine, not in CI, until the runner has a browser. Setup and
what it checks: [docs/UI.md](docs/UI.md) ("Checks").

## Review checklist

A reviewer (human or agent) checks every PR for these:

- **Keep it simple.** A new option, layer or integration needs a reason a single user on a home
  server has. "Someone might want it" is not one. Prefer a good default to a setting, and a setting in
  the UI to one in the config file ([ADR 0006](docs/adr/0006-simple-to-run.md) §10).
- **One home per setting.** A new setting is stored in the database and set in the UI. Only the
  bootstrap keys (`data_dir`, `listen`, `auth.mode`) and secrets come from the file or `MIMAMORI_*`.
- **Fails closed.** Security code grants nothing on an unknown or zero value.
- **Docs and decisions.** A changed behaviour updates DESIGN.md and adds one file in
  `docs/decisions/`.

## CI

`.github/workflows/ci.yml` runs on pull requests, on pushes to `main`, nightly and on demand, as
two jobs in parallel after a short path check, on GitHub-hosted `ubuntu-latest` runners.

Every job has a hard `timeout-minutes`: changes 2, check 10, test 15 (30 for the nightly run).
That is about 5× the measured worst case (check 109 s, test 122 s over 100
runs), so only a runaway job such as a hung test trips it. Raise one only with a measured reason.

- **changes:** on a pull request that changes only Markdown files, skips check and test (they
  report success). A Markdown file Go code embeds or reads (`go:embed`, `ReadFile`: docs/OPTIONS.md,
  docs/AGENTS.md, docs/UI.md), a file under `testdata` or any other file runs both;
- **check:** `go vet`, golangci-lint, shellcheck, the cross builds and a hadolint lint of the
  Dockerfile (the real image build is a host step of the release checklist in docs/DEPLOY.md, so a
  green CI does not prove the image builds);
- **test:** on a pull request `make test` (no race detector, several times faster); on push to
  `main`, nightly and on demand the whole suite under `-race` (`make test-race`), so a data race
  shows on `main` minutes after the merge and again every night.

A new push to a pull request cancels that pull request's earlier run (`concurrency`); runs on
`main`, nightly and manual runs are never cancelled. `release-tag.yml` starts only for a push to
`main` that changes `CHANGELOG.md`, which every release PR does.

Every workflow sets `permissions: contents: read` at the top; a job that needs more (the release:
`contents`, `actions` and `packages` write) asks for it itself.

**Running it locally.** `make lint-ci` runs zizmor over `.github/workflows/*.yml` with
`.github/zizmor.yml` (offline, well under a second). It fails on a `uses:` that is not pinned to a
commit hash (`unpinned-uses`, policy `hash-pin`), on missing or too broad `permissions:` and on a
`pull_request_target` trigger (`dangerous-triggers`). Pin a new action with
`git ls-remote https://github.com/<owner>/<action>.git refs/tags/<tag>` and put the tag in a comment.
Install with `sudo pacman -S --needed zizmor act`. To run the `check` job:

```sh
act -W .github/workflows/ci.yml -j check
```

act does not cover the Actions cache (every run starts cold) or repository secrets (pass them with
`-s NAME=value` or `--secret-file`). It is a syntax and step-order check, not proof the job passes on
GitHub.

**Caches.** `actions/setup-go` keeps the Go build, module and test result caches in the GitHub
Actions cache, keyed by `go.sum`, and `golangci-lint-action` keeps golangci-lint's cache there.
Entries a pull request saves are visible to that pull request only, so a PR job can never plant
build-cache entries that main's CI then uses. Everything in them is keyed by content, so a stale entry
is never used, only missed. GitHub evicts entries unused for seven days and bounds the repository's
cache size itself.

**Only what changed is tested.** `go test` reuses a package's cached result when its test
binary is identical and every file and directory its tests read has the same size and mtime.
The test binary covers the package and everything it imports, so a change reruns the
changed package and every package that depends on it, and nothing else. A change that
leaves the compiled code the same, such as a comment, reruns nothing. Environment variables
the tests read are part of the key too. A checkout would give every file a new mtime, so
`scripts/ci-content-mtimes.sh` first sets each tracked file and directory's mtime from its git
object hash: same content, same time. The nightly run and manual runs pass
`TESTFLAGS=-count=1` and run everything uncached.

One package reruns every time: `internal/web`. Its connection checks resolve adapter
credentials from goroutines running in parallel. The environment lookups therefore happen in
a different order from run to run, and Go treats the order of the lookups as part of the
key. Check with `GODEBUG=gocachetest=1 go test ./pkg/` and `-test.testlogfile` when another
package stops caching. Locally, `make test-race TESTFLAGS=-count=1`
does the same.

**Test fixtures.** Two shared costs were most of the suite's time under `-race`:

- Migrating a fresh database per test. Use `storetest.Dir(t)` (or `storetest.Seed`) from
  `internal/store/storetest` instead of `t.TempDir()` for a store's data directory. It
  migrates once per test binary and copies the result.
- Building a recognition engine per test. Title normalisation is memoised (`titleForms` in
  `internal/recognition/normalize.go`), and its rules skip their regular expressions when a
  literal they need is missing. `TestApplyRulesMatchesReference` and
  `FuzzApplyRulesMatchesReference` keep that identical to the unguarded rules.

**Writing fast tests.** `make test` takes well under 30 s; keep every test under 1 s:

- Open stores on `storetest.Dir(t)` (in `internal/store` itself `openTemp`); only the
  migration tests migrate from scratch.
- Call `t.Parallel()` first in a test (and in its subtests) unless it writes package-level
  state (test hooks such as `clock`, `subspleaseURL`) or uses `t.Setenv`, which panics in a
  parallel test. `internal/web` runs its tests in parallel; `newEnv` and `newAuthEnv` give
  each its own server and store.
- Make every wait injectable: a timeout, back-off, grace or poll interval comes from an
  option or a test hook with a short value in tests (the production default unchanged), or
  a fake clock where the code has `Now`. A dead address is a closed local listener (it
  refuses at once), not `127.0.0.1:1` or a remote address.
- No `time.Sleep` in tests: wait on a channel or poll a condition with a deadline.
- A web server parses its page templates once per process and builds the MCP tool schemas
  on the first `/mcp` call, so `internal/web` peaks at about 1.5 GB instead of 16 GB.
  Keep per-server setup lazy or shared the same way. Check a package's peak with
  `go test -c -o /tmp/x/web.test ./internal/web && (cd internal/web && /tmp/x/web.test)`
  under `systemd-run --user --scope -p MemoryMax=2G`.
- Find slow tests with `go test -count=1 -json ./... | jq -r 'select(.Test and .Action=="pass" and .Elapsed>1) | "\(.Elapsed) \(.Test)"'`.

## Live integration tests

The offline suite cannot catch a wrong URL, a changed API or a broken credential, so
`internal/live` holds tests (build tag `live`, never run by `go test ./...` or CI on PRs) that
talk to the real services. Each check skips, with a reason, when its settings are missing; with
nothing configured the whole run skips and exits 0.

```sh
cp .env.e2e.example .env.e2e   # git-ignored; fill in what you want to test
make test-live                 # = scripts/e2e-live.sh, prints a PASS/SKIP/FAIL table
```

Settings come from `.env.e2e` (sourced by bash, so quote odd values) or the environment. Any
secret can be given as `NAME_FILE=/path` instead. Secrets are masked in all output, and the
report fails the run if one still shows up.

| Check | Variables | What it does |
|---|---|---|
| AniList | `E2E_ANILIST_TOKEN` | `Viewer`, one `MediaListCollection` page, rate-limit header, token expiry (warns under 14 days, fails when expired). Read-only. |
| qBittorrent | `E2E_QBIT_URL`, `E2E_QBIT_USER`, `E2E_QBIT_PASSWORD`, `E2E_QBIT_PATH_MAP` (or `E2E_QBIT_SAVE_PATH`) | Login, versions, creates category `mimamori-e2e`, adds self-generated torrents without trackers (tag and category `mimamori-e2e`, save path `<library>/_mimamori-e2e` via `path_map`), each removed with its data: a raw upload with only `paused`/`stopped` (logs the states qBittorrent reports, fails only if anything transferred), then a stopped add of the `.torrent` file and of a magnet through the client (must come back listed stopped and stay so, at the mapped path). Other torrents are never touched. The category is left behind (the client cannot delete categories). |
| Library over SMB | `E2E_SMB_SHARE` (`//host/share`), `E2E_SMB_USER`, `E2E_SMB_PASSWORD`, `E2E_SMB_LIBRARY` | Lists the library root (read-only), then writes, reads back, renames and deletes a probe inside `<library>/_mimamori-e2e/` and removes that folder. |
| Library on disk | `E2E_LIBRARY_ROOT` | The same probe on a plain directory, for runs inside the CT. |
| Sources | `E2E_SOURCES=1` (optional `E2E_NYAA_URL`, `E2E_ANIMETOSHO_URL`) | One query each to nyaa and AnimeTosho; checks the feed parses into releases with title, info hash, link, size and date. |

Cleanup always runs (`t.Cleanup`) and a leftover fails the run. If a run is killed, the next
one removes what it left (only items named `mimamori-e2e*` or inside `_mimamori-e2e/`).

The SMB check uses the pure-Go client `github.com/hirochachacha/go-smb2` (BSD-2-Clause) rather
than `smbclient`: no mount privileges, no extra package on the runner or a Windows dev machine,
real errors instead of scraped output. The cost is one more module in `go.mod`.

### Smoke test of the deployed instance

`mimamori smoke --quick` checks the running service, so a wrong qBittorrent password, an expired
AniList token or an unreachable NAS shows up after a deploy, not when a download is missing. It checks `/healthz`, `/api/status` (version,
the newest run of each kind not failed, scheduler has upcoming jobs) and `/api/doctor` (no check
failed; a WARN or SKIP fails unless allowed).

1. Create a token named `smoke` with scope `admin` under **API tokens and agent access** on Settings, System (`/settings/system`) of the instance
   (it is shown once, only its hash is stored).
2. Run `mimamori smoke --quick --token-file ~/smoke.token http://192.0.2.23:8085`.

Revoke the token on the same page.

`mimamori smoke <url>` is the functional suite on top of it: list handling against AniList,
the library against a baseline kept on the runner, the sanity of a dry plan, a download canary that reaches
qBittorrent stopped and is removed again, and that the suite leaves no trace. It uses the same token
(`SMOKE_TOKEN` or `SMOKE_TOKEN_FILE`) and never changes the mode; see
[docs/DEPLOY.md](docs/DEPLOY.md#functional-smoke-suite). Its checks are unit-tested in `internal/smoke`, and
`cmd/mimamori/smoke_test.go` runs it against a real `serve` with fakes, including an injected
regression that must fail the plan check.

