// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// countingQuerier counts the queries that go through it.
type countingQuerier struct {
	querier
	n int
}

func (c *countingQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.n++
	return c.querier.QueryContext(ctx, query, args...)
}

func (c *countingQuerier) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.n++
	return c.querier.QueryRowContext(ctx, query, args...)
}

// The decisions of one episode come with their releases' episode ranges in one query, over a
// log of 200 decisions: those whose release covers the episode, of the series, newest run first.
func TestListEpisodeDecisionsOneQuery(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	for _, id := range []int64{7, 8} {
		if err := s.UpsertSeries(ctx, Series{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	release := func(hash string, series int64, from, to *int) {
		t.Helper()
		if err := s.UpsertRelease(ctx, Release{InfoHash: hash, Source: "nyaa", Title: hash}, now); err != nil {
			t.Fatal(err)
		}
		if err := s.SetReleaseMatch(ctx, hash, ReleaseMatch{SeriesID: &series, EpFrom: from, EpTo: to}); err != nil {
			t.Fatal(err)
		}
	}
	var ds []Decision
	want := map[string]bool{}
	for i := range 200 {
		run, err := s.StartRun(ctx, "run", false, now.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		hash := fmt.Sprintf("h%03d", i)
		series, from, to := int64(7), ptr(i%10+1), ptr(i%10+1)
		switch i {
		case 0: // a batch covers episode 3
			to = ptr(12)
		case 1: // another series' release of episode 3
			series, from, to = 8, ptr(3), ptr(3)
		case 2: // no episode in the name
			from, to = nil, nil
		}
		release(hash, series, from, to)
		ds = append(ds, Decision{RunID: run, InfoHash: hash, SeriesID: &series, Verdict: VerdictRejected})
		if series == 7 && from != nil && *from <= 3 && *to >= 3 {
			want[hash] = true
		}
	}
	if err := s.SaveDecisions(ctx, ds); err != nil {
		t.Fatal(err)
	}

	c := &countingQuerier{querier: s.r}
	s.r = c
	got, err := s.ListEpisodeDecisions(ctx, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if c.n != 1 {
		t.Errorf("%d queries, want 1", c.n)
	}
	if len(got) != len(want) {
		t.Fatalf("%d decisions, want %d", len(got), len(want))
	}
	for i, d := range got {
		if !want[d.InfoHash] || *d.SeriesID != 7 {
			t.Errorf("decision %+v is not about episode 3 of series 7", d)
		}
		if i > 0 && d.RunID >= got[i-1].RunID {
			t.Errorf("decision %d (run %d) is not newer-first after run %d", i, d.RunID, got[i-1].RunID)
		}
	}
}

// planQuerier records the query plan of every query that goes through it.
type planQuerier struct {
	querier
	t     *testing.T
	plans []string
}

func (p *planQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := p.querier.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		p.t.Fatal(err)
	}
	plan := ""
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			p.t.Fatal(err)
		}
		plan += detail + "; "
	}
	if err := rows.Close(); err != nil {
		p.t.Fatal(err)
	}
	p.plans = append(p.plans, plan)
	return p.querier.QueryContext(ctx, query, args...)
}

// The decisions of one series are read through an index, not by scanning the whole log:
// Causes.Of reads them for every monitored series on the dashboard and the series list, and
// the log holds over a million rows in production.
func TestSeriesDecisionsUseIndex(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := &planQuerier{querier: s.r, t: t}
	s.r = p
	if _, err := s.ListSeriesDecisions(ctx, 7, 200); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListSeriesDecisions(ctx, 7, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListEpisodeDecisions(ctx, 7, 3); err != nil {
		t.Fatal(err)
	}
	for _, plan := range p.plans {
		if !strings.Contains(plan, "decisions_series") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("plan %q: want a search of decisions_series without a sort", plan)
		}
	}
}

// Decisions of runs older than the cutoff are pruned, in batches, except those of each series'
// latest run, whatever their age; newer ones stay.
func TestPruneDecisions(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	base := time.Unix(1_800_000_000, 0)
	for _, id := range []int64{7, 8} {
		if err := s.UpsertSeries(ctx, Series{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	seven, eight := int64(7), int64(8)
	run := func(at time.Time, ds ...Decision) int64 {
		t.Helper()
		id, err := s.StartRun(ctx, "feeds", false, at)
		if err != nil {
			t.Fatal(err)
		}
		for i := range ds {
			ds[i].RunID, ds[i].Verdict = id, VerdictRejected
		}
		if err := s.WithTx(ctx, func(tx *Tx) error { return tx.SaveDecisions(ctx, ds) }); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// More than one batch in the oldest run.
	var many []Decision
	for i := range pruneBatch + 10 {
		many = append(many, Decision{InfoHash: fmt.Sprintf("m%05d", i), SeriesID: &seven})
	}
	r1 := run(base, append(many, Decision{InfoHash: "b1", SeriesID: &eight}, Decision{InfoHash: "u1"})...)
	r2 := run(base.Add(time.Hour), Decision{InfoHash: "a2", SeriesID: &seven}, Decision{InfoHash: "u2"})
	r3 := run(base.Add(72*time.Hour), Decision{InfoHash: "a3", SeriesID: &seven}, Decision{InfoHash: "u3"})

	n, err := s.PruneDecisions(ctx, base.Add(72*time.Hour).Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(pruneBatch + 10 + 3); n != want {
		t.Errorf("pruned %d, want %d", n, want)
	}
	left := func(run int64) []string {
		t.Helper()
		ds, err := s.ListDecisions(ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range ds {
			out = append(out, d.InfoHash)
		}
		return out
	}
	// Series 8's latest run is r1: its decision stays although it is old.
	if got := left(r1); fmt.Sprint(got) != "[b1]" {
		t.Errorf("run 1 keeps %v, want [b1]", got)
	}
	if got := left(r2); len(got) != 0 {
		t.Errorf("run 2 keeps %v, want none", got)
	}
	if got := left(r3); fmt.Sprint(got) != "[a3 u3]" {
		t.Errorf("run 3 keeps %v, want [a3 u3]", got)
	}
	if n, err := s.PruneDecisions(ctx, base.Add(24*time.Hour)); err != nil || n != 0 {
		t.Errorf("second prune: %d %v, want nothing", n, err)
	}
	if err := s.Vacuum(ctx); err != nil {
		t.Errorf("vacuum after the prune: %v", err)
	}
	if got := left(r3); fmt.Sprint(got) != "[a3 u3]" {
		t.Errorf("after vacuum, run 3 keeps %v", got)
	}
}

// The decision search narrows by series, run, episode and a part of the title, newest run
// first, paged.
func TestSearchDecisions(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	for _, id := range []int64{7, 8} {
		if err := s.UpsertSeries(ctx, Series{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	release := func(hash, title string, series int64, ep int) {
		t.Helper()
		if err := s.UpsertRelease(ctx, Release{InfoHash: hash, Source: "nyaa", Title: title}, now); err != nil {
			t.Fatal(err)
		}
		if err := s.SetReleaseMatch(ctx, hash, ReleaseMatch{SeriesID: &series, EpFrom: &ep, EpTo: &ep}); err != nil {
			t.Fatal(err)
		}
	}
	release("a1", "[SubsPlease] Frieren - 01 (1080p)", 7, 1)
	release("a2", "[Erai_raws] Frieren - 02 100%", 7, 2)
	release("b1", "[SubsPlease] Bocchi - 01", 8, 1)
	r1, _ := s.StartRun(ctx, "feeds", false, now)
	r2, _ := s.StartRun(ctx, "feeds", false, now.Add(time.Hour))
	seven, eight := int64(7), int64(8)
	if err := s.SaveDecisions(ctx, []Decision{
		{RunID: r1, InfoHash: "a1", SeriesID: &seven, Verdict: VerdictRejected},
		{RunID: r1, InfoHash: "b1", SeriesID: &eight, Verdict: VerdictPicked},
		{RunID: r2, InfoHash: "a1", SeriesID: &seven, Verdict: VerdictPicked},
		{RunID: r2, InfoHash: "a2", SeriesID: &seven, Verdict: VerdictSkipped},
		{RunID: r2, InfoHash: "zz", Verdict: VerdictRejected},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		q             DecisionQuery
		limit, offset int
		want          string
	}{
		{DecisionQuery{}, 50, 0, "[2/a1 2/a2 2/zz 1/a1 1/b1]"},
		{DecisionQuery{SeriesID: 7}, 50, 0, "[2/a1 2/a2 1/a1]"},
		{DecisionQuery{RunID: r1}, 50, 0, "[1/a1 1/b1]"},
		{DecisionQuery{SeriesID: 7, Episode: 1}, 50, 0, "[2/a1 1/a1]"},
		{DecisionQuery{Title: "subsplease"}, 50, 0, "[2/a1 1/a1 1/b1]"},
		{DecisionQuery{Title: "_raws"}, 50, 0, "[2/a2]"},
		{DecisionQuery{Title: "100%"}, 50, 0, "[2/a2]"},
		{DecisionQuery{Title: "%"}, 50, 0, "[2/a2]"},
		{DecisionQuery{SeriesID: 7}, 2, 2, "[1/a1]"},
		{DecisionQuery{SeriesID: 8, Episode: 2}, 50, 0, "[]"},
	} {
		ds, err := s.SearchDecisions(ctx, c.q, c.limit, c.offset)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, d := range ds {
			got = append(got, fmt.Sprintf("%d/%s", d.RunID-r1+1, d.InfoHash))
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%+v limit %d offset %d: %v, want %s", c.q, c.limit, c.offset, got, c.want)
		}
	}
}
