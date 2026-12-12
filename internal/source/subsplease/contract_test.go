// SPDX-License-Identifier: GPL-3.0-or-later

package subsplease

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/sourcetest"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fixtureServer serves the recorded answer of a contract scenario to every request.
func fixtureServer(t *testing.T, sc sourcetest.Scenario) *httptest.Server {
	t.Helper()
	file, status := map[sourcetest.Scenario]string{
		sourcetest.Results:     "latest.xml",
		sourcetest.Empty:       "empty.xml",
		sourcetest.Blocked:     "ddos-challenge.html",
		sourcetest.Unavailable: "",
	}[sc], http.StatusOK
	switch sc {
	case sourcetest.Blocked, sourcetest.Unavailable:
		status = http.StatusServiceUnavailable
	default:
		// Results and empty: 200.
	}
	var body []byte
	if file != "" {
		body = fixture(t, file)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestContract(t *testing.T) {
	sourcetest.Run(t, sourcetest.Harness{
		New: func(t *testing.T, sc sourcetest.Scenario) source.Source {
			c, err := New(Options{BaseURL: fixtureServer(t, sc).URL, MinInterval: time.Millisecond, CacheTTL: -1, MaxRetries: -1})
			if err != nil {
				t.Fatal(err)
			}
			return c
		}})
}

// The registry builds the source from its settings, and only as the single "subsplease".
func TestAdapter(t *testing.T) {
	srv := fixtureServer(t, sourcetest.Results)
	s := providertest.CheckAdapter(t, source.APIVersion, Adapter(), provider.Instance{
		Settings: map[string]any{"base_url": srv.URL, "min_interval": "10ms", "resolution": "720"},
	}, provider.Deps{})
	c := s.(*Client)
	if c.base.String() != srv.URL || c.opts.MinInterval != 10*time.Millisecond || c.opts.Store != nil || c.opts.Resolution != "720" {
		t.Fatalf("built %+v", c.opts)
	}
}
