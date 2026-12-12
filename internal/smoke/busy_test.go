// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// busyInstance answers the plan and canary routes from a script: each request takes the next
// answer of its route, and the last one repeats.
type busyInstance struct {
	mu      sync.Mutex
	answers map[string][]busyAnswer
	calls   map[string]int
}

type busyAnswer struct {
	status int
	body   any
}

func (b *busyInstance) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	as := b.answers[key]
	if len(as) == 0 {
		http.NotFound(w, r)
		return
	}
	n := b.calls[key]
	b.calls[key]++
	a := as[min(n, len(as)-1)]
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_ = json.NewEncoder(w).Encode(a.body)
}

func busyRunner(t *testing.T, answers map[string][]busyAnswer, timeout time.Duration) (*runner, *busyInstance) {
	b := &busyInstance{answers: answers, calls: map[string]int{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	cfg := Config{BaseURL: srv.URL, PlanTimeout: timeout, Poll: time.Millisecond}
	cfg.defaults()
	return &runner{cfg: cfg, api: &api{base: cfg.BaseURL, http: cfg.HTTP}}, b
}

var conflictBody = map[string]string{"error": "another run is in progress"}

// A preview the instance accepted but that lost the single-flight to a scheduled job is
// started again, as is one refused with 409; the suite gets the preview that ran.
func TestPlanWaitsForTheSingleFlight(t *testing.T) {
	r, b := busyRunner(t, map[string][]busyAnswer{
		"POST /api/debug/plan": {
			{409, conflictBody},
			{202, PlanJob{ID: 1, State: "running"}},
			{202, PlanJob{ID: 2, State: "running"}},
		},
		"GET /api/debug/plan": {
			{200, PlanJob{ID: 1, State: "failed", Error: planBusy}},
			{200, PlanJob{ID: 2, State: "done", Plan: &Plan{RunID: 9, DryRun: true}}},
		},
	}, time.Minute)
	job, err := r.plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != 2 || job.State != "done" || job.Plan.RunID != 9 {
		t.Errorf("job %+v", job)
	}
	if n := b.calls["POST /api/debug/plan"]; n != 3 {
		t.Errorf("POST /api/debug/plan %d times, want 3", n)
	}
}

// A preview that failed for another reason is reported as it is, not started again.
func TestPlanDoesNotRetryOtherFailures(t *testing.T) {
	r, b := busyRunner(t, map[string][]busyAnswer{
		"POST /api/debug/plan": {{202, PlanJob{ID: 1, State: "running"}}},
		"GET /api/debug/plan":  {{200, PlanJob{ID: 1, State: "failed", Error: "the run did not start"}}},
	}, time.Minute)
	job, err := r.plan(context.Background())
	if err != nil || job.State != "failed" || b.calls["POST /api/debug/plan"] != 1 {
		t.Errorf("job %+v, err %v, posts %d", job, err, b.calls["POST /api/debug/plan"])
	}
}

// An instance that stays busy beyond the budget is an error that says so.
func TestPlanGivesUpWhenBusyTooLong(t *testing.T) {
	r, _ := busyRunner(t, map[string][]busyAnswer{
		// Every preview loses to another run at once (no polling in between to race the deadline).
		"POST /api/debug/plan": {{202, PlanJob{ID: 1, State: "failed", Error: planBusy}}},
	}, 20*time.Millisecond)
	_, err := r.plan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "stayed busy") {
		t.Errorf("err = %v", err)
	}
}

// A canary refused because a run or another canary is in progress is posted again; a canary
// refused for another reason (the client holds the pick) is not.
func TestCanaryWaitsForTheSingleFlight(t *testing.T) {
	r, b := busyRunner(t, map[string][]busyAnswer{
		"POST /api/debug/canary": {
			{409, map[string]string{"error": "a run is in progress; the canary waits for it to finish"}},
			{409, map[string]string{"error": "a canary is running"}},
			{200, CanaryResult{Source: "pick", OK: true}},
		},
	}, time.Minute)
	res, err := r.postCanary(context.Background(), map[string]any{"infohash": "aa"})
	if err != nil || !res.OK || b.calls["POST /api/debug/canary"] != 3 {
		t.Errorf("res %+v, err %v, posts %d", res, err, b.calls["POST /api/debug/canary"])
	}

	r, b = busyRunner(t, map[string][]busyAnswer{
		"POST /api/debug/canary": {{409, map[string]string{"error": "canary: the download client holds this release already"}}},
	}, time.Minute)
	if _, err := r.postCanary(context.Background(), map[string]any{"infohash": "aa"}); err == nil ||
		b.calls["POST /api/debug/canary"] != 1 {
		t.Errorf("err %v, posts %d: a conflict that is not a busy instance must not be retried", err, b.calls["POST /api/debug/canary"])
	}
}

// An old instance without the debug routes answers 404: the suite reports the
// plan and the canary as failed with the instance's message, never as skipped (ADR 0004 §3).
func TestDebugAPIMissingFailsTheChecks(t *testing.T) {
	off := busyAnswer{404, map[string]string{"error": "no such endpoint"}}
	r, _ := busyRunner(t, map[string][]busyAnswer{
		"POST /api/debug/plan":   {off},
		"POST /api/debug/canary": {off},
	}, time.Second)
	job, jobErr := r.plan(context.Background())
	plan := checkPlan(planInput{Job: job, JobErr: jobErr})
	res, err := r.canary(context.Background(), nil)
	canary := checkCanary(res, err, "")
	for _, c := range []Check{plan, canary} {
		if c.Status != Fail {
			t.Errorf("%s: status %s, want fail", c.Name, c.Status)
		}
		if !strings.Contains(strings.Join(c.Details, " "), "no such endpoint") {
			t.Errorf("%s: no explanation in %+v", c.Name, c)
		}
	}
}
