# Library layout fixtures

Each directory is one way people organise an anime library. `library/` is the tree
(empty files; only names, sizes and modification times matter to the scanner) and
`expected.json` is the inventory a scan must produce against the fixed AniList snapshot in
`testdata/catalog/anilist.json` with the embedded anime-relations file (`TestLayouts`).

| Layout | What it covers |
|---|---|
| `flat` | `Show/` with flat files; files renamed to a bare number (`Laid-Back Camp/01.mkv`, folder matched by the English title); partial downloads (`.!qB`), subtitles and hidden files are skipped. |
| `seasons` | `Show/Season 2/`, `Show/S03/` subfolders that map to different AniList entries while the files do not state the season; a `Season 4` the catalog does not have stays unknown. |
| `absolute` | One folder with absolute numbering across seasons: anime-relations moves *Shingeki no Kyojin* 26–37 to Season 2 and *Sousou no Frieren* 29+ to the 2nd Season. |
| `batch` | Batch subfolders `Show/[Group] Show S2 (01-12) [Batch]/` and a top-level batch folder. The *Kaguya-sama* top folder is ambiguous in the catalog (every entry shares the franchise prefix), so its season 1 batch is reported unknown until the folder is mapped by hand (see `TestUnknownFilesAreRetried`). |
| `specials` | `Specials/` and `OVA/` folders resolve to the franchise's only special or OVA entry; when the franchise has several, the file is reported, not guessed. `Extras/` is ignored. |
| `continuous` | Continuous numbering when only the later season is tracked: in the *Re:Zero* 4th season folder, SubsPlease's `- 80` to `- 82` are episodes 14–16 by the rule from season 1 (`21355:67-85 -> 189046:1-19`), although seasons 1–3 are not in the catalog. |
| `multi` | Multi-episode files (`01-02`, `03~04`, `07-10`). |
| `unplaced` | What cannot be placed: a stray file in the root, an unmapped folder, an episode past the end, a file without an episode number, a creditless ending, and a file of another series in the wrong folder (counted for the series it names). |

`expected.json`: `folders` maps every folder the scan records to its AniList ID (`null` =
unmapped), `present` maps AniList IDs to the episodes on disk, `unknown` and `ignored` list
the files that must not count, and `untracked` the AniList IDs left out of the catalog.
