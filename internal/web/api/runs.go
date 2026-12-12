// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

var runKinds = []orchestrator.Kind{orchestrator.KindRun, orchestrator.KindPlan, orchestrator.KindSync,
	orchestrator.KindFeeds, orchestrator.KindBackfill, orchestrator.KindTrack, orchestrator.KindScan}

// ListRuns is GET /api/runs.
func (a *API) ListRuns(w http.ResponseWriter, r *http.Request) error {
	limit, err := QueryInt(r, "limit", 50)
	if err != nil {
		return err
	}
	runs, err := a.Store.ListRuns(r.Context(), min(max(limit, 1), 500))
	if err != nil {
		return err
	}
	out := make([]RunView, 0, len(runs))
	for _, run := range runs {
		out = append(out, NewRunView(run))
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// GetRun returns one run with its decisions.
func (a *API) GetRun(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	runs, err := a.Store.ListRuns(r.Context(), 0)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.ID != id {
			continue
		}
		ds, err := a.Store.ListDecisions(r.Context(), id)
		if err != nil {
			return err
		}
		route.WriteJSON(w, http.StatusOK, struct {
			RunView
			Decisions []DecisionView `json:"decisions"`
		}{NewRunView(run), DecisionViews(r.Context(), a.Store, ds)})
		return nil
	}
	return store.ErrNotFound
}

// StartRun triggers a run in the background; it answers 202 at once and the run shows up
// in /api/runs. A run already in progress answers 409.
func (a *API) StartRun(w http.ResponseWriter, r *http.Request) error {
	if a.Runner == nil {
		return ErrNoRunner
	}
	var b struct {
		Kind   orchestrator.Kind `json:"kind"`
		DryRun bool              `json:"dry_run"`
	}
	if r.ContentLength != 0 {
		if err := Decode(r, &b); err != nil {
			return err
		}
	}
	if b.Kind == "" {
		b.Kind = orchestrator.KindRun
	}
	if !slices.Contains(runKinds, b.Kind) {
		return badRequest("kind %q is not one of %v", b.Kind, runKinds)
	}
	dry, err := a.Backend.StartRun(r.Context(), b.Kind, b.DryRun)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "kind": b.Kind, "dry_run": dry})
	return nil
}

// DecisionView is why a release was picked or rejected.
type DecisionView struct {
	RunID    int64    `json:"run_id"`
	InfoHash string   `json:"infohash"`
	Title    string   `json:"title,omitempty"`
	SeriesID *int64   `json:"series_id"`
	Verdict  string   `json:"verdict"`
	Reasons  []string `json:"reasons"`
}

// DecisionViews describes ds with the titles of their releases.
func DecisionViews(ctx context.Context, st *store.Store, ds []store.Decision) []DecisionView {
	out := make([]DecisionView, 0, len(ds))
	for _, d := range ds {
		v := DecisionView{RunID: d.RunID, InfoHash: d.InfoHash, SeriesID: d.SeriesID, Verdict: d.Verdict, Reasons: d.Reasons}
		if v.Reasons == nil {
			v.Reasons = []string{}
		}
		if rel, err := st.GetRelease(ctx, d.InfoHash); err == nil {
			v.Title = rel.Title
		}
		out = append(out, v)
	}
	return out
}

// QueryView is one query of a search.
type QueryView struct {
	Purpose  planner.Purpose `json:"purpose"`
	SeriesID int64           `json:"series_id,omitempty"`
	Text     string          `json:"text,omitempty"`
	User     string          `json:"user,omitempty"`
	Results  int             `json:"results"`
	Error    string          `json:"error,omitempty"`
}
