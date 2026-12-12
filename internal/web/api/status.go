// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// RunView is a row of the runs history.
type RunView struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Status string `json:"status"` // running, ok, degraded or failed
	// Degraded names the steps that failed without stopping the run (status degraded).
	Degraded   []string        `json:"degraded,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at"`
	DryRun     bool            `json:"dry_run"`
	Stats      json.RawMessage `json:"stats"`
	Error      string          `json:"error,omitempty"`
}

// NewRunView is the row of r.
func NewRunView(r store.Run) RunView {
	v := RunView{ID: r.ID, Kind: r.Kind, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, DryRun: r.DryRun,
		Stats: json.RawMessage(r.StatsJSON), Error: r.Error}
	if !json.Valid(v.Stats) {
		v.Stats = json.RawMessage(`{}`)
	}
	switch {
	case r.FinishedAt == nil:
		v.Status = "running"
	case r.Error == "":
		v.Status = "ok"
		if v.Degraded = degradedSteps(v.Stats); len(v.Degraded) > 0 {
			v.Status = orchestrator.StatusDegraded
		}
	default:
		v.Status = "failed"
	}
	return v
}

// degradedSteps names the steps of a run's stats that failed without stopping the run: a
// degraded step (the list sync, the scan) and the plan when a source did not answer.
func degradedSteps(stats json.RawMessage) []string {
	var st orchestrator.Stats
	if json.Unmarshal(stats, &st) != nil {
		return nil
	}
	var out []string
	for _, step := range st.Steps {
		if step.Status == orchestrator.StatusDegraded && !slices.Contains(out, step.Name) {
			out = append(out, step.Name)
		}
	}
	for _, e := range st.Errors {
		if strings.HasPrefix(e, "plan: ") && !slices.Contains(out, "plan") {
			out = append(out, "plan")
		}
	}
	return out
}

// StatusBody is GET /api/status.
type StatusBody struct {
	Version string `json:"version"`
	DryRun  bool   `json:"dry_run"`
	// Mode is dry_run, approve or auto; Pending the picks waiting for approval.
	Mode     string    `json:"mode"`
	Pending  int       `json:"approvals_pending"`
	Running  bool      `json:"running"`
	Now      time.Time `json:"now"`
	LastRuns []RunView `json:"last_runs"`
	// Next are the due times of the scheduled jobs by kind.
	Next map[orchestrator.Kind]time.Time `json:"next_runs"`
	// Setup says whether the instance is set up; Missing names what still is (docs/adr/0004-ui-tiers.md §5).
	Setup setup.Status `json:"setup"`
}

// Status is GET /api/status.
func (a *API) Status(w http.ResponseWriter, r *http.Request) error {
	runs, err := a.Store.ListRuns(r.Context(), 10)
	if err != nil {
		return err
	}
	eff := a.Config(r.Context())
	pending, err := a.Store.CountPendingApprovals(r.Context())
	if err != nil {
		return err
	}
	b := StatusBody{Version: a.Version, DryRun: eff.DryRun(), Mode: eff.EffectiveMode(), Pending: pending, Now: a.Now(),
		LastRuns: []RunView{}, Next: map[orchestrator.Kind]time.Time{}}
	for _, run := range runs {
		b.LastRuns = append(b.LastRuns, NewRunView(run))
	}
	if a.Runner != nil {
		b.Running = a.Runner.Busy()
	}
	if a.Next != nil {
		b.Next = a.Next()
	}
	if b.Setup, err = a.Backend.Setup(r.Context()); err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// Doctor is GET /api/doctor: it runs the setup checks. The HTTP status is 200 even when a check fails; the body
// says so in "failed".
func (a *API) Doctor(w http.ResponseWriter, r *http.Request) error {
	route.WriteJSON(w, http.StatusOK, a.Deps.Doctor(r.Context()).Body())
	return nil
}
