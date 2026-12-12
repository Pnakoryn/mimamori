// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// noteUntracked is the archive note of a COMPLETED series the app never saw monitored and
// never downloaded for: it was finished before it entered the catalog.
const noteUntracked = "finished before it was tracked: not archived automatically"

// archive moves the folders of COMPLETED series to archive_root, only those the app
// tracked before they were finished (store.Series.Tracked or a downloads row). It
// runs after a successful sync and never fails it: a failed COMPLETED fetch only logs a warning. It
// returns the number of series archived (planned ones in a dry run count as none).
func (r *runner) archive(ctx context.Context) int {
	root := r.cfg.ArchiveRoot
	if root == "" {
		return 0
	}
	st, log := r.o.d.Store, r.o.d.Log
	ids, err := r.o.d.List.Completed(ctx, st)
	if err != nil {
		log.Warn("archive: completed fetch failed", "err", err)
		return 0
	}
	done := func(id int64) bool { return slices.Contains(ids, id) }
	downloads, err := st.ListDownloads(ctx)
	if err != nil {
		log.Warn("archive: downloads", "err", err)
		return 0
	}
	if !r.dry {
		r.clearStaleNotes(ctx, done)
		downloads = r.dropLeftClient(ctx, downloads)
	}
	archived := 0
	for _, id := range ids {
		sr, err := st.GetSeries(ctx, id)
		if err != nil {
			log.Warn("archive failed", "series", id, "err", err)
			continue
		}
		if sr.ArchivedAt != nil || sr.FolderPath == nil {
			continue
		}
		note := func(n string) {
			if r.dry || sr.ArchiveNote == n { // a dry run changes nothing in the store
				return
			}
			if err := st.SetSeriesArchiveNote(ctx, id, n); err != nil {
				log.Warn("archive: note", "series", id, "err", err)
			}
		}
		if !sr.Tracked && !slices.ContainsFunc(downloads, func(d store.Download) bool {
			return d.SeriesID != nil && *d.SeriesID == id
		}) { // finished before the app saw it monitored: the owner did not ask for a move
			note(noteUntracked)
			continue
		}
		if n := r.torrentsIn(sr, downloads); n > 0 {
			note(fmt.Sprintf("waiting for %d torrents", n))
			continue
		}
		now := r.o.d.Now()
		res, err := library.Archive(ctx, st, r.cfg.LibraryRoot, root, id, done, r.dry, now)
		switch {
		case errors.Is(err, library.ErrNoFolder):
			note("no folder")
			continue
		case errors.Is(err, library.ErrAlreadyArchived):
			continue
		case errors.Is(err, library.ErrFolderShared):
			note(err.Error())
			continue
		case err != nil:
			note(err.Error())
			log.Warn("archive failed", "series", id, "err", err)
			continue
		}
		if r.dry {
			log.Info("would archive", "series", id, "from", res.From, "to", res.To, "files", res.Files)
			continue
		}
		log.Info("archived series", "series", id, "from", res.From, "to", res.To, "files", res.Files)
		archived++
		if err := st.RecordAudit(ctx, store.AuditEntry{At: now, Actor: "system", Action: "series.archive",
			Target: "series:" + strconv.FormatInt(id, 10),
			Args:   audit.Args([]string{"from", "to", "files"}, map[string]any{"from": res.From, "to": res.To, "files": res.Files}),
			Result: "ok"}); err != nil {
			log.Warn("archive: audit", "series", id, "err", err)
		}
	}
	if archived > 0 {
		if err := mediaserver.Refresh(ctx, r.o.d.MediaServers); err != nil {
			log.Warn("media server refresh failed", "err", err)
		}
	}
	return archived
}

// dropLeftClient marks completed downloads whose torrent the client no longer holds as removed
// (they left the client after finishing), so they stop blocking the archive. Rows still in the
// client, rows in any other state, and every row when the client cannot be listed are kept.
func (r *runner) dropLeftClient(ctx context.Context, downloads []store.Download) []store.Download {
	cl := r.client()
	if cl == nil {
		return downloads
	}
	log := r.o.d.Log
	ts, err := cl.List(ctx, client.Tag)
	if err != nil {
		log.Warn("archive: list client", "err", err)
		return downloads
	}
	live := map[string]bool{}
	for _, t := range ts {
		live[strings.ToLower(t.Hash)] = true
	}
	for i, d := range downloads {
		if d.State != store.DownloadCompleted || live[strings.ToLower(d.InfoHash)] {
			continue
		}
		d.State, d.Error = store.DownloadRemoved, "left the client after finishing"
		if err := r.o.d.Store.UpsertDownload(ctx, d); err != nil {
			log.Warn("archive: mark download removed", "hash", d.InfoHash, "err", err)
			continue
		}
		downloads[i] = d
	}
	return downloads
}

// torrentsIn counts the app's downloads that are still in the client and save into the series
// folder or below it, whatever series they belong to (or none): library.Archive moves the
// whole folder, including the files of other series that share it. Rows hold local paths: the client maps its own
// paths back through its path_map before they are stored.
func (r *runner) torrentsIn(sr store.Series, downloads []store.Download) int {
	dir := *sr.FolderPath
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.cfg.LibraryRoot, filepath.FromSlash(dir))
	}
	dir = filepath.Clean(dir)
	n := 0
	for _, d := range downloads {
		if d.State == store.DownloadRemoved || d.SavePath == "" {
			continue
		}
		rel, err := filepath.Rel(dir, filepath.Clean(d.SavePath))
		if err == nil && filepath.IsLocal(rel) {
			n++
		}
	}
	return n
}

// clearStaleNotes clears the archive note of every series that is not COMPLETED any more.
func (r *runner) clearStaleNotes(ctx context.Context, done func(int64) bool) {
	st, log := r.o.d.Store, r.o.d.Log
	all, err := st.ListSeries(ctx)
	if err != nil {
		log.Warn("archive: list series", "err", err)
		return
	}
	for _, s := range all {
		if s.ArchiveNote == "" || done(s.ID) {
			continue
		}
		if err := st.SetSeriesArchiveNote(ctx, s.ID, ""); err != nil {
			log.Warn("archive: clear note", "series", s.ID, "err", err)
		}
	}
}
