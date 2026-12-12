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
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// CancelOutcome is what CancelUpgrade did to the replacement of one episode.
type CancelOutcome struct {
	// Cancelled: an open upgrade ended as cancelled and its download left the client.
	Cancelled bool
	// Shared: an open upgrade ended as cancelled, but its download covers other episodes
	// that are still being replaced, so it goes on; this episode's old file is kept.
	Shared bool
	// Approvals is how many pending approvals of the replacement left the queue.
	Approvals int
	// Problems are cleanup steps that failed (the client, the file system). The upgrade is
	// cancelled all the same: the old file is never replaced.
	Problems []string
}

// CancelUpgrades ends the replacements of episodes the user skipped or blocked: an
// open upgrade ends as cancelled, its torrent (the one this upgrade added, nothing else)
// leaves the client with its data, and what it already put into the library goes too. The
// old file and its row stay. A download that other episodes' open upgrades still wait for
// goes on. A pending approval of an upgrade of the episode is removed from the queue. The
// result holds the episodes something was cancelled for.
func (d *Dispatcher) CancelUpgrades(ctx context.Context, seriesID int64, episodes []int, by, why string) (map[int]CancelOutcome, error) {
	mu.Lock()
	defer mu.Unlock()
	out := map[int]CancelOutcome{}
	now := d.opts.Now()

	pend, err := d.st.ListApprovals(ctx, 0, store.ApprovalPending)
	if err != nil {
		return out, err
	}
	for _, a := range pend {
		if a.SeriesID != seriesID || a.Upgrade == nil || !slices.Contains(episodes, a.Upgrade.Episode) {
			continue
		}
		ok, err := d.st.DecideApproval(ctx, a.ID, store.ApprovalRejected, by, now)
		if err != nil {
			return out, err
		}
		if !ok {
			continue // decided or expired meanwhile
		}
		if err := d.st.SetApprovalNote(ctx, a.ID, "cancelled: "+why); err != nil {
			return out, err
		}
		o := out[a.Upgrade.Episode]
		o.Approvals++
		out[a.Upgrade.Episode] = o
	}

	ups, err := d.st.ListUpgrades(ctx)
	if err != nil {
		return out, err
	}
	for i, u := range ups {
		if u.SeriesID != seriesID || !slices.Contains(episodes, u.Episode) || u.State != store.UpgradeDownloading {
			continue
		}
		episode := u.Episode
		fin, err := d.st.FinishUpgrade(ctx, u.ID, store.UpgradeCancelled, why, now)
		if err != nil {
			return out, err
		}
		ups[i].State = store.UpgradeCancelled
		if !fin {
			continue // settled meanwhile
		}
		o := out[episode]
		shared := slices.ContainsFunc(ups, func(x store.Upgrade) bool {
			return x.ID != u.ID && x.State == store.UpgradeDownloading && strings.EqualFold(x.InfoHash, u.InfoHash)
		})
		if shared {
			// Cancelling the next episode of the same download sees this one as ended, so
			// the last of them removes the download.
			o.Shared = true
			out[episode] = o
			d.opts.Log.Info("upgrade cancelled, its download goes on for other episodes", "series", seriesID, "episode", episode)
			continue
		}
		o.Cancelled = true
		d.opts.Log.Info("upgrade cancelled", "series", seriesID, "episode", episode, "why", why)
		if err := d.dropUpgradeDownload(ctx, u, why); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			d.opts.Log.Warn("upgrade cancelled: cleanup", "series", seriesID, "episode", episode, "err", err)
			o.Problems = append(o.Problems, err.Error())
		}
		out[episode] = o
	}
	return out, nil
}

// dropUpgradeDownload removes the torrent of a cancelled upgrade from the client with its
// data, deletes the files of it the library already holds and records the download as removed.
func (d *Dispatcher) dropUpgradeDownload(ctx context.Context, u store.Upgrade, why string) error {
	switch {
	case d.opts.DryRun:
		return fmt.Errorf("dry run: the download client is not contacted; remove %s there by hand", u.Title)
	case d.dl == nil:
		return fmt.Errorf("the download client is not reachable; remove %s there by hand", u.Title)
	}
	ts, err := d.dl.List(ctx, client.Tag)
	if err != nil {
		return fmt.Errorf("list the download client: %w; remove %s there by hand", err, u.Title)
	}
	if t, ok := indexTorrents(ts)[strings.ToLower(u.InfoHash)]; ok {
		if err := d.dl.Remove(ctx, t.Hash, true); err != nil {
			return fmt.Errorf("remove %s from the download client: %w; remove it there by hand", u.Title, err)
		}
		if err := d.dropUpgradeFiles(ctx, u, t); err != nil {
			return err
		}
	}
	if u.DownloadID == nil {
		return nil
	}
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.ID != *u.DownloadID {
			continue
		}
		now := d.opts.Now()
		r.State, r.Error, r.StalledSince = store.DownloadRemoved, "cancelled: "+why, nil
		if r.FinishedAt == nil {
			r.FinishedAt = &now
		}
		return d.st.UpsertDownload(ctx, r)
	}
	return nil
}

// dropUpgradeFiles deletes the library files the torrent t of a cancelled upgrade left: the
// files of the episode inside its content (also the copy of a client that downloads to
// download_dir) and their hard-linked names. The old file is never one of them.
func (d *Dispatcher) dropUpgradeFiles(ctx context.Context, u store.Upgrade, t client.Torrent) error {
	if t.Name == "" || d.opts.Root == "" {
		return nil
	}
	files, err := d.st.ListLocalFilesBySeries(ctx, u.SeriesID)
	if err != nil {
		return err
	}
	abs := func(rel string) string { return filepath.Join(d.opts.Root, filepath.FromSlash(rel)) }
	var oldInfo os.FileInfo
	for _, f := range files {
		if f.ID == u.OldFileID {
			oldInfo, _ = os.Stat(abs(f.Path))
		}
	}
	isOld := func(fi os.FileInfo) bool { return oldInfo != nil && os.SameFile(fi, oldInfo) }
	content := filepath.Join(t.SavePath, t.Name)
	ofTorrent := func(f store.LocalFile) bool {
		if !slices.Contains(f.WholeEpisodes(), u.Episode) {
			return false
		}
		if t.SavePath != "" && !d.inDownloadDir(t.SavePath) {
			p := abs(f.Path)
			return p == content || strings.HasPrefix(p, content+string(filepath.Separator))
		}
		// Copied out of download_dir into the series folder under the torrent's name.
		return path.Base(f.Path) == t.Name || strings.Contains("/"+f.Path, "/"+t.Name+"/")
	}
	var gone []os.FileInfo
	drop := func(f store.LocalFile, fi os.FileInfo) error {
		if err := os.Remove(abs(f.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("delete %s: %w", f.Path, err)
		}
		gone = append(gone, fi)
		return d.st.DeleteLocalFile(ctx, f.Path)
	}
	for _, f := range files {
		if f.ID == u.OldFileID || !ofTorrent(f) || !d.plainFile(f.Path) {
			continue
		}
		fi, err := os.Stat(abs(f.Path))
		if err != nil || isOld(fi) {
			continue
		}
		if err := drop(f, fi); err != nil {
			return err
		}
	}
	// Other names of what was deleted (organise hard links, ignored by the scanner).
	for _, f := range files {
		if f.ID == u.OldFileID || f.Status != store.FileIgnored || !d.plainFile(f.Path) {
			continue
		}
		fi, err := os.Stat(abs(f.Path))
		if err != nil || isOld(fi) || !slices.ContainsFunc(gone, func(g os.FileInfo) bool { return os.SameFile(fi, g) }) {
			continue
		}
		if err := drop(f, fi); err != nil {
			return err
		}
	}
	return nil
}
