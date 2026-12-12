// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func TestStartSeriesSearch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.srv.startSeriesSearch(ctx, 154587); err != nil {
		t.Fatal(err)
	}
	e.srv.Wait()
	runs := e.run.runs()
	if len(runs) != 1 {
		t.Fatalf("runs %+v", runs)
	}
	o := runs[0]
	if o.Kind != orchestrator.KindSeries || !slices.Equal(o.SeriesIDs, []int64{154587}) || o.Mode != planner.ModeBackfill ||
		!o.IgnoreBackoff || o.Sync {
		t.Errorf("options %+v", o)
	}

	e.run.busy = true
	var he *route.HTTPError
	if _, err := e.srv.startSeriesSearch(ctx, 154587); !errors.As(err, &he) || he.Status != http.StatusConflict {
		t.Errorf("busy: err %v, want a conflict", err)
	}
	e.run.busy = false
	if _, err := e.srv.startSeriesSearch(ctx, 999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown series: err %v", err)
	}
	if n := len(e.run.runs()); n != 1 {
		t.Errorf("%d runs started, want 1", n)
	}
}

func TestListRunsShowsSeriesRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id, err := e.st.StartRun(ctx, string(orchestrator.KindSeries), false, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishRun(ctx, id, testNow.Add(time.Second), nil, ""); err != nil {
		t.Fatal(err)
	}
	var runs []api.RunView
	e.do("GET", "/api/runs", nil, 200, &runs)
	if len(runs) != 1 || runs[0].Kind != "series" || runs[0].Status != "ok" {
		t.Errorf("runs %+v", runs)
	}
	// It searches chosen series: POST /api/runs cannot start one without them.
	e.errorOf("POST", "/api/runs", `{"kind":"series"}`, 400)
}
