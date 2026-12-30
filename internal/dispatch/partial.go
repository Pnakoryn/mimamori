// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// pendingCleanup bounds the removal of a torrent whose file selection failed.
const pendingCleanup = 30 * time.Second

// Downloads of a part of a batch (docs/DESIGN.md §4.2.4). The steps of a new one, and what a
// crash after each leaves behind for recoverPending:
//
//  1. add the torrent stopped, tagged client.PendingTag only: no row, so it is removed;
//  2. select its files and read the selection back: the same;
//  3. write the row: the selection is known to be right, so steps 4 and 5 are done again;
//  4. start the torrent;
//  5. swap the pending tag for the real ones.
//
// The torrent is never started with a wrong selection: any failure before step 3 removes it.
// Its files are never deleted then. Nothing was downloaded, and clients delete every file of
// a torrent, also one left out, which may be an episode in the library.

// addPartial downloads the files p.Files of a torrent. t is the torrent when the client has
// it already (live), from the completed download again.
func (d *Dispatcher) addPartial(ctx context.Context, runID int64, p addTarget, row store.Download, t client.Torrent, live bool,
	again *store.Download, e *Entry) {
	hash := row.InfoHash
	sel, ok := client.SelectorOf(d.dl)
	if !ok {
		d.fail(ctx, runID, e, p, errors.New("the download client cannot download a part of a torrent"))
		return
	}
	row.Partial, row.Episodes = true, slices.Clone(p.Episodes)
	record := func() error {
		if again != nil {
			return d.st.RedownloadDownload(ctx, row)
		}
		return d.st.UpsertDownload(ctx, row)
	}
	if live {
		extended, err := extend(ctx, sel, t, p.Files)
		if err != nil {
			d.fail(ctx, runID, e, p, fmt.Errorf("select more files: %w", err))
			return
		}
		if extended {
			row.ClientID, row.SavePath = t.Hash, t.SavePath
			// The range keeps covering the files the torrent holds already (layout.holder);
			// Episodes says what is coming.
			if again.EpFrom != nil && again.EpTo != nil && row.EpFrom != nil && row.EpTo != nil {
				from, to := min(*again.EpFrom, *row.EpFrom), max(*again.EpTo, *row.EpTo)
				row.EpFrom, row.EpTo = &from, &to
			}
			e.Action, e.SavePath = ActionAdded, t.SavePath
			d.opts.Log.Info("selected more files of a torrent", "title", p.Title, "series", p.SeriesID, "episodes", p.Episodes)
			if err := record(); err != nil {
				e.Err = fmt.Errorf("record download: %w", err)
			}
			return
		}
		// The files are missing on disk although the client has them: add the torrent anew.
		if err := d.dl.Remove(ctx, t.Hash, false); err != nil {
			d.fail(ctx, runID, e, p, fmt.Errorf("remove the finished torrent before adding it again: %w", err))
			return
		}
	}

	dir, err := d.seriesDir(ctx, p.SeriesID)
	if err != nil {
		d.fail(ctx, runID, e, p, fmt.Errorf("series folder: %w", err))
		return
	}
	req := d.addRequest(p, hash, dir, d.opts.DownloadDir)
	if err := resolveLink(ctx, p, &req); err != nil {
		d.fail(ctx, runID, e, p, err)
		return
	}
	row.ClientID, row.SavePath = hash, req.SavePath
	if err := d.addSelected(ctx, sel, hash, req, p.Files); err != nil {
		d.fail(ctx, runID, e, p, err)
		return
	}
	if err := record(); err != nil {
		d.dropPending(ctx, hash)
		d.fail(ctx, runID, e, p, fmt.Errorf("record download: %w", err))
		return
	}
	e.Action, e.SavePath = ActionAdded, dir
	d.opts.Log.Info("added a part of a torrent", "title", p.Title, "series", p.SeriesID, "episodes", p.Episodes, "path", dir)
	if err := finishPending(ctx, sel, hash, p.SeriesID); err != nil {
		e.Err = fmt.Errorf("start the torrent (tried again on the next run): %w", err)
	}
}

// addSelected adds the torrent stopped and selects its files. After an error the client does
// not hold it (or holds a torrent that was there before and is not ours).
func (d *Dispatcher) addSelected(ctx context.Context, sel client.FileSelector, hash string, req client.AddRequest, files *store.FileSelection) error {
	if req.Magnet != "" {
		return errors.New("a part of a torrent needs its .torrent file, not a magnet link")
	}
	// A torrent the user added must not be changed, let alone removed.
	all, err := d.dl.List(ctx, "")
	if err != nil {
		return fmt.Errorf("list client: %w", err)
	}
	if slices.ContainsFunc(all, func(t client.Torrent) bool { return strings.EqualFold(t.Hash, hash) }) {
		return errors.New("the client already holds this torrent, added by someone else")
	}
	req.InfoHash, req.Paused = hash, true
	req.Category, req.Tags = d.opts.Category, []string{client.PendingTag}
	if err := d.dl.Add(ctx, req); err != nil {
		d.dropPending(ctx, hash)
		return fmt.Errorf("add to client: %w", err)
	}
	if err := d.selectNew(ctx, sel, hash, files); err != nil {
		d.dropPending(ctx, hash)
		if !errors.Is(err, client.ErrNotSelected) {
			return fmt.Errorf("select files: %w", err) // the client or the run stopped: just try again
		}
		// The planner would pick it the same way on every run.
		if merr := planner.MarkUnselectable(context.WithoutCancel(ctx), d.st, hash); merr != nil {
			d.opts.Log.Warn("could not note that the files cannot be selected", "hash", hash, "err", merr)
		}
		return fmt.Errorf("select files: %w", err)
	}
	return nil
}

// selectNew leaves out files.Skip of a torrent just added, and checks the selection. A file
// that is on disk already stays selected: the client verifies and seeds it, while qBittorrent
// can be set to move the files left out into a folder ".unwanted", out of the library.
func (d *Dispatcher) selectNew(ctx context.Context, sel client.FileSelector, hash string, files *store.FileSelection) error {
	ts, err := d.dl.List(ctx, client.PendingTag)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ts, func(t client.Torrent) bool { return strings.EqualFold(t.Hash, hash) })
	if i < 0 {
		return errors.New("the client does not list the torrent")
	}
	list, err := sel.FileList(ctx, hash)
	if err != nil {
		return err
	}
	keep, skip := matchFiles(list, files.Keep), matchFiles(list, files.Skip)
	if len(keep) != len(files.Keep) || len(skip) != len(files.Skip) || len(keep)+len(skip) != len(list) {
		return fmt.Errorf("%w: the client lists other files than the torrent file (%d, expected %d)", client.ErrNotSelected,
			len(list), len(files.Keep)+len(files.Skip))
	}
	at := filePath(ts[i], list)
	for id, f := range skip {
		if onDisk(at(f)) {
			keep[id] = f
			delete(skip, id)
		}
	}
	if err := sel.SelectFiles(ctx, hash, indexes(keep), indexes(skip)); err != nil {
		return err
	}
	if list, err = sel.FileList(ctx, hash); err != nil {
		return err
	}
	for _, f := range list {
		if _, left := skip[f.Index]; f.Selected == left {
			return fmt.Errorf("%w: %q", client.ErrNotSelected, f.Path)
		}
	}
	return nil
}

// filePath tells where the files of the torrent's list are. Their paths start at the folder
// above its content, or at the content itself when the torrent has no folder of its own.
func filePath(t client.Torrent, list []client.File) func(client.File) string {
	base := t.Content()
	if len(list) > 0 {
		if root, _, _ := strings.Cut(list[0].Path, "/"); root == filepath.Base(base) {
			base = filepath.Dir(base)
		}
	}
	return func(f client.File) string { return filepath.Join(base, filepath.FromSlash(f.Path)) }
}

func onDisk(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// extend selects the files of files.Keep that the finished torrent t of ours left out; it
// never deselects one. It reports false when that does not bring every video: the client has
// one already that is not on disk (it was deleted since), or no longer lists one by its name.
func extend(ctx context.Context, sel client.FileSelector, t client.Torrent, files *store.FileSelection) (bool, error) {
	list, err := sel.FileList(ctx, t.Hash)
	if err != nil {
		return false, err
	}
	var videos []string
	for _, p := range files.Keep {
		if isVideo(p) {
			videos = append(videos, p)
		}
	}
	have := matchFiles(list, videos)
	if len(have) != len(videos) {
		return false, nil
	}
	at, missing := filePath(t, list), false
	for _, f := range have {
		if f.Progress >= 1 && !onDisk(at(f)) {
			return false, nil
		}
		missing = missing || f.Progress < 1
	}
	if !missing {
		return false, nil
	}
	var on []int
	for _, f := range matchFiles(list, files.Keep) {
		if !f.Selected {
			on = append(on, f.Index)
		}
	}
	slices.Sort(on)
	if len(on) > 0 {
		if err := sel.SelectFiles(ctx, t.Hash, on, nil); err != nil {
			return false, err
		}
	}
	return true, sel.Start(ctx, t.Hash) // the client may have stopped it at its share ratio
}

func isVideo(p string) bool {
	ext := strings.TrimPrefix(filepath.Ext(p), ".")
	return slices.ContainsFunc(config.VideoExtensions(), func(v string) bool { return strings.EqualFold(v, ext) })
}

// matchFiles finds paths (of the .torrent file) in the client's list, by path and never by
// position; the result is by File.Index. A client set to create no folder for a torrent lists
// the files without the torrent's own one: then all paths are taken without it.
func matchFiles(list []client.File, paths []string) map[int]client.File {
	byPath := map[string]client.File{}
	for _, f := range list {
		byPath[f.Path] = f
	}
	find := func(strip bool) map[int]client.File {
		out := map[int]client.File{}
		for _, p := range paths {
			if strip {
				_, p, _ = strings.Cut(p, "/")
			}
			if f, ok := byPath[p]; ok {
				out[f.Index] = f
			}
		}
		return out
	}
	if out := find(false); len(out) > 0 {
		return out
	}
	return find(true)
}

func indexes(files map[int]client.File) []int {
	out := make([]int, 0, len(files))
	for i := range files {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

func finishPending(ctx context.Context, sel client.FileSelector, hash string, seriesID int64) error {
	if err := sel.Start(ctx, hash); err != nil {
		return err
	}
	return sel.Retag(ctx, hash, []string{client.Tag, client.SeriesTag(seriesID)}, []string{client.PendingTag})
}

// dropPending removes the torrent if it is one we were still selecting files of. It runs even
// when ctx ended; what it cannot remove, recoverPending does.
func (d *Dispatcher) dropPending(ctx context.Context, hash string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pendingCleanup)
	defer cancel()
	ts, err := d.dl.List(ctx, client.PendingTag)
	if err == nil && slices.ContainsFunc(ts, func(t client.Torrent) bool { return strings.EqualFold(t.Hash, hash) }) {
		err = d.dl.Remove(ctx, hash, false)
	}
	if err != nil {
		d.opts.Log.Warn("could not remove a torrent that was not started; tried again on the next run", "hash", hash, "err", err)
	}
}

// recoverPending finishes or removes the torrents whose file selection was interrupted (mu is
// held, so none is in progress). A failure is logged: the next pass tries again.
func (d *Dispatcher) recoverPending(ctx context.Context) {
	sel, ok := client.SelectorOf(d.dl)
	if !ok {
		return
	}
	ts, err := d.dl.List(ctx, client.PendingTag)
	if err != nil || len(ts) == 0 {
		return // an unreachable client is reported by the caller's own listing
	}
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		d.opts.Log.Warn("unfinished file selection", "err", err)
		return
	}
	for _, t := range ts {
		i := slices.IndexFunc(rows, func(r store.Download) bool {
			return strings.EqualFold(r.InfoHash, t.Hash) && r.Partial && r.SeriesID != nil &&
				slices.Contains([]store.DownloadState{store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled}, r.State)
		})
		if i >= 0 {
			err = finishPending(ctx, sel, t.Hash, *rows[i].SeriesID)
		} else {
			err = d.dl.Remove(ctx, t.Hash, false)
		}
		d.opts.Log.Info("recovered an unfinished file selection", "hash", t.Hash, "started", i >= 0, "err", err)
	}
}

// RemoveUnfinished removes the torrent of an unfinished download with its files. Clients
// delete every file of a torrent, so when a partial download shares its torrent with episodes
// that are in the library (under root) already, only the files it was still fetching go.
func RemoveUnfinished(ctx context.Context, st *store.Store, dl client.DownloadClient, root string, row store.Download, log *slog.Logger) error {
	sel, ok := client.SelectorOf(dl)
	if !row.Partial || !ok {
		return dl.Remove(ctx, row.InfoHash, true)
	}
	ts, err := dl.List(ctx, "")
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ts, func(t client.Torrent) bool { return strings.EqualFold(t.Hash, row.InfoHash) })
	if i < 0 {
		return nil // gone already
	}
	list, err := sel.FileList(ctx, ts[i].Hash)
	if err != nil {
		return err
	}
	local, err := st.ListLocalFiles(ctx)
	if err != nil {
		return err
	}
	keep := map[string]bool{} // library files of other episodes
	for _, f := range local {
		if f.Status == store.FilePresent && !slices.ContainsFunc(f.WholeEpisodes(), func(e int) bool { return slices.Contains(row.Episodes, e) }) {
			keep[filepath.Join(root, filepath.FromSlash(f.Path))] = true
		}
	}
	at := filePath(ts[i], list)
	if !slices.ContainsFunc(list, func(f client.File) bool { return keep[at(f)] }) {
		return dl.Remove(ctx, ts[i].Hash, true)
	}
	if err := dl.Remove(ctx, ts[i].Hash, false); err != nil {
		return err
	}
	for _, f := range list {
		p := at(f)
		if !f.Selected || f.Progress >= 1 || keep[p] || !filepath.IsLocal(filepath.FromSlash(f.Path)) || !onDisk(p) {
			continue
		}
		if err := os.Remove(p); err != nil {
			log.Warn("could not delete an unfinished file", "file", p, "err", err)
		}
	}
	return nil
}
