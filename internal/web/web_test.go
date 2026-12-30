// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/nonet"

	"go.uber.org/goleak"
	"golang.org/x/crypto/bcrypt"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func TestMain(m *testing.M) {
	passwordCost = bcrypt.MinCost
	nonet.Block()
	goleak.VerifyTestMain(m)
}

// rebuildHandler makes the next Handler call build the routes again: Handler reads the Server's
// options when it is built, so a test that changes them after its first request calls this.
func (s *Server) rebuildHandler() { s.handlerOnce = sync.Once{} }

var testNow = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// fakeRunner records what the API asks of the pipeline.
type fakeRunner struct {
	mu      sync.Mutex
	opts    []orchestrator.Options
	reloads int
	busy    bool
	result  *orchestrator.Result
	err     error
	release chan struct{} // when set, Run waits for it
	ctxErr  error         // the context's error when Run returned
}

func (f *fakeRunner) Run(ctx context.Context, o orchestrator.Options) (*orchestrator.Result, error) {
	f.mu.Lock()
	f.opts = append(f.opts, o)
	ch, res, err := f.release, f.result, f.err
	f.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	f.ctxErr = ctx.Err()
	f.mu.Unlock()
	if o.Progress != nil {
		o.Progress(orchestrator.Step{Name: "scan", Status: orchestrator.StatusOK, Summary: "3 files"})
	}
	if res == nil && err == nil {
		res = &orchestrator.Result{Kind: o.Kind}
	}
	return res, err
}

func (f *fakeRunner) Busy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.busy
}

func (f *fakeRunner) Reload(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reloads++
	return nil
}

func (f *fakeRunner) runs() []orchestrator.Options {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]orchestrator.Options(nil), f.opts...)
}

type fakeClient struct {
	removed []string
	// deleted is the deleteFiles argument of each Remove, in order.
	deleted []bool
	err     error
	addErr  error
	adds    []client.AddRequest
	list    []client.Torrent
}

func (f *fakeClient) Add(_ context.Context, req client.AddRequest) error {
	if f.addErr != nil {
		return f.addErr
	}
	f.adds = append(f.adds, req)
	return nil
}
func (f *fakeClient) List(context.Context, string) ([]client.Torrent, error) {
	return f.list, nil
}
func (f *fakeClient) Remove(_ context.Context, hash string, deleteFiles bool) error {
	f.removed = append(f.removed, hash)
	f.deleted = append(f.deleted, deleteFiles)
	return f.err
}

type env struct {
	t     *testing.T
	st    *store.Store
	vault *secrets.Vault
	cfg   *config.Config
	run   *fakeRunner
	dl    *fakeClient
	srv   *Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// The defaults are dry run: a test that expects calls to the fake client (e.dl) switches it off,
	// e.g. e.cfg.Mode = config.ModeAuto.
	cfg := config.Defaults()
	cfg.Auth.Mode = config.AuthNone // authentication has its own tests (auth_test.go)
	vault, err := secrets.New(st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(ctx, setup.Setting, testNow); err != nil { // an instance that is set up
		t.Fatal(err)
	}
	e := &env{t: t, st: st, vault: vault, cfg: &cfg, run: &fakeRunner{}, dl: &fakeClient{}}
	e.srv = New(Options{Config: e.cfg, Store: st, Secrets: vault, Runner: e.run, Client: e.dl, Version: "test",
		Now: func() time.Time { return testNow },
		Next: func() map[orchestrator.Kind]time.Time {
			return map[orchestrator.Kind]time.Time{orchestrator.KindSync: testNow.Add(time.Hour)}
		},
		Doctor: func(context.Context) *doctor.Report {
			return &doctor.Report{Results: []doctor.Result{{Name: "config", Status: doctor.Pass, Detail: "ok"}}}
		}})
	t.Cleanup(e.srv.Wait)
	// Bocchi has 12 episodes (all aired, 2 on disk); Frieren airs episode 5 next.
	for _, s := range []store.Series{
		{ID: 130003, TitleRomaji: "Bocchi the Rock!", Format: "TV", AiringStatus: "FINISHED", Episodes: ptr(12),
			ListStatus: "CURRENT", Progress: 1, Monitored: true, UpdatedAt: testNow},
		{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV", AiringStatus: "RELEASING", Episodes: ptr(28),
			NextAiringEp: ptr(5), ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow},
	} {
		if err := st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
		storetest.AniListID(ctx, t, st, s.ID)
		if err := st.UpsertTitle(ctx, store.SeriesTitle{SeriesID: s.ID, Title: s.TitleRomaji, Kind: store.TitleMain,
			Normalized: strings.ToLower(s.TitleRomaji)}); err != nil {
			t.Fatal(err)
		}
	}
	for ep := 1; ep <= 2; ep++ {
		if err := st.UpsertLocalFile(ctx, store.LocalFile{Path: "Bocchi/" + string(rune('0'+ep)) + ".mkv",
			SeriesID: ptr(int64(130003)), EpFrom: ptr(float64(ep)), EpTo: ptr(float64(ep)), Version: 1,
			Status: store.FilePresent, Confidence: 1, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// do sends a request and decodes the JSON answer into out (when not nil).
func (e *env) do(method, target string, body any, wantStatus int, out any) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, rd)
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, target, rec.Code, wantStatus, rec.Body.String())
	}
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s %s: bad JSON %v: %s", method, target, err, rec.Body.String())
		}
	}
	return rec
}

func (e *env) errorOf(method, target string, body any, wantStatus int) string {
	e.t.Helper()
	var b route.ErrBody
	e.do(method, target, body, wantStatus, &b)
	if b.Error == "" {
		e.t.Fatalf("%s %s: no error text", method, target)
	}
	return b.Error
}

func TestHealthAndStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var h map[string]string
	e.do("GET", "/healthz", nil, 200, &h)
	if h["status"] != "ok" {
		t.Errorf("healthz %v", h)
	}
	id, _ := e.st.StartRun(context.Background(), "sync", true, testNow)
	_ = e.st.FinishRun(context.Background(), id, testNow.Add(time.Second), map[string]int{"picks": 3}, "")
	_, _ = e.st.StartRun(context.Background(), "run", false, testNow)

	var s api.StatusBody
	e.do("GET", "/api/status", nil, 200, &s)
	if s.Version != "test" || !s.DryRun || s.Running || len(s.LastRuns) != 2 {
		t.Fatalf("status %+v", s)
	}
	if s.LastRuns[0].Status != "running" || s.LastRuns[1].Status != "ok" || !strings.Contains(string(s.LastRuns[1].Stats), `"picks"`) {
		t.Errorf("runs %+v", s.LastRuns)
	}
	if got := s.Next[orchestrator.KindSync]; !got.Equal(testNow.Add(time.Hour)) {
		t.Errorf("next %v", s.Next)
	}
	e.run.busy = true
	e.do("GET", "/api/status", nil, 200, &s)
	if !s.Running {
		t.Error("running flag")
	}
}

func TestDoctor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d struct {
		Failed  bool
		Results []doctor.Result
	}
	e.do("GET", "/api/doctor", nil, 200, &d)
	if d.Failed || len(d.Results) != 1 || d.Results[0].Status != doctor.Pass {
		t.Errorf("doctor %+v", d)
	}
}

func TestUnknownEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.errorOf("GET", "/api/nope", nil, 404)
	e.errorOf("POST", "/api/status", nil, 405)
	var fields []string
	e.do("GET", "/api/rules/fields", nil, 200, &fields)
	if len(fields) == 0 {
		t.Error("no rule fields")
	}
}

func TestSeriesListAndDetail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	if len(list) != 2 || list[0].ID != 130003 {
		t.Fatalf("list %+v", list)
	}
	if list[0].WantedCount != 10 || list[0].WantedRanges != "3-12" || list[0].EffectivePolicy != "all_missing" {
		t.Errorf("bocchi %+v", list[0])
	}

	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if len(d.Grid) != 12 || d.Grid[0].State != epPresent || d.Grid[1].State != epPresent || d.Grid[2].State != epWanted {
		t.Errorf("grid %+v", d.Grid)
	}
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if len(d.Grid) != 28 || d.Grid[3].State != epWanted || d.Grid[4].State != epUnavailable {
		t.Errorf("frieren grid %+v", d.Grid)
	}
	if len(d.Titles) != 1 || d.Aliases == nil || d.Pins == nil || d.Groups == nil {
		t.Errorf("detail %+v", d)
	}
	e.errorOf("GET", "/api/series/999", nil, 404)
	e.errorOf("GET", "/api/series/abc", nil, 400)
}

func TestInFlightShowsInGrid(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "aa", SeriesID: ptr(int64(130003)),
		EpFrom: ptr(3), EpTo: ptr(4), State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Grid[2].State != epInFlight || d.Grid[3].State != epInFlight || d.Grid[4].State != epWanted {
		t.Errorf("grid %+v", d.Grid[:5])
	}
}

func TestPatchSeries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d api.SeriesDetail
	e.do("PATCH", "/api/series/130003", `{"monitored":false,"folder_path":"Bocchi the Rock!","folder_locked":true,
		"policy":"after_progress","groups":["SubsPlease","Erai-raws"]}`, 200, &d)
	if d.Monitored || d.FolderPath == nil || *d.FolderPath != "Bocchi the Rock!" || !d.FolderLocked ||
		d.Policy != "after_progress" || d.EffectivePolicy != "after_progress" || len(d.Groups) != 2 || d.Groups[0] != "SubsPlease" {
		t.Errorf("patched %+v", d.SeriesView)
	}
	// Absent fields stay; empty values clear.
	e.do("PATCH", "/api/series/130003", `{"monitored":true,"policy":"","groups":[],"folder_locked":false,"folder_path":""}`, 200, &d)
	if !d.Monitored || d.FolderPath != nil || d.FolderLocked || d.Policy != "" || len(d.Groups) != 0 {
		t.Errorf("cleared %+v", d.SeriesView)
	}
	e.do("PATCH", "/api/series/130003", `{}`, 200, &d)

	for _, bad := range []string{
		`{"policy":"sometimes"}`, `{"folder_path":"../outside"}`, `{"folder_path":"/abs"}`,
		`{"folder_locked":true}`, `{"groups":[" "]}`, `{"monitored":"yes"}`, `{"unknown":1}`, `nope`,
	} {
		e.errorOf("PATCH", "/api/series/130003", bad, 400)
	}
	e.errorOf("PATCH", "/api/series/999", `{"monitored":true}`, 404)
	// A rejected patch changes nothing.
	e.do("PATCH", "/api/series/130003", `{"monitored":false,"policy":"bad"}`, 400, nil)
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if !d.Monitored {
		t.Error("a rejected patch was partly applied")
	}
}

func TestAliasesReloadTheRunningService(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var got []string
	e.do("POST", "/api/series/130003/aliases", `{"title":"Bocchi"}`, 201, &got)
	if len(got) != 1 || got[0] != "Bocchi" || e.run.reloads != 1 {
		t.Fatalf("add: %v, reloads %d", got, e.run.reloads)
	}
	e.do("GET", "/api/series/130003/aliases", nil, 200, &got)
	if len(got) != 1 {
		t.Errorf("list %v", got)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if len(d.Aliases) != 1 || len(d.Titles) != 2 {
		t.Errorf("detail %+v", d)
	}
	e.do("DELETE", "/api/series/130003/aliases?title=Bocchi", nil, 200, &got)
	if len(got) != 0 || got == nil || e.run.reloads != 2 {
		t.Errorf("delete: %v, reloads %d", got, e.run.reloads)
	}
	e.errorOf("DELETE", "/api/series/130003/aliases?title=Bocchi", nil, 404)
	e.errorOf("DELETE", "/api/series/130003/aliases", nil, 400)
	e.errorOf("POST", "/api/series/130003/aliases", `{"title":"!!!"}`, 400)
	e.errorOf("POST", "/api/series/130003/aliases", `{"title":"Bocchi the Rock!"}`, 400) // already a main title
	e.errorOf("POST", "/api/series/999/aliases", `{"title":"x y"}`, 404)
	if e.run.reloads != 2 {
		t.Errorf("failed changes reloaded: %d", e.run.reloads)
	}
}

func TestPins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	hash := strings.Repeat("ab", 20)
	var pins []api.PinView
	e.do("POST", "/api/series/130003/pins", map[string]string{"kind": "infohash", "key": strings.ToUpper(hash)}, 201, &pins)
	if len(pins) != 1 || pins[0].Key != hash || e.run.reloads != 1 {
		t.Fatalf("add %+v reloads %d", pins, e.run.reloads)
	}
	e.do("POST", "/api/series/130003/pins", map[string]string{"kind": "prefix", "key": "[SubsPlease] Bocchi"}, 201, &pins)
	if len(pins) != 2 {
		t.Fatalf("pins %+v", pins)
	}
	e.do("GET", "/api/series/154587/pins", nil, 200, &pins)
	if len(pins) != 0 {
		t.Errorf("other series: %+v", pins)
	}
	// A pin of another series cannot be removed through this one.
	e.errorOf("DELETE", "/api/series/154587/pins?kind=infohash&key="+hash, nil, 404)
	e.do("DELETE", "/api/series/130003/pins?kind=infohash&key="+hash, nil, 200, &pins)
	if len(pins) != 1 || pins[0].Kind != "prefix" || e.run.reloads != 3 {
		t.Errorf("after delete %+v reloads %d", pins, e.run.reloads)
	}
	e.errorOf("POST", "/api/series/130003/pins", map[string]string{"kind": "magnet", "key": "x"}, 400)
	e.errorOf("POST", "/api/series/130003/pins", map[string]string{"kind": "infohash", "key": "xyz"}, 400)
	e.errorOf("DELETE", "/api/series/130003/pins?kind=infohash", nil, 400)
}

func TestStartRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.release = make(chan struct{})
	var out map[string]any
	e.do("POST", "/api/runs", `{"kind":"sync"}`, 202, &out)
	if out["kind"] != "sync" || out["accepted"] != true {
		t.Errorf("answer %v", out)
	}
	for range 500 { // the run starts in a goroutine: wait until it is recorded, so the order is fixed
		if len(e.run.runs()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.do("POST", "/api/runs", nil, 202, nil) // default kind: run
	close(e.run.release)
	e.srv.Wait()
	runs := e.run.runs()
	if len(runs) != 2 || runs[0].Kind != orchestrator.KindSync || runs[1].Kind != orchestrator.KindRun {
		t.Fatalf("runs %+v", runs)
	}

	e.run.busy = true
	e.errorOf("POST", "/api/runs", `{"kind":"run"}`, 409)
	e.run.busy = false
	e.errorOf("POST", "/api/runs", `{"kind":"explode"}`, 400)
	e.errorOf("POST", "/api/runs", `{"dry_run":"maybe"}`, 400)
	e.do("POST", "/api/runs", `{"kind":"run","dry_run":true}`, 202, &out)
	e.srv.Wait()
	if runs := e.run.runs(); !runs[len(runs)-1].DryRun {
		t.Errorf("dry_run not passed: %+v", runs[len(runs)-1])
	}
}

func TestNoRunner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Runner = nil
	e.errorOf("POST", "/api/runs", nil, 503)
	e.errorOf("GET", "/api/debug/plan", nil, 503)
	e.do("POST", "/api/series/130003/aliases", `{"title":"Bocchi"}`, 201, nil) // nothing to reload
	e.do("GET", "/api/status", nil, 200, nil)
}

func TestPlan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true,
		Stats: orchestrator.Stats{Steps: []orchestrator.Step{{Name: "plan", Status: orchestrator.StatusOK}}},
		Plan: &planner.Plan{Budget: 20,
			Picks: []planner.Pick{{SeriesID: 130003, SeriesTitle: "Bocchi the Rock!", Episodes: []int{3},
				Release: source.Release{Title: "[SubsPlease] Bocchi the Rock! - 03 (1080p)", InfoHash: "cc", Seeders: 9},
				Info:    release.Info{Group: "SubsPlease", Resolution: 1080}, Reasons: []string{"best group"}}},
			Unresolved: []planner.Unresolved{{SeriesID: 154587, SeriesTitle: "Frieren", Episodes: []int{1}, Reason: "no release"}},
			Queries:    []planner.QueryLog{{Purpose: planner.PurposeBackfill, SeriesID: 154587, Results: 4}},
			Errors:     []string{"nyaa: slow"}}}
	var j planJob
	e.do("GET", "/api/debug/plan", nil, 200, &j)
	if j.State != planIdle {
		t.Errorf("before any preview: %+v", j)
	}
	e.do("POST", "/api/debug/plan", nil, 202, &j)
	if j.State != planRunning && j.State != planDone {
		t.Errorf("started preview: %+v", j)
	}
	e.srv.Wait()
	e.do("GET", "/api/debug/plan", nil, 200, &j)
	opts := e.run.runs()[0]
	if opts.Kind != orchestrator.KindPlan || !opts.DryRun || opts.Sync || !opts.Scan {
		t.Errorf("default plan options %+v: a plan scans the library, incrementally, and does not sync", opts)
	}
	p := j.Plan
	if j.State != planDone || len(j.Steps) != 1 || j.Steps[0].Name != "scan" || p == nil {
		t.Fatalf("finished preview %+v", j)
	}
	if p.RunID != 7 || len(p.Picks) != 1 || p.Picks[0].Group != "SubsPlease" || p.Picks[0].Resolution != 1080 ||
		p.Picks[0].InfoHash != "cc" || len(p.Unresolved) != 1 || len(p.Queries) != 1 || p.Errors[0] != "nyaa: slow" || p.Budget != 20 {
		t.Errorf("plan %+v", p)
	}
	e.do("POST", "/api/debug/plan?sync=true", nil, 202, nil)
	e.srv.Wait()
	if opts := e.run.runs()[1]; !opts.Sync || !opts.Scan {
		t.Errorf("options %+v", opts)
	}
	e.errorOf("POST", "/api/debug/plan?sync=perhaps", nil, 400)
	e.run.busy = true
	e.errorOf("POST", "/api/debug/plan", nil, 409)
	e.run.busy = false
	e.run.err = orchestrator.ErrBusy
	e.run.result = nil
	e.do("POST", "/api/debug/plan", nil, 202, nil)
	e.srv.Wait()
	e.do("GET", "/api/debug/plan", nil, 200, &j)
	if j.State != planFailed || j.Error == "" {
		t.Errorf("a preview that lost the single-flight race: %+v", j)
	}
}

// A preview runs in the background: cancelling the request that started it (a closed tab)
// does not cancel it, and a second preview waits for the first (single-flight).
func TestPlanSurvivesRequestCancel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.release = make(chan struct{})
	e.run.result = &orchestrator.Result{RunID: 9, Kind: orchestrator.KindPlan, DryRun: true, Plan: &planner.Plan{Budget: 5}}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/debug/plan", nil)
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("POST /api/debug/plan = %d: %s", rec.Code, rec.Body.String())
	}
	cancel() // the tab closes
	var j planJob
	e.do("GET", "/api/debug/plan", nil, 200, &j)
	if j.State != planRunning {
		t.Fatalf("preview after the request ended: %+v", j)
	}
	e.errorOf("POST", "/api/debug/plan", nil, 409)
	close(e.run.release)
	e.srv.Wait()
	e.do("GET", "/api/debug/plan", nil, 200, &j)
	if j.State != planDone || j.Plan == nil || j.Plan.RunID != 9 {
		t.Errorf("finished preview %+v", j)
	}
	e.run.mu.Lock()
	err := e.run.ctxErr
	e.run.mu.Unlock()
	if err != nil {
		t.Errorf("the run's context ended with %v", err)
	}
}

func TestRunsAndDecisions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id1, _ := e.st.StartRun(ctx, "run", true, testNow)
	_ = e.st.FinishRun(ctx, id1, testNow.Add(time.Second), map[string]int{"picks": 1}, "wanted: boom")
	id2, _ := e.st.StartRun(ctx, "feeds", false, testNow.Add(time.Minute))
	_ = e.st.FinishRun(ctx, id2, testNow.Add(time.Minute+time.Second), nil, "")
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "aa", Source: "nyaa", Title: "Bocchi 03"}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveDecisions(ctx, []store.Decision{
		{RunID: id1, InfoHash: "aa", SeriesID: ptr(int64(130003)), Verdict: store.VerdictPicked, Reasons: []string{"best"}},
		{RunID: id2, InfoHash: "aa", SeriesID: ptr(int64(130003)), Verdict: store.VerdictSkipped},
		{RunID: id2, InfoHash: "bb", Verdict: store.VerdictRejected, Reasons: []string{"unidentified"}},
	}); err != nil {
		t.Fatal(err)
	}

	var runs []api.RunView
	e.do("GET", "/api/runs", nil, 200, &runs)
	if len(runs) != 2 || runs[0].ID != id2 || runs[0].Status != "ok" || runs[1].Status != "failed" || runs[1].Error != "wanted: boom" {
		t.Errorf("runs %+v", runs)
	}
	e.do("GET", "/api/runs?limit=1", nil, 200, &runs)
	if len(runs) != 1 {
		t.Errorf("limit: %d", len(runs))
	}
	e.errorOf("GET", "/api/runs?limit=-1", nil, 400)

	var one struct {
		api.RunView
		Decisions []api.DecisionView
	}
	e.do("GET", "/api/runs/"+itoa(id2), nil, 200, &one)
	if one.ID != id2 || len(one.Decisions) != 2 {
		t.Errorf("run %+v", one)
	}
	e.errorOf("GET", "/api/runs/999", nil, 404)

	var ds []api.DecisionView
	e.do("GET", "/api/debug/decisions?series=130003", nil, 200, &ds)
	if len(ds) != 2 || ds[0].RunID != id2 || ds[0].Title != "Bocchi 03" || ds[1].Verdict != "picked" || ds[1].Reasons[0] != "best" {
		t.Errorf("series decisions %+v", ds)
	}
	e.do("GET", "/api/debug/decisions?run="+itoa(id2), nil, 200, &ds)
	if len(ds) != 2 || ds[1].Reasons[0] != "unidentified" || ds[1].SeriesID != nil {
		t.Errorf("run decisions %+v", ds)
	}
	e.do("GET", "/api/debug/decisions?series=154587", nil, 200, &ds)
	if ds == nil || len(ds) != 0 {
		t.Errorf("empty %v", ds)
	}
	e.errorOf("GET", "/api/debug/decisions", nil, 400)
	e.errorOf("GET", "/api/debug/decisions?series=x", nil, 400)
}

func itoa(n int64) string { return strings.TrimSpace(strings.Trim(jsonNum(n), "\n")) }

func jsonNum(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestDownloads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	for i, h := range []string{"aa", "bb"} {
		if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: h, SeriesID: ptr(int64(130003)), EpFrom: ptr(i + 3),
			EpTo: ptr(i + 3), State: store.DownloadDownloading, AddedAt: testNow.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	var ds []api.DownloadView
	e.do("GET", "/api/downloads", nil, 200, &ds)
	if len(ds) != 2 || ds[0].InfoHash != "bb" || ds[0].SeriesTitle != "Bocchi the Rock!" {
		t.Fatalf("downloads %+v", ds)
	}
	e.do("GET", "/api/downloads?state=completed", nil, 200, &ds)
	if ds == nil || len(ds) != 0 {
		t.Errorf("filter %v", ds)
	}

	// dry_run is on by default: only the record changes.
	e.do("DELETE", "/api/downloads/1", nil, 204, nil)
	if len(e.dl.removed) != 0 {
		t.Errorf("dry run contacted the client: %v", e.dl.removed)
	}
	e.errorOf("DELETE", "/api/downloads/1", nil, 409)
	e.errorOf("DELETE", "/api/downloads/99", nil, 404)

	e.cfg.Mode = config.ModeAuto
	e.do("DELETE", "/api/downloads/2?delete_files=true", nil, 204, nil)
	if len(e.dl.removed) != 1 || e.dl.removed[0] != "bb" {
		t.Errorf("removed %v", e.dl.removed)
	}
	e.do("GET", "/api/downloads?state=removed", nil, 200, &ds)
	if len(ds) != 2 || ds[0].FinishedAt == nil {
		t.Errorf("removed %+v", ds)
	}

	// A failing client leaves the record alone.
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "cc", State: store.DownloadQueued, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	e.dl.err = errors.New("qbittorrent down")
	e.do("GET", "/api/downloads?state=queued", nil, 200, &ds)
	if msg := e.errorOf("DELETE", "/api/downloads/"+itoa(ds[0].ID), nil, 502); !strings.Contains(msg, "qbittorrent down") {
		t.Errorf("msg %q", msg)
	}
	e.do("GET", "/api/downloads?state=queued", nil, 200, &ds)
	if len(ds) != 1 {
		t.Errorf("queued %+v", ds)
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var s api.SettingsBody
	e.do("GET", "/api/settings", nil, 200, &s)
	if s.Mode != "dry_run" || s.WantedPolicy != "all_missing" || s.WantedGrace != "48h0m0s" || len(s.Ranking.Criteria) == 0 || s.Listen != e.cfg.Listen {
		t.Fatalf("defaults %+v", s)
	}
	e.do("PUT", "/api/settings", `{"wanted_policy":"after_progress","wanted_grace":"12h",
		"ranking":{"criteria":["group","seeders"],"resolutions":["720p"]}}`, 200, &s)
	if s.WantedPolicy != "after_progress" || s.WantedGrace != "12h0m0s" || len(s.Ranking.Criteria) != 2 || s.Ranking.Resolutions[0] != "720p" {
		t.Errorf("updated %+v", s)
	}
	e.do("PUT", "/api/settings", `{"wanted_grace":"1h"}`, 200, &s)
	if s.WantedPolicy != "after_progress" || s.WantedGrace != "1h0m0s" {
		t.Errorf("partial %+v", s)
	}
	for _, bad := range []string{`{"wanted_policy":"x"}`, `{"wanted_grace":"soon"}`, `{"wanted_grace":"-1h"}`,
		`{"ranking":{"criteria":["luck"],"resolutions":[]}}`, `{"dry_run":false}`} {
		e.errorOf("PUT", "/api/settings", bad, 400)
	}
	e.do("GET", "/api/settings", nil, 200, &s)
	if s.WantedGrace != "1h0m0s" {
		t.Errorf("rejected update applied: %+v", s)
	}
}

func TestRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var rs []api.RuleBody
	e.do("GET", "/api/rules", nil, 200, &rs)
	if rs == nil || len(rs) != 0 {
		t.Fatalf("empty list: %v", rs)
	}
	var r api.RuleBody
	e.do("POST", "/api/rules", `{"name":"no CAMs","action":"discard","priority":5,
		"conditions":[{"field":"release.title","op":"contains","value":"CAM"}]}`, 201, &r)
	if r.ID == 0 || !r.Enabled || r.Match != "all" || len(r.Scope) != 0 || len(r.Conditions) != 1 {
		t.Fatalf("created %+v", r)
	}
	e.do("PUT", "/api/rules/"+itoa(r.ID), `{"name":"no CAMs","enabled":false,"action":"discard","match":"any","priority":6,
		"scope":[130003],"conditions":[{"field":"release.title","op":"contains","value":"CAM"}]}`, 200, &r)
	if r.Enabled || r.Match != "any" || r.Priority != 6 || len(r.Scope) != 1 {
		t.Errorf("updated %+v", r)
	}
	for _, bad := range []string{`{"name":"","action":"discard"}`, `{"name":"x","action":"explode"}`,
		`{"name":"x","action":"discard","conditions":[{"field":"nope","op":"eq","value":"1"}]}`, `{"name":"x","bogus":1}`} {
		e.errorOf("POST", "/api/rules", bad, 400)
	}
	e.errorOf("PUT", "/api/rules/"+itoa(r.ID), `{"id":99,"name":"x","action":"discard","conditions":[{"field":"release.title","op":"contains","value":"CAM"}]}`, 400)
	e.errorOf("PUT", "/api/rules/99", `{"name":"x","action":"discard","conditions":[{"field":"release.title","op":"contains","value":"CAM"}]}`, 404)
	e.do("DELETE", "/api/rules/"+itoa(r.ID), nil, 204, nil)
	e.errorOf("DELETE", "/api/rules/"+itoa(r.ID), nil, 404)
}

func TestGroups(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var g api.GroupsBody
	e.do("GET", "/api/groups", nil, 200, &g)
	if g.Global == nil || g.Series == nil || len(g.Global) != 0 {
		t.Fatalf("empty %+v", g)
	}
	e.do("PUT", "/api/groups", `{"groups":["SubsPlease","Erai-raws","SubsPlease"]}`, 200, &g)
	if len(g.Global) != 2 || g.Global[0] != "SubsPlease" {
		t.Errorf("global %+v", g)
	}
	e.do("PUT", "/api/groups", `{"series_id":130003,"groups":["ASW"]}`, 200, &g)
	if len(g.Series[130003]) != 1 || len(g.Global) != 2 {
		t.Errorf("series %+v", g)
	}
	g = api.GroupsBody{}
	e.do("PUT", "/api/groups", `{"series_id":130003,"groups":[]}`, 200, &g)
	if len(g.Series) != 0 {
		t.Errorf("cleared %+v", g)
	}
	e.errorOf("PUT", "/api/groups", `{"series_id":999,"groups":["x"]}`, 404)
	e.errorOf("PUT", "/api/groups", `{"series_id":-1,"groups":[]}`, 400)
	e.errorOf("PUT", "/api/groups", `{"groups":[""]}`, 400)
}

func TestServeAndShutdown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.srv.ServeListener(ctx, ln) }()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("healthz %d", resp.StatusCode)
	}
	// A run started through the API stops with the server.
	e.run.release = make(chan struct{})
	req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+ln.Addr().String()+"/api/runs", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Errorf("start %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
	http.DefaultClient.CloseIdleConnections()
}

func TestAPIRankingWithoutTheCutoffResolutionIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"1080p"}, "cutoff_group_rank": {"2"}})
	var s struct {
		Ranking rules.Ranking `json:"ranking"`
	}
	e.do("GET", "/api/settings", nil, 200, &s)
	before := slices.Clone(s.Ranking.Resolutions)
	e.errorOf("PUT", "/api/settings", `{"ranking":{"criteria":["group"],"resolutions":["720p","480p"]}}`, 400)
	e.do("GET", "/api/settings", nil, 200, &s)
	if !slices.Equal(s.Ranking.Resolutions, before) {
		t.Errorf("refused ranking stored: %v", s.Ranking.Resolutions)
	}
	free := newEnv(t)
	free.do("PUT", "/api/settings", `{"ranking":{"criteria":["group"],"resolutions":["720p","480p"]}}`, 200, &s)
}

func TestHealthzStalled(t *testing.T) {
	e := newEnv(t)
	stalled := false
	e.srv.o.Stalled = func() bool { return stalled }
	for _, want := range []struct {
		stalled bool
		code    int
		status  string
	}{{false, 200, "ok"}, {true, 503, "stalled"}} {
		stalled = want.stalled
		var h map[string]string
		e.do("GET", "/healthz", nil, want.code, &h)
		if len(h) != 1 || h["status"] != want.status {
			t.Errorf("stalled %v: healthz %v", want.stalled, h)
		}
	}
}
