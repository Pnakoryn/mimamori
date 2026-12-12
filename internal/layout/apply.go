// SPDX-License-Identifier: GPL-3.0-or-later

package layout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Apply carries out the moves of a Plan. A file held by a tracked torrent the client still
// lists is moved by the client (client.FileMover: the torrent's location once, then each
// file's name), so seeding goes on; with a client that cannot, it is skipped (waiting for
// seeding to end). The client moves a torrent's content as a whole, so a torrent moves only
// when every local file inside it has a free move. Other files are renamed, never over an
// existing file; a file Plan names a holder for (Move.Hash) is not renamed while the client
// still lists that torrent, even when its content is not at SavePath/Name. Each moved file's local_files row takes the new path, a moved torrent's
// download row the new save path.
// A series whose files all moved is locked to its layout folder, and old folders left
// empty are removed. dc may be nil (no client): files a download may hold are then skipped.
//
// It returns the number of files moved and the moves not carried out (with their reason,
// those of the plan included).
func Apply(ctx context.Context, st *store.Store, dc client.DownloadClient, libRoot string, moves []Move, now time.Time) (done int, skipped []Move, err error) {
	libRoot = filepath.Clean(libRoot)
	abs := func(rel string) string { return filepath.Join(libRoot, filepath.FromSlash(rel)) }
	var todo []Move
	for _, m := range moves {
		if m.Reason != "" {
			skipped = append(skipped, m)
		} else {
			todo = append(todo, m)
		}
	}
	if len(todo) == 0 {
		return 0, skipped, nil
	}
	downloads, err := st.ListDownloads(ctx)
	if err != nil {
		return 0, skipped, fmt.Errorf("layout: apply: %w", err)
	}
	tracked := map[string]store.Download{}
	for _, d := range downloads {
		if d.State == store.DownloadRemoved {
			continue
		}
		tracked[strings.ToLower(d.InfoHash)] = d
		if d.ClientID != "" {
			tracked[strings.ToLower(d.ClientID)] = d
		}
	}
	var torrents []client.Torrent
	listed := map[string]bool{} // every hash the client lists, lower case
	if dc != nil {
		all, err := dc.List(ctx, "")
		if err != nil {
			return 0, skipped, fmt.Errorf("layout: apply: %w", err)
		}
		for _, t := range all {
			listed[strings.ToLower(t.Hash)] = true
			if _, ok := tracked[strings.ToLower(t.Hash)]; ok && t.Name != "" && t.SavePath != "" {
				torrents = append(torrents, t)
			}
		}
	}
	mover, _ := dc.(client.FileMover)
	torrentFiles := map[string][]string{} // a torrent's files (relative to its save path), by hash
	// heldBy returns the tracked torrent whose content holds the file.
	// A torrent without a root folder (content == save path) holds only the files Plan
	// names it for (Move.Hash) that the client lists among the torrent's files: a foreign
	// file in the same folder is not the torrent's.
	heldBy := func(m Move) (client.Torrent, bool, error) {
		p := abs(m.From)
		for _, t := range torrents {
			if !within(t.Content(), p) {
				continue
			}
			if t.ContentIsSavePath() {
				if !sameTorrent(tracked, t, m.Hash) {
					continue
				}
				if mover != nil {
					list, ok := torrentFiles[t.Hash]
					if !ok {
						var err error
						if list, err = mover.Files(ctx, t.Hash); err != nil {
							return client.Torrent{}, false, fmt.Errorf("files of torrent %s: %w", t.Hash, err)
						}
						torrentFiles[t.Hash] = list
					}
					rel, err := filepath.Rel(filepath.Clean(t.SavePath), p)
					if err != nil || !slices.Contains(list, filepath.ToSlash(rel)) {
						continue
					}
				}
			}
			return t, true, nil
		}
		return client.Torrent{}, false, nil
	}
	// stillListed reports whether the client still lists the download Plan named as the
	// file's holder. Its content may sit elsewhere than SavePath/Name (no root folder, a
	// renamed torrent), so such a file is not renamed behind the client's back.
	stillListed := func(hash string) bool {
		if hash == "" {
			return false
		}
		d, ok := tracked[strings.ToLower(hash)]
		return listed[strings.ToLower(hash)] || ok && (listed[strings.ToLower(d.InfoHash)] || d.ClientID != "" && listed[strings.ToLower(d.ClientID)])
	}

	files := map[int64]map[string]store.LocalFile{} // the series' local files by path
	fileOf := func(m Move) (store.LocalFile, error) {
		if files[m.SeriesID] == nil {
			list, err := st.ListLocalFilesBySeries(ctx, m.SeriesID)
			if err != nil {
				return store.LocalFile{}, err
			}
			files[m.SeriesID] = map[string]store.LocalFile{}
			for _, f := range list {
				files[m.SeriesID][f.Path] = f
			}
		}
		f, ok := files[m.SeriesID][m.From]
		if !ok {
			return f, fmt.Errorf("%s: %w", m.From, store.ErrNotFound)
		}
		return f, nil
	}
	// record moves the file's row to its new path.
	record := func(m Move) error {
		f, err := fileOf(m)
		if err != nil {
			return err
		}
		f.Path, f.ScannedAt = m.To, now
		return st.WithTx(ctx, func(tx *store.Tx) error {
			if err := tx.UpsertLocalFile(ctx, f); err != nil {
				return err
			}
			return tx.DeleteLocalFile(ctx, m.From)
		})
	}

	skip := func(m Move, reason string) {
		m.Reason = reason
		skipped = append(skipped, m)
	}
	var moved []Move
	byTorrent := map[string][]Move{}
	var hashes []string // torrents in order of their first move
	for _, m := range todo {
		t, held, err := heldBy(m)
		if err != nil {
			return done, skipped, fmt.Errorf("layout: apply: %w", err)
		}
		switch {
		case held:
			if _, ok := byTorrent[t.Hash]; !ok {
				hashes = append(hashes, t.Hash)
			}
			byTorrent[t.Hash] = append(byTorrent[t.Hash], m)
		case m.Hash != "" && dc == nil:
			skip(m, ReasonWaiting) // no client to ask whether it still seeds
		case stillListed(m.Hash):
			skip(m, ReasonWaiting) // its torrent still seeds, its content elsewhere than SavePath/Name
		default:
			ok, err := renameFile(abs(m.From), abs(m.To))
			if err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
			if !ok {
				skip(m, "conflict: "+path.Base(m.To)+" exists")
				continue
			}
			if err := record(m); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
			done++
			moved = append(moved, m)
		}
	}

	var allRows []store.LocalFile // every local file, loaded for the first torrent to move
	for _, h := range hashes {
		group := byTorrent[h]
		var t client.Torrent
		for _, x := range torrents {
			if x.Hash == h {
				t = x
			}
		}
		if mover == nil {
			for _, m := range group {
				skip(m, ReasonWaiting)
			}
			continue
		}
		dir := path.Dir(group[0].To)
		if slices.ContainsFunc(group, func(m Move) bool { return path.Dir(m.To) != dir }) {
			for _, m := range group {
				skip(m, "the torrent's files go to different folders")
			}
			continue
		}
		// setLocation moves the torrent's whole content: every library file in it must move
		// with the group, or its row would keep a path that no longer exists.
		if slices.ContainsFunc(group, func(m Move) bool { return exists(libRoot, m.To) }) {
			for _, m := range group {
				if exists(libRoot, m.To) {
					skip(m, "conflict: "+path.Base(m.To)+" exists")
				} else {
					skip(m, ReasonTorrentHeld)
				}
			}
			continue
		}
		if allRows == nil {
			if allRows, err = st.ListLocalFiles(ctx); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
		}
		content := t.Content()
		oldSave, newSave := filepath.Clean(t.SavePath), abs(dir)
		// Without a move no setLocation runs, so library files outside the group (renamed by
		// an earlier, half-finished Apply) keep their paths and need not move.
		if oldSave != newSave && slices.ContainsFunc(allRows, func(f store.LocalFile) bool {
			if !within(content, abs(f.Path)) || slices.ContainsFunc(group, func(m Move) bool { return m.From == f.Path }) {
				return false
			}
			if !t.ContentIsSavePath() {
				return true
			}
			// No root folder: other torrents' files share the folder and are not moved with this one.
			rel, err := filepath.Rel(filepath.Clean(t.SavePath), abs(f.Path))
			return err == nil && slices.Contains(torrentFiles[t.Hash], filepath.ToSlash(rel))
		}) {
			for _, m := range group {
				skip(m, ReasonTorrentHeld)
			}
			continue
		}
		if oldSave != newSave {
			if err := os.MkdirAll(newSave, 0o775); err != nil { //nolint:gosec // G301: series folders are group-writable for qBittorrent (DEPLOY.md, UMask=0002)
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
			if err := mover.SetLocation(ctx, t.Hash, newSave); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: move torrent %s: %w", t.Hash, err)
			}
			d := tracked[strings.ToLower(t.Hash)]
			d.SavePath = newSave
			if err := st.UpsertDownload(ctx, d); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
		}
		rootFolder := false // the files sit in a root folder the renames leave behind
		for _, m := range group {
			oldRel, err := filepath.Rel(oldSave, abs(m.From))
			if err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
			rootFolder = rootFolder || strings.Contains(filepath.ToSlash(oldRel), "/")
			if err := mover.RenameFile(ctx, t.Hash, filepath.ToSlash(oldRel), path.Base(m.To)); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: rename in torrent %s: %w", t.Hash, err)
			}
			if err := record(m); err != nil {
				return done, skipped, fmt.Errorf("layout: apply: %w", err)
			}
			done++
			moved = append(moved, m)
		}
		// The renames lifted the files out of the root folder: drop it if it is empty.
		// The folder is named after the content path (the client may have renamed it), not t.Name.
		if rootName := filepath.Base(content); rootFolder && !t.ContentIsSavePath() && filepath.IsLocal(rootName) {
			root := filepath.Join(newSave, rootName)
			if fi, err := os.Lstat(root); err == nil && fi.IsDir() && root != libRoot && within(libRoot, root) {
				_ = os.Remove(root) // fails on a folder that is not empty
			}
		}
	}

	// Lock every series whose files are all in place to its layout folder.
	left := map[int64]bool{}
	for _, m := range skipped {
		left[m.SeriesID] = true
	}
	locked := map[int64]bool{}
	for _, m := range moved {
		if left[m.SeriesID] || locked[m.SeriesID] {
			continue
		}
		locked[m.SeriesID] = true
		dir := path.Dir(m.To)
		if err := st.SetSeriesFolder(ctx, m.SeriesID, &dir, true); err != nil {
			return done, skipped, fmt.Errorf("layout: apply: %w", err)
		}
	}
	removeEmpty(libRoot, moved)
	return done, skipped, nil
}

// sameTorrent reports whether hash (a download's info hash or client id) names t.
func sameTorrent(tracked map[string]store.Download, t client.Torrent, hash string) bool {
	if hash == "" {
		return false
	}
	h := strings.ToLower(hash)
	if h == strings.ToLower(t.Hash) {
		return true
	}
	d, ok := tracked[h]
	return ok && (strings.EqualFold(d.InfoHash, t.Hash) || d.ClientID != "" && strings.EqualFold(d.ClientID, t.Hash))
}

// renameFile moves from to to unless to exists (ok false then). It creates to's folder.
func renameFile(from, to string) (ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o775); err != nil { //nolint:gosec // G301: series folders are group-writable for qBittorrent (DEPLOY.md, UMask=0002)
		return false, err
	}
	if _, err := os.Lstat(to); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.Rename(from, to); err != nil {
		return false, err
	}
	return true, nil
}

// removeEmpty removes the folders the moves left empty, deepest first, up to (not
// including) the library root.
func removeEmpty(libRoot string, moved []Move) {
	seen := map[string]bool{}
	var dirs []string
	for _, m := range moved {
		for d := path.Dir(m.From); d != "." && d != "/" && !seen[d]; d = path.Dir(d) {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	// Deeper paths first: a parent is only empty once its children are gone.
	slices.SortFunc(dirs, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
	for _, d := range dirs {
		_ = os.Remove(filepath.Join(libRoot, filepath.FromSlash(d))) // fails on a folder that is not empty
	}
}
