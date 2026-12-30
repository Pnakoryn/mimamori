# Episodes from the torrent's file list

Issue #13. A release whose name and match give no episodes was skipped as "episodes unknown",
although the file names inside usually answer it.

**Decision.** The planner reads the `.torrent` file of such a candidate before the selection and
takes the episodes from its video files. It is strict: every video file (samples and extras
aside) must be identified as the series and the episodes must form one gap-free range, because
`release.Episodes` and the download row hold a range. Files whose names carry no series title
(`01.mkv`) are not identified, so such packs stay skipped.

At most 5 torrent files per run, cached by info hash. Errors from the fetch are classified, never
quoted, in decision reasons: indexer links carry API keys. Manual search is unchanged, and a
release downloaded before is not read again.
