// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/upgrade"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// seriesUpgrades are the files of one series that may be upgraded.
type seriesUpgrades struct {
	files map[int]upgrade.File
	tried map[string]bool
}

// upgradable finds the episodes whose file a better release may replace (docs/DESIGN.md
// §4.2.13): monitored series that need no attention, episodes the ledger has on_disk (not
// upgrading, skipped or blocked) with the file the ledger links. Whether a file is eligible
// at all (keep, batch, quality unknown, cap, watched, cutoff) is upgrade.Eligible's call;
// files it rules out for every release are left out here, so their series need no target.
// Upgrades never cause a search: their candidates come from the known releases and feeds.
func (r *run) upgradable(ctx context.Context, byID map[int64]*store.Series, results []wanted.Result) (map[int64]*seriesUpgrades, error) {
	opts := r.pl.opts.Upgrades
	if !opts.Enabled {
		return nil, nil
	}
	var ids []int64
	for _, w := range results {
		if s := byID[w.SeriesID]; s != nil && s.Monitored && len(w.Attention) == 0 {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	recs, err := r.pl.st.ListEpisodeStates(ctx, ids...)
	if err != nil {
		return nil, err
	}
	files, err := r.pl.st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	byFile := make(map[int64]store.LocalFile, len(files))
	for _, f := range files {
		byFile[f.ID] = f
	}
	dls, err := r.pl.st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	byDL := make(map[int64]store.Download, len(dls))
	for _, d := range dls {
		byDL[d.ID] = d
	}
	keeps, err := r.pl.st.ListEpisodeKeeps(ctx)
	if err != nil {
		return nil, err
	}
	ups, err := r.pl.st.ListUpgrades(ctx, ids...)
	if err != nil {
		return nil, err
	}
	replaced := map[int64]map[int]int{}
	tried := map[int64]map[string]bool{}
	for _, u := range ups {
		if tried[u.SeriesID] == nil {
			tried[u.SeriesID], replaced[u.SeriesID] = map[string]bool{}, map[int]int{}
		}
		tried[u.SeriesID][strings.ToLower(u.InfoHash)] = true
		if u.State == store.UpgradeReplaced {
			replaced[u.SeriesID][u.Episode]++
		}
	}
	out := map[int64]*seriesUpgrades{}
	for _, rec := range recs {
		if rec.State != store.EpisodeOnDisk || rec.LocalFileID == nil {
			continue
		}
		lf, ok := byFile[*rec.LocalFileID]
		eps := lf.WholeEpisodes()
		if !ok || !slices.Contains(eps, rec.Episode) || lf.SeriesID == nil || *lf.SeriesID != rec.SeriesID {
			continue
		}
		s := byID[rec.SeriesID]
		f := upgrade.File{
			SeriesID: rec.SeriesID, Episode: rec.Episode, ID: lf.ID, Path: lf.Path, Info: release.Parse(path.Base(lf.Path)),
			Episodes: len(eps), Replaced: replaced[rec.SeriesID][rec.Episode], Watched: s.Progress >= rec.Episode,
		}
		_, f.Keep = keeps[rec.SeriesID][rec.Episode]
		if rec.DownloadID != nil {
			if d, ok := byDL[*rec.DownloadID]; ok && d.EpFrom != nil && d.EpTo != nil && *d.EpTo > *d.EpFrom {
				f.FromBatch = true
			}
		}
		if ok, _, _ := upgrade.Eligible(opts, r.pl.rules, f); !ok {
			continue
		}
		u := out[rec.SeriesID]
		if u == nil {
			u = &seriesUpgrades{files: map[int]upgrade.File{}, tried: tried[rec.SeriesID]}
			if u.tried == nil {
				u.tried = map[string]bool{}
			}
			out[rec.SeriesID] = u
		}
		u.files[rec.Episode] = f
	}
	return out, nil
}

// upgradeChoice is a candidate picked to upgrade a file.
type upgradeChoice struct {
	idx  int
	spec store.UpgradeSpec
}

// chooseUpgrades picks, for every upgradable episode no other pick covers, the best-ranked
// single release of that episode that was never downloaded nor tried as an upgrade, when
// upgrade.Decide says it is strictly better than the file. Only that one release is weighed:
// it is what the rules would download. The candidate's decision reason says why or why not.
func (pl *Planner) chooseUpgrades(t *target, cands []rules.Candidate, res []rules.Result,
	dl map[string]store.DownloadState, sel *selection) []upgradeChoice {
	if len(t.upgradable) == 0 {
		return nil
	}
	if sel.upgrades == nil {
		sel.upgrades = map[int]bool{}
	}
	eps := make([]int, 0, len(t.upgradable))
	for e := range t.upgradable {
		eps = append(eps, e)
	}
	slices.Sort(eps)
	var out []upgradeChoice
	for _, ep := range eps {
		if sel.covered[ep] {
			continue
		}
		best := -1
		for i := range cands {
			c := &cands[i]
			if !res[i].Accepted || !c.Match.Identified || c.Info.IsBatch || sel.picked[i] {
				continue
			}
			if got, _ := episodesOf(c, t.series); len(got) != 1 || got[0] != ep {
				continue
			}
			h := strings.ToLower(c.Release.InfoHash)
			if _, seen := dl[c.Release.InfoHash]; seen || t.tried[h] {
				sel.why[i] = "skipped: tried before as an upgrade of episode " + itoa(ep)
				if seen {
					sel.why[i] = "skipped: downloaded before"
				}
				continue
			}
			if best < 0 || res[i].Rank < res[best].Rank {
				best = i
			}
		}
		if best < 0 {
			continue
		}
		f := t.upgradable[ep]
		c := &cands[best]
		v := upgrade.Decide(pl.opts.Upgrades, pl.rules, f, &c.Info, c.Release.Title)
		if !v.Upgrade {
			sel.why[best] = "skipped: " + v.Reason
			continue
		}
		sel.picked[best], sel.upgrades[best], sel.why[best] = true, true, v.Reason
		sel.covered[ep] = true
		out = append(out, upgradeChoice{idx: best, spec: store.UpgradeSpec{
			Episode: ep, OldFileID: f.ID, OldPath: f.Path, OldQuality: upgrade.Quality(&f.Info),
			NewQuality: upgrade.Quality(&c.Info), Reason: v.Reason,
		}})
	}
	return out
}

// replaceSpec is the upgrade spec of a single picked for an episode the user asked to
// replace, nil for any other pick. The dispatcher records it as an upgrade, so the
// old file is replaced only once the new one is downloaded and identified (§4.2.13).
func replaceSpec(t *target, o option, c *rules.Candidate) *store.UpgradeSpec {
	if o.batch || len(o.wanted) != 1 {
		return nil
	}
	x, ok := t.replace[o.wanted[0]]
	if !ok {
		return nil
	}
	old := release.Parse(path.Base(x.OldPath))
	return &store.UpgradeSpec{Episode: x.Episode, OldFileID: x.OldFileID, OldPath: x.OldPath,
		OldQuality: upgrade.Quality(&old), NewQuality: upgrade.Quality(&c.Info),
		Reason: "replacement of " + x.OldPath + ", asked for by you"}
}

func itoa(n int) string { return formatEpisodes([]int{n}) }
