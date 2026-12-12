// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

type panicRunner struct{ fakeRunner }

func (*panicRunner) Run(context.Context, orchestrator.Options) (*orchestrator.Result, error) {
	panic("planner exploded")
}

func TestPlanPanicLeavesServerServing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var logs bytes.Buffer
	e.srv.log = slog.New(slog.NewTextHandler(&logs, nil))
	e.srv.o.Runner = &panicRunner{}
	e.do("POST", "/api/debug/plan", nil, http.StatusAccepted, nil)
	e.srv.Wait()
	st := e.srv.planStatus()
	if st.State != planFailed || !strings.Contains(st.Error, "planner exploded") {
		t.Errorf("plan job %+v", st)
	}
	if !strings.Contains(logs.String(), "stack=") {
		t.Errorf("no stack in the log: %s", logs.String())
	}
	e.do("GET", "/api/status", nil, http.StatusOK, nil) // still serving
}

func Test500HidesErrorAndCarriesRequestID(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var logs bytes.Buffer
	e.srv.log = slog.New(slog.NewTextHandler(&logs, nil))
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil)
	req.Header.Set("X-Request-Id", "req-123")
	rec := httptest.NewRecorder()
	route.WithRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.srv.fail(w, r, errors.New("SELECT secret FROM /var/lib/x"))
	})).ServeHTTP(rec, req)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "SELECT") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"error": "internal error"`) || !strings.Contains(rec.Body.String(), `"request_id": "req-123"`) {
		t.Errorf("body %s", rec.Body.String())
	}
	if rec.Header().Get("X-Request-Id") != "req-123" {
		t.Errorf("header %q", rec.Header().Get("X-Request-Id"))
	}
	if !strings.Contains(logs.String(), "request_id=req-123") || !strings.Contains(logs.String(), "SELECT secret") {
		t.Errorf("log %s", logs.String())
	}
}

func TestRequestIDGenerated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := e.do("GET", "/api/status", nil, http.StatusOK, nil)
	if len(rec.Header().Get("X-Request-Id")) < 8 {
		t.Errorf("no generated request id: %v", rec.Header())
	}
}
