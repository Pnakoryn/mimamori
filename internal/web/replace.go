// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// Replacing an episode on disk with another release (docs/DESIGN.md §4.2.3): "download
// again" does nothing while an episode's file exists, so it is refused for such an episode
// unless a replacement is asked for. A replacement blocks the release that produced the file
// and stores a request (store.Replacement): the episode is wanted, the planner picks a single
// release for it as an upgrade of the file, and the dispatcher replaces the file only once the
// new one is downloaded and identified (§4.2.13).

// diskEpisode is an episode with a present library file.
type diskEpisode struct {
	Episode int
	File    store.LocalFile
	Rec     store.EpisodeRecord // the ledger record; zero without one
}

// onDisk returns the episodes of eps that have a present file in the library, with the file:
// the one the ledger links, else the first one found.
func (s *Server) onDisk(ctx context.Context, seriesID int64, eps []int) ([]diskEpisode, error) {
	files, err := s.o.Store.ListLocalFilesBySeries(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	recs, err := ledger.Load(ctx, s.o.Store, seriesID)
	if err != nil {
		return nil, err
	}
	var out []diskEpisode
	for _, ep := range eps {
		rec := recs[seriesID][ep]
		var file *store.LocalFile
		for i := range files {
			f := &files[i]
			if !slices.Contains(f.WholeEpisodes(), ep) || *f.SeriesID != seriesID {
				continue
			}
			if file == nil || (rec.LocalFileID != nil && f.ID == *rec.LocalFileID) {
				file = f
			}
		}
		if file != nil {
			out = append(out, diskEpisode{Episode: ep, File: *file, Rec: rec})
		}
	}
	return out, nil
}

func diskEpisodes(disk []diskEpisode) []int {
	out := make([]int, 0, len(disk))
	for _, d := range disk {
		out = append(out, d.Episode)
	}
	return out
}

// onDiskSentence says that nothing is downloaded while the episodes' files exist.
func onDiskSentence(eps []int) string {
	if len(eps) == 1 {
		return fmt.Sprintf("Episode %d is on disk. Nothing is downloaded while the file exists.", eps[0])
	}
	return fmt.Sprintf("Episodes %s are on disk. Nothing is downloaded while the files exist.", library.FormatRanges(eps))
}

// requestReplacements asks for another release of each episode on disk: the release that
// produced its file is blocked for the series and a replacement request is stored, all in
// one transaction. Every episode is checked first; nothing is stored when one is refused.
func (s *Server) requestReplacements(ctx context.Context, sr store.Series, disk []diskEpisode, now time.Time) error {
	if !sr.Monitored {
		return conflict("the series is not monitored: follow it first, then ask for the replacement")
	}
	dls, err := s.o.Store.ListDownloads(ctx)
	if err != nil {
		return err
	}
	titles, err := s.o.Store.DownloadTitles(ctx)
	if err != nil {
		return err
	}
	type plan struct {
		x     store.Replacement
		block *store.BlockedRelease
	}
	var plans []plan
	for _, d := range disk {
		if d.Rec.State == ledger.Upgrading {
			return conflict("episode %d is already being replaced by a download", d.Episode)
		}
		if n := len(d.File.WholeEpisodes()); n > 1 {
			return conflict("episode %d is in %s together with %d other episodes; replace that file by hand", d.Episode, d.File.Path, n-1)
		}
		dl := producer(dls, sr.ID, d)
		if dl != nil && *dl.EpTo > *dl.EpFrom {
			return conflict("episode %d came with the batch %s: replacing one of its files would break the batch's seeding; delete the file by hand, then download it again",
				d.Episode, cmp.Or(titles[dl.ID], dl.InfoHash))
		}
		p := plan{x: store.Replacement{SeriesID: sr.ID, Episode: d.Episode, OldFileID: d.File.ID, OldPath: d.File.Path,
			RequestedAt: now, RequestedBy: ledger.ActorUser}}
		if dl != nil {
			p.x.InfoHash = dl.InfoHash
			p.block = &store.BlockedRelease{SeriesID: sr.ID, InfoHash: dl.InfoHash,
				Title: cmp.Or(titles[dl.ID], path.Base(d.File.Path)), BlockedAt: now, BlockedBy: ledger.ActorUser}
		}
		plans = append(plans, p)
	}
	return s.o.Store.WithTx(ctx, func(tx *store.Tx) error {
		for _, p := range plans {
			if p.block != nil {
				if err := tx.BlockRelease(ctx, *p.block); err != nil {
					return err
				}
			}
			if err := tx.RequestReplacement(ctx, p.x); err != nil {
				return err
			}
		}
		return nil
	})
}

// producer is the completed download that brought the episode's file: the one the ledger
// links, else the newest completed download of the series covering the episode; nil when
// none is known (a file put there by hand).
func producer(dls []store.Download, seriesID int64, d diskEpisode) *store.Download {
	var best *store.Download
	for i := range dls {
		dl := &dls[i]
		if dl.SeriesID == nil || *dl.SeriesID != seriesID || dl.EpFrom == nil || dl.EpTo == nil ||
			dl.State != store.DownloadCompleted || d.Episode < *dl.EpFrom || d.Episode > *dl.EpTo {
			continue
		}
		if d.Rec.DownloadID != nil && dl.ID == *d.Rec.DownloadID {
			return dl
		}
		if best == nil || dl.ID > best.ID {
			best = dl
		}
	}
	return best
}

// cancelUpgrades ends the replacements of the episodes a skip or block names: one
// that downloads or waits to be put in place is cancelled and its download removed, one in
// the approval queue leaves the queue. The effect's notes say what happened.
func (s *Server) cancelUpgrades(ctx context.Context, eff *api.IgnoreEffect, reason string) error {
	if len(eff.Episodes) == 0 {
		return nil
	}
	dl := s.o.Client
	if p, ok := dl.(client.Provider); ok {
		c, err := p.Current(ctx)
		if err != nil {
			s.log.Warn("cancel upgrades: download client", "err", err)
		}
		dl = c
	}
	opts := dispatch.OptionsFrom(s.effective(ctx))
	opts.Log, opts.Now = s.log, s.now
	outs, err := dispatch.New(s.o.Store, dl, nil, opts).CancelUpgrades(ctx, eff.SeriesID, eff.Episodes, ledger.ActorUser, reason)
	if err != nil {
		return err
	}
	eps := make([]int, 0, len(outs))
	for ep := range outs {
		eps = append(eps, ep)
	}
	slices.Sort(eps)
	for _, ep := range eps {
		o := outs[ep]
		switch {
		case o.Cancelled && len(o.Problems) > 0:
			eff.Notes = append(eff.Notes, fmt.Sprintf("The replacement of episode %d was cancelled and the file on disk is kept.", ep))
		case o.Cancelled:
			eff.Notes = append(eff.Notes, fmt.Sprintf("The replacement of episode %d was cancelled: its download was removed and the file on disk is kept.", ep))
		case o.Shared:
			eff.Notes = append(eff.Notes, fmt.Sprintf("Episode %d keeps its file on disk; the download that was to replace it goes on for the other episodes it covers.", ep))
		}
		if o.Approvals > 0 {
			eff.Notes = append(eff.Notes, fmt.Sprintf("The replacement of episode %d waiting for approval was removed from the queue.", ep))
		}
		for _, p := range o.Problems {
			eff.Problems = append(eff.Problems, fmt.Sprintf("Episode %d: %s.", ep, p))
		}
	}
	return nil
}
