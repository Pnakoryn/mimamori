# Web UI

Design rules for the web UI (`internal/web/ui/`: templates, `static/app.css`, htmx). This file is
the reference for the look ("Graphite") and for the shared patterns.

## Browsers

**Evergreen only:** the current Chrome, Firefox and Safari. A feature that
works in the current version of all three engines ("Baseline newly available" or older) may be used
without a fallback; one that is missing in any of them needs a fallback that keeps the page working,
or waits. Prefer a platform feature (`<dialog>`, popover, `:has()`, container queries, `@layer`,
anchor positioning once all three ship it) over script or a CSS workaround. The web-platform guides
the `ui-design` skill points to (Modern Web Guidance) say for each feature where it ships.

## Mode

**Operate.** An admin tool for one owner who checks in for seconds: familiar patterns and the task
come first. The identity lives in the frame (mark, rail, headings, the one accent); the work area
stays dense and calm.

## Identity

- **Graphite, dark first.** A warm near-black ground, 2 px corners, borders and no shadows. The
  light theme follows `prefers-color-scheme: light`; there is no theme switch.
- **Orange is the only colour that acts:** the primary button, the current-item marker, the filled
  count (something waits for you), the selected choice, the wanted outline.
- **Purple means in flight and info:** a running download, a queued pick, a neutral notice.
- **Wanted is not a warning:** an episode the app will fetch has its own pair (`--wanted`, an orange
  outline on the surface) in the badge, the episode cell and the slot (calendar, week guide). Yellow is for
  something wrong ("needs attention", a stalled download).
- **State colours:** green ok, yellow warn (with a triangle), crimson bad. A state always carries an
  icon or a word, never the colour alone.
- **Type:** system fonts only, no web font: headings, the wordmark, table
  heads, counts and episode numbers in the system monospace (`--display`: `ui-monospace` and the
  usual fallbacks); everything else in `system-ui` (`--font`). The headings stay monospace, but the
  face differs per OS (SF Mono, Consolas, DejaVu or Liberation Mono…). Nothing to download, so no
  font swap moves the page (CLS 0).
- **Links** are text-coloured and underlined, so the accent stays rare; they turn orange on hover.
- **Does not do:** shadows, pills and round corners, gradients, colour for "on disk", cover art as
  decoration, a second accent, emoji or unicode marks as icons.

## Signature elements

Three parts carry the look in the work area; everything else is plain.

- **The episode tape** (series page): one square cell per episode, see "Components".
- **The status line** (dashboard, under the title): status by exception, one quiet line
  between two rules: the verdict ("All fine", "N warnings" as a link to the doctor, "Checking the
  connections…" before the first doctor report), when the last check ran (a link to the run) and
  when the next one is due. A failed doctor check or a failed newest run puts a `bad` alert above
  the line with a link to where it is fixed, and the line then has no verdict (nor while the disk
  is low: the banner says why). Dry run, approve mode and low space get no alert of their own. It
  wraps on a phone; while the instance is not set up there is no block. The block refreshes from
  `/ui/health` every 60 s; what is not working is announced once per page load (see "Live regions").
- **The week guide** (dashboard, below "Needs you"): the next 7 days, today first and the six days
  after it, times in UTC like the calendar page. Each episode is a slot that says its state in the
  owner's words (downloaded, downloading, wanted, not aired yet). Today has the rail's orange square
  in its heading and the word "today"; an orange "now" line separates what has aired from what has
  not (drawn at the time the page was rendered; it is decoration, `aria-hidden`). Orange is
  otherwise only the outline of a wanted slot, purple only a slot in flight; a slot on disk is a
  quiet fill. A day shows its first four entries and a link "N more" to that day on the calendar;
  an empty day is blank. From 40rem of the page column the days are seven joined columns (`--guide-day-min` each) whose
  box scrolls sideways by itself when they do not fit; up to 40rem of the page column the same markup is an agenda list
  by CSS only: one day under the other, a slot one row with the time in a first column
  (`--guide-when`), empty days left out except today ("nothing airs today"). The page never
  scrolls sideways, and the guide stays below "Needs you" at every width.
  The guide is rendered with the page, not by the live refresh.
- **One mark for today**, on the dashboard's guide and on both views of the calendar page: the
  rail's square and the bold date in the day's heading, the word "today", `aria-current="date"` on
  the day, and (in the day columns) the "now" line. No outline, no other colour.
- **The calendar page** (`/calendar`): the week of the guide's day columns by default, a month as
  the overview that leads into a week.
- **The season page** (`/season`): the upcoming season by default (`?s=2027-winter`), links to the previous and
  next season. Two sections of cards, "New seasons of shows you watched" and "Everything else"; each card has the
  Follow form or an "on your list" badge, and a link to AniList. AniList failing shows an alert, no AniList
  connection the empty state.

## Frame

`_base.html`: a rail on the left from 40rem (mark, wordmark, navigation, log out), the bar with the
burger below 40rem (a button that opens the navigation as a popover, no JavaScript); these are window widths (`@media`). `main` is the
size container `page`: content (tables, forms, the week guide, the month) switches layout by the
width of the page column (`@container page`), which from 40rem of window is 13.5rem narrower than
the window. The current page has one marker: the orange square
in front of its label. Then the banners (`.alert.banner`), `main` and the footer with the
diagnostics link. Mode banners (dry run, approve) are neutral; only low disk space is a warning
banner. Settings pages and the setup wizard get `main.measure` (60rem). When the window is wider
than that cap (110rem, `main.measure` 60rem), `main` is centred in the space right of the rail; the
footer text is centred too.

Wide screens: `fieldset` and `.choice-list` are capped at 48rem, short table columns
(Episodes, State, Progress, Added, Finished, List) carry `td.short` (one line from 60rem of page column) so the title or release column
takes the rest, and the series Overview puts "Download for this series" below the episodes at every width.
From 60rem of page column the tape cells are 2.75rem with `--t-base` numbers.

## Tokens

All in `internal/web/ui/static/app.css`, in three blocks. `/styleguide` shows every one with its
value in both themes.

1. **Primitives:** the raw values. Colour ramps (`--graphite-*`, `--orange-*`, `--violet-*`,
   `--green-*`, `--yellow-*`, `--crimson-*`) and the scales: spacing `--s1` .25rem to `--s6` 2rem,
   type `--t-sm` `--t-base` `--t-lg` `--t-xl`, radius `--r1` `--r2`, border `--bw` `--bw-2`, the
   families `--font` (`system-ui`), `--display` (the system monospace) and `--mono` (the same as
   `--display`, for code), and `--display-track` (the tracking of headings and the wordmark: the
   display face is a monospace).
2. **Semantic:** what a rule uses for colour. The light theme redefines these and nothing else.
3. **Component:** a decision one component owns. `--ctl-h` is the one height of buttons, inputs and
   selects (phones raise it to `--ctl-h-touch`), `--ctl-line` their one border, `--ctl-radius`
   their corner; `--target-min` (24 px) is the smallest thing to click (a chip, a text button);
   `--panel-*` the one bordered box; `--badge-<tone>-fg/-bg`; `--ep-size` and
   `--ep-<state>-fg/-bg` the episode tape (the slot reads them too); `--guide-day-min` the
   narrowest day column of the week guide, `--guide-when` the time column of its slot on a phone;
   `--cover-ph-size` the letter of a cover placeholder, `--burger-size` the burger icon,
   `--t-input-touch` the type of a field on a phone (16 px at least: iOS zooms in below). The colour ones point at semantic tokens.

Rules: a rule or a template never holds a colour literal and never reads a colour primitive; the
scales (spacing, type, radius, border) are used directly; a new colour is a primitive plus a semantic
token in both themes plus a row in `contrastPairs`. `TestTokenLayers` and `TestTokenContrast`
(`internal/web/csstokens_test.go`, part of `make test`) enforce this.

Which semantic token:

| Token | Use it for |
|---|---|
| `--bg`, `--surface`, `--surface-2` | the page; panels, inputs, the rail; hover rows, table heads, insets |
| `--line`, `--line-strong` | separators and panel borders; borders of controls (3:1) |
| `--text`, `--muted` | text; secondary text and labels |
| `--accent`, `--accent-hover`, `--accent-text` | the fill of what acts, its hover, the text on that fill |
| `--accent-ink` | the accent as text or as a small mark on any surface (link hover, rail marker) |
| `--focus` | the focus ring, nothing else |
| `--info`, `--info-bg` | neutral notices |
| `--inflight`, `--inflight-bg` | a download in flight or queued |
| `--wanted`, `--wanted-bg` | an episode the app will fetch |
| `--present`, `--present-bg` | an episode on disk (quiet on purpose) |
| `--ok`, `--warn`, `--bad` with `-bg` | results and problems |
| `--link`, `--link-line` | links |

## Contrast

Computed by `TestTokenContrast` from the tokens in `app.css` (WCAG 2 ratio; 4.5 for text, 3 for
control borders, the focus ring and other marks). The test fails when a pair is below "Needs" or
when this table is not its output. Not covered: mixed colours (the badge border, the 45 % aired
part of the episode bar, disabled controls at 55 % opacity).

| Foreground | Background | Dark | Light | Needs | Used for |
|---|---|---:|---:|---:|---|
| `--text` | `--bg` | 15.81 | 15.12 | 4.5 | body text on the page |
| `--text` | `--surface` | 14.80 | 16.77 | 4.5 | body text on panels, tables, inputs, the rail |
| `--text` | `--surface-2` | 13.29 | 13.81 | 4.5 | text on hover rows, the neutral alert, the current nav item; progress value |
| `--muted` | `--bg` | 7.29 | 6.35 | 4.5 | secondary text on the page |
| `--muted` | `--surface` | 6.82 | 7.04 | 4.5 | secondary text, labels, placeholder, off episode cells |
| `--muted` | `--surface-2` | 6.13 | 5.80 | 4.5 | table head, counts, neutral badge |
| `--accent-text` | `--accent` | 7.30 | 5.44 | 4.5 | primary button label, filled count, current chip |
| `--accent-text` | `--accent-hover` | 8.75 | 6.45 | 4.5 | primary button label, hover |
| `--accent-ink` | `--bg` | 8.32 | 5.59 | 4.5 | hovered link on the page, current tab underline |
| `--accent-ink` | `--surface` | 7.79 | 6.20 | 4.5 | hovered link on a panel, the week guide's "now" label |
| `--accent-ink` | `--surface-2` | 7.00 | 5.10 | 4.5 | hovered link on a hover row, current-item marker in the rail and on today in the week guide |
| `--ok` | `--ok-bg` | 8.01 | 5.68 | 4.5 | ok badge |
| `--ok` | `--surface` | 10.13 | 6.54 | 4.5 | ok text or icon on a panel |
| `--ok` | `--bg` | 10.83 | 5.90 | 4.5 | ok text or icon on the page |
| `--text` | `--ok-bg` | 11.69 | 14.56 | 4.5 | text of an ok alert |
| `--warn` | `--warn-bg` | 8.94 | 6.24 | 4.5 | warn badge, icon of a warn alert |
| `--warn` | `--surface` | 11.56 | 7.06 | 4.5 | warn text or icon on a panel |
| `--warn` | `--bg` | 12.36 | 6.37 | 4.5 | warn text or icon on the page |
| `--text` | `--warn-bg` | 11.44 | 14.83 | 4.5 | text of a warn alert |
| `--bad` | `--bad-bg` | 6.01 | 5.74 | 4.5 | bad badge, summary of an open confirmation |
| `--bad` | `--surface` | 6.81 | 6.89 | 4.5 | field error, danger button |
| `--bad` | `--bg` | 7.28 | 6.22 | 4.5 | bad text or icon on the page |
| `--bad-bg` | `--bad` | 6.01 | 5.74 | 4.5 | pressed danger button |
| `--text` | `--bad-bg` | 13.05 | 13.95 | 4.5 | text of a bad alert or an open confirmation |
| `--info` | `--info-bg` | 6.89 | 6.21 | 4.5 | info badge |
| `--info` | `--surface` | 8.33 | 7.35 | 4.5 | info text or icon on a panel |
| `--info` | `--surface-2` | 7.48 | 6.05 | 4.5 | icon of the neutral alert |
| `--info` | `--bg` | 8.90 | 6.63 | 4.5 | info text or icon on the page |
| `--text` | `--info-bg` | 12.24 | 14.16 | 4.5 | text of an info alert |
| `--inflight` | `--inflight-bg` | 8.55 | 7.19 | 4.5 | in-flight badge and episode cell |
| `--text` | `--inflight-bg` | 12.24 | 14.16 | 4.5 | title of an in-flight slot |
| `--inflight` | `--surface` | 10.34 | 8.51 | 3 | in-flight cell outline |
| `--wanted` | `--wanted-bg` | 7.79 | 6.20 | 4.5 | wanted badge and episode cell |
| `--wanted` | `--surface` | 7.79 | 6.20 | 4.5 | wanted cell outline, state word of a wanted slot |
| `--present` | `--present-bg` | 7.88 | 9.21 | 4.5 | episode cell: on disk |
| `--line-strong` | `--surface` | 4.11 | 3.83 | 3 | control border on a panel |
| `--line-strong` | `--bg` | 4.39 | 3.45 | 3 | control border on the page |
| `--focus` | `--bg` | 10.78 | 5.59 | 3 | focus ring on the page |
| `--focus` | `--surface` | 10.09 | 6.20 | 3 | focus ring on a panel |
| `--focus` | `--surface-2` | 9.06 | 5.10 | 3 | focus ring on a hover row |
| `--accent` | `--bg` | 7.39 | 3.03 | 3 | primary button fill on the page |
| `--accent` | `--surface` | 6.92 | 3.35 | 3 | primary button fill, selected choice border, the week guide's "now" line |

The light `--accent` is 2.76:1 on `--surface-2`: do not put an accent mark on a hover row or an
inset; use `--accent-ink` there.

## Icons

One sprite, `static/icons.svg`, on a 16 px grid, drawn as a stroke in the text colour. Templates
write `{{icon "name"}}`; an episode state gets `{{icon (stateIcon .State)}}` beside `stateWord`.

- An icon is decoration (`aria-hidden`): the meaning is in a visible word, an `aria-label` on the
  button, or an `sr-only` word.
- No unicode arrows, check marks or emoji in templates or Go code (`TestIconsReplaceGlyphs`).
- A new icon is a `<symbol id="i-name">` in the sprite; the styleguide test fails until the
  styleguide shows it.

## Components and states

`/styleguide` (in `make dev`, http://127.0.0.1:8099/styleguide) renders each of these in every
state. It is the first page to look at after a CSS change, and a new component or state gets a row
there in the same change.

| Component | Classes | Variants and states |
|---|---|---|
| Button | `button`, `a.btn` | default, `.primary`, `.danger`, `.link`; hover, focus ring, active, disabled; busy is disabled with the text of `submit.js` |
| Field | `label` around `input`, `select`, `textarea`; `.hint`, `.field-error` | default, focus, disabled, invalid (`aria-invalid`), placeholder |
| Check, radio | `label.check` | native, accent-coloured |
| Choice | `label.choice` in `.choice-list` | default, hover, checked (accent border), focus |
| Panel | `.panel` (a `section`, `div` or `details`) | the one bordered box, no shadow; `fieldset`, `.choice` and `.ranked li` are the same box with their own layout |
| Series list views | `/series` shows the table (bulk actions, wanted ranges, folder; `.dense`, one line per series, so the 14 demo series fit a 1280x900 window); `?view=cards` shows the cards. Switch: links "Table" and "Cards" in the count line, the current one `aria-current="true"`; the choice is kept in the `view` parameter and a cookie | table (default), cards |
| Series card | `li.card.panel` in `ul.cards` | cover or initial, title, one badge, episode bar |
| Badge | `.badge` | neutral (no tone class) and six tones: `ok`, `warn`, `bad`, `info`, `inflight`, `wanted`; always text, an icon optional |
| Count | `.count` | neutral; `.hot` (filled) only when something waits for the owner |
| Chip | `a.chip` in `.chips` | default, current (`aria-current`); a toggle chip is a link that sets or removes one parameter, on with `aria-current="true"` and the `check` icon before its label |
| In-page chips | `nav.chips` with `aria-label="On this page"`, `a.chip` to `#<panel id>` | a long settings page (Library) under its tabs: one chip per panel, in page order; no current state; every target panel has the `id` (no `tabindex`) |
| Filter bar | `.filterbar` | search form, status chips, toggle chips; one row from 64rem, stacked parts below; "Clear filters" in the count line only when a filter is set |
| Pager | `nav.chips` with `aria-label="Pages"` below a long list | "Previous" and "Next" chips (`rel="prev"`/`rel="next"`, left out at the ends) around "Page N of M"; only with more than one page; the list's other parameters stay in the links, and a filter or chip link starts again on page 1 (the series list: 50 rows a page) |
| Alert | `.alert`; `.alert.banner` full width above the page | neutral, `ok`, `warn`, `bad`, `info`; an icon may lead it. The result of a save is shown as the first child of the panel that was saved (`redirectAt` carries the panel id as `at` and as the URL fragment); only a message with no panel at the top of `main`. A service that failed (a search, a preview, a connection test, the doctor) is one sentence in the owner's words, the program's raw error in a closed `details` after it (partials `srcfail` and `checks`), reported once |
| Pending restart | partial `restartnotice` | an `info` alert directly under the Settings tabs on every Settings page while a restart setting changed since start: the changes in the owner's words ("Backup schedule and 2 more changes apply after a restart.", names in `restartNames`), never keys, and "Restart now" as a `details.confirm` with a default button; nothing when no restart is pending |
| Empty state | partial `emptyhelp` | dashed box; plain inside a panel |
| Confirmation | `details.danger`, `details.confirm` | closed: a danger (or, `confirm`, a default) button; open: a box in the danger (or surface) tone |
| Table | `table`, `.stack-sm`, `.dense` | head, row hover, `tr.off`; stacked up to 40rem of the page column. `.dense` (the series list): above 62rem of the page column one line per row, tighter padding; the `td.grow` cells share the room the other columns leave (`.main` gets more), and in them `.fit` holds a `.cut` element that ends in an ellipsis and carries the full text in `title`, next to parts that stay whole. Up to 62rem it stacks and wraps like every table (narrower, a title would show fewer than 12 characters) |
| Lists | `ul.plain`, `dl.data`, `.entry` | rows with separators; key and value; a row with a cover. Every focusable element in a block that htmx replaces on a timer (the dashboard's live panels) carries a stable `id` built from what it shows (`dl-<download id>`, `air-<series>-<episode>`, `feed-<download id>`), never from its position: htmx puts the focus back on the element with the same id |
| Reorder list | `ol.ranked` (Group priority), the Rules table; partials `grouplist`, `rulelist` | each row has the id of its item (`group-<slug>`, `rule-<id>`) and up/down arrows with ids built from it (`group-<slug>-up`, `rule-<id>-down`), never from the position: an arrow posts with htmx (`hx-target` the list, `outerHTML`) and gets the list back, so htmx puts the focus back on the arrow pressed; when that arrow is disabled at the top or bottom the other one has `autofocus` in the answer. A `role="status"` line outside the list says what moved ("Moved SubsPlease to position 2 of 5."), filled with `hx-swap-oob="innerHTML"`. Without scripts the arrow posts and the redirect goes to the row's anchor. Dragging by the grip (`reorder.js`, mouse only, listens on the document so it survives the swap) posts the whole order |
| Navigation | the rail, `.subnav` | one rule for the current item (`aria-current`): text colour and weight; the mark is the rail's square or the tab's underline; `.subnav` also switches between views of one page kept in a query parameter (Approvals: `?show=decided`). The Settings tabs (`settingsnav`, drawn from `settingsTabs` in `settings_tabs.go`) are two `nav.subnav.subnav-group` rows, `aria-label="Settings: Connections"` and `"Settings: Behaviour"`, each led by its group's name (`span.subnav-label`); Quality adds its own row (Presets, Group priority, Rules) |
| Episode tape | `.ep` in `ol.tape` or `.legend` | square cells in groups of ten; `present` is quiet grey, `in_flight` purple with a bar, `wanted` an orange outline, `removed` dotted, `unavailable` dashed, `skipped` and `blocked` plain: each with its icon and word |
| Slot | `a.slot`, partial `slot` | one airing episode as a link to its series: time and episode (display face, muted), title (two lines at most, the full one in `title`), state as icon and word, in the owner's words (`calendarEntry.Label`; the API keeps the ledger state): `present` "downloaded" (or "downloaded, upgrading") a quiet fill, `in_flight` "downloading" purple, `wanted` "wanted" the orange outline, `unavailable` "not aired yet" dashed, anything else (skipped, blocked, removed) plain with its word |
| Calendar | `/calendar`; tabs `nav.subnav` (Week, Month), the period row `nav.week-nav` (`.btn` Previous, This (only off the current period), Next; the period as `h2`, "times in UTC"; up to 40rem of the page column the `h2` on its own line); the week is the partial `guidedays` with all entries, the month the partial `calmonth` | week (default, Monday to Sunday UTC): the guide's seven joined day columns, `li#day-<date>`, each entry its slot and a muted line of the planned group and "estimated date" (a projected or estimated date; when every entry of the period is estimated, the heading row says "dates estimated" once instead), no covers; month: `.month-head` (weekday names, `aria-hidden`) and `ol.month` of `li.month-day` (`out` outside the month, number muted; `past`; `empty` blank), seven equal columns joined by rules, the heading a link to the day's week, at most three compact slots (`a.slot.compact`: icon, "Ep N", title cut with an ellipsis; time and state word `sr-only`) and "N more", then `ul.legend.month-legend` of the states shown (its list rules are on `.month-legend`, not on `.legend`, which the series page also uses; `.legend-key`, the slot's box with its icon, and the word); past days (`.past`) recede by muted text and slots without a fill, wanted and in flight keep their style, never `opacity`; the week up to 40rem of the page column and the month up to 62rem of it (narrower, a compact slot has no room for the title) are the guide's agenda list (the month's out and empty days hidden, the compact slot shown as the three-part slot, the heading in words); no entry is the empty state with a link to the next period |
| Status line | `div#status` with `p.runline`, partial `status` | all fine; warnings (a link to the doctor); checking the connections; one failed check (a `bad` alert with "Fix it in Settings" and "All checks", the line without a verdict); several failed checks (a list in one alert); a failed newest run (an alert with "See what happened"); a running check; no check yet |
| Week guide | `section.guide`, partials `guide` and `guidedays` | the next 7 days, today first, as seven joined day columns in `.guide-scroll` from 40rem of the page column; today (`aria-current="date"`, the rail's marker and the word "today"); the "now" line (`.guide-now`, `aria-hidden`); an empty day (`li.empty`, blank, "Nothing airs" for a screen reader); at most four entries a day (the cap is the partial's argument) and a last line "N more" to `/calendar?week=<date>#day-<date>`; up to 40rem of the page column an agenda list from the same markup (empty days hidden, today says "Nothing airs today"); seven empty days are the empty state |
| Progress, episode bar | `progress`, partial `epbar` | both monochrome |
| Chart | `figure.chart.panel` in `.charts` | bars `bar-ok`, `bar-bad`, `bar-pick`, `bar-add` |

**Live regions**. A screen reader announces only changes to a live region that was already
in the page, so a live region (`role="status"`, empty at load) is in the page from the start and
outside anything htmx replaces; an answer fills it with one sentence through
`hx-swap-oob="innerHTML"` (never `"true"`, an outerHTML swap that puts a new region in its place). A block
that is polled (the status line, the preview, the live panels) carries no `role="alert"`,
`role="status"` or `aria-live`: each swap would announce it again, or not at all. The status line
says what is not working once, in `#status-say`, from the answer to the page's first `/ui/health`
request (`?first=1`); the preview says how it ended in `#preview-say` and is `aria-busy` while it
runs; a copy button writes "Copied" or the failure into the `role="status"` element right after it
(`data-copy-say`), not into its own label.

### Badge tones

A badge shows a state word in one of six tones or neutral. A template keeps the word and writes
`class="badge {{tone .State}}"`; `stateTone` (`internal/web/ui.go`) is the one place that maps a
state to its tone, and a state it does not know is neutral. `toneIcon` gives the icon of a tone.

| Tone | Means | States |
|---|---|---|
| `ok` | done, as wanted | ok, pass, picked, completed, approved, replaced, working |
| `warn` | something is wrong, the app goes on | warn, stalled, degraded, not set up, restart needed; "needs attention", "dry run" |
| `bad` | failed or refused | fail, failed, rejected, failing |
| `info` | a neutral fact about now | running, pending; "airing", "approve" |
| `inflight` | on its way | queued, downloading |
| `wanted` | the app will fetch it | wanted; "missing 3" |
| neutral | everything else, and an episode on disk (the normal case stays quiet) | on disk, watched, skip, skipped, expired, removed, blocked, not aired, configured; "own", "batch", "off" |

### Form layouts

Four classes lay out a form; they work on a `form` or on a `div` inside one.

| Class | Layout |
|---|---|
| `.stack` | fields one under the other |
| `.fields` | a grid of fields, as many columns as fit |
| `.inline-form` | a wrapping row of fields with their button, aligned at the bottom; a `fieldset` in it takes a row of its own |
| `.actions` | a row of buttons (and a `details.danger` beside them), centred; Save goes here |

Beside them: `form.inline` keeps a one-button form inside a sentence or a list row, and
`.narrow-form` caps the width of a form in the setup wizard.

A choice that is saved at once (setup step 3, the download client) is a radio group with no
button of its own: its `fieldset` posts on `change` (`hx-post`, `hx-trigger="change"`) and
swaps its section (`hx-select`). While it saves, `hx-disabled-elt` disables the group's other
options, not the `fieldset`: a disabled fieldset takes the focus from the chosen radio. Each
radio has an `id`, so htmx puts keyboard focus back on it after the swap. The submit button sits in `<noscript>`. The step's
one `primary` button is then the Save of what the choice shows, or its Continue when it shows
nothing to fill in.

The setup wizard's steps 2 to 5 are the forms of their Settings pages (the list and
client cards, the Folders form, the presets and the mode choice), not forms of their own. A
step's Continue is a `primary` link shown only once the step passes its test; until then one
muted sentence (`#setup-wait`) says what to do instead.

## Where a setting lives

One control per setting; other pages show the value and link to it. Settings has nine pages in
two groups: Connections
(Overview `/settings`, Lists `/settings/lists`, Download client `/settings/client`, Release
sources `/settings/sources`, Library `/settings/library`, Notifications
`/settings/notifications`) and Behaviour (What to download `/settings/downloads`, Quality
`/settings/quality`, System `/settings/system`). "Lives on" names the final page; until a page's
issue moves its panel there, the panel is on Overview or System.

| Setting | Lives on | Elsewhere |
|---|---|---|
| Mode (dry run, approve, auto) | What to download (`/settings/downloads#dry-run`) | Overview: one line with a link |
| qBittorrent password | Download client, the qBittorrent form | a read-only credential row only when a file or environment variable sets it |
| Daily download limit (`run_caps.per_day`) | What to download, "Most downloads per day" | Gates: read-only value with a link |
| Global group list | Group priority (`/groups`) | Quality links to it |
| Language and format (all series) | Quality, "Language and audio" | Group priority: read-only value with a link |
| Folder mapping | partial `_foldermap.html`: "Use this folder"; removing it is the danger confirmation "Forget this folder" | fix page and series Settings tab |

Every panel of the Settings pages, and the page it is on:

| Panel | Lives on |
|---|---|
| Anime lists (AniList, other list accounts), the follow target | Lists |
| Download client (qBittorrent or the built-in client) | Download client |
| Release sources (nyaa, SubsPlease, AnimeTosho, Torznab) | Release sources |
| Notifications (channels and events) | Notifications |
| Media server (Jellyfin) | Library |
| Folders (library folder and download folder) | Library |
| Add an integration, More integrations | the page of each entry's kind (Lists, Download client, Release sources, Library) |
| This service (address, `base_url`) | System |
| Setup ("Run the setup again") | System |
| Recent changes (credential audit) | System |
| Server (listen address, restart, MCP) | System |
| Quality upgrades | Quality |
| Organise downloaded files | Library |
| Backup | System |
| Change password, the login | System |
| API tokens | System |
| Wanted episodes (grace period) | What to download |
| Intervals | System |
| Downloads (stall timeout) | What to download |
| Status of every service (one table row each: state, Test, a link to its card), "Run all checks" | Overview |

The settings no form writes, each meant for a labelled field on its page (no catch-all form):

| Setting | Lives on |
|---|---|
| `anilist.statuses`, `household.progress` | Lists |
| `nyaa.base_url`, `nyaa.min_interval`, `nyaa.filter`, `planner.category` (the nyaa category), `animetosho.base_url`, `animetosho.min_interval` | Release sources |
| `folder_template`, `min_free_space`, `organise.layout` | Library |
| `approval.expire` | What to download |

`api.mcp` and the four `auth.*` limits have their forms on System.

## Confirmation

A destructive or bulk action is a `<details class="danger">` whose summary names the action. It
opens to one sentence saying what happens and how many items it affects, and a `button.danger`
with the specific verb ("Block specials of 2 series"). The reference is the rule delete in
`rule_edit.html`.

- No checkbox that enables a button, and no JS `confirm()`.
- The sentence says whether it can be undone, and the safer alternative when there is one.
- The summary never wraps (`white-space: nowrap`). In a table, put the action in a `td.act`
  (`width: 1%`, one line): from 40rem of the page column (`@container page`, the same query that stacks the cells) its opened form floats under the row, right-aligned to the cell
  (`min(32rem, 90vw)`), so opening never reflows the table; below 40rem the cells stack and it opens in place.

Which one: red is only for what removes or cannot be undone.

- Adds something or only opens a preview ("Download the missing episodes", the specials of every
  series): the neutral `<details class="confirm">` with a default or `primary` button.
- Removes or cannot be undone (unfollow, forget a folder, detach, merge, reject all, delete,
  revoke, reset, clear): `<details class="danger">` with a `button.danger`.
- A bulk action with a preview table (skip, block or download again for a whole series or
  several): its own page. The h1 and title ask the question with the count ("Skip 6 episodes of
  1 series?"), the sentence says what happens, the submit follows the same rule (`button.danger`
  "Skip 6 episodes" for skip and block, a default "Download 6 episodes again"), "Cancel" is an `a.btn`.
- Switching the mode needs no confirmation: it is easy to undo.

## Empty state

Always the `emptyhelp` partial (`_components.html`): a bold lead line, a hint, and a link to the
next step when one exists (`{{template "emptyhelp" (list "Title" "Hint" "/href" "Label")}}`;
pass `""` as href when there is no next step). No bare "Nothing here" text.

## Buttons

- `primary`: the one main action of a form. At most one per form.
- `danger`: destructive actions, only inside a confirmation (see above).
- Default: everything else.
- Save sits at the end of its form, in `<div class="actions">`, not at the top or per row.
- A button says what happens ("Save settings", "Delete rule"), not "Submit" or "OK".

## Form errors

- Show the error next to the field it belongs to, and link it with `aria-describedby`
  (and `aria-invalid="true"` on the field).
- Re-render the form with the user's values; never reset it.
- An error that belongs to no field goes at the top of the form with `role="alert"`.
- A refused save answers 200 with the form. The handler collects a `formErrs` (field name →
  message, `""` = no field); the template uses `fielderr` under the input and `fieldattr` on it.
- `static/submit.js` (every page) disables a form's submit button and shows its `data-busy`
  text, else its own label with "…" ("Delete rule…", "Log in…"); a label "Save" or "Save …"
  shows "Saving…", and an icon-only button keeps its icon and `aria-label`. htmx buttons carry `hx-disabled-elt="this"`. Settings pages and the rule
  editor load `static/unsaved.js`, which asks before leaving with unsaved input. A submit of any
  form of the page never asks (it leaves on purpose), and a single `<select>` is unsaved only when
  it moved off its first `selected` option (else its first option).

## Copy

- Use the user's words, not engine names: gate titles, not `list_status`; "Watching", not a status code.
- Say what happened or will happen, in a sentence, with counts where known.
- Labels are visible; placeholders are not labels.
- A page, a hint or a notification names a page, never a command. A doctor hint carries the page as `Link` and the command as `CLIHint`.

## Check

Before you hand in a UI change, run `make dev` (http://127.0.0.1:8099) and look at `/styleguide`
and the changed page at **1280 px** and **390 px** wide, in dark and light (headless Chromium:
`--force-dark-mode` gives dark, the default is light). Check keyboard focus is visible and nothing
scrolls sideways at 390 px. CSP: no inline style or script, nothing from another host.

`make dev` serves demo data, so every page has content without a setup step: 14 series with
generated covers, an episode tape with every state (`/series/154587`), an episode on each day of
the calendar's week, downloads in every state, pending approvals, runs with decisions
(`/runs/7`), a failed check on the dashboard's status line and the three kinds of "Needs you" items. It is
offline: buttons that would ask another service answer with an error. The calendar is only filled
in the week the data was seeded: `make dev-reset && make dev` starts over. The data comes from `internal/demo`, loaded when `MIMAMORI_DEV_DEMO=1` (set by `make dev`; see `cmd/mimamori/dev_on.go`).

## Checks

Two checks need no judgement, so a review starts from what they leave.

**Token lint** (`make lint`, so CI too): ast-grep rules `lint/ast-grep/rules/ui-*.yml`, with their
fixtures in `lint/ast-grep/rule-tests/` (`ast-grep test`, also in `make lint`).

- `app.css`: no colour literal (hex, `rgb()`/`hsl()` and the other colour functions, a named
  colour) outside a token definition, which is a custom property in a `:root` rule; no font family
  outside the tokens and the `@font-face` rules; no literal font size, radius, or border or outline
  width. The allowed literals, listed in the rules: `0` and `100%` anywhere, `50%` as a radius (a
  circle), `currentColor`, `transparent`, `inherit`, and the share in `color-mix()`. Breakpoints,
  measures and grid minimums are not checked: they are not colours, fonts, sizes of type, radii or
  border widths.
- Templates: no `style` attribute and no `<style>` block (the CSP drops them anyway); no colour
  literal in a colour attribute (`fill`, `stroke`, `stop-color`, …) and no `font-family` or
  `font-size` attribute.
- The icon sprite `icons.svg` is linted like a template: a colour is `currentColor`, `none` or a
  token reference, never a literal. Not linted: `favicon.svg`, which
  the browser draws outside the page where no token applies; its colours copy `--graphite-900`,
  `--graphite-100` and `--orange-500` by hand.

A new size or colour is a token first (the "Tokens" section), then used.

**Browser checks** (`make ui-check`, on a developer machine: CI does not run them, because the
runner has no browser). It builds the dev binary, starts it like `make dev` but on a fresh temporary
directory and port 8097 (`UI_CHECK_PORT`), and runs `tools/ui-check/check.mjs` (Playwright and
axe-core, dev-only dependencies that never reach the binary). A second instance with a password on the next
port (8098) covers `/login` and `/login/reset`, which exist only then. Every page, in dark and light, at
390, 720, 900 and 1280 px (the middle two because layouts broke between 640 and 1000 px):

1. no page-level horizontal scroll (a box with its own `overflow-x: auto` may scroll);
2. no console error, uncaught error, failed same-origin request or CSP violation;
3. axe-core with the WCAG 2.1 A and AA tags reports no violation;
4. each page, loaded once at 390 px with an empty cache, stays within the budget (the "Budget"
   section); its weight is printed as `weight <path>: <n> KB`.

The page list is derived: the dev build lists its GET routes at `/styleguide/routes`, the routes
without a parameter are start pages, their links reach the rest (one page per route, plus one per
`step`, `view`, `tab` and `show` value). A route no page links to fails the run unless it is in
`NOT_LINKED` in `check.mjs` with its reason; an axe rule is disabled only in `DISABLED_RULES` there,
with its reason. The run ends with `ui-check: <pages> pages × 2 themes × 4 widths = <n> views
checked, heaviest page <w> KB of 60 KB, <k> findings` and exits non-zero on any finding; exit 2
(with the instance's log) means the check could not run.

## Budget

The front end stays this small:

- **A page: at most 60 KB** transferred with an empty cache: the HTML, CSS, JS, the icon sprite and
  any htmx fragment it loads, compressed and with headers; images (covers) not counted.
  `make ui-check` weighs every page and fails above it. A page without htmx weighs 12-18 KB, one
  with htmx (16 KB of it) 29-35 KB.
- **The stylesheet: at most 10 KB** compressed, as sent. `TestCSSBudget` (`make test`) checks it.
- **No web font** (the "Identity" section).
- **Minified at build time.** The readable sources stay in `internal/web/ui/static`; `go generate
  ./internal/web` (part of `make build`) writes the minified copies of the stylesheet and the
  scripts to `internal/web/ui/min` with `github.com/tdewolff/minify/v2` (pinned in `go.mod`),
  and the server sends those. After editing `app.css` or a script, run `make generate` and commit
  both; `TestMinifiedAssetsFresh` fails on a stale or missing copy. A conflict in `ui/min` is
  resolved by running `make generate` again. Comments stay in the sources: the minifier drops them.
- **Images off the critical path.** Every `<img>` has `width` and `height`; one below the first
  screen has `loading="lazy" decoding="async"` (`TestImagesSized`). A cover in the first screen
  loads at once and is not preloaded: the series page's cover and the first four series cards
  (one of them is the LCP on a phone).

Setup: `make ui-check` installs the dependencies itself (`npm ci --prefix tools/ui-check`) when
`tools/ui-check/node_modules` lacks them; it needs the npm registry (a loop session has it:
`.loop/config.json` lists the `node` sandbox toolchain) and fails only if `npm` is missing or
`npm ci` fails. The lockfile pins
Playwright to the version mise installs; `npm ci` downloads no browser. It uses Playwright's own
Chromium if one is installed (`~/.cache/ms-playwright`), else `chromium` or `google-chrome` from
`PATH`, such as the system Chromium (`UI_CHECK_BROWSER=/path/to/chrome` picks one); it never
downloads a browser.

One-off browser checks: a check `make ui-check` does not do (an element's size, a dialog) is a
script under `/tmp` that gets its browser from `launch()` in `tools/ui-check/browser.mjs` (same
choice as above), with `make dev` running (run `make ui-check` once, or `npm ci` in `tools/ui-check`, to install the dependencies). Import it by absolute path and run it with `node`. This
one measures a field, accepts the wizard's "Continue" `confirm`, and sees the `beforeunload` prompt:

```js
import { launch } from '/abs/path/to/repo/tools/ui-check/browser.mjs';
const browser = await launch();
const page = await (await browser.newContext()).newPage(); // browser.newPage() skips beforeunload on close
const url = 'http://127.0.0.1:8099/setup?step=4';
await page.goto(url);
const field = page.locator('input[name=download_dir]');
console.log('size', await field.boundingBox()); // {x, y, width, height}
await field.pressSequentially('/mnt/dl'); // an unsaved edit; typing is a user gesture, fill() is not
page.once('dialog', (d) => { console.log('confirm:', d.message()); d.accept(); });
await page.locator('a.btn[data-continue]').click(); // "Continue" asks first
await page.waitForURL('**/setup?step=5');
await page.goto(url);
await field.pressSequentially('/mnt/dl');
page.once('dialog', (d) => { console.log('beforeunload:', d.type()); d.dismiss(); });
await page.close({ runBeforeUnload: true }); // dismissed: the page stays open
await browser.close();
```
