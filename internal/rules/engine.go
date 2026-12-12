// SPDX-License-Identifier: GPL-3.0-or-later

// Package rules filters and ranks candidate releases. It generalises Taiga's feed filters
// (DESIGN §2.2), re-derived from their description rather than Taiga's code, and adds a
// ranking Taiga does not have.
//
// Evaluation has two phases.
//
// Filtering looks at one candidate at a time. Enabled rules whose scope covers the
// candidate's series run by priority (highest first):
//   - discard: a match rejects the candidate. Every matching discard rule is reported.
//   - select: the select rules in scope form an allow-list. When at least one applies to the
//     series, a candidate that matches none of them is rejected. With no select rule in
//     scope everything that is not discarded passes, because the wanted calculator already
//     limits the search to monitored series and missing episodes.
//   - prefer, scoped to series IDs ("strong", as in Taiga): a requirement for those series;
//     a candidate that does not match is rejected even when no candidate matches.
//   - prefer, global ("soft"): never rejects; it is the first ranking criterion.
//
// Discard wins over select. Because filtering never looks at other candidates, adding a
// discard rule can only add rejections. (Taiga's soft prefer discards the non-matching
// items when some item matches; that makes one discard rule able to revive another item,
// which is why soft prefer ranks here instead.)
//
// Ranking orders the accepted candidates of each Bucket (same series, same episode range,
// batch or not) by the configured criteria, compared lexicographically: soft prefer rules,
// group priority (per-series list, then the global list, then unlisted groups), resolution
// preference, version, trusted uploader, seeders, and closeness of the per-episode size to
// the bucket's median at that resolution. Info hash, title and input position break the
// remaining ties, so the order is total and deterministic.
//
// A series locked to a release group (store.GroupLock, origin not 'unlocked') rejects every
// candidate of another group with the reason "locked to <group>"; airing, backfill, batches
// and upgrades all pass through this filter.
//
// Every Result carries human-readable reasons, persisted to the decisions table.
package rules

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Bucket groups the candidates that compete with each other.
type Bucket struct {
	SeriesID int64
	// HasEpisodes is false when the name has no episode numbers (movies, season packs);
	// First and Last are then 0.
	HasEpisodes bool
	First, Last float64
	Batch       bool
}

// BucketOf returns the bucket a candidate ranks in.
func BucketOf(c *Candidate) Bucket {
	b := Bucket{SeriesID: c.Match.SeriesID, Batch: c.Info.IsBatch}
	if e := c.episodes(); e != nil {
		b.HasEpisodes, b.First, b.Last = true, e.First, e.Last
	}
	return b
}

// Result is the engine's verdict on one candidate.
type Result struct {
	Bucket   Bucket
	Accepted bool
	// Rank is the 1-based place among the accepted candidates of the bucket, 0 when rejected.
	Rank int
	// Of is the number of accepted candidates in the bucket.
	Of      int
	Reasons []string
}

// Verdict maps the result to a decisions verdict: the best of a bucket is picked, the other
// accepted ones are skipped. The planner may overrule it (a batch covering the episodes).
func (r Result) Verdict() string {
	switch {
	case !r.Accepted:
		return store.VerdictRejected
	case r.Rank == 1:
		return store.VerdictPicked
	default:
		return store.VerdictSkipped
	}
}

// Engine evaluates candidates against a fixed rule set, group priority and ranking.
// It is safe for concurrent use.
type Engine struct {
	rules   []*Rule // enabled, by priority (highest first), then ID
	soft    []*Rule // the soft prefer rules among them, same order
	groups  groupIndex
	ranking []Criterion
	resRank map[int]int
	media   MediaConfig
	// locks are the series' group locks, loaded once with the engine (Load).
	locks map[int64]store.GroupLock
	// blocked are the releases the owner blocked, by series ID and lower-case info hash.
	blocked map[int64]map[string]store.BlockedRelease
}

// WithBlocked returns a copy of the engine that rejects the given blocked releases.
func (e *Engine) WithBlocked(blocked map[int64]map[string]store.BlockedRelease) *Engine {
	c := *e
	c.blocked = blocked
	return &c
}

// WithGroupLocks returns a copy of the engine that enforces the given group locks.
func (e *Engine) WithGroupLocks(locks map[int64]store.GroupLock) *Engine {
	c := *e
	c.locks = locks
	return &c
}

// LockedGroup returns the release group a series is locked to; ok is false without a
// lock or with an 'unlocked' row.
func (e *Engine) LockedGroup(seriesID int64) (group string, ok bool) {
	l, found := e.locks[seriesID]
	if !found || l.Origin == store.LockOriginUnlocked {
		return "", false
	}
	return l.Group, true
}

// OffLock reports whether the group differs from the series' locked group.
func (e *Engine) OffLock(seriesID int64, group string) (locked string, off bool) {
	locked, ok := e.LockedGroup(seriesID)
	if !ok {
		return "", false
	}
	return locked, !strings.EqualFold(strings.TrimSpace(group), strings.TrimSpace(locked))
}

// New compiles the rules and builds an engine. Any invalid rule is an error: running
// without one of the user's discard rules could download what they excluded.
func New(rs []store.Rule, groups []store.GroupPriority, rk Ranking) (*Engine, error) {
	if err := rk.Validate(); err != nil {
		return nil, err
	}
	rk = WithMedia(rk)
	e := &Engine{media: *rk.Media, groups: newGroupIndex(groups), ranking: slices.Clone(rk.Criteria), resRank: map[int]int{}}
	for _, sr := range rs {
		r, err := Compile(sr)
		if err != nil {
			return nil, err
		}
		if r.Enabled {
			e.rules = append(e.rules, r)
		}
	}
	sort.SliceStable(e.rules, func(i, j int) bool {
		if e.rules[i].Priority != e.rules[j].Priority {
			return e.rules[i].Priority > e.rules[j].Priority
		}
		return e.rules[i].ID < e.rules[j].ID
	})
	for _, r := range e.rules {
		if r.Action == ActionPrefer && !r.strong() {
			e.soft = append(e.soft, r)
		}
	}
	for _, s := range rk.Resolutions {
		h, _ := ParseResolution(s) // checked by Validate
		if _, dup := e.resRank[h]; !dup {
			e.resRank[h] = len(e.resRank) + 1
		}
	}
	return e, nil
}

// Evaluate filters and ranks cands. The results are in the same order as cands.
func (e *Engine) Evaluate(cands []Candidate) []Result {
	res := make([]Result, len(cands))
	buckets := map[Bucket][]int{}
	for i := range cands {
		c := &cands[i]
		res[i] = e.filter(c)
		if res[i].Accepted {
			buckets[res[i].Bucket] = append(buckets[res[i].Bucket], i)
		}
	}
	for _, idx := range buckets {
		e.rank(cands, idx, res)
	}
	return res
}

func (e *Engine) filter(c *Candidate) Result {
	r := Result{Bucket: BucketOf(c), Accepted: true}
	var (
		rejects, notes []string
		selectInScope  bool
		selected       bool
	)
	for _, rule := range e.rules {
		if !rule.inScope(c) {
			continue
		}
		ok, why := rule.matches(c)
		switch rule.Action {
		case ActionDiscard:
			if ok {
				rejects = append(rejects, fmt.Sprintf("rejected: %s (%s)", rule.Name, strings.Join(why, ", ")))
			}
		case ActionSelect:
			selectInScope = true
			if ok {
				selected = true
				notes = append(notes, fmt.Sprintf("selected: %s (%s)", rule.Name, strings.Join(why, ", ")))
			}
		case ActionPrefer:
			switch {
			case ok:
				notes = append(notes, fmt.Sprintf("preferred: %s (%s)", rule.Name, strings.Join(why, ", ")))
			case rule.strong():
				rejects = append(rejects, fmt.Sprintf("rejected: %s not met (%s)", rule.Name, strings.Join(why, ", ")))
			}
		}
	}
	if why := e.media.For(c.Match.SeriesID).classify(&c.Info).reject; why != "" {
		rejects = append(rejects, fmt.Sprintf("rejected: %s (media policy: reject)", why))
	}
	if locked, off := e.OffLock(c.Match.SeriesID, c.Info.Group); off {
		rejects = append(rejects, "locked to "+locked)
	}
	if b, ok := e.blocked[c.Match.SeriesID][strings.ToLower(c.Release.InfoHash)]; ok {
		rejects = append(rejects, "blocked by you on "+b.BlockedAt.Format("2006-01-02"))
	}
	if selectInScope && !selected {
		rejects = append(rejects, "rejected: not selected by any select rule")
	}
	if len(rejects) > 0 {
		r.Accepted = false
		r.Reasons = rejects
		return r
	}
	r.Reasons = notes
	return r
}

// groupIndex resolves a group's effective rank for a series: the series' own list first,
// then the global list (ranks shifted behind it), then unlisted.
type groupIndex struct {
	global    map[string]int
	perSeries map[int64]map[string]int
	// names keeps each list's names as written, in rank order (0 = global).
	names map[int64][]string
}

func newGroupIndex(gs []store.GroupPriority) groupIndex {
	gi := groupIndex{global: map[string]int{}, perSeries: map[int64]map[string]int{}, names: map[int64][]string{}}
	sorted := slices.Clone(gs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Rank < sorted[j].Rank })
	for _, g := range sorted {
		name := strings.ToLower(strings.TrimSpace(g.Group))
		if name == "" {
			continue
		}
		m := gi.global
		if g.SeriesID != 0 {
			if gi.perSeries[g.SeriesID] == nil {
				gi.perSeries[g.SeriesID] = map[string]int{}
			}
			m = gi.perSeries[g.SeriesID]
		}
		if _, dup := m[name]; !dup {
			m[name] = len(m) + 1 // dense ranks in list order
			gi.names[g.SeriesID] = append(gi.names[g.SeriesID], strings.TrimSpace(g.Group))
		}
	}
	return gi
}

// unlisted is the rank of a group on no list.
const unlisted = 1 << 30

// rank returns the effective rank and whether it came from the series override.
func (gi groupIndex) rank(seriesID int64, group string) (int, bool) {
	name := strings.ToLower(strings.TrimSpace(group))
	if name == "" {
		return unlisted, false
	}
	own := gi.perSeries[seriesID]
	if r, ok := own[name]; ok {
		return r, true
	}
	if r, ok := gi.global[name]; ok {
		return len(own) + r, false
	}
	return unlisted, false
}

// Groups returns the effective group priority list of a series, best first: its own list,
// then the global list without the groups already named.
func (e *Engine) Groups(seriesID int64) []string {
	var out []string
	if seriesID != 0 {
		out = slices.Clone(e.groups.names[seriesID])
	}
	own := e.groups.perSeries[seriesID]
	for _, g := range e.groups.names[0] {
		if _, dup := own[strings.ToLower(g)]; !dup || seriesID == 0 {
			out = append(out, g)
		}
	}
	return out
}

// GroupRank returns a group's effective rank for a series (1 = most preferred) and whether
// the group is on the series' or the global list at all.
func (e *Engine) GroupRank(seriesID int64, group string) (int, bool) {
	r, _ := e.groups.rank(seriesID, group)
	return r, r != unlisted
}
