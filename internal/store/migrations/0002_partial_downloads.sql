-- Downloads of only some episodes of a batch (issue 14).
-- partial: the client downloads only the episodes in downloads.episodes, not ep_from to ep_to.
-- files: the file selection of a queued pick as JSON, empty for a whole torrent.
ALTER TABLE downloads ADD COLUMN partial INTEGER NOT NULL DEFAULT 0;
ALTER TABLE approvals ADD COLUMN files TEXT NOT NULL DEFAULT '';
