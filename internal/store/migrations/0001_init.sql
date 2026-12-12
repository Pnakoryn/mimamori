-- The schema of a new database. A later change to it is a new file, NNNN_<name>.sql with the next
-- free number: never edit an applied migration (scripts/check-migrations.sh).

CREATE TABLE series (
    id             INTEGER PRIMARY KEY,  -- AniList id
    title_romaji   TEXT NOT NULL DEFAULT '',
    title_english  TEXT NOT NULL DEFAULT '',
    title_native   TEXT NOT NULL DEFAULT '',
    format         TEXT NOT NULL DEFAULT '',
    airing_status  TEXT NOT NULL DEFAULT '',
    episodes       INTEGER,
    next_airing_ep INTEGER,
    next_airing_at INTEGER,
    season_year    INTEGER,
    list_status    TEXT NOT NULL DEFAULT '',
    progress       INTEGER NOT NULL DEFAULT 0,
    folder_path    TEXT,
    folder_locked  INTEGER NOT NULL DEFAULT 0,
    monitored      INTEGER NOT NULL DEFAULT 1,
    updated_at     INTEGER NOT NULL,
    last_aired_ep INTEGER,
    last_aired_at INTEGER,
    show_title TEXT NOT NULL DEFAULT '',
    show_season INTEGER,
    show_ep_offset INTEGER NOT NULL DEFAULT 0,
    show_source TEXT NOT NULL DEFAULT '',
    archived_at INTEGER,
    archive_path TEXT,
    archive_note TEXT NOT NULL DEFAULT '',
    cover_url TEXT,
    cover_file TEXT,
    tracked INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE series_titles (
    series_id  INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    kind       TEXT NOT NULL CHECK (kind IN ('main', 'synonym', 'user', 'folder')),
    normalized TEXT NOT NULL,
    provider TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (series_id, title)
);

CREATE TABLE local_files (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    series_id   INTEGER REFERENCES series(id) ON DELETE SET NULL,
    path        TEXT NOT NULL UNIQUE,
    size        INTEGER NOT NULL DEFAULT 0,
    mtime       INTEGER NOT NULL DEFAULT 0,
    ep_from     INTEGER,
    ep_to       INTEGER,
    group_name  TEXT NOT NULL DEFAULT '',
    resolution  TEXT NOT NULL DEFAULT '',
    version     INTEGER NOT NULL DEFAULT 1,
    parsed_json TEXT NOT NULL DEFAULT '{}',
    scanned_at  INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'unknown' CHECK (status IN ('present', 'unknown', 'ignored')),
    confidence REAL NOT NULL DEFAULT 0,
    method TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    folder_series_id INTEGER,
    suggestion INTEGER,
    ident_context TEXT NOT NULL DEFAULT ''
);

CREATE TABLE releases (
    infohash    TEXT PRIMARY KEY,
    source      TEXT NOT NULL,
    title       TEXT NOT NULL,
    link        TEXT NOT NULL DEFAULT '',
    view_url    TEXT NOT NULL DEFAULT '',
    size        INTEGER NOT NULL DEFAULT 0,
    seeders     INTEGER NOT NULL DEFAULT 0,
    leechers    INTEGER NOT NULL DEFAULT 0,
    trusted     INTEGER NOT NULL DEFAULT 0,
    remake      INTEGER NOT NULL DEFAULT 0,
    pub_date    INTEGER,
    parsed_json TEXT NOT NULL DEFAULT '{}',
    series_id   INTEGER REFERENCES series(id) ON DELETE SET NULL,
    ep_from     INTEGER,
    ep_to       INTEGER,
    is_batch    INTEGER NOT NULL DEFAULT 0,
    confidence  REAL NOT NULL DEFAULT 0,
    first_seen  INTEGER NOT NULL,
    last_seen   INTEGER NOT NULL
);

CREATE TABLE runs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT NOT NULL,
    started_at  INTEGER NOT NULL,
    finished_at INTEGER,
    dry_run     INTEGER NOT NULL DEFAULT 0,
    stats_json  TEXT NOT NULL DEFAULT '{}',
    error       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE decisions (
    run_id       INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    infohash     TEXT NOT NULL,
    series_id    INTEGER REFERENCES series(id) ON DELETE SET NULL,
    verdict      TEXT NOT NULL CHECK (verdict IN ('picked', 'rejected', 'skipped')),
    reasons_json TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (run_id, infohash)
);

CREATE TABLE downloads (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    infohash    TEXT NOT NULL UNIQUE,
    series_id   INTEGER REFERENCES series(id) ON DELETE SET NULL,
    ep_from     INTEGER,
    ep_to       INTEGER,
    client_id   TEXT NOT NULL DEFAULT '',
    save_path   TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL CHECK (state IN ('queued', 'downloading', 'completed', 'failed', 'stalled', 'removed')),
    added_at    INTEGER NOT NULL,
    finished_at INTEGER,
    error       TEXT NOT NULL DEFAULT '',
    stalled_since INTEGER,
    episodes TEXT,
    progress REAL NOT NULL DEFAULT 0
);

CREATE TABLE rules (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    name              TEXT NOT NULL,
    enabled           INTEGER NOT NULL DEFAULT 1,
    priority          INTEGER NOT NULL DEFAULT 0,
    action            TEXT NOT NULL,
    match             TEXT NOT NULL DEFAULT 'all',
    scope_series_json TEXT NOT NULL DEFAULT '[]',
    conditions_json   TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE group_priority (
    group_name      TEXT NOT NULL,
    rank            INTEGER NOT NULL,
    scope_series_id INTEGER NOT NULL DEFAULT 0,  -- 0 = global
    PRIMARY KEY (group_name, scope_series_id)
);

CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value_json TEXT NOT NULL,
    updated_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE kv_cache (
    key        TEXT PRIMARY KEY,
    value      BLOB NOT NULL,
    expires_at INTEGER  -- NULL = never expires
);

CREATE TABLE series_queries (
    series_id INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    query     TEXT NOT NULL,
    PRIMARY KEY (series_id, query)
);

CREATE TABLE ignore_patterns (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    series_id INTEGER NOT NULL DEFAULT 0,
    pattern   TEXT NOT NULL,
    UNIQUE (series_id, pattern)
);

CREATE TABLE pins (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK (kind IN ('infohash', 'prefix')),
    key        TEXT NOT NULL,
    series_id  INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    UNIQUE (kind, key)
);

CREATE TABLE library_folders (
    path       TEXT PRIMARY KEY,
    series_id  INTEGER REFERENCES series(id) ON DELETE SET NULL,  -- NULL = unmapped
    confidence REAL NOT NULL DEFAULT 0,
    method     TEXT NOT NULL CHECK (method IN ('manual', 'auto', 'created', 'none')),
    suggestion INTEGER,  -- best guess when unmapped
    notes      TEXT NOT NULL DEFAULT '',
    scanned_at INTEGER NOT NULL,
    candidates TEXT NOT NULL DEFAULT ''
);

CREATE TABLE search_state (
    series_id      INTEGER PRIMARY KEY REFERENCES series(id) ON DELETE CASCADE,
    attempts       INTEGER NOT NULL DEFAULT 0,  -- consecutive fruitless searches
    last_search_at INTEGER NOT NULL,
    next_search_at INTEGER NOT NULL,
    wanted_json    TEXT NOT NULL DEFAULT '[]',  -- wanted episodes at the last search
    note           TEXT NOT NULL DEFAULT ''  -- outcome of the last search
);

CREATE TABLE auth_admin (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    password_hash TEXT NOT NULL,  -- bcrypt
    updated_at    INTEGER NOT NULL
);

CREATE TABLE auth_sessions (
    id_hash    TEXT PRIMARY KEY,
    csrf_token TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);

CREATE TABLE auth_tokens (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER,
    scope TEXT NOT NULL CHECK (scope IN ('read','act','admin'))
);

CREATE TABLE episode_history (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    series_id     INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    episode       INTEGER NOT NULL,
    from_state    TEXT NOT NULL DEFAULT '',
    to_state      TEXT NOT NULL,
    actor         TEXT NOT NULL,
    reason        TEXT NOT NULL DEFAULT '',
    download_id   INTEGER,
    local_file_id INTEGER,
    at            INTEGER NOT NULL
);

CREATE TABLE secrets (
    name       TEXT PRIMARY KEY,
    key_id     TEXT NOT NULL,
    nonce      BLOB NOT NULL,
    ciphertext BLOB NOT NULL,
    updated_at INTEGER NOT NULL,
    updated_by TEXT NOT NULL
);

CREATE TABLE series_gates (
    series_id  INTEGER PRIMARY KEY REFERENCES series(id) ON DELETE CASCADE,
    gates_json TEXT NOT NULL CHECK (json_valid(gates_json) AND json_type(gates_json) = 'object'),
    updated_at INTEGER NOT NULL
);

CREATE TABLE approvals (
    id           INTEGER PRIMARY KEY,
    series_id    INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    infohash     TEXT NOT NULL,
    title        TEXT NOT NULL,  -- the release title
    link         TEXT NOT NULL DEFAULT '',  -- .torrent URL
    view_url     TEXT NOT NULL DEFAULT '',
    source       TEXT NOT NULL DEFAULT '',
    grp          TEXT NOT NULL DEFAULT '',
    size         INTEGER NOT NULL DEFAULT 0,
    seeders      INTEGER NOT NULL DEFAULT 0,
    batch        INTEGER NOT NULL DEFAULT 0,
    episodes     TEXT NOT NULL DEFAULT '[]',  -- JSON: the wanted episodes the release covers
    ep_from      INTEGER,  -- the range the download will record
    ep_to        INTEGER,
    reasons      TEXT NOT NULL DEFAULT '[]',  -- JSON: why the planner picked it
    run_id       INTEGER,
    status       TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    decided_at   INTEGER,
    decided_by   TEXT NOT NULL DEFAULT '',  -- user, link, expiry, ...
    note         TEXT NOT NULL DEFAULT '',  -- what happened when it was carried out
    upgrade TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT 'run'
);

CREATE TABLE external_ids (
    namespace   TEXT NOT NULL,  -- provider.Namespace: anilist, mal, kitsu, anidb, ...
    external_id TEXT NOT NULL,
    series_id   INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    source      TEXT NOT NULL,  -- provenance: list:<instance>, metadata:<instance>, anime-relations, offline-db, user
    entry       INTEGER NOT NULL DEFAULT 0,  -- 1: the series' own entry at a list (the list's ID of it), 0: a cross reference
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (namespace, external_id)
);

CREATE TABLE id_conflicts (
    id              INTEGER PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('taken', 'differs')),
    namespace       TEXT NOT NULL,
    external_id     TEXT NOT NULL,
    series_id       INTEGER NOT NULL,
    other_series_id INTEGER NOT NULL DEFAULT 0,
    other_id        TEXT NOT NULL DEFAULT '',
    source          TEXT NOT NULL,
    hold            INTEGER NOT NULL DEFAULT 0,
    detail          TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'dismissed')),
    resolution      TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    UNIQUE (kind, namespace, external_id, series_id, other_series_id)
);

CREATE TABLE external_id_rejections (
    namespace   TEXT NOT NULL,
    external_id TEXT NOT NULL,
    series_id   INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    created_at  INTEGER NOT NULL,
    PRIMARY KEY (namespace, external_id, series_id)
);

CREATE TABLE series_relations (
    series_id     INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    namespace     TEXT NOT NULL,
    related_id    TEXT NOT NULL,
    relation_type TEXT NOT NULL,
    PRIMARY KEY (series_id, namespace, related_id, relation_type)
);

CREATE TABLE episode_state (
    series_id     INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    episode       INTEGER NOT NULL,
    state         TEXT NOT NULL CHECK (state IN ('wanted', 'downloading', 'on_disk', 'upgrading', 'acquired_removed', 'watched', 'skipped', 'blocked', 'unavailable')),
    download_id   INTEGER REFERENCES downloads(id) ON DELETE SET NULL,
    local_file_id INTEGER REFERENCES local_files(id) ON DELETE SET NULL,
    local_path    TEXT NOT NULL DEFAULT '',
    actor         TEXT NOT NULL,
    reason        TEXT NOT NULL DEFAULT '',
    updated_at    INTEGER NOT NULL,
    PRIMARY KEY (series_id, episode)
);

CREATE TABLE episode_keep (
    series_id  INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    episode    INTEGER NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    PRIMARY KEY (series_id, episode)
);

CREATE TABLE series_list_entries (
    series_id  INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    instance   TEXT NOT NULL,
    status     TEXT NOT NULL,
    progress   INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (series_id, instance)
);

CREATE TABLE embedded_torrents (
    instance     TEXT NOT NULL,  -- the [client] instance's name
    infohash     TEXT NOT NULL,  -- lower-case hex
    name         TEXT NOT NULL DEFAULT '',
    magnet       TEXT NOT NULL DEFAULT '',
    torrent      BLOB,  -- the .torrent file, once known
    save_path    TEXT NOT NULL,
    tags_json    TEXT NOT NULL DEFAULT '[]',
    category     TEXT NOT NULL DEFAULT '',
    stopped      INTEGER NOT NULL DEFAULT 0,  -- added stopped or paused: no transfer at all
    seeded       INTEGER NOT NULL DEFAULT 0,  -- the seeding rules stopped its upload
    uploaded     INTEGER NOT NULL DEFAULT 0,  -- payload bytes, all sessions
    downloaded   INTEGER NOT NULL DEFAULT 0,  -- payload bytes, all sessions
    added_at     INTEGER NOT NULL,
    completed_at INTEGER,
    verify INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (instance, infohash)
);

CREATE TABLE series_group_lock (
    series_id  INTEGER PRIMARY KEY REFERENCES series(id) ON DELETE CASCADE,
    group_name TEXT NOT NULL,
    origin     TEXT NOT NULL CHECK (origin IN ('schedule', 'download', 'inferred', 'manual', 'unlocked')),
    updated_at INTEGER NOT NULL,
    CHECK ((origin = 'unlocked') = (group_name = ''))
);

CREATE TABLE anilist_media (
    anilist_id    INTEGER PRIMARY KEY,
    format        TEXT NOT NULL DEFAULT '',
    season_year   INTEGER,
    title_romaji  TEXT NOT NULL DEFAULT '',
    title_english TEXT NOT NULL DEFAULT '',
    title_native  TEXT NOT NULL DEFAULT '',
    prequels      TEXT NOT NULL DEFAULT '',
    fetched_at    TEXT NOT NULL
);

CREATE TABLE watch_prompt_dismissed (
    series_id INTEGER PRIMARY KEY REFERENCES series(id) ON DELETE CASCADE,
    progress  INTEGER NOT NULL
);

CREATE TABLE audit_log (
    id     INTEGER PRIMARY KEY,
    at     INTEGER NOT NULL,  -- unix seconds (UTC)
    actor  TEXT NOT NULL,
    via    TEXT NOT NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    args   TEXT NOT NULL,  -- JSON of the allowlisted arguments
    result TEXT NOT NULL CHECK (result IN ('ok', 'error', 'denied', 'limited', 'refused')),
    detail TEXT NOT NULL
);

CREATE TABLE embedded_kept (
    instance TEXT NOT NULL,  -- the [client] instance's name
    path     TEXT NOT NULL,  -- absolute path of the file
    infohash TEXT NOT NULL,  -- lower-case hex
    size     INTEGER NOT NULL,  -- bytes
    mtime_ns INTEGER NOT NULL,  -- modification time, unix nanoseconds
    PRIMARY KEY (instance, path)
);

CREATE TABLE blocked_releases (
    series_id  INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    infohash   TEXT NOT NULL,  -- lower-case hex
    title      TEXT NOT NULL,  -- the release title when it was blocked
    blocked_at INTEGER NOT NULL,  -- unix seconds (UTC)
    blocked_by TEXT NOT NULL,  -- "user", "link" or "token:<name>"
    PRIMARY KEY (series_id, infohash)
);

CREATE TABLE episode_replacements (
    series_id    INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    episode      INTEGER NOT NULL,
    old_file_id  INTEGER NOT NULL,  -- local_files.id of the file to replace
    old_path     TEXT NOT NULL,  -- its path below library_root when asked
    infohash     TEXT NOT NULL,  -- the blocked release that produced it; '' when none is known
    requested_at INTEGER NOT NULL,  -- unix seconds (UTC)
    requested_by TEXT NOT NULL,
    PRIMARY KEY (series_id, episode)
);

CREATE TABLE upgrades (
    id          INTEGER PRIMARY KEY,
    series_id   INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    episode     INTEGER NOT NULL,
    infohash    TEXT NOT NULL,
    title       TEXT NOT NULL DEFAULT '',
    download_id INTEGER REFERENCES downloads(id) ON DELETE SET NULL,
    old_file_id INTEGER,  -- no foreign key: the row goes with the file
    old_path    TEXT NOT NULL DEFAULT '',
    old_quality TEXT NOT NULL DEFAULT '',
    new_quality TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL CHECK (state IN ('downloading', 'replaced', 'failed', 'rejected', 'cancelled')),
    note        TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    finished_at INTEGER
);

CREATE TABLE file_overrides (
    path       TEXT PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('episode', 'extra', 'ignore')),
    series_id  INTEGER,
    ep_from    REAL,
    ep_to      REAL,
    created_at TEXT NOT NULL
);

CREATE INDEX series_titles_normalized ON series_titles(normalized);

CREATE INDEX local_files_series ON local_files(series_id);

CREATE INDEX releases_series ON releases(series_id);

CREATE INDEX downloads_series ON downloads(series_id);

CREATE INDEX library_folders_series ON library_folders(series_id);

CREATE INDEX releases_last_seen ON releases(series_id, last_seen);

CREATE INDEX auth_sessions_expires ON auth_sessions(expires_at);

CREATE INDEX episode_history_episode ON episode_history(series_id, episode);

CREATE INDEX approvals_status ON approvals(status, id);

CREATE INDEX approvals_series ON approvals(series_id, status);

CREATE INDEX external_ids_series ON external_ids(series_id, namespace);

CREATE INDEX id_conflicts_status ON id_conflicts(status, id);

CREATE INDEX series_relations_related ON series_relations(namespace, related_id);

CREATE INDEX episode_state_download ON episode_state(download_id);

CREATE INDEX episode_state_file ON episode_state(local_file_id);

CREATE INDEX audit_log_at ON audit_log(at);

CREATE INDEX embedded_kept_infohash ON embedded_kept(instance, infohash);

CREATE INDEX upgrades_episode ON upgrades(series_id, episode);

CREATE INDEX upgrades_download ON upgrades(download_id);

CREATE INDEX decisions_series ON decisions(series_id, run_id DESC, infohash);
