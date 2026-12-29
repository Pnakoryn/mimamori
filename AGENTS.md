# mimamori

Self-hosted, headless take on Taiga's torrent auto-download: AniList list → library scan → nyaa.si search → qBittorrent.
Go 1.27.4+, CGO-free SQLite, single binary (`mimamori`) for an LXC or a container. Read `docs/DESIGN.md` before changing behaviour.

## Workflow
- Work is tracked in GitHub issues: `https://github.com/Pnakoryn/mimamori/issues`. Never print a token or put it in a shell command or URL.
- Only start an issue once the issues it depends on are closed.
- The `model/*` label says which tier should implement the issue: `local`, `sonnet` or `opus`. `local` (the local agents) is the default; use `sonnet`/`opus` only when the planner judges the issue's complexity and likelihood of error warrant a stronger hosted model. If the work turns out harder or easier than labelled, say so on the issue.
- One branch per issue, `<issue#>-short-slug`, off `main`. The PR body contains `Closes #<issue#>`.
- Local UI instance: `make dev`. UI tokens, shared patterns (confirmation, empty state, buttons, form errors) and the browser support (evergreen only: current Chrome, Firefox, Safari): `docs/UI.md`.
- Agent-ready issues follow `.github/ISSUE_TEMPLATE/agent-task.md` (`### Do`, `### Done when`, `### Depends on`, a `model/*` label). The checks an issue must pass: `make build && make test && make lint && make lint-ci && make shellcheck` (plus `make ui-check` for UI changes).
- Conventional Commit messages. Update `docs/DESIGN.md` in the same PR when a design decision changes, and add one new file in `docs/decisions/` (`YYYY-MM-DD-<issue>-<slug>.md`). Never append to a shared list: that was the main source of merge conflicts.
- Recognition logic is re-derived from Taiga (GPLv3). Reimplement the ideas, never copy its code.

## Code conventions
Each rule is a mistake an agent made here. `make lint` enforces the mechanical ones (ast-grep rules in `lint/ast-grep/`, `scripts/check-migrations.sh`: SQL double quotes, `== "true"` query parsing, hand-rolled `slices.Contains`, edited migrations).
- Reading: don't read `docs/*.md`, `CONTRIBUTING.md` or whole `*_test.go` files; `grep -n`, then read line ranges. Long files fill a small context and get compacted away.
- Go `flag` stops at the first positional: a flag after it stays in `fs.Args()` (parse it there or reject it). `fs.Args()` never holds the subcommand; don't strip it.
- Security code fails closed: an unknown or zero value (scope, mode, role) grants nothing. No unused helpers, least of all ones with a permissive default.
- Use the standard library (`strings.Contains`, `slices.Contains`); don't hand-roll helpers, also not in tests.
- Tests go in `<file>_test.go` next to the code; reuse the package's helpers (`openTemp`, `newAuthEnv`, `overridesFixture`/`runCmd`, `mainOf`); list them with `grep -n '^func [a-z]' internal/<pkg>/*_test.go` before writing one. A page test that a text is absent checks `mainOf(t, body)`: the shared nav and footer link every section (Diagnostics too) on every page.
- A migration takes the next free number in `internal/store/migrations/` and bumps the `schema_migrations` count in `TestMigrationExternalIDsFromV024` (`internal/store/ids_test.go`).
- A new column or table that refers to a series also goes into `seriesRefs` (`internal/store/ids_test.go`) and `MergeSeries` (`internal/store/merge.go`); `TestMergeCoversEverySeriesColumn` fails otherwise.
- A partial two pages use goes in an `internal/web/ui/templates/_*.html` file: each page is parsed with those plus its own file, so a `define` in a page's file is invisible to the other pages.
- Tests that go through `web.Server` (`newEnv`, `newAuthEnv`, the fake download client) stay in `internal/web`: the helpers are unexported, so moving code into a subpackage moves only its unit tests. `newEnv` seeds two monitored series without external IDs: Bocchi (id 130003) and Frieren (id 154587), and is dry run (`config.Defaults()`): a test that expects calls to the fake client switches that off.
- A new `/api` route gets a row in `internal/web/scope_matrix_test.go` (`TestScopeTableComplete` fails otherwise).
- A changed command, flag or default: `git grep` the docs, scripts and workflows for it and update every use.

## Commands
- `make build`: static binary `./mimamori` with version/commit/date injected via ldflags.
- `make test`: `go test ./...`.
- `make lint`: `golangci-lint run ./...` (golangci-lint v2, config in `.golangci.yml`).
- `golangci-lint fmt <files>`: gofmt plus goimports (adds missing imports, drops unused ones). Use it after moving code between packages; don't install `goimports`.
- Scratch files in agent runs: a new `mktemp -d` under `/tmp` (writable in the sandbox). `rm -rf` is denied by the permission rules, so make a fresh directory instead of deleting one.
- `make dev`: throwaway local instance on `http://127.0.0.1:8099` (loopback, no login, dry run, data under `./.dev/`). Built with the tag `dev`, the only build that serves `/styleguide` (every token and component).
- `make ui-check`: the browser check (Playwright + axe-core in Chromium: every page, both themes, 390-1280 px) against a throwaway dev instance; the script runs `npm ci` in `tools/ui-check` itself when the dependencies are missing. It runs in the loop sandbox and is what "check in a browser" means in an issue: quote its last line (`ui-check: ... 0 findings`) in your SUMMARY. For a check it doesn't do (an element's size, a dialog), write a one-off script with `launch()` from `tools/ui-check/browser.mjs`: docs/UI.md, "One-off browser checks". Other browsers, throttling and judging a look are host steps.
- `make cross`: `CGO_ENABLED=0` linux amd64 + arm64 binaries in `dist/`.
- `make run`: `go run ./cmd/mimamori serve`.

<!-- harness:start -->
## Loop config
`.loop/config.json` is generated: edit `.harness/overlay/.loop/config.json`, then `harness update`; the fields: agent-loop `loop/README.md`.

## Work packets
Work packets: Beads; rules in `.beads/PRIME.md` (injected at session start in Claude Code; read it yourself in other agents).
<!-- harness:end -->
