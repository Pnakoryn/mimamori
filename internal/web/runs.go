// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// startBackground starts a run of the given kind in the background and reports whether it
// is a dry run (the config's dry_run makes every run one). A run in progress is a conflict.
func (s *Server) startBackground(ctx context.Context, kind orchestrator.Kind, dryRun bool) (bool, error) {
	opts := orchestrator.OptionsFor(kind)
	opts.DryRun = opts.DryRun || dryRun
	return s.startOptions(ctx, opts)
}

// startSeriesSearch starts a targeted search for one series now (a `series` run: backoff
// ignored, the normal mode, caps and budget) in the background and reports whether it is a
// dry run. An unknown series is not found; a run in progress is a conflict.
func (s *Server) startSeriesSearch(ctx context.Context, seriesID int64) (dryRun bool, err error) {
	if _, err := s.o.Store.GetSeries(ctx, seriesID); err != nil {
		return false, err
	}
	opts := orchestrator.OptionsFor(orchestrator.KindSeries)
	opts.SeriesIDs = []int64{seriesID}
	return s.startOptions(ctx, opts)
}

// startOptions starts a run with opts in the background; see startBackground.
//
//nolint:contextcheck // the run takes the server's context: it outlives the request that starts it
func (s *Server) startOptions(ctx context.Context, opts orchestrator.Options) (bool, error) {
	if s.o.Runner == nil {
		return false, api.ErrNoRunner
	}
	if err := s.requireSetup(ctx); err != nil {
		return false, err
	}
	if s.o.Runner.Busy() {
		return false, conflict("another run is in progress")
	}
	kind := opts.Kind
	s.mu.Lock()
	runCtx := s.ctx // the server's, not the request's: a run outlives the request that starts it
	s.mu.Unlock()
	s.runsWG.Add(1)
	go func() {
		defer s.runsWG.Done()
		res, err := s.o.Runner.Run(runCtx, opts)
		switch {
		case errors.Is(err, orchestrator.ErrBusy):
			s.log.Warn("api run dropped: another run is in progress", "kind", kind)
		case err != nil:
			s.log.Error("api run failed", "kind", kind, "err", err)
		default:
			s.log.Info("api run done", "kind", kind, "run", res.RunID)
		}
	}()
	return opts.DryRun || s.dryRun(ctx), nil
}

// runStep runs opts and waits for it after the checks of startOptions, then returns the
// summary of the run's step name. A refusal (no runner, setup not finished, a run in progress)
// or a failure of the run or of the step is an *route.HTTPError whose Msg is the reason.
func (s *Server) runStep(ctx context.Context, opts orchestrator.Options, name string) (string, error) {
	if s.o.Runner == nil {
		return "", api.ErrNoRunner
	}
	if err := s.requireSetup(ctx); err != nil {
		return "", err
	}
	if s.o.Runner.Busy() {
		return "", conflict("another run is in progress")
	}
	res, err := s.o.Runner.Run(ctx, opts)
	switch {
	case errors.Is(err, orchestrator.ErrBusy):
		return "", conflict("another run is in progress")
	case err != nil:
		return "", conflict("%s", strings.TrimRight(err.Error(), ". "))
	}
	for _, st := range res.Stats.Steps {
		if st.Name != name {
			continue
		}
		if st.Status == orchestrator.StatusOK {
			return st.Summary, nil
		}
		if st.Error != "" {
			return "", conflict("%s", strings.TrimRight(st.Error, ". "))
		}
	}
	if res.Err != nil {
		return "", conflict("%s", strings.TrimRight(res.Err.Error(), ". "))
	}
	return "", conflict("the %s step did not run", name)
}

type pickView struct {
	SeriesID    int64    `json:"series_id"`
	SeriesTitle string   `json:"series_title"`
	Episodes    []int    `json:"episodes"`
	Batch       bool     `json:"batch"`
	Title       string   `json:"title"`
	InfoHash    string   `json:"infohash"`
	Group       string   `json:"group"`
	Resolution  int      `json:"resolution"`
	Seeders     int      `json:"seeders"`
	Size        int64    `json:"size"`
	Confidence  float64  `json:"confidence"`
	Reasons     []string `json:"reasons"`
}

type unresolvedView struct {
	SeriesID    int64  `json:"series_id"`
	SeriesTitle string `json:"series_title"`
	Episodes    []int  `json:"episodes"`
	Reason      string `json:"reason"`
}

// heldPlanView is a group of episodes the download gates keep back in a plan.
type heldPlanView struct {
	SeriesID    int64      `json:"series_id"`
	SeriesTitle string     `json:"series_title"`
	Episodes    []int      `json:"episodes"`
	Gate        gates.Name `json:"gate"`
	Reason      string     `json:"reason"`
	// Release is the pick a run cap held back, empty for the other gates.
	Release string `json:"release,omitempty"`
}

type planBody struct {
	RunID      int64               `json:"run_id"`
	DryRun     bool                `json:"dry_run"`
	Steps      []orchestrator.Step `json:"steps"`
	Picks      []pickView          `json:"picks"`
	Unresolved []unresolvedView    `json:"unresolved"`
	Held       []heldPlanView      `json:"held"`
	Queries    []api.QueryView     `json:"queries"`
	Budget     int                 `json:"query_budget"`
	Errors     []string            `json:"errors"`
	Error      string              `json:"error,omitempty"`
	// Failure is the alert of the page for the sources that failed (not in the API: Errors is).
	Failure *sourceFailure `json:"-"`
	// SyncFailed is why the list sync of the run failed, "" when it did not (the API has it in Steps).
	SyncFailed string `json:"-"`
}

// newPlanBody describes the result of a plan run.
func newPlanBody(res *orchestrator.Result) *planBody {
	b := &planBody{RunID: res.RunID, DryRun: res.DryRun, Steps: res.Stats.Steps, Picks: []pickView{},
		Unresolved: []unresolvedView{}, Held: []heldPlanView{}, Queries: []api.QueryView{}, Errors: []string{}}
	if res.Err != nil {
		b.Error = res.Err.Error()
	}
	for _, st := range b.Steps {
		if st.Name == "sync" && st.Status == orchestrator.StatusDegraded {
			b.SyncFailed = strings.TrimRight(st.Error, ". ")
		}
	}
	if p := res.Plan; p != nil {
		b.Budget = p.Budget
		b.Errors = append(b.Errors, p.Errors...)
		b.Failure = planFailure(p)
		for _, pk := range p.Picks {
			b.Picks = append(b.Picks, pickView{SeriesID: pk.SeriesID, SeriesTitle: pk.SeriesTitle,
				Episodes: pk.Episodes, Batch: pk.Batch, Title: pk.Release.Title, InfoHash: pk.Release.InfoHash,
				Group: pk.Info.Group, Resolution: pk.Info.Resolution, Seeders: pk.Release.Seeders,
				Size: pk.Release.Size, Confidence: pk.Match.Confidence, Reasons: pk.Reasons})
		}
		for _, u := range p.Unresolved {
			b.Unresolved = append(b.Unresolved, unresolvedView{u.SeriesID, u.SeriesTitle, u.Episodes, u.Reason})
		}
		for _, h := range p.Held {
			b.Held = append(b.Held, heldPlanView{h.SeriesID, h.SeriesTitle, h.Episodes, h.Gate, h.Reason, h.Release})
		}
		for _, q := range p.Queries {
			b.Queries = append(b.Queries, api.QueryView{Purpose: q.Purpose, SeriesID: q.SeriesID, Text: q.Query.Text, User: q.Query.User,
				Results: q.Results, Error: q.Err})
		}
	}
	return b
}

// decisions lists why releases were picked or rejected: ?series= (newest runs first,
// ?limit=, default 200) or ?run=.
func (s *Server) decisions(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var ds []store.Decision
	var err error
	switch {
	case q.Get("series") != "":
		id, perr := strconv.ParseInt(q.Get("series"), 10, 64)
		if perr != nil || id <= 0 {
			return badRequest("series: %q is not a valid id", q.Get("series"))
		}
		limit, lerr := api.QueryInt(r, "limit", 200)
		if lerr != nil {
			return lerr
		}
		ds, err = s.o.Store.ListSeriesDecisions(r.Context(), id, min(max(limit, 1), 1000))
	case q.Get("run") != "":
		id, perr := strconv.ParseInt(q.Get("run"), 10, 64)
		if perr != nil || id <= 0 {
			return badRequest("run: %q is not a valid id", q.Get("run"))
		}
		ds, err = s.o.Store.ListDecisions(r.Context(), id)
	default:
		return badRequest("give series=<id> or run=<id>")
	}
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, api.DecisionViews(r.Context(), s.o.Store, ds))
	return nil
}
