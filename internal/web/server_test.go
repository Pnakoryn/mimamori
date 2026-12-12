// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The server bounds reading a request.
func TestHTTPServerHasReadTimeout(t *testing.T) {
	t.Parallel()
	srv := newEnv(t).srv.httpServer()
	if srv.ReadTimeout <= 0 || srv.ReadHeaderTimeout <= 0 {
		t.Errorf("ReadTimeout %v, ReadHeaderTimeout %v: want both set", srv.ReadTimeout, srv.ReadHeaderTimeout)
	}
}

// ReadTimeout does not cancel a handler that runs past it once the body is read: readTimeout
// relies on it.
func TestReadTimeoutSparesLongHandlers(t *testing.T) {
	t.Parallel()
	const timeout = 100 * time.Millisecond
	for _, body := range []string{"", "a=b"} {
		ts := httptest.NewUnstartedServer((http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
				http.Error(w, "cancelled", http.StatusInternalServerError)
			case <-time.After(3 * timeout):
				_, _ = io.WriteString(w, "ok")
			}
		})))
		ts.Config.ReadTimeout = timeout
		ts.Start()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		ts.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("body %q: status %d (%s), want 200", body, resp.StatusCode, got)
		}
	}
}
