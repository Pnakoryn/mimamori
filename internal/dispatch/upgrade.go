// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// RecycleDir is the folder below library_root that replaced files are moved to. It is
// hidden, so the scanner never counts what is in it; emptying it is the user's call.
const RecycleDir = ".mimamori-recycle"

// recordUpgrade stores the upgrade of a download that was just recorded.
func (d *Dispatcher) recordUpgrade(ctx context.Context, p addTarget, hash string) error {
	id, err := d.st.DownloadID(ctx, hash)
	if err != nil {
		return err
	}
	_, err = d.st.InsertUpgrade(ctx, store.Upgrade{SeriesID: p.SeriesID, InfoHash: hash, Title: p.Title, DownloadID: &id,
		UpgradeSpec: *p.Upgrade, State: store.UpgradeDownloading, CreatedAt: d.opts.Now()})
	return err
}

// finishUpgrades settles the upgrades whose download is over (docs/DESIGN.md §4.2.13). A
// failed, stalled or vanished download ends the upgrade with the old file kept. A completed
// one (the series was rescanned already) replaces the old file: the new file must count as
// the episode, the old torrent (ours, single-episode, completed) leaves the client with its
// files kept, and the old file and its hard-linked names move to RecycleDir. The new
// download is never touched, so it keeps seeding. A step that fails for a reason that may
// pass (the client, the file system) leaves the upgrade open for the next pass.
func (d *Dispatcher) finishUpgrades(ctx context.Context, live map[string]client.Torrent, now time.Time, rep *TrackReport) error {
	ups, err := d.st.ListUpgrades(ctx)
	if err != nil {
		return err
	}
	var open []store.Upgrade
	for _, u := range ups {
		if u.State == store.UpgradeDownloading {
			open = append(open, u)
		}
	}
	if len(open) == 0 {
		return nil
	}
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]store.Download{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	for _, u := range open {
		var dl store.Download
		ok := u.DownloadID != nil
		if ok {
			dl, ok = byID[*u.DownloadID]
		}
		var note string
		switch {
		case !ok:
			note = "its download is gone"
		case dl.State == store.DownloadFailed || dl.State == store.DownloadRemoved:
			note = "download " + string(dl.State) + ": " + dl.Error
		case dl.State == store.DownloadCompleted:
			done, why, err := d.replace(ctx, u, dl, rows, live)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				d.opts.Log.Warn("upgrade: replace", "series", u.SeriesID, "episode", u.Episode, "err", err)
				rep.Errors = append(rep.Errors, fmt.Errorf("upgrade of %s: %w", u.OldPath, err))
				continue
			}
			if done {
				if fin, err := d.st.FinishUpgrade(ctx, u.ID, store.UpgradeReplaced, why, now); err != nil {
					return err
				} else if fin {
					u.State, u.Note = store.UpgradeReplaced, why
					rep.Upgraded = append(rep.Upgraded, u)
					d.opts.Log.Info("upgraded", "series", u.SeriesID, "episode", u.Episode, "note", why)
				}
				if err := d.st.EndReplacement(ctx, u.SeriesID, u.Episode); err != nil {
					return err
				}
				continue
			}
			note = why
		default:
			continue // still on its way
		}
		fin, err := d.st.FinishUpgrade(ctx, u.ID, store.UpgradeFailed, note, now)
		if err != nil {
			return err
		}
		// A replacement the user asked for ends with it: the old file stays on disk.
		if err := d.st.EndReplacement(ctx, u.SeriesID, u.Episode); err != nil {
			return err
		}
		if fin {
			u.State, u.Note = store.UpgradeFailed, note
			rep.UpgradeFailed = append(rep.UpgradeFailed, u)
			d.opts.Log.Info("upgrade not done, old file kept", "series", u.SeriesID, "episode", u.Episode, "why", note)
		}
	}
	return nil
}

// replace replaces the old file of a completed upgrade. done false with a reason ends the
// upgrade as failed (old file kept); an error leaves it open.
func (d *Dispatcher) replace(ctx context.Context, u store.Upgrade, dl store.Download, rows []store.Download,
	live map[string]client.Torrent) (done bool, why string, err error) {
	files, err := d.st.ListLocalFilesBySeries(ctx, u.SeriesID)
	if err != nil {
		return false, "", err
	}
	abs := func(rel string) string { return filepath.Join(d.opts.Root, filepath.FromSlash(rel)) }
	var old *store.LocalFile
	for i := range files {
		if files[i].ID == u.OldFileID {
			old = &files[i]
		}
	}
	if old == nil || !slices.Contains(old.WholeEpisodes(), u.Episode) {
		// Renamed, deleted or re-identified meanwhile: there is nothing left to replace, and
		// guessing which file it became could recycle the wrong one.
		return false, "the old file " + u.OldPath + " changed while the upgrade downloaded", nil
	}
	if plain, err := d.checkPlainFile(old.Path); err != nil {
		return false, "", fmt.Errorf("old file: %w", err) // the file system may answer next pass
	} else if !plain {
		return false, "the old file " + old.Path + " is not a plain file inside the library; kept", nil
	}
	oldInfo, err := os.Stat(abs(old.Path))
	if err != nil {
		return false, "", fmt.Errorf("old file: %w", err)
	}
	var newFile *store.LocalFile
	for i := range files {
		f := &files[i]
		if f.ID == old.ID || !slices.Equal(f.WholeEpisodes(), []int{u.Episode}) {
			continue
		}
		if fi, err := os.Stat(abs(f.Path)); err == nil && !os.SameFile(fi, oldInfo) {
			newFile = f
			break
		}
	}
	if newFile == nil {
		return false, fmt.Sprintf("the download left no file that counts as episode %d; kept %s", u.Episode, old.Path), nil
	}
	newInfo, err := os.Stat(abs(newFile.Path))
	if err != nil {
		return false, "", fmt.Errorf("new file: %w", err)
	}

	// The old file's torrent: a completed single-episode download of ours other than the new
	// one. It leaves the client (files kept) so it does not error on the moved file.
	for _, r := range rows {
		if r.ID == dl.ID || r.SeriesID == nil || *r.SeriesID != u.SeriesID || r.State != store.DownloadCompleted ||
			r.EpFrom == nil || r.EpTo == nil || *r.EpFrom != u.Episode || *r.EpTo != u.Episode {
			continue
		}
		if t, ok := live[strings.ToLower(r.InfoHash)]; ok {
			if err := d.dl.Remove(ctx, t.Hash, false); err != nil {
				return false, "", fmt.Errorf("remove the old torrent %s from the client: %w", r.InfoHash, err)
			}
			delete(live, strings.ToLower(r.InfoHash))
		}
	}

	// The old file and every other name of it (organise hard links, ignored by the scanner).
	victims := []store.LocalFile{*old}
	for _, f := range files {
		if f.ID == old.ID || f.Status != store.FileIgnored || !d.plainFile(f.Path) {
			continue
		}
		if fi, err := os.Stat(abs(f.Path)); err == nil && os.SameFile(fi, oldInfo) {
			victims = append(victims, f)
		}
	}
	bin := path.Join(RecycleDir, d.opts.Now().Format("2006-01-02"))
	var moved []string
	for _, v := range victims {
		if fi, err := os.Stat(abs(v.Path)); err == nil && os.SameFile(fi, newInfo) {
			continue // never the new file, whatever its names
		}
		dst, err := recycleTarget(abs(path.Join(bin, v.Path)))
		if err != nil {
			return false, "", err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return false, "", fmt.Errorf("recycle folder: %w", err)
		}
		if err := os.Rename(abs(v.Path), dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, "", fmt.Errorf("move %s to the recycle folder: %w", v.Path, err)
		}
		if err := d.st.DeleteLocalFile(ctx, v.Path); err != nil {
			return false, "", err
		}
		rel, _ := filepath.Rel(d.opts.Root, dst)
		moved = append(moved, filepath.ToSlash(rel))
	}
	return true, fmt.Sprintf("%s replaced %s (moved to %s)", newFile.Path, old.Path, strings.Join(moved, ", ")), nil
}

// plainFile reports whether rel (a library path, slash-separated) names a regular file inside
// library_root: no folder, no symbolic link, nothing outside the root (also not through a
// linked folder). Only such a file is ever moved out of the library. A file that cannot be
// checked counts as not plain.
func (d *Dispatcher) plainFile(rel string) bool {
	plain, err := d.checkPlainFile(rel)
	return err == nil && plain
}

// checkPlainFile is plainFile with the file system's error kept apart: an error (a missing
// file, an unreadable mount) may pass on the next try, false is a lasting answer.
func (d *Dispatcher) checkPlainFile(rel string) (bool, error) {
	p := filepath.FromSlash(rel)
	if d.opts.Root == "" || !filepath.IsLocal(p) {
		return false, nil
	}
	full := filepath.Join(d.opts.Root, p)
	fi, err := os.Lstat(full)
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, nil
	}
	root, err := filepath.EvalSymlinks(d.opts.Root)
	if err != nil {
		return false, err
	}
	target, err := filepath.EvalSymlinks(full)
	if err != nil {
		return false, err
	}
	in, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(in), nil
}

// recycleTarget returns p, or p with a counter before the extension when p exists.
func recycleTarget(p string) (string, error) {
	ext := filepath.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 1; i < 1000; i++ {
		cand := p
		if i > 1 {
			cand = stem + " (" + strconv.Itoa(i) + ")" + ext
		}
		if _, err := os.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no free name in the recycle folder for %s", filepath.Base(p))
}
