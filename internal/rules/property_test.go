// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Generators draw from small domains so that ties on every criterion are common.

var (
	genGroups = []string{"SubsPlease", "Erai-raws", "Judas", "ASW", ""}
	genRes    = []int{0, 480, 720, 1080, 2160}
	genSizes  = []int64{0, 10 * mib, 300 * mib, 700 * mib, 1400 * mib, 20 << 30}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func genCandidate(r *rand.Rand, i int, sameBucket bool) Candidate {
	c := cand(fmt.Sprintf("h%03d", i), pick(r, genGroups), pick(r, genRes))
	c.Info.Version = 1 + r.IntN(3)
	c.Release.Seeders = pick(r, []int{0, 1, 5, 50})
	c.Release.Size = pick(r, genSizes)
	c.Release.Trusted = r.IntN(2) == 0
	c.Release.Remake = r.IntN(5) == 0
	if r.IntN(3) == 0 {
		c.Info.VideoTerms = []string{"HEVC"}
	}
	c.Match.Identified = r.IntN(6) != 0
	if !sameBucket {
		c.Match.SeriesID = int64(1 + r.IntN(2))
		ep := float64(1 + r.IntN(2))
		c.Match.Episodes = &release.Episodes{First: ep, Last: ep}
	}
	return c
}

func genCondition(r *rand.Rand) store.RuleCondition {
	switch r.IntN(8) {
	case 0:
		return cond("episode.group", pick(r, []Op{OpEq, OpNe, OpBegins, OpContains}), pick(r, genGroups[:4]))
	case 1:
		return cond("episode.resolution", pick(r, []Op{OpEq, OpLt, OpGe}), strconv.Itoa(pick(r, genRes)))
	case 2:
		return cond("episode.version", pick(r, []Op{OpGt, OpLe}), strconv.Itoa(1+r.IntN(2)))
	case 3:
		return cond("release.seeders", pick(r, []Op{OpLt, OpGe}), strconv.Itoa(r.IntN(10)))
	case 4:
		return cond("release.trusted", OpEq, strconv.FormatBool(r.IntN(2) == 0))
	case 5:
		return cond("release.size_per_episode", pick(r, []Op{OpLt, OpGt}), pick(r, []string{"100MiB", "1GiB"}))
	case 6:
		return cond("episode.video", pick(r, []Op{OpContains, OpNotContains}), "hevc")
	default:
		return cond("series.id", OpEq, strconv.Itoa(1+r.IntN(2)))
	}
}

func genRule(r *rand.Rand, action Action) store.Rule {
	rl := store.Rule{
		Name: fmt.Sprintf("%s-%d", action, r.IntN(1000)), Enabled: r.IntN(8) != 0,
		Priority: r.IntN(5), Action: string(action), Match: string(pick(r, []MatchMode{MatchAll, MatchAny})),
	}
	for n := 1 + r.IntN(3); n > 0; n-- {
		rl.Conditions = append(rl.Conditions, genCondition(r))
	}
	if r.IntN(3) == 0 {
		rl.Scope = []int64{int64(1 + r.IntN(2))}
	}
	return rl
}

func genRules(r *rand.Rand) []store.Rule {
	var rs []store.Rule
	for n := r.IntN(6); n > 0; n-- {
		rs = append(rs, genRule(r, pick(r, []Action{ActionDiscard, ActionSelect, ActionPrefer, ActionPrefer})))
	}
	return rs
}

func genEngine(t *testing.T, r *rand.Rand, rs []store.Rule) *Engine {
	t.Helper()
	gs := []store.GroupPriority{{Group: "SubsPlease", Rank: 1}, {Group: "Erai-raws", Rank: 2}, {Group: "Judas", Rank: 1, SeriesID: 2}}
	rk := DefaultRanking([]string{"1080p", "720p"})
	r.Shuffle(len(rk.Criteria), func(i, j int) { rk.Criteria[i], rk.Criteria[j] = rk.Criteria[j], rk.Criteria[i] })
	rk.Criteria = rk.Criteria[:r.IntN(len(rk.Criteria)+1)]
	e, err := New(rs, gs, rk)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// TestRankingIsTotalOrder checks that compare is a strict total order on the keys of one
// bucket (irreflexive, antisymmetric, transitive, total) and that the resulting ranks do
// not depend on the input order.
func TestRankingIsTotalOrder(t *testing.T) {
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 18))
		e := genEngine(t, r, genRules(r))
		n := 2 + r.IntN(12)
		cands := make([]Candidate, n)
		idx := make([]int, n)
		for i := range cands {
			cands[i] = genCandidate(r, i, true)
			if r.IntN(10) == 0 && i > 0 { // same release seen twice
				cands[i].Release.InfoHash = cands[i-1].Release.InfoHash
			}
			idx[i] = i
		}
		ks := e.keys(cands, idx)
		for i := range ks {
			if d, _ := e.compare(&ks[i], &ks[i]); d != 0 {
				t.Fatalf("seed %d: compare(x, x) = %d", seed, d)
			}
			for j := range ks {
				if i == j {
					continue
				}
				dij, _ := e.compare(&ks[i], &ks[j])
				dji, _ := e.compare(&ks[j], &ks[i])
				if dij == 0 || sign(dij) != -sign(dji) {
					t.Fatalf("seed %d: compare(%d,%d) = %d, compare(%d,%d) = %d", seed, i, j, dij, j, i, dji)
				}
				for k := range ks {
					djk, _ := e.compare(&ks[j], &ks[k])
					if dij < 0 && djk < 0 {
						if dik, _ := e.compare(&ks[i], &ks[k]); dik >= 0 {
							t.Fatalf("seed %d: %d < %d < %d but not %d < %d", seed, i, j, k, i, k)
						}
					}
				}
			}
		}

		// Permutation invariance on distinct releases: same rank per info hash.
		uniq := cands[:0:0]
		seen := map[string]bool{}
		for _, c := range cands {
			if !seen[c.Release.InfoHash] {
				seen[c.Release.InfoHash] = true
				uniq = append(uniq, c)
			}
		}
		ranks := func(cs []Candidate) map[string]int {
			m := map[string]int{}
			for i, res := range e.Evaluate(cs) {
				m[cs[i].Release.InfoHash] = res.Rank
			}
			return m
		}
		want := ranks(uniq)
		for range 3 {
			shuffled := append([]Candidate(nil), uniq...)
			r.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
			got := ranks(shuffled)
			for h, rk := range want {
				if got[h] != rk {
					t.Fatalf("seed %d: %s ranked %d, %d after shuffling", seed, h, rk, got[h])
				}
			}
		}
	}
}

// TestDiscardIsMonotonic checks that adding a discard rule never turns a rejected
// candidate into an accepted (let alone picked) one, and only adds rejection reasons.
func TestDiscardIsMonotonic(t *testing.T) {
	for seed := range uint64(500) {
		r := rand.New(rand.NewPCG(seed, 81))
		rs := genRules(r)
		cands := make([]Candidate, 1+r.IntN(15))
		for i := range cands {
			cands[i] = genCandidate(r, i, false)
		}
		before := genEngine(t, rankRand(seed), rs).Evaluate(cands)
		extra := genRule(r, ActionDiscard)
		extra.Enabled = true
		after := genEngine(t, rankRand(seed), append(append([]store.Rule(nil), rs...), extra)).Evaluate(cands)
		for i := range cands {
			b, a := before[i], after[i]
			if !b.Accepted && a.Accepted {
				t.Fatalf("seed %d: %s rejected (%q), accepted after adding %+v (%q)",
					seed, cands[i].Release.InfoHash, b.Reasons, extra, a.Reasons)
			}
			if !b.Accepted {
				for _, why := range b.Reasons {
					if !hasReason(a, why) {
						t.Fatalf("seed %d: reason %q lost", seed, why)
					}
				}
			}
			if a.Verdict() == store.VerdictPicked && b.Verdict() == store.VerdictRejected {
				t.Fatalf("seed %d: rejected item picked", seed)
			}
		}
	}
}

// rankRand gives both engines of one seed the same ranking.
func rankRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 7)) }
