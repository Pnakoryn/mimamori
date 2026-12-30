// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/organise"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// TrackReport is the outcome of Track. Lists hold info hashes.
type TrackReport struct {
	DryRun    bool
	Adopted   []string // torrents with our tags but no row, now recorded
	Completed []string // finished; the series was rescanned
	Stalled   []string // removed after StallTimeout without progress
	Failed    []string // the client reports an error
	Vanished  []string // no longer in the client
	// Upgraded are the upgrades whose old file was replaced, UpgradeFailed those that ended
	// with the old file kept (docs/DESIGN.md §4.2.13).
	Upgraded      []store.Upgrade
	UpgradeFailed []store.Upgrade
	// Organised are the per-file outcomes of the organise step of finished downloads.
	Organised []organise.Result
	// Errors are problems that did not stop the pass (a rescan or removal that will be retried).
	Errors []error
	// Ledger are the episode transitions the pass caused (docs/DESIGN.md §4.2.7).
	Ledger []store.EpisodeTransition
}

// changed reports whether the pass changed any download.
func (r *TrackReport) changed() bool {
	return len(r.Adopted)+len(r.Completed)+len(r.Stalled)+len(r.Failed)+len(r.Vanished)+
		len(r.Upgraded)+len(r.UpgradeFailed) > 0
}

// Track brings the downloads table in line with the client. It adopts torrents carrying
// our tags that have no row, rescans the series of every download that finished, and
// removes downloads that have made no progress for StallTimeout, marking them removed
// with the reason in error: they stop counting as in flight, so the episodes are wanted
// again, while the hash stays in the table, so the planner picks another release.
//
// Track fails only when the client cannot be listed; nothing changes then. In a dry run it
// does nothing and does not call the client.
func (d *Dispatcher) Track(ctx context.Context) (*TrackReport, error) {
	mu.Lock()
	defer mu.Unlock()
	rep := &TrackReport{DryRun: d.opts.DryRun}
	if d.opts.DryRun {
		return rep, nil
	}
	d.recoverPending(ctx)
	ts, err := d.dl.List(ctx, client.Tag)
	if err != nil {
		return nil, fmt.Errorf("dispatch: list client: %w", err)
	}
	live := indexTorrents(ts)
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, r := range rows {
		have[strings.ToLower(r.InfoHash)] = true
	}
	now := d.opts.Now()

	// Adopt torrents we added but never recorded (a crash between Add and the write).
	for _, t := range ts {
		h := strings.ToLower(t.Hash)
		sid, ok := seriesFromTags(t.Tags)
		if have[h] || !ok {
			continue
		}
		if _, err := d.st.GetSeries(ctx, sid); err != nil {
			continue // a tag of some other tool, or a series we no longer know
		}
		row := store.Download{InfoHash: h, SeriesID: &sid, ClientID: t.Hash, SavePath: t.SavePath,
			State: store.DownloadQueued, AddedAt: now}
		if eps := release.Parse(t.Name).Episodes; eps != nil {
			row.EpFrom, row.EpTo = rangeOf(*eps)
		}
		if err := d.st.UpsertDownload(ctx, row); err != nil {
			return rep, err
		}
		d.opts.Log.Info("adopted orphaned torrent", "hash", h, "series", sid)
		rep.Adopted = append(rep.Adopted, h)
		rows = append(rows, row)
	}

	// The torrents of each series that did not fail: the first completion locks the group.
	byName := map[int64][]string{}
	for _, t := range ts {
		if sid, ok := seriesFromTags(t.Tags); ok && t.State != client.StateFailed {
			byName[sid] = append(byName[sid], t.Name)
		}
	}

	for _, row := range rows {
		switch row.State {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
		default:
			continue
		}
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		t, ok := live[strings.ToLower(row.InfoHash)]
		if !ok {
			if now.Sub(row.AddedAt) < vanishGrace {
				continue
			}
			row.State, row.Error, row.StalledSince = store.DownloadRemoved, store.VanishedError, nil
			if err := d.st.UpsertDownload(ctx, row); err != nil {
				return rep, err
			}
			rep.Vanished = append(rep.Vanished, strings.ToLower(row.InfoHash))
			continue
		}
		var names []string
		if row.SeriesID != nil {
			names = byName[*row.SeriesID]
		}
		if err := d.update(ctx, row, t, names, now, rep); err != nil {
			return rep, err
		}
	}
	if err := d.finishUpgrades(ctx, live, now, rep); err != nil {
		return rep, err
	}
	if rep.changed() {
		if rep.Ledger, err = ledger.Reconcile(ctx, d.st, now); err != nil {
			return rep, fmt.Errorf("dispatch: episode ledger: %w", err)
		}
	}
	return rep, nil
}

// update applies the client's view t to one active row. names are the names of the series'
// torrents in the client (for the group lock of the first completion).
func (d *Dispatcher) update(ctx context.Context, row store.Download, t client.Torrent, names []string, now time.Time, rep *TrackReport) error {
	h := strings.ToLower(row.InfoHash)
	before := row
	save := func() error {
		if sameRow(before, row) {
			return nil
		}
		return d.st.UpsertDownload(ctx, row)
	}
	row.SavePath = t.SavePath
	// The last seen progress: a download that vanishes from the client later counts its
	// file only when it was complete (ledger.Reconcile).
	prev := row.Progress
	row.Progress = t.Progress
	switch t.State {
	case client.StateCompleted:
		row.Progress = 1
		if row.SeriesID != nil && d.inDownloadDir(t.SavePath) {
			moved, err := d.moveFromDownloadDir(ctx, *row.SeriesID, t)
			if err != nil {
				// The row stays active, so the move is retried on the next pass; it keeps
				// progress 1 in case the torrent vanishes before then.
				d.opts.Log.Warn("move from download_dir", "torrent", t.Name, "err", err)
				rep.Errors = append(rep.Errors, fmt.Errorf("move %s out of download_dir: %w", t.Name, err))
				return save()
			}
			t.SavePath, row.SavePath = moved, moved
		}
		layoutOn := row.SeriesID != nil && d.layoutMapped(ctx, *row.SeriesID)
		removed := false
		if row.SeriesID != nil && !layoutOn {
			removed = d.organise(ctx, *row.SeriesID, t, rep)
		}
		if row.SeriesID != nil && d.rescan != nil {
			if _, err := d.rescan.ScanSeries(ctx, *row.SeriesID, false); err != nil {
				rep.Errors = append(rep.Errors, fmt.Errorf("rescan series %d: %w", *row.SeriesID, err))
				if !removed {
					// The row stays active, so the rescan is retried on the next pass; it
					// keeps progress 1 in case the torrent vanishes before then.
					return save()
				}
				// The torrent is gone from the client, so the next pass would see it as
				// vanished and want its episodes again: record it finished; the next scan
				// picks the files up.
				row.State, row.FinishedAt, row.StalledSince, row.Error = store.DownloadCompleted, &now, nil, ""
				rep.Completed = append(rep.Completed, h)
				d.lockGroup(ctx, *row.SeriesID, t, names)
				return d.st.UpsertDownload(ctx, row)
			}
		}
		if layoutOn {
			d.applyLayout(ctx, *row.SeriesID, row, t, now, rep)
			// Apply stores the torrent's new save path after setLocation; keep it.
			if downloads, err := d.st.ListDownloads(ctx); err == nil {
				for _, x := range downloads {
					if x.InfoHash == row.InfoHash {
						row.SavePath = x.SavePath
					}
				}
			}
		}
		row.State, row.FinishedAt, row.StalledSince, row.Error = store.DownloadCompleted, &now, nil, ""
		rep.Completed = append(rep.Completed, h)
		if row.SeriesID != nil {
			d.lockGroup(ctx, *row.SeriesID, t, names)
		}
	case client.StateFailed:
		row.State, row.FinishedAt, row.StalledSince = store.DownloadFailed, &now, nil
		row.Error = cmp.Or(t.Error, "the client reports an error")
		rep.Failed = append(rep.Failed, h)
	default:
		row.State = stateOf(t.State)
		// The clock runs while the download makes no progress; seeds alone do not reset it.
		// A download the client queues or the owner paused is waiting, not stalled.
		waiting := t.State == client.StateQueued || t.Stopped
		switch {
		case waiting || t.Progress > prev:
			row.StalledSince = nil
		case row.StalledSince == nil:
			row.StalledSince = &now
		case now.Sub(*row.StalledSince) >= d.opts.StallTimeout:
			// The partial files are of no use: nothing resumes them, so they go too.
			if err := RemoveUnfinished(ctx, d.st, d.dl, d.opts.Root, row, d.opts.Log); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				rep.Errors = append(rep.Errors, fmt.Errorf("remove stalled %s: %w", h, err))
				break
			}
			row.State = store.DownloadRemoved
			row.Error = "stalled: no progress for " + now.Sub(*row.StalledSince).Round(time.Minute).String()
			d.opts.Log.Info("removed stalled download", "hash", h, "error", row.Error)
			rep.Stalled = append(rep.Stalled, h)
		}
	}
	return save()
}

func sameRow(a, b store.Download) bool {
	return a.State == b.State && a.SavePath == b.SavePath && a.Error == b.Error && a.Progress == b.Progress &&
		(a.StalledSince == nil) == (b.StalledSince == nil) && (a.FinishedAt == nil) == (b.FinishedAt == nil)
}

// organise gives the files of a finished download their template names (before the series
// is rescanned, so the scan sees them). Problems are reported, never fatal: the downloaded
// files stay as they are and the library still counts them.
// It reports whether it removed the torrent from the client (move mode).
func (d *Dispatcher) organise(ctx context.Context, seriesID int64, t client.Torrent, rep *TrackReport) (removed bool) {
	o := d.opts.Organiser
	mode := o.Mode()
	if mode == organise.Off {
		return false
	}
	fail := func(err error) {
		d.opts.Log.Warn("organise", "torrent", t.Name, "series", seriesID, "err", err)
		rep.Errors = append(rep.Errors, fmt.Errorf("organise %s: %w", t.Name, err))
	}
	s, err := d.st.GetSeries(ctx, seriesID)
	if err != nil {
		fail(err)
		return false
	}
	if t.Name == "" || t.SavePath == "" {
		fail(errors.New("the client reports no name or save path"))
		return false
	}
	if mode == organise.Move {
		// Moving the files out from under a torrent would silently stop it seeding (and make
		// the client report missing files). Either stop it deliberately or do nothing.
		if !d.opts.MoveRemoveTorrent {
			fail(errors.New("refusing to move: the torrent is still in the download client and moving would break its seeding; " +
				"use mode \"hardlink\", or set organise.move_remove_torrent to remove the torrent (keeping its files) first"))
			return false
		}
		if err := d.dl.Remove(ctx, t.Hash, false); err != nil {
			fail(fmt.Errorf("remove torrent before moving: %w", err))
			return false
		}
		removed = true
		d.opts.Log.Warn("organise: removed the torrent from the client (files kept) so its files can be moved", "torrent", t.Name)
	}
	job := organise.Job{
		Content: filepath.Join(t.SavePath, t.Name),
		Dir:     t.SavePath,
		Series: organise.Fields{
			Title: seriesTitle(s), TitleRomaji: s.TitleRomaji, TitleEnglish: s.TitleEnglish,
		},
	}
	if s.SeasonYear != nil {
		job.Series.Year = *s.SeasonYear
	}
	results, err := o.Run(ctx, job)
	for _, r := range results {
		rep.Organised = append(rep.Organised, r)
		switch {
		case r.Err != nil:
			fail(fmt.Errorf("%s: %w", filepath.Base(r.Src), r.Err))
		case r.Action == organise.Skipped:
			d.opts.Log.Info("organise: skipped", "file", filepath.Base(r.Src), "why", r.Note)
		default:
			d.opts.Log.Info("organise", "action", string(r.Action), "from", filepath.Base(r.Src), "to", filepath.Base(r.Dst))
		}
	}
	if err != nil {
		fail(err)
	}
	return removed
}

// layoutMapped reports whether the Jellyfin layout handles the series' finished files:
// the layout is on, the series has a show mapping, and it does not keep an old folder with
// files in it (keepsFolder; its downloads go there and use the organise step).
func (d *Dispatcher) layoutMapped(ctx context.Context, seriesID int64) bool {
	if !d.opts.Layout {
		return false
	}
	rel, ok, err := layout.FolderFor(ctx, d.st, seriesID)
	if err != nil || !ok {
		return false
	}
	s, err := d.st.GetSeries(ctx, seriesID)
	if err != nil {
		return false
	}
	keep, err := d.keepsFolder(ctx, s, rel)
	return err == nil && !keep
}

// applyLayout renames the finished torrent's files into the layout (after the rescan, which put the
// download's files into local_files). Held files go through the client's rename, so the
// torrent keeps seeding. Problems are reported, never fatal.
func (d *Dispatcher) applyLayout(ctx context.Context, seriesID int64, row store.Download, t client.Torrent, now time.Time, rep *TrackReport) {
	fail := func(err error) {
		d.opts.Log.Warn("layout", "torrent", t.Name, "series", seriesID, "err", err)
		rep.Errors = append(rep.Errors, fmt.Errorf("layout %s: %w", t.Name, err))
	}
	all, err := layout.Plan(ctx, d.st, d.opts.Root, []int64{seriesID})
	if err != nil {
		fail(err)
		return
	}
	// Only the finished torrent's files move; the series' older files move through MCP
	// reorganise, never as a side effect of a download.
	// A torrent without a root folder (content == save path) owns only the files Plan names it for.
	content := t.Content()
	var moves []layout.Move
	for _, m := range all {
		p := filepath.Join(filepath.Clean(d.opts.Root), filepath.FromSlash(m.From))
		if (p == content || strings.HasPrefix(p, content+string(filepath.Separator))) &&
			(!t.ContentIsSavePath() || ownsMove(row, t, m.Hash)) {
			moves = append(moves, m)
		}
	}
	if len(all) > 0 && len(moves) == 0 {
		err := fmt.Errorf("no layout move inside %s", content)
		d.opts.Log.Warn("layout", "torrent", t.Name, "series", seriesID, "err", err)
		rep.Errors = append(rep.Errors, fmt.Errorf("layout %s: %w", t.Name, err))
	}
	done, skipped, err := layout.Apply(ctx, d.st, d.dl, d.opts.Root, moves, now)
	if err != nil {
		fail(err)
	}
	for _, m := range skipped {
		// The row is marked completed, so a skipped move is not retried: report it.
		d.opts.Log.Warn("layout: skipped", "file", m.From, "why", m.Reason)
		rep.Errors = append(rep.Errors, fmt.Errorf("layout %s: %s not moved: %s", t.Name, m.From, m.Reason))
	}
	d.opts.Log.Info("layout", "torrent", t.Name, "series", seriesID, "moved", done, "skipped", len(skipped))
}

// ownsMove reports whether hash (Plan's holder of a file: a download's info hash or client id)
// names the torrent t, like layout's sameTorrent.
func ownsMove(row store.Download, t client.Torrent, hash string) bool {
	if hash == "" {
		return false
	}
	return strings.EqualFold(hash, t.Hash) || strings.EqualFold(hash, row.InfoHash) ||
		row.ClientID != "" && strings.EqualFold(hash, row.ClientID)
}

func seriesTitle(s store.Series) string {
	for _, t := range []string{s.TitleRomaji, s.TitleEnglish, s.TitleNative} {
		if t != "" {
			return t
		}
	}
	return ""
}
