// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func TestRecoverPanicAnswersGeneric500(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var logs bytes.Buffer
	e.srv.log = slog.New(slog.NewTextHandler(&logs, nil))
	h := route.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("kaboom secret")
	}), e.srv.guard().Recover, route.WithRequestID)
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil)
	req.Header.Set("X-Request-Id", "req-9")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	if got := rec.Header().Get("X-Request-Id"); got != "req-9" {
		t.Errorf("X-Request-Id %q", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "internal error") || !strings.Contains(body, "req-9") || strings.Contains(body, "kaboom") {
		t.Errorf("body %s", body)
	}
	if !strings.Contains(logs.String(), "kaboom") || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("log %s", logs.String())
	}
}
