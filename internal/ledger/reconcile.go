// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// ReasonRemovedByUser is the reason of the transition from on_disk to acquired_removed when
// the file of an episode was deleted from the library; the path stays in the record.
const ReasonRemovedByUser = "removed_by_user"

// ReasonArchived is the reason of the transition to acquired_removed when the files were
// moved to archive_root: not a removal by the user, so no problem and no notification.
const ReasonArchived = "archived"

// staleRetries is how often Reconcile starts over when an episode changed while it worked
// (a user action at the same moment).
const staleRetries = 3

// Reconcile brings the ledger in line with the facts and returns the transitions it made.
// Each rule is attributed to the component whose fact it reflects:
//
//   - library: an episode a present file holds is on_disk. An on_disk episode no file holds
//     any more is acquired_removed (removed_by_user, or archived when the series was archived)
//     when its file is gone from the library, or wanted when the
//     file is still there but no longer counts as that episode (identified differently).
//   - dispatch: an episode an active download (queued, downloading, stalled) holds is
//     downloading. When the download fails, stalls or vanishes it is wanted again (another
//     release is picked); when it finished but the library has no file for the episode, it is
//     acquired_removed: downloading it again would bring the same file back.
//   - list: an acquired_removed episode at or before the list progress is watched.
//   - upgrades: an on_disk episode an active upgrade download holds is upgrading; once that
//     download is over it is on_disk again, upgraded (library) or with the old file kept
//     (dispatch).
//
// Skipped, blocked and watched episodes are the user's and are never changed here. Call it
// after anything that changes the facts: a library scan, a dispatch, a tracking pass, a list
// sync. It is idempotent. Links that follow a renamed file or a new download of the same
// episode are updated without a transition and are not returned.
func Reconcile(ctx context.Context, st Backend, now time.Time) ([]store.EpisodeTransition, error) {
	for attempt := 1; ; attempt++ {
		ts, err := plan(ctx, st, now)
		if err != nil {
			return nil, err
		}
		err = st.ApplyEpisodeTransitions(ctx, ts)
		if errors.Is(err, store.ErrStaleTransition) && attempt < staleRetries {
			continue
		}
		if err != nil {
			return nil, err
		}
		changes := ts[:0:0]
		for _, t := range ts {
			if t.From != t.To {
				changes = append(changes, t)
			}
		}
		return changes, nil
	}
}

// facts are the inputs of one reconciliation.
type facts struct {
	files     map[int64]store.LocalFile         // every file by id
	disk      map[int64]map[int]store.LocalFile // series -> episode -> present file (lowest id)
	active    map[int64]map[int]store.Download  // series -> episode -> active download (latest)
	completed map[int64]map[int]store.Download  // series -> episode -> completed download (latest)
	downloads map[int64]store.Download          // by id
	titles    map[int64]string                  // release title by download id
	ledger    map[int64]map[int]store.EpisodeRecord
	// upgrading are the downloads of unfinished upgrades by episode; lastUpgrade is the
	// latest upgrade of an episode.
	upgrading   map[int64]map[int]store.Download
	lastUpgrade map[int64]map[int]store.Upgrade
}

func plan(ctx context.Context, st Backend, now time.Time) ([]store.EpisodeTransition, error) {
	series, err := st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	f := facts{files: map[int64]store.LocalFile{}, disk: map[int64]map[int]store.LocalFile{},
		active: map[int64]map[int]store.Download{}, completed: map[int64]map[int]store.Download{},
		downloads: map[int64]store.Download{}}
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	for _, lf := range files {
		f.files[lf.ID] = lf
		for _, ep := range lf.WholeEpisodes() {
			m := f.disk[*lf.SeriesID]
			if m == nil {
				m = map[int]store.LocalFile{}
				f.disk[*lf.SeriesID] = m
			}
			if cur, ok := m[ep]; !ok || lf.ID < cur.ID {
				m[ep] = lf
			}
		}
	}
	dls, err := st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range dls {
		f.downloads[d.ID] = d
		if d.SeriesID == nil || d.EpFrom == nil || d.EpTo == nil || *d.EpTo-*d.EpFrom > 5000 {
			continue
		}
		var into map[int64]map[int]store.Download
		switch d.State {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
			into = f.active
		case store.DownloadCompleted:
			into = f.completed
		default:
			continue
		}
		m := into[*d.SeriesID]
		if m == nil {
			m = map[int]store.Download{}
			into[*d.SeriesID] = m
		}
		for ep := max(*d.EpFrom, 0); ep <= *d.EpTo; ep++ {
			if cur, ok := m[ep]; !ok || d.ID > cur.ID {
				m[ep] = d
			}
		}
	}
	if f.titles, err = st.DownloadTitles(ctx); err != nil {
		return nil, err
	}
	if f.ledger, err = Load(ctx, st); err != nil {
		return nil, err
	}
	ups, err := st.ListUpgrades(ctx)
	if err != nil {
		return nil, err
	}
	f.upgrading, f.lastUpgrade = map[int64]map[int]store.Download{}, map[int64]map[int]store.Upgrade{}
	for _, u := range ups {
		if f.lastUpgrade[u.SeriesID] == nil {
			f.lastUpgrade[u.SeriesID] = map[int]store.Upgrade{}
		}
		f.lastUpgrade[u.SeriesID][u.Episode] = u
		if u.State != store.UpgradeDownloading || u.DownloadID == nil {
			continue
		}
		d, ok := f.downloads[*u.DownloadID]
		// A completed download whose old file was not replaced yet is still upgrading: the
		// dispatcher replaces it (or gives up and finishes the upgrade) on its next pass.
		if !ok || d.State == store.DownloadFailed || d.State == store.DownloadRemoved {
			continue
		}
		if f.upgrading[u.SeriesID] == nil {
			f.upgrading[u.SeriesID] = map[int]store.Download{}
		}
		f.upgrading[u.SeriesID][u.Episode] = d
	}

	var out []store.EpisodeTransition
	for _, s := range series {
		eps := map[int]bool{}
		for ep := range f.disk[s.ID] {
			eps[ep] = true
		}
		for ep := range f.active[s.ID] {
			eps[ep] = true
		}
		for ep := range f.completed[s.ID] {
			eps[ep] = true
		}
		for ep := range f.ledger[s.ID] {
			eps[ep] = true
		}
		order := make([]int, 0, len(eps))
		for ep := range eps {
			order = append(order, ep)
		}
		slices.Sort(order)
		for _, ep := range order {
			out = append(out, f.episode(s, ep, now)...)
		}
	}
	return out, nil
}

// episode works out the transitions of one episode.
func (f *facts) episode(s store.Series, ep int, now time.Time) []store.EpisodeTransition {
	rec, has := f.ledger[s.ID][ep]
	cur := State("")
	if has {
		cur = rec.State
	}
	if userOwned(cur) {
		return nil
	}
	var out []store.EpisodeTransition
	move := func(to State, actor, reason string, dl, file *int64, path string) {
		out = append(out, store.EpisodeTransition{SeriesID: s.ID, Episode: ep, From: cur, To: to, Actor: actor,
			Reason: reason, DownloadID: dl, LocalFileID: file, LocalPath: path, At: now})
		cur = to
	}

	lf, onDisk := f.disk[s.ID][ep]
	if onDisk && f.uncounted(rec, lf) {
		lf, onDisk = f.otherFile(s.ID, ep, lf.ID)
	}
	var recDl store.Download
	recDlOK := false
	if has && rec.DownloadID != nil {
		recDl, recDlOK = f.downloads[*rec.DownloadID]
	}
	// A torrent client creates the files of a download at their final names (often at full
	// size) before any data arrives, so a file does not count while its download is active.
	if _, active := f.active[s.ID][ep]; active && cur == Downloading &&
		(!recDlOK || recDl.State != store.DownloadCompleted) {
		onDisk = false
	}

	if onDisk {
		up, upgrading := f.upgrading[s.ID][ep]
		switch {
		case cur == Downloading && recDlOK && (recDl.State == store.DownloadFailed ||
			recDl.State == store.DownloadRemoved && (recDl.Error != store.VanishedError || recDl.Progress < 1)):
			// The file was created by the download that never finished: it does not count. A
			// download that vanished from the client counts its file only when the tracker last
			// saw it complete; it may have finished there since, but nothing tells.
			what := "removed before it finished"
			switch {
			case recDl.State == store.DownloadFailed:
				what = "failed before it finished"
			case recDl.Error == store.VanishedError:
				what = fmt.Sprintf("gone from the client at %d%%", int(math.Floor(recDl.Progress*100+1e-9)))
			}
			move(Wanted, ActorDispatch, f.title(recDl)+": "+what+"; "+lf.Path+" is not counted",
				&recDl.ID, &lf.ID, lf.Path)
		case cur == OnDisk && upgrading:
			move(Upgrading, ActorDispatch, "upgrading to "+f.title(up), &up.ID, &lf.ID, lf.Path)
		case cur == Upgrading && upgrading:
			if !f.holds(rec.LocalFileID, s.ID, ep) {
				move(Upgrading, "", "", rec.DownloadID, &lf.ID, lf.Path)
			}
		case cur == Upgrading:
			u := f.lastUpgrade[s.ID][ep]
			if u.State == store.UpgradeReplaced {
				move(OnDisk, ActorLibrary, "upgraded: "+lf.Path+" replaced "+u.OldPath, u.DownloadID, &lf.ID, lf.Path)
			} else {
				move(OnDisk, ActorDispatch, "upgrade "+orUnknown(u.Title)+" not done ("+orUnknown(u.Note)+"); kept "+lf.Path,
					rec.DownloadID, &lf.ID, lf.Path)
			}
		case cur == OnDisk:
			if !f.holds(rec.LocalFileID, s.ID, ep) { // renamed or replaced: follow the file
				move(OnDisk, "", "", rec.DownloadID, &lf.ID, lf.Path)
			}
		case Allowed(cur, OnDisk, ActorLibrary):
			var dl *int64
			if has {
				dl = rec.DownloadID // the download that brought it, if any
			}
			move(OnDisk, ActorLibrary, "in the library: "+lf.Path, dl, &lf.ID, lf.Path)
		}
	} else if d, ok := f.active[s.ID][ep]; ok && cur != Upgrading { // an upgrading file that is gone was deleted
		switch {
		case cur == Downloading:
			if rec.DownloadID == nil || *rec.DownloadID != d.ID {
				move(Downloading, "", "", &d.ID, nil, "")
			}
		case Allowed(cur, Downloading, ActorDispatch):
			move(Downloading, ActorDispatch, "downloading "+f.title(d), &d.ID, nil, "")
		}
	} else {
		switch cur {
		case OnDisk, Upgrading:
			if rec.LocalFileID != nil {
				if lf, ok := f.files[*rec.LocalFileID]; ok {
					move(Wanted, ActorLibrary, fmt.Sprintf("%s no longer counts as episode %d (%s)", lf.Path, ep,
						fileStatus(lf)), rec.DownloadID, rec.LocalFileID, rec.LocalPath)
					break
				}
			}
			// The scanner holds back rows of files that vanished for a reason that looks like a
			// missing mount (library/removals.go), so a row that is gone was deleted, unless
			// library.Archive moved the series folder to archive_root and deleted the rows.
			reason := ReasonRemovedByUser
			if s.ArchivedAt != nil {
				reason = ReasonArchived
			}
			move(AcquiredRemoved, ActorLibrary, reason, rec.DownloadID, nil, rec.LocalPath)
		case Downloading:
			d, ok := store.Download{}, false
			if rec.DownloadID != nil {
				d, ok = f.downloads[*rec.DownloadID]
			}
			switch {
			case !ok:
				move(Wanted, ActorDispatch, "its download is gone", nil, nil, "")
			case d.State == store.DownloadCompleted:
				move(AcquiredRemoved, ActorDispatch, "downloaded "+f.title(d)+", but the library has no file for it",
					&d.ID, nil, "")
			case d.State == store.DownloadFailed || d.State == store.DownloadRemoved:
				move(Wanted, ActorDispatch, f.title(d)+": "+orUnknown(d.Error), &d.ID, nil, "")
			}
		case "":
			if d, ok := f.completed[s.ID][ep]; ok {
				move(AcquiredRemoved, ActorDispatch, "downloaded "+f.title(d)+", but the library has no file for it",
					&d.ID, nil, "")
			}
		default:
			// Other states have no file or download to follow.
		}
	}

	if cur == AcquiredRemoved && s.Progress >= ep && ep > 0 {
		var dl, file *int64
		path := ""
		if n := len(out); n > 0 {
			dl, file, path = out[n-1].DownloadID, out[n-1].LocalFileID, out[n-1].LocalPath
		} else if has {
			dl, file, path = rec.DownloadID, rec.LocalFileID, rec.LocalPath
		}
		move(Watched, ActorList, fmt.Sprintf("watched (list progress %d)", s.Progress), dl, file, path)
	}
	return out
}

// uncounted reports whether lf is the file an unfinished download left behind when the
// episode went back to wanted, unchanged since: the same row, modified no later than then.
func (f *facts) uncounted(rec store.EpisodeRecord, lf store.LocalFile) bool {
	return rec.State == Wanted && rec.Actor == ActorDispatch && rec.LocalFileID != nil &&
		*rec.LocalFileID == lf.ID && lf.MTime.Unix() <= rec.UpdatedAt.Unix()
}

// otherFile returns the present file with the lowest id other than skip that holds the episode.
func (f *facts) otherFile(seriesID int64, ep int, skip int64) (store.LocalFile, bool) {
	var best store.LocalFile
	found := false
	for id, lf := range f.files {
		if id != skip && (!found || id < best.ID) && f.holds(&id, seriesID, ep) {
			best, found = lf, true
		}
	}
	return best, found
}

// holds reports whether the file with the given id is present and holds the episode.
func (f *facts) holds(id *int64, seriesID int64, ep int) bool {
	if id == nil {
		return false
	}
	lf, ok := f.files[*id]
	return ok && lf.SeriesID != nil && *lf.SeriesID == seriesID && slices.Contains(lf.WholeEpisodes(), ep)
}

func (f *facts) title(d store.Download) string {
	if t := f.titles[d.ID]; t != "" {
		return t
	}
	return "torrent " + d.InfoHash
}

func fileStatus(lf store.LocalFile) string {
	if lf.Status != store.FilePresent {
		s := string(lf.Status)
		if lf.Reason != "" {
			s += ": " + lf.Reason
		}
		return s
	}
	return "identified differently"
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
