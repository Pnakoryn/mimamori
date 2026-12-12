# ADR 0004: UI tiers, diagnostics, `/api/debug` and information architecture

- **Status:** accepted

## Context

A tool like this tends to show the engine more than the result: why it did something (decisions,
query budgets, gate chains, IDs), with every tuning constant editable, and no onboarding. A household
needs something else: is anything waiting for me, what happens next, fix this, change what and how it
downloads.

The decision: one UI, simple by default, with the engine's explanations and editors in a separate
diagnostics section; plain server-rendered templates plus HTMX; nothing a user needs is only in the
API. This ADR sets the rules: which page and section belongs to which tier, what lives under
`/api/debug`, the navigation, what "set up" means, and how options are tiered.

## Decisions

### 1. Two UI tiers: default and diagnostics

Every page, page section and UI form route is in exactly one tier:

- **Default:** what a household needs to get its shows: is anything waiting for me, what
  happens next, fix this, change what and how it downloads.
- **Diagnostics:** why the engine did something, and the editors of the engine's internals
  (rules, gate chain, pins, aliases, IDs).

The tier is a property of the UI only. The JSON API is complete (§3), and the CLI keeps the
operator tools (corpus export, pin, alias, secrets, smoke, backup).

Rejected: a build tag or a second frontend (two UIs drift, and a build without diagnostics cannot be
debugged while the tool runs unattended); a switch that hides diagnostics (it hides pages exactly
when something goes wrong, see ADR 0006 §8); a per-cookie switch (invisible state that makes two
people see different UIs of the same instance).

### 2. Diagnostics

The diagnostics pages are always served. They have no entry in the main nav: the footer links
"Diagnostics" to `/diagnostics`, a hub page listing them with one line each. Engine details on the
default pages sit in collapsed `<details>`, so a default page reads as plain words until opened.

**The diagnostics pages** (all `GET` routes and their form `POST`s unless noted):

| Page | Routes |
|---|---|
| Diagnostics hub | `GET /diagnostics` |
| Doctor (full checks with details and rate-limit numbers) | `GET /doctor` |
| Runs, with the run charts | `GET /runs` |
| Run detail (steps, decisions) | `GET /runs/{id}` |
| Plan (preview with query budget, per-query decisions) | `GET /plan`, `GET /plan/panel`, `POST /plan/preview` (but not `POST /plan/run`, §4) |
| Rules editor | `GET /rules`, `GET /rules/new`, `POST /rules`, `GET`/`POST /rules/{id}`, `POST /rules/{id}/enable`, `/move`, `/delete` |
| Group priority, full editor (global and per series, series overrides) | `GET /groups`, `POST /groups/add`, `/remove`, `/move`, `/order`, `/clear`, `/media`, `/media/clear` |
| Download gates chain editor ("Custom") | `GET`/`POST /settings/gates`, `POST /settings/gates/reset` |
| Pin an unidentified release | `GET`/`POST /releases/pin` |

**Diagnostics sections of default pages** (collapsed):

| Page | Sections |
|---|---|
| Dashboard | the runs table (kinds, IDs, dry badges); unidentified releases; ID conflicts that do **not** hold planning |
| Series detail | held back by the download gates; the per-gate override form; library folder editor; titles and aliases; pins; IDs (and `POST /series/{id}/ids/detach`); latest decisions; the links to this series' group priority and language and format; ID conflicts that do not hold planning |
| Search releases | the "Why" column's rule and score details beyond a one-line verdict; "Requests sent"; pin from a result (`POST /series/{id}/search/pin`) |
| Calendar | the "Date from" column |
| Settings, Lists and the other connection pages | the credentials' recent changes (audit); raw doctor check details and rate-limit numbers per card |

The download canary and corpus export have no UI; they are API/CLI (`/api/debug/canary`,
`mimamori smoke`, the corpus tool). Alias and pin *data* are editable by the CLI and the API too.

### 3. `/api/debug`

**Rule.** An endpoint lives under `/api/debug/` when it explains engine internals or runs an
operator test against outside systems, *and* nothing a user needs to keep the instance working
or to undo their own changes depends on it. Endpoints that write user data (aliases, pins, IDs,
merges, conflicts, rules, groups, gates, media preferences, credentials) are in the main API
even when their UI is in diagnostics. The diagnostics pages call Go functions, not `/api/debug`.

`/api/debug/*` is always served and needs admin scope:

| Path | Used by |
|---|---|
| `GET`/`POST /api/debug/plan` | smoke suite (`internal/smoke/smoke.go`, the plan check) |
| `GET /api/debug/decisions` | smoke suite (decisions of the preview run) |
| `POST /api/debug/canary` | smoke suite (canary) |

Everything else is in the main API, in particular `/api/doctor` and `/api/status` (health, used by
`doctor --json`, whose output has the same structure), `/api/runs` (activity, and `POST /api/runs` is
"check now"), `/api/library/problems`, and `/healthz`, which keeps its conventional path. A new
debug-only endpoint (for example an effective-config dump) goes under `/api/debug/`.

The smoke suite reports its plan, decisions and canary checks as **failed**, not skipped, when the
instance does not answer them, so a deploy that silently lost its canary is visible; `--no-canary`
skips the canary on purpose.

### 4. Information architecture

**Main nav: few entries, each a question a household asks** (`navItems` in `internal/web/ui.go`).

| Entry | Path | Note |
|---|---|---|
| Dashboard | `/` | needs me / what happens next / health |
| Series | `/series` | |
| Downloads | `/downloads` | what is downloading and what was downloaded |
| Calendar | `/calendar` | cheap, read-only |
| Season | `/season` | the upcoming season |
| Approvals | `/approvals` | only in approve mode or while picks wait |
| Settings | `/settings` | subnav below |

Runs, Plan, Doctor, Rules and Groups are not in the nav. Diagnostics adds no nav entry (§2).

**Settings subnav: nine tabs in two groups.** The tabs are drawn from `settingsTabs`
(`internal/web/settings_tabs.go`) as two `.subnav` rows, each led by its group's name and labelled
"Settings: Connections" and "Settings: Behaviour"; Quality has its second row (Presets, Group
priority, Rules).

| Group | Tab | Path | Holds |
|---|---|---|---|
| Connections | Overview | `/settings` | the page "Settings" opens: one status row per service with its last test, "Test" and a link to its page, "Run all checks" |
| Connections | Lists | `/settings/lists` | list accounts, follow target, list statuses, household progress, "Sync now" |
| Connections | Download client | `/settings/client` | qBittorrent or the built-in client |
| Connections | Release sources | `/settings/sources` | nyaa, SubsPlease, AnimeTosho, Torznab, one panel each |
| Connections | Library | `/settings/library` | library and download folders, folder name pattern, free space, organise, media server |
| Connections | Notifications | `/settings/notifications` | channels and events |
| Behaviour | What to download | `/settings/downloads` | the mode (dry run / approve / auto) on top, then the preset question and the cap; "Custom" links to the gate chain editor; wanted episodes and `approval.expire` |
| Behaviour | Quality | `/settings/quality` | the quality preset, the preferred groups as one ordered list, one language choice, quality upgrades; "Custom" links to the rules and group editors |
| Behaviour | System | `/settings/system` | this service, login and password, API tokens, backup, intervals, restart, audit, "Run the setup again" |

**Where things live.** The Dashboard's "Check now" posts to `POST /plan/run`. ID conflicts that hold
planning are a "Needs you" item on the Dashboard; the others are in the series page's diagnostics. A
wrong folder match is fixed with a guided "fix a wrong match" on the series page (default); the
folder editor itself is diagnostics. The series page's "Download for this series" choice is default,
the per-gate form diagnostics. `GET /torrents` lists the built-in client's torrents (404 with an
external client), linked from the Dashboard.

The download client card is whichever client the configuration names: `[qbittorrent]`, or a
`[client]` table (`type = "transmission"`, `type = "deluge"`). These clients add no UI routes of their
own: their credentials come from the adapter declarations. Several list accounts (`[[lists]]` with
more than one instance) add no routes either: each list instance gets its own card, with its own
credentials and connect button. `[household] progress` (how the accounts' progress combines) is on
What to download, shown only when more than one list account is configured.

A route that a default-tier flow posts to is default even when the form it comes from is in
diagnostics (for example `POST /series/{id}/folder`).

### 5. First run

**What "set up" means.** An instance is *ready* when all of these hold. They are cheap, local
facts, checked without a network call; the live tests are the wizard's and the doctor's job:

1. **Admin access:** `auth.mode = "password"` with a password set, or `auth.mode = "none"` (chosen
   in the file on purpose).
2. **A list:** at least one enabled list instance (`[[lists]]`, or the single-section `[anilist]`)
   whose required credentials are present (any origin: file, environment, secret store).
3. **A download client:** the configured client has its address and its required credentials.
4. **A library:** `library_root` is set and is a readable directory.

`base_url`, the path mapping, the mode and what to download are not required: they have
defaults or are only needed for some setups, and the doctor reports what is wrong with them.

**Latched.** The first time the instance is ready (checked at startup and after every change of
a setting or credential), `setup.completed_at` is stored in the settings table. After that,
setup is complete for good: a later breakage (an expired token) is a health problem shown on the
Dashboard and by the doctor, and runs degrade. It never sends the user back to the wizard and never
stops downloads.

**Before the latch:**

- the Dashboard shows "Finish setup" with the missing pieces and a link to `/setup`, instead of
  "0 series" and runs;
- the scheduler starts no job, so no run reports "ok" while nothing is connected; `POST /api/runs`,
  `POST /api/debug/plan` and `POST /plan/run` answer 409 "not set up: …" with the missing pieces;
- `GET /api/status` has `"setup": {"complete": false, "missing": ["list", "client", ...]}`
  (always present, `complete: true` and `missing: []` after the latch).

**The wizard** (`/setup`) is server-driven, one step per request, HTMX only for in-place
tests. Steps: 1. admin password and address, 2. list, 3. download client (the built-in one,
preselected on a fresh install, or an external one through its Connections card),
4. library and a preview scan, 5. what to download, 6. mode (approve proposed). Steps 1 to 4
cover the required pieces; 5 and 6 have defaults and can be skipped. Every step saves through the
same code as Settings, so the wizard adds no second way to store anything. It is reachable
after the latch ("Run the setup again" on Settings, System) and walks the same settings.

`library_root` is a runtime setting like `base_url`, so step 4 works without a file.

**Step 1 and the admin password:**

| `auth.mode` | Step 1 |
|---|---|
| `password` (default), password already set | skipped: the user had to log in to get here |
| `password`, no password set | **required:** set the admin password, authorised by a one-time **setup code** (ADR 0006 §2); the browser is logged in afterwards |
| `none` | no password and no setup code; shows that authentication is off and that anyone who can reach the port controls the instance, and how to change `[auth]` in the file |

The wizard and the UI never turn authentication off: a UI that can switch it off is a footgun, and
the file is where `none` is chosen (ADR 0006 §3.1).

Rejected: *first visitor sets the password* (a window in which anyone on the network can take the
instance, and the install may sit on a shared LAN for hours before its owner opens it);
*the CLI password is mandatory* (the UI is a blank page until the user finds the CLI);
*a default password* (never changed in practice).

### 6. Option tiers

Every option gets one tier. The rule, asked in this order:

1. **Essential:** the setup is broken or does the wrong thing for this household unless the user
   decides it, and the user can answer it in their own terms without knowing the engine. Shown in
   Settings (and in the wizard when it is one of the required pieces). Examples: list account,
   download client address, library folder, mode, what to download, quality preset, the cap.
2. **Advanced:** some setups have a real reason to change it, its effect fits in one sentence in
   the user's terms, and a wrong value is noticed and recoverable. Shown under Settings, System or in
   the "Custom" editors, and in the API. Examples: job intervals, grace period, stall timeout, a
   source's `min_interval`.
3. **Internal:** everything else: constants of the engine's algorithms whose right value depends
   on engine internals rather than the user's setup. A fixed value in code (`internal/config/fixed.go`),
   not an option: a file that sets one fails to load as an unknown key. Examples: `query_share`,
   `batch_max_group_rank`, `backoff_base`.

**Where it can be set** is recorded next to the tier, because it is separate from it: file only, UI
and file, or UI only. Bootstrap and security keys (`listen`, `data_dir`, `[auth]`, `cookie_secure`)
are file only whatever their tier, and are never internal. A secret is never internal; it moves only
between the file and the secret store. `docs/OPTIONS.md` is the audited list.

### 7. UI technology

Server-rendered `html/template` pages plus the vendored HTMX, no build step, no CDN.
HTMX is used for partial refreshes, in-place tests and polling; every form still works as a
plain post with a redirect. Small single-purpose vanilla scripts like `copy.js` and `reorder.js`
are fine.

Alpine.js may be added only when all of these hold: a concrete widget needs client-only state
that a round trip per interaction cannot express acceptably (showing and hiding dependent fields
without a request, for example); the page still works without JavaScript; it is vendored into
`ui/static` in its CSP build (the HTMX config disallows `eval`); and the PR adding it records the
widget in a decision record (`docs/decisions/`). No widget qualifies: the wizard is one step per
request. A Node-built frontend (Astro or similar) is rejected: it adds a build step and a toolchain
for no widget that needs it.

## Consequences

- One template set and one route table. Tests check the nav, the diagnostics hub and the collapsed
  sections against this ADR's lists.
- The nav and the Settings tabs mirror questions a household asks, not the implementation.
- The API has a `/api/debug` prefix with 3 paths, always served, admin scope.
- First run has a precise definition, a status field, a latch, and a setup code that closes the
  "nobody can log in" gap without opening a first-visitor window.
- `library_root` is a runtime setting (like `base_url`).
- The option count is a measured, rule-based classification instead of taste.
