# ADR 0001: Release-name parser

- **Status:** accepted
- **Implementation:** `internal/release`

## Context

Everything downstream of the nyaa feed depends on reading a torrent name correctly: which
show it is (title, season, part), which episodes it holds (single, range, batch), and the
group, version and resolution the filter rules act on. A wrong parse means a wrong or missed
download, so DESIGN §7 lists recognition accuracy as the main project risk.

Taiga uses Anitomy for this. Anitomy is C++ (MPL-2.0), so in Go we can either use an existing
port or write our own. The options were measured against real data before deciding.

## What we measured

**Corpus.** 501 real titles taken from nyaa.si RSS on 2026-10-18 (97 queries, rate-limited),
hand-labelled, in `testdata/releases/*.json`. It covers 134 groups and every shape listed in
weekly episodes, `v2`, ranges and batches, season markers in all common spellings,
split cours, absolute numbering, specials/OVA/movies/`.5` episodes, titles that contain or
end in numbers, CJK titles and groups, scene-style names, and multi-season collections.
51 cases where the expected value is a judgement call are flagged `ambiguous`. Conventions:
[testdata/releases/README.md](../../testdata/releases/README.md).

**Candidates.** A throwaway harness (a separate Go module, not in this repository) scored each parser field by
field:

| | licence | last release | notes |
|---|---|---|---|
| `nssteinbrenner/anitogo` v1.0.0 | MPL-2.0, no "Incompatible With Secondary Licenses" notice, so GPLv3-compatible (MPL §3.3) | 2023-12-22, single maintainer, 26 stars, no activity since | port of Anitomy as of 2022; upstream Anitomy has moved on (active `develop` branch, 2026 commits) |
| `anitogo` + wrapper | as above | | anitogo plus input rewrites and title clean-up written for the evaluation: the ceiling of the "wrap it" option |
| `5rahim/habari` v0.1.12 | GPL-3.0 (no "or later" notice; compatible, but would pin the combined binary to GPLv3) | 2026-02-08, 5 stars, used by Seanime | found during the evaluation; Anitomy-inspired rewrite |

**Results** (full tables, per category, in [0001-release-parser-accuracy.md](0001-release-parser-accuracy.md)):

| field | anitogo | anitogo + wrapper | habari | target |
|---|---|---|---|---|
| title (normalised compare) | 79.4 % | 90.8 % | 84.4 % | ≥ 98 % |
| title (exact) | 77.4 % | 88.8 % | 82.6 % | |
| episodes | 91.4 % | 92.0 % | 91.8 % | ≥ 98 % |
| group | 94.6 % | 99.6 % | 95.8 % | ≥ 98 % |
| season | 95.8 % | 95.8 % | 97.8 % | |
| is_batch | 82.6 % | 92.6 % | 81.8 % | |
| title + episodes + group all right | 72.1 % | 88.2 % | 77.2 % | |

anitogo is also slow for what it does: about 65 µs, 76 KB and 790 allocations per name,
because it rebuilds its keyword tables on every call and gives every token a random UUID.
That is fine for our volumes, but it shows the code was not written with care for cost.

## Why the wrapper cannot reach the target

The wrapper fixes what can be fixed from the outside: scene-style `-GROUP` suffixes, which
brings group to 99.6 %, plus alternative titles after `|` / `/` / `(…)`, trailing `Part N`,
`OVA`/`Movie` words in the title, and CJK `第N话` markers. What is left happens inside the
tokenizer and the number heuristics, and the wrapper cannot reach those:

- **Numbers that belong to the title.** `Mob Psycho 100 III` becomes title `Mob Psycho`,
  episode 100 (11 corpus cases). Others: `Steins;Gate 0` (episode 0), `Elf 17`,
  `Kaiju No. 8`, `2.5 Dimensional Seduction`, and `The 100 Girlfriends … S03`, which comes out as title `The`.
  Anitomy guesses an episode number whenever none is marked explicitly. Taiga accepts that
  and repairs it later in recognition (DESIGN §2.3 step 1). For us it also breaks batch
  detection, and a season pack read as "episode 100" would send the planner wrong.
- **Ranges and episode markers** the number parser does not know: `S10 E01-E12`,
  `Episode 240 - 247`, `Season 3 Part 2 - 01 ~ 10`, `Movie 01`, `OVA - 01–03` (en dash), and
  the wrong number winning when several are present (`- 22 … | Episode 94`).
- **Keywords that are also group names.** `[Hi10]` is dropped as a video term.
- **Alternative title or subtitle?** A parenthesised segment after the title is an
  alternative name for Judas/EMBER (`Kusuriya no Hitorigoto (The Apothecary Diaries)`) but a
  subtitle for SubsPlease (`Shingeki no Kyojin (The Final Season)`). Stripping it in post
  processing fixes one group and breaks the other (absolute category: 89 % → 72 %). Telling
  them apart needs token context: where the episode marker is, and whether more parentheses
  follow.

habari has the same classes of failure and adds a regression that matters to us: it
collapses ranges (`S01E01-E13`, `01 ~ 12`, `S00E01-E05`) to their first episode, which
would make most batches look like single episodes.

## Decision

**We write our own parser in `internal/release`. It reimplements Anitomy's approach in
idiomatic Go, and our rules are part of it rather than a layer on top.**

- Same pipeline shape as Anitomy: split on brackets and delimiters, classify tokens against
  keyword tables, find episode/season/version/volume with ordered number heuristics, and
  take title and group from what is left. Our rules are first-class parts of it: scene
  `-GROUP` suffixes, alternative-title separators, `Part N`/`Cour N`, CJK
  season/episode markers, `.5` episodes as specials, batch detection, and title-number
  protection (a trailing number is not an episode when the name already has an explicit
  episode, season, batch or pack marker, or when it is followed by a roman numeral or
  `Season`).
- Typed output (`release.Info` with ints, ranges and enums), not Anitomy's string lists.
  Keyword tables are built once and there are no per-token allocations beyond the token
  slice.
- **Licence hygiene:** we do not copy code from Anitomy, anitogo or habari. We reimplement
  the ideas, the same rule CLAUDE.md sets for Taiga. That keeps `internal/release` plainly
  GPL-3.0-or-later with no MPL-2.0 files mixed in. Their behaviour (and Anitomy's test
  data) are fair references.
- **Gate:** the golden corpus, run as a table test in `internal/release`. The parser is done when
  title (normalised), episodes and group each reach ≥ 98 % on the corpus, with the
  remaining failures listed as known issues in the test. The appendix holds the
  anitogo baseline the parser is measured against.

### Options not chosen

1. **Depend on anitogo and wrap it.** It is the cheapest start, but the measured ceiling is
   about 91 / 92 / 99.6 % on the gate fields. The remaining failures are tokenizer-level, so
   we would need to fork it anyway. Upstream has been silent since 2023.
2. **Fork anitogo into the tree and fix it.** This keeps its 77–95 % head start, but we
   would inherit MPL-2.0 per-file obligations inside our GPL module, its stringly-typed
   model and its allocation pattern. We would also be maintaining someone else's internals
   while rewriting the parts that matter most (the number heuristics). The corpus makes a
   clean implementation safe, so the head start is worth little.
3. **Depend on habari.** It is the best raw title score, but it breaks ranges, would tie the
   binary to GPL-3.0-only, and has the same structural failures.

## Consequences

- The parser is bigger than "wrap a library" and is design-heavy. A rough size is 1,500–2,500 lines including tests,
  similar to anitogo's non-test code.
- The corpus is the contract. Changing an expected value means changing the convention
  in `testdata/releases/README.md` in the same PR.
- Some corpus cases need knowledge a parser does not have (`note: type not derivable from
  name`, for example a movie with no "Movie" in the name). They are known failures
  and are resolved by identification, not the parser.
- Identification keeps Taiga's merged-title fallback ("title + number"). The parser
  gets numbered titles right in most cases; the fallback is a safety net.
