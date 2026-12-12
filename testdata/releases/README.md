# Golden release-name corpus

Real torrent titles from nyaa.si (RSS, category `1_2`, collected 2026-10-18), each with the
parse we expect from `release.Parse` and the AniList entry it belongs to. This corpus is the
quality gate for the parser and for identification, which runs it against the
fixed catalog in [`../catalog`](../catalog). See
[ADR 0001](../../docs/adr/0001-release-parser.md) and DESIGN §2.3.

Files are grouped by the shape they exercise. A case appears in exactly one file.

| file | what it covers |
|---|---|
| `episodes.json` | weekly single episodes from the big groups (SubsPlease, Erai-raws, ASW, Judas, EMBER, Yameii, ToonsHub, DKB, …) and smaller ones |
| `versions.json` | `v2`/`v3`, glued (`01v2`, `S01E02v2`, `S03v2`) and detached (`S05E08 v2`, `[v2]`, `V2`) |
| `batches.json` | ranges (`01-12`, `01 ~ 13`, `(26-37)`, `S01E01-E13`, `Episode 240 - 247`), `[Batch]`, `Complete`, season packs |
| `seasons.json` | `S2`, `Season 2`, `2nd Season`, `Second Season`, `(Season 02)`, `第三季`, `Part 2`/`pt. 2`, bare sequel numbers |
| `absolute.json` | absolute numbering (`Jujutsu Kaisen - 59`, `Dr. Stone S4 - 37`, `S25E1216`) and alternative episode numbers |
| `specials.json` | `S00Exx`, `Special`, OVA/OAD, movies, recaps, `12.5`-style episodes |
| `numeric.json` | titles containing or ending in numbers (`86`, `Steins;Gate 0`, `Mob Psycho 100 III`, `Kaiju No. 8`, `Elf 17`), multi-episode files |
| `nonascii.json` | CJK/Japanese titles and groups, `×`, `☆`, `♡`, `△`, accented groups |
| `misc.json` | scene-style names (`…H.264-VARYG`, dots/underscores), multi-season collections, odd layouts |

## Schema

```json
{
  "name": "[SubsPlease] Sousou no Frieren S2 - 10 (1080p) [7D35515E].mkv",
  "title": "Sousou no Frieren",
  "alt_titles": ["..."],
  "group": "SubsPlease",
  "season": 2,
  "part": 2,
  "episodes": [10],
  "episode_alt": 94,
  "version": 2,
  "resolution": 1080,
  "source": "web",
  "is_batch": false,
  "type": "special",
  "year": 2026,
  "checksum": "7D35515E",
  "extension": "mkv",
  "ambiguous": true,
  "note": "why this case is interesting",
  "anilist_id": 182255,
  "anilist_episodes": [10],
  "anilist_ambiguous": true,
  "anilist_note": "why the identification label is what it is"
}
```

`name`, `title`, `group`, `is_batch` and `anilist_id` are always present. Every other field is omitted
when it is empty, and an omitted field means "zero / not present" (`version` defaults to 1).

## Conventions

These are the rules the expected values follow. Change them only together with the parser.

- **title**: the primary series title as written, with the group, season/part markers,
  episode, year, technical tags and alternative titles removed. Separators (`.`, `_`) are
  turned into spaces. Punctuation inside the title is kept (`Re:Zero`, `Steins;Gate 0`,
  `Fate/Zero`, `Ranma 1/2`, `[Oshi no Ko]`). Roman numerals and bare sequel numbers that are
  part of the name stay in the title (`Overlord IV`, `Mob Psycho 100 III`,
  `Otomege Sekai wa Mob ni Kibishii Sekai Desu 2`); normalisation handles them.
- **alt_titles**: other names for the same show given in the name, after `|`, `/`, `;` or in
  trailing parentheses (`Kusuriya no Hitorigoto (The Apothecary Diaries)`). When a CJK title
  comes first and a romaji/English one follows (`名侦探柯南 / Detective Conan`), the
  Latin-script one is `title`. Informational: not part of the corpus gate.
- **season**: the season number when the name states one (`S2`, `Season 2`, `2nd Season`,
  `S03E05`). Omitted when it is not stated. `S00` is never a season: those cases have
  `type: special` (or `ova`).
- **part**: a split-cour marker attached to the title (`Part 2`, `pt. 2`, `Part I`,
  `Cour 1`, `P2`). When `Part N` is the name of the series (`Lupin the Third Part 6`,
  `JoJo's … Part 7`) it stays in the title and `part` is omitted.
- **episodes**: `[n]` for one episode, `[first, last]` for a range or multi-episode file.
  Decimals are allowed (`12.5`). When a name has several numbering schemes the primary one
  wins (the one next to the title or in `SxxEyy`), and an absolute/alternative number goes
  to `episode_alt`.
- **version**: `v2` → 2. Omitted for v1.
- **group**: the release group, normally the leading `[...]`. For scene-style names the
  trailing `-GROUP` (`…H.264-VARYG`, `…-NanDesuKa (CR).mkv`). Empty when there is none.
- **resolution**: the frame height (`1080p` → 1080, `1920x1080` → 1080, `4K` → 2160).
- **source**: `bd`, `web`, `dvd`, `tv` or `ld` when the name states it.  WEB, WEB-DL and WEBRip are all `web`; BD, BDRip and Remux are all `bd`.
- **audio**: `dub` (dub only), `dual` (Dual Audio / DUAL) or `multi` (Multi-Audio). Omitted
  when the name does not say, which for anime means original audio with subtitles.
- **subs**: `sub` (Eng Sub, Subbed, Soft Subs), `multi` (Multi-Subs, Multiple Subtitle) or
  `hard` (HardSub). Omitted when the name does not say. The group name does not count
  (`[SubsPlease]` says nothing). Gated at 98 % like title, episodes and group.
- **codec**: `avc` (x264, H.264, AVC), `hevc` (x265, H.265, HEVC) or `av1`. **bit_depth**: `8`
  or `10` (`10bit`, `10-bit`, `Hi10`).
- **is_batch**: true when the torrent holds more than one episode: a range, a `Batch` or
  `Complete` keyword, or a season/series pack without an episode number. Movies and single
  OVAs are not batches.
- **type**: `movie`, `ova` (also OAD/OAV), `ona` or `special` (also `SP`, `S00Exx`, `.5`
  episodes, recaps). Omitted for regular TV episodes. A few cases need knowledge the name
  does not carry (`note: type not derivable from name`); parsers are not expected to get
  those.
- **checksum**: the CRC32 in brackets, upper-case. **extension**: only when the name ends
  in a real file extension.
- **ambiguous**: the expected value is a judgement call (unbalanced brackets, a subtitle vs
  an alternative title, multi-season collections). Reports show accuracy with and without
  them; they are not excluded from the gate.

## Identification labels

- **anilist_id**: the AniList entry whose episodes the torrent holds, in that entry's own
  numbering. Absolute numbering is resolved: `Jujutsu Kaisen - 59` is
  `172463` (*Shimetsu Kaiyuu - Zenpen*) episode 12. When anime-relations maps an episode to
  another entry, the label follows it (`Steins;Gate 0 - 24` is the Valentine special).
  `0` means AniList has no entry for it (a compilation film, BD extras); such a release must
  never be identified. A label is a fact about AniList, not about the catalog: a case whose
  entry is missing from the catalog must come out unidentified.
- **anilist_episodes**: the episodes in that entry's numbering, when they differ from
  `episodes`. A batch that runs on into the next season counts only the entry's own part.
- **anilist_ambiguous**: the name does not settle one entry: collections, batches across
  several entries, group-specific season or special numbering, names that contradict
  themselves. For these, naming the labelled entry or declining (unidentified) are both
  correct; naming any other entry above the threshold is still a wrong ID. Reports show
  accuracy with and without this allowance.
- **anilist_note**: why the label is what it is, when that is not obvious.

## Adding cases

`mimamori corpus export` lists your own aliases, pins and folder mappings in this schema as candidates (opt-in; no hashes or paths). Review them, label the parse fields, and add the series to the catalog before committing.


Add real names only (copy them verbatim from nyaa), check every field by hand, and add a
`note` when the case exists for a specific reason. Label `anilist_id` from AniList itself;
if the entry (or its franchise) is not in the fixture catalog, add it there too. When a parser bug is found in the wild,
add the name here first.
