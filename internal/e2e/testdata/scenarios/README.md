# End-to-end scenarios

Each `*.yaml` file is one scenario for the harness in `internal/e2e` (`go test ./internal/e2e`).
A scenario describes the world the fake services present and one or more pipeline `steps`
(`run` or `plan`, dry or real), each with the outcome it must produce. Unknown keys are
errors. `scenario.go` documents every field.

- `anilist`: list entries by AniList ID. The media come from `testdata/catalog/anilist.json`
  (a real snapshot); `airing`, `episodes`, `next_episode` and `synonyms` override it.
- `library` / `library_from`: empty files of the library tree, or a copy of a fixture tree
  such as `internal/library/testdata/layouts/<name>/library`.
- `feeds`: the nyaa releases, newest first; the uploader is the `[Group]` prefix. `from`/`to`
  expand a `%02d` title into a series of numbers. nyaa answers like the real site (word
  search, `u=` uploader feeds, at most 75 items).
- `tosho`: the releases AnimeTosho knows (enable the fallback with `config.animetosho`); a
  release with the same `hash` as a feed is the same torrent. Steps can set `nyaa_blocked`
  and `tosho_down`; picks can be checked for `source` and `reason`.
- `subsplease`: the releases SubsPlease's RSS feed lists (enable the source with `config.subsplease`;
  steps `add_subsplease` and `subsplease_down`, expectation `subsplease_queries`); no seeders are reported.
- `torznab`: the releases the Torznab indexer (Prowlarr, instance `prowlarr`) knows, by the words of
  the query and as its latest feed; `private: true` leaves out the magnet link, so the torrent comes
  through the indexer's key-protected download proxy (enable with `config.torznab`; steps `add_torznab`
  and `torznab_down`; expectations `torznab_queries` and `torznab_key_not_stored`).
- `qbit`: torrents qBittorrent holds. Torrents the dispatcher adds join the fake.
- Steps can advance the clock and change feeds, list, torrents and library between runs, and
  act on the episode ledger as the user would (`set_ledger`: download again, skip, block) and
  decide the approval queue (`approve` / `reject` by release title, `config.mode: approve`;
  `expect.queued`, `expect.approvals` by status).
  `expect.ledger` checks the ledger states of a series, `expect.history` transitions in its
  history (actor, reason substring).

| Scenario | Covers |
|---|---|
| 01 | dry run: singles beat a batch that is mostly present; qBittorrent untouched |
| 02 | finished series: one batch wins, best group's batch first, no double add |
| 03 | gap-filling batch replaces the singles it contains |
| 04 | airing show over several weeks |
| 05 | seasons with the same normalised title that nothing settles: both need attention and are not planned |
| 05b–05d | title collisions settled by the episode count, the files' own names and the other folders |
| 05e | an unmapped folder with matching files: the series needs attention and is not planned |
| 06 | other seasons / shows are not picked |
| 06b | a release stating a season that is not on the list ("Season 3", "S3", "3rd Season") is not picked as the listed season |
| 07 | absolute numbering moved to the right season by anime-relations |
| 08 | planner backoff, `--ignore-backoff`, release only a targeted search finds |
| 09 | torrents already in qBittorrent are adopted (Track and Dispatch) |
| 10 | stalled download: timer, removal, fallback to the next release |
| 11 | completed download is rescanned into the inventory |
| 12 | AniList, nyaa and qBittorrent outages |
| 13 | missing library mount is not scanned |
| 14–18 | library layouts through the whole pipeline (seasons, absolute, batch, specials, unplaceable) |
| 19 | group priority, min seeders, remakes |
| 20 | movie and TV entries of one franchise |
| 21 | AnimeTosho fallback: nyaa blocked or down, both down, stored fallback releases (`tosho:`, `animetosho: true`) |
| 22 | a release both sources list is one candidate and keeps nyaa's copy; no fallback request when nyaa answers |
| 23 | the fallback is not contacted unless enabled |
| 24 | episode ledger: downloaded, watched and deleted is never downloaded again (also after the grace period) |
| 25 | episode ledger: a deleted episode comes back only on request; the completed release is re-added |
| 26 | episode ledger: a stall makes the episode wanted again and the next release is taken |
| 27 | deletion detection: a deleted file is `removed_by_user` and not wanted; "download again" picks it |
| 28 | deletion detection: an unmounted share marks nothing removed and raises a problem; recovers on remount |
| 29 | deletion detection: a mass disappearance is held back until the user confirms it |
| 30 | deletion detection: a renamed or moved file is followed by its episode, not removed |
| 32 | approve mode: picks are queued and qBittorrent is not contacted until an approval; a rejection skips the episode in the ledger; an unanswered pick expires and is proposed again |
| 36 | manual search on a series page: all sources, verdicts and episodes per result, own requests (the planner budget is untouched), pin an unidentified release, grab through dispatch in approve mode (tags, downloads, ledger, history; no queue), repeat and refused grabs, dry run grab |
| 37 | continuous numbering into the only listed season: SubsPlease's "Re:Zero - 80" is the 4th season's episode 14 by the anime-relations rule from the untracked season 1, in the library and on nyaa |
| 33 | ignore controls: skipped and blocked episodes are held with the user's reason, survive time, and come back with "download again" |
| 35 | skip and block interact with approval rejects (skipped to blocked to wanted) and with removed episodes (acquired_removed replaced by a skip) |
| 38 | language preferences: subs beat a dub and dual audio even from the first group on the priority list; a lone dub is still picked; the decisions name the reason ("ranked lower: English dub") |
| 38b | a series' own language preferences override the global ones (`config.media.series`) |
| 38c | a rejected dub is filtered; the codec preference ranks HEVC first (`config.media.global`) |
| 39 | SubsPlease's feed is polled first in airing mode; its copy of a torrent is preferred over nyaa's, nyaa's feed of that group is skipped and the missing seeders are not read as zero; either source down does not stop the other |
| 42 | a Torznab indexer is asked for what nyaa lacks and its latest feed is polled; a private release is fetched through the indexer's proxy with the API key and uploaded as a file, no stored link holds the key; a failing indexer does not stop the run |
| 43 | the real `myanimelist` adapter against a fake of the API v2 (paged animelist, bearer token) and AniList list the same show: one series, picked once; the API down fails the sync without a change |
| 44 | AniList, MyAnimeList (real adapter) and Kitsu (real adapter) list the same show: one series, picked once; either extra list down fails the sync without a change |
