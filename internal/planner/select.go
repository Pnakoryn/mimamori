// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/diskspace"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// maxRange caps the episodes read from one release; longer ranges are misparses.
const maxRange = 5000

// option is a candidate that may be picked: accepted, identified, not downloaded before,
// covering at least one wanted episode, and the best such candidate of its bucket.
type option struct {
	idx      int
	eps      []int // every whole episode in the release, series numbering
	wanted   []int // the wanted ones among eps
	batch    bool
	explicit bool // episodes stated in the name rather than inferred from the series
	rank     int  // rank in the rules bucket
	group    int  // effective group rank
	listed   bool
	seeders  int
	hash     string
	again    bool // downloaded before; picked again for more of its episodes
	// files are the files of the wanted episodes when only they are downloaded.
	files *store.FileSelection
}

// brings are the episodes that are downloaded with the option.
func (o option) brings() []int {
	if o.files != nil {
		return o.wanted
	}
	return o.eps
}

// extra is how many episodes come with the option that are not wanted.
func (o option) extra() int {
	return len(o.brings()) - len(o.wanted)
}

// choice is a pick with its reason.
type choice struct {
	opt    option
	reason string
}

// selection is the outcome of choose for one series.
type selection struct {
	picks   []choice
	covered map[int]bool
	picked  map[int]bool   // by candidate index
	why     map[int]string // pick or skip reason by candidate index
	// upgrades are the picked candidates that upgrade a file (chooseUpgrades).
	upgrades map[int]bool
}

// episodesOf returns the whole episodes a candidate holds in the series' numbering.
// explicit is false when the name states no numbers and they were inferred: by
// identification, or here (a season pack holds every episode of a series with a known
// count, a release without numbers is episode 1 of a one-episode entry such as a film).
//
// Only the match's episodes count. When the name has numbers but the match has none,
// identification decided that they are not this series' episodes (a number that belongs
// to the title, a special numbered its own way): the episodes are unknown.
func episodesOf(c *rules.Candidate, s *store.Series) (eps []int, explicit bool) {
	explicit = c.Info.Episodes != nil
	if e := c.Match.Episodes; e != nil {
		lo, hi := int(math.Ceil(e.First)), int(math.Floor(e.Last))
		if hi < lo || hi-lo > maxRange {
			return nil, explicit
		}
		for n := lo; n <= hi; n++ {
			eps = append(eps, n)
		}
		return eps, explicit
	}
	n := 0
	if s != nil && s.Episodes != nil {
		n = *s.Episodes
	}
	switch {
	case c.Info.IsBatch && n > 0 && n <= maxRange:
		for i := 1; i <= n; i++ {
			eps = append(eps, i)
		}
		return eps, false
	case !c.Info.IsBatch && n == 1:
		return []int{1}, false
	}
	return nil, false
}

// unmatchedNumbers reports a candidate whose name has episode numbers that
// identification did not assign to the series.
func unmatchedNumbers(c *rules.Candidate) bool {
	return c.Info.Episodes != nil && c.Match.Episodes == nil
}

// nameEpisodes returns the whole episode numbers stated in the name, as parsed.
func nameEpisodes(c *rules.Candidate) []int {
	e := c.Info.Episodes
	if e == nil {
		return nil
	}
	lo, hi := int(math.Ceil(e.First)), int(math.Floor(e.Last))
	if hi < lo || hi-lo > maxRange {
		return nil
	}
	out := make([]int, 0, hi-lo+1)
	for n := lo; n <= hi; n++ {
		out = append(out, n)
	}
	return out
}

// choose picks the releases of one series. It never picks two releases that share an
// episode. The steps:
//
//  1. Finished series: batches whose episodes are mostly wanted (at least
//     BatchMinCoverage of them) and whose group is acceptable are taken greedily, most
//     newly covered episodes first; together they must cover at least BatchMinCoverage
//     of the wanted episodes, else none is taken. The share of a batch's own episodes does
//     not matter when only its wanted files are downloaded.
//  2. The best single release of every wanted episode still uncovered.
//  3. Batches that cover wanted episodes no pick covers yet, greedily; singles inside a
//     batch taken here are dropped, since the batch downloads them anyway.
func (pl *Planner) choose(t *target, cands []rules.Candidate, res []rules.Result, dl map[string]store.DownloadState) selection {
	sel := selection{covered: map[int]bool{}, picked: map[int]bool{}, why: map[int]string{}}
	opts := pl.options(t, cands, res, dl, sel.why)

	singles := map[int]option{}
	var batches []option
	for _, o := range opts {
		if o.batch {
			batches = append(batches, o)
			continue
		}
		e := o.eps[0]
		if cur, ok := singles[e]; ok {
			if !betterSingle(o, cur) {
				sel.why[o.idx] = fmt.Sprintf("skipped: another release of episode %d ranks higher", e)
				continue
			}
			sel.why[cur.idx] = fmt.Sprintf("skipped: another release of episode %d ranks higher", e)
		}
		singles[e] = o
	}

	picks := map[int]choice{}
	take := func(o option, reason string) {
		if o.again {
			reason += " (downloaded before; requested again)"
		}
		if o.files != nil {
			reason += fmt.Sprintf("; downloads only episodes %s of %s (%d of %d files, %s)", formatEpisodes(o.wanted), formatEpisodes(o.eps),
				len(o.files.Keep), len(o.files.Keep)+len(o.files.Skip), diskspace.Human(uint64(max(o.files.Size, 0)))) //nolint:gosec // G115: not negative
		}
		picks[o.idx] = choice{opt: o, reason: reason}
		for _, e := range o.wanted {
			sel.covered[e] = true
		}
	}
	batchWhy := map[int]string{}
	need := pl.opts.BatchMinCoverage
	nWanted := len(t.wanted)

	// 1. Preferred batches.
	if t.series.AiringStatus == wanted.StatusFinished {
		var good []option
		for _, b := range batches {
			eff := float64(len(b.wanted)) / float64(len(b.eps))
			switch {
			case eff < need && b.files == nil:
				batchWhy[b.idx] = fmt.Sprintf("only %d of its %d episodes are wanted (%s, need %s)",
					len(b.wanted), len(b.eps), pct(eff), pct(need))
				if w := t.wholeWhy[b.hash]; w != "" {
					batchWhy[b.idx] += "; its files cannot be chosen: " + w
				}
			case !pl.groupOK(t.series.ID, b):
				batchWhy[b.idx] = fmt.Sprintf("group %q is not ranked high enough to prefer its batch",
					cands[b.idx].Info.Group)
			default:
				good = append(good, b)
			}
		}
		chosen := greedy(good, nil, map[int]bool{})
		cov := 0
		for _, b := range chosen {
			cov += len(b.wanted)
		}
		if nWanted > 0 && float64(cov)/float64(nWanted) >= need {
			for _, b := range chosen {
				take(b, fmt.Sprintf("picked: batch covers %d of %d wanted episodes (%s); series finished",
					len(b.wanted), nWanted, pct(float64(len(b.wanted))/float64(nWanted))))
			}
		} else {
			for _, b := range good {
				batchWhy[b.idx] = fmt.Sprintf("batches cover only %d of %d wanted episodes (need %s)",
					cov, nWanted, pct(need))
			}
		}
	} else {
		for _, b := range batches {
			batchWhy[b.idx] = "series is not finished, singles are preferred"
		}
	}

	// 2. Singles.
	for _, e := range t.wanted {
		s, ok := singles[e]
		if !ok {
			continue
		}
		if sel.covered[e] {
			sel.why[s.idx] = fmt.Sprintf("skipped: episode %d is covered by a picked batch", e)
			continue
		}
		take(s, fmt.Sprintf("picked: best release of episode %d", e))
	}

	// 3. Gap-filling batches.
	var held []option
	for _, c := range picks {
		if c.opt.batch {
			held = append(held, c.opt)
		}
	}
	for {
		var rest []option
		for _, b := range batches {
			if _, ok := picks[b.idx]; !ok {
				rest = append(rest, b)
			}
		}
		next := greedy(rest, held, sel.covered)
		if len(next) == 0 {
			break
		}
		b := next[0]
		var fills []int
		for _, e := range b.wanted {
			if !sel.covered[e] {
				fills = append(fills, e)
			}
		}
		replaced := 0
		for idx, c := range picks {
			if !c.opt.batch && slices.Contains(b.brings(), c.opt.eps[0]) {
				delete(picks, idx)
				sel.why[idx] = fmt.Sprintf("skipped: episode %d comes with the batch %q", c.opt.eps[0], cands[b.idx].Release.Title)
				replaced++
			}
		}
		reason := fmt.Sprintf("picked: batch fills episodes %s that no other release covers", formatEpisodes(fills))
		if replaced > 0 {
			reason += fmt.Sprintf(" (replaces %d single %s)", replaced, plural(replaced, "release", "releases"))
		}
		take(b, reason)
		held = append(held, b)
	}

	for _, b := range batches {
		if _, ok := picks[b.idx]; ok {
			continue
		}
		var why []string
		if w := batchWhy[b.idx]; w != "" {
			why = append(why, w)
		}
		switch over := overlapping(b, held); {
		case over >= 0:
			why = append(why, fmt.Sprintf("overlaps the picked batch %q", cands[over].Release.Title))
		case coveredAll(b.wanted, sel.covered):
			why = append(why, "its wanted episodes are covered by other picks")
		}
		sel.why[b.idx] = "skipped: " + strings.Join(why, "; ")
	}

	for idx, c := range picks {
		sel.picked[idx] = true
		sel.why[idx] = c.reason
		sel.picks = append(sel.picks, c)
	}
	sort.Slice(sel.picks, func(i, j int) bool {
		a, b := sel.picks[i].opt, sel.picks[j].opt
		if a.wanted[0] != b.wanted[0] {
			return a.wanted[0] < b.wanted[0]
		}
		return a.idx < b.idx
	})
	return sel
}

// options returns the pickable candidates and notes why the other accepted ones are not.
func (pl *Planner) options(t *target, cands []rules.Candidate, res []rules.Result,
	dl map[string]store.DownloadState, why map[int]string) []option {
	best := map[rules.Bucket]option{}
	for i := range cands {
		if !res[i].Accepted {
			continue
		}
		c := &cands[i]
		st, again := dl[c.Release.InfoHash]
		had, partial := t.partial[c.Release.InfoHash]
		if again && (st != store.DownloadCompleted || len(t.requested) == 0 && !partial) {
			why[i] = fmt.Sprintf("skipped: downloaded before (%s)", st)
			continue
		}
		if !c.Match.Identified {
			why[i] = fmt.Sprintf("skipped: not identified with enough confidence (%.2f)", c.Match.Confidence)
			continue
		}
		eps, explicit := episodesOf(c, t.series)
		if len(eps) == 0 {
			why[i] = "skipped: episodes unknown"
			if w := t.listWhy[c.Release.InfoHash]; w != "" {
				why[i] += "; " + w
			}
			if unmatchedNumbers(c) {
				why[i] = fmt.Sprintf("skipped: episodes unknown; the name's episode %s is not an episode of this series",
					formatEpisodes(nameEpisodes(c)))
			}
			continue
		}
		batch := c.Info.IsBatch || len(eps) > 1
		var w []int
		for _, e := range eps {
			// A replacement swaps one file for one file: a batch does not cover it.
			if _, replace := t.replace[e]; t.want[e] && (!batch || !replace) {
				w = append(w, e)
			}
		}
		if len(w) == 0 {
			why[i] = fmt.Sprintf("skipped: episode %s not wanted", formatEpisodes(eps))
			if gave := slices.DeleteFunc(slices.Clone(eps), func(e int) bool { return !t.gaveUp[e] }); len(gave) > 0 {
				why[i] = fmt.Sprintf("skipped: episode %s: %s", formatEpisodes(gave), deadReleasesWhy)
			}
			continue
		}
		var files *store.FileSelection
		if m := t.maps[c.Release.InfoHash]; m != nil && batch && len(w) < len(eps) {
			files = m.selection(pl.ident, t.series.ID, w)
		} else if later := t.wholeWhy[c.Release.InfoHash]; batch && len(w) < len(eps) && waits(later) {
			why[i] = "skipped: only a part of it is wanted: " + later
			continue
		}
		// A completed release is fetched again only for episodes the user asked for again, or
		// that a partial download left out.
		if again && !slices.ContainsFunc(w, func(e int) bool {
			return t.requested[e] || partial && files != nil && !slices.Contains(had, e)
		}) {
			why[i] = fmt.Sprintf("skipped: downloaded before (%s)", st)
			continue
		}
		group, listed := pl.rules.GroupRank(t.series.ID, c.Info.Group)
		o := option{idx: i, eps: eps, wanted: w, batch: batch, explicit: explicit,
			rank: res[i].Rank, group: group, listed: listed, seeders: c.Release.Seeders, hash: c.Release.InfoHash,
			again: again, files: files}
		b := res[i].Bucket
		if cur, ok := best[b]; ok && cur.rank <= o.rank {
			continue // the rules already explain the lower rank
		}
		best[b] = o
	}
	out := make([]option, 0, len(best))
	for _, o := range best {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].idx < out[j].idx })
	return out
}

// groupOK reports whether a batch's group is good enough for the batch to be preferred.
func (pl *Planner) groupOK(seriesID int64, b option) bool {
	if pl.opts.BatchMaxGroupRank > 0 {
		return b.listed && b.group <= pl.opts.BatchMaxGroupRank
	}
	return b.listed || len(pl.rules.Groups(seriesID)) == 0
}

// greedy picks batches from cands, never one sharing an episode with held or an earlier
// pick, each time the one adding the most wanted episodes not in covered (ties: better
// batch). It stops when no batch adds anything.
func greedy(cands, held []option, covered map[int]bool) []option {
	cov := map[int]bool{}
	for e := range covered {
		cov[e] = true
	}
	taken := slices.Clone(held)
	var out []option
	used := map[int]bool{}
	for {
		bestI, bestN := -1, 0
		for i, b := range cands {
			if used[i] || overlapping(b, taken) >= 0 {
				continue
			}
			n := 0
			for _, e := range b.wanted {
				if !cov[e] {
					n++
				}
			}
			if n == 0 {
				continue
			}
			if bestI < 0 || n > bestN || (n == bestN && betterBatch(b, cands[bestI])) {
				bestI, bestN = i, n
			}
		}
		if bestI < 0 {
			return out
		}
		b := cands[bestI]
		used[bestI] = true
		taken = append(taken, b)
		out = append(out, b)
		for _, e := range b.wanted {
			cov[e] = true
		}
	}
}

// overlapping returns the candidate index of the first batch in held sharing an episode
// with b, or -1.
func overlapping(b option, held []option) int {
	for _, h := range held {
		if h.idx == b.idx {
			continue
		}
		lo, hi := h.eps[0], h.eps[len(h.eps)-1]
		if b.eps[0] <= hi && lo <= b.eps[len(b.eps)-1] {
			return h.idx
		}
	}
	return -1
}

// betterSingle orders two releases of the same episode from different buckets: stated
// episode numbers, group rank, rules rank, seeders, info hash.
func betterSingle(a, b option) bool {
	if a.explicit != b.explicit {
		return a.explicit
	}
	return betterBatch(a, b)
}

// betterBatch orders batches: group rank, fewer unwanted episodes, rules rank, seeders,
// info hash.
func betterBatch(a, b option) bool {
	if a.group != b.group {
		return a.group < b.group
	}
	if wa, wb := a.extra(), b.extra(); wa != wb {
		return wa < wb
	}
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.seeders != b.seeders {
		return a.seeders > b.seeders
	}
	return a.hash < b.hash
}

func coveredAll(eps []int, covered map[int]bool) bool {
	for _, e := range eps {
		if !covered[e] {
			return false
		}
	}
	return true
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

// formatEpisodes renders sorted episodes as "1-3, 5".
func formatEpisodes(eps []int) string { return library.FormatRanges(eps) }

func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
