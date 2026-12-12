// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"
)

func TestRunHistory(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	base := time.Unix(1_800_000_000, 0)

	if _, ok, err := s.LastRunStart(ctx, "sync"); err != nil || ok {
		t.Fatalf("empty history: ok %v, err %v", ok, err)
	}
	old, _ := s.StartRun(ctx, "sync", true, base)
	_ = s.FinishRun(ctx, old, base.Add(time.Second), map[string]int{"picks": 0}, "")
	if err := s.SaveDecisions(ctx, []Decision{{RunID: old, InfoHash: "aa", Verdict: VerdictPicked}}); err != nil {
		t.Fatal(err)
	}
	full, _ := s.StartRun(ctx, "run", false, base.Add(time.Hour))
	_ = s.FinishRun(ctx, full, base.Add(time.Hour+time.Minute), nil, "wanted: down")
	open, _ := s.StartRun(ctx, "sync", true, base.Add(2*time.Hour)) // never finished

	if got, ok, err := s.LastRunStart(ctx, "sync"); err != nil || !ok || !got.Equal(base) {
		t.Errorf("last sync %v %v %v; an unfinished run must not count", got, ok, err)
	}
	if got, _, _ := s.LastRunStart(ctx, "sync", "run"); !got.Equal(base.Add(time.Hour)) {
		t.Errorf("last sync or run %v", got)
	}

	runs, err := s.ListRuns(ctx, 2)
	if err != nil || len(runs) != 2 || runs[0].ID != open || runs[0].FinishedAt != nil || runs[1].Error != "wanted: down" {
		t.Fatalf("list %+v %v", runs, err)
	}
	if n, err := s.InterruptRuns(ctx, base.Add(3*time.Hour), "interrupted"); err != nil || n != 1 {
		t.Fatalf("interrupt %d %v", n, err)
	}
	runs, _ = s.ListRuns(ctx, 0)
	if len(runs) != 3 || runs[0].FinishedAt == nil || runs[0].Error != "interrupted" || !runs[0].DryRun || runs[1].DryRun {
		t.Fatalf("after interrupt %+v", runs)
	}

	if n, err := s.PruneRuns(ctx, base.Add(30*time.Minute)); err != nil || n != 1 {
		t.Fatalf("prune %d %v", n, err)
	}
	if ds, err := s.ListDecisions(ctx, old); err != nil || len(ds) != 0 {
		t.Errorf("decisions of a pruned run survive: %v %v", ds, err)
	}
	if runs, _ = s.ListRuns(ctx, 0); len(runs) != 2 {
		t.Errorf("after prune %+v", runs)
	}
}
