// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Plan preview states.
const (
	planIdle    = "idle"    // nothing was previewed since the service started
	planRunning = "running" // the pipeline is working; steps lists the ones finished so far
	planDone    = "done"    // plan holds the result (its error is set when the run ended early)
	planFailed  = "failed"  // the run could not start; error says why
)

// planJob is a plan preview running in the background, or the last one that ran. The preview
// is not bound to the request that started it: it lives as long as the service, so a closed
// tab or a slow release source does not cancel it, and its result stays until the next preview.
type planJob struct {
	ID       int64               `json:"id"`
	State    string              `json:"state"`
	Sync     bool                `json:"sync"`
	Started  time.Time           `json:"started,omitempty"`
	Finished *time.Time          `json:"finished,omitempty"`
	Steps    []orchestrator.Step `json:"steps"`
	Error    string              `json:"error,omitempty"`
	Plan     *planBody           `json:"plan,omitempty"`
	// picks are the plan's picks with their links, for the download canary.
	picks []planner.Pick
}

// planStatus returns a snapshot of the latest preview.
func (s *Server) planStatus() planJob {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if s.planJob == nil {
		return planJob{State: planIdle, Steps: []orchestrator.Step{}}
	}
	j := *s.planJob
	j.Steps = slices.Clone(j.Steps)
	if j.Steps == nil {
		j.Steps = []orchestrator.Step{}
	}
	return j
}

// startPlan starts a plan preview in the background and returns its initial state. The
// pipeline's single-flight applies: it answers 409 while another run, or a preview, is in
// progress. A plan always scans the library (incrementally), so it reflects the files on
// disk; sync also syncs the AniList list first.
func (s *Server) startPlan(sync bool) (planJob, error) {
	if s.o.Runner == nil {
		return planJob{}, api.ErrNoRunner
	}
	if err := s.requireSetup(context.Background()); err != nil {
		return planJob{}, err
	}
	s.planMu.Lock()
	if s.planJob != nil && s.planJob.State == planRunning {
		s.planMu.Unlock()
		return planJob{}, conflict("a plan preview is already running")
	}
	if s.o.Runner.Busy() {
		s.planMu.Unlock()
		return planJob{}, conflict("another run is in progress")
	}
	s.planSeq++
	job := &planJob{ID: s.planSeq, State: planRunning, Sync: sync, Started: s.now(), Steps: []orchestrator.Step{}}
	s.planJob = job
	s.planMu.Unlock()

	s.mu.Lock()
	ctx := s.ctx
	s.mu.Unlock()
	opts := orchestrator.OptionsFor(orchestrator.KindPlan)
	opts.Sync = sync
	opts.Progress = func(st orchestrator.Step) {
		s.planMu.Lock()
		job.Steps = append(job.Steps, st)
		s.planMu.Unlock()
	}
	s.runsWG.Add(1)
	go func() {
		defer s.runsWG.Done()
		s.finishPlan(ctx, job, opts)
	}()
	return s.planStatus(), nil
}

func (s *Server) finishPlan(ctx context.Context, job *planJob, opts orchestrator.Options) {
	res, err := s.runRecovered(ctx, opts)
	now := s.now()
	s.planMu.Lock()
	defer s.planMu.Unlock()
	job.Finished = &now
	switch {
	case res != nil:
		job.State, job.Plan = planDone, newPlanBody(res)
		if res.Plan != nil {
			job.picks = slices.Clone(res.Plan.Picks)
		}
		if res.Err != nil {
			job.Error = res.Err.Error()
		}
		s.log.Info("plan preview done", "run", res.RunID)
	case errors.Is(err, orchestrator.ErrBusy):
		job.State, job.Error = planFailed, "another run is in progress"
	default:
		job.State = planFailed
		job.Error = "the run did not start"
		if err != nil {
			job.Error = err.Error()
		}
		s.log.Error("plan preview failed", "err", err)
	}
}

// getPlan answers with the latest plan preview (state "idle" before the first).
func (s *Server) getPlan(w http.ResponseWriter, _ *http.Request) error {
	if s.o.Runner == nil {
		return api.ErrNoRunner
	}
	route.WriteJSON(w, http.StatusOK, s.planStatus())
	return nil
}

// postPlan starts a plan preview in the background: 202 with its state, 409 while another
// run is in progress.
func (s *Server) postPlan(w http.ResponseWriter, r *http.Request) error {
	sync, err := api.QueryBool(r, "sync")
	if err != nil {
		return err
	}
	j, err := s.startPlan(sync)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusAccepted, j)
	return nil
}

// runRecovered runs the pipeline and turns a panic into an error: the preview ends as
// failed and the service keeps serving.
func (s *Server) runRecovered(ctx context.Context, opts orchestrator.Options) (res *orchestrator.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("plan preview panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			res, err = nil, fmt.Errorf("plan preview panicked: %v", p)
		}
	}()
	return s.o.Runner.Run(ctx, opts)
}
