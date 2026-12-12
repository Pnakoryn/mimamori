// SPDX-License-Identifier: GPL-3.0-or-later

package example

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

// fixture reads a file of testdata.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fixtureServer answers every request with the recorded answer of a scenario.
func fixtureServer(t *testing.T, sc sourcetest.Scenario) *httptest.Server {
	t.Helper()
	file, status := map[sourcetest.Scenario]string{
		sourcetest.Results:     "search.json",
		sourcetest.Empty:       "empty.json",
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

// TestContract runs the shared source suite against the fixtures, without waits.
func TestContract(t *testing.T) {
	sourcetest.Run(t, sourcetest.Harness{New: func(t *testing.T, sc sourcetest.Scenario) source.Source {
		c, err := New(Options{BaseURL: fixtureServer(t, sc).URL, MinInterval: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}})
}

// TestAdapter checks the declaration and the factory through the registry: the settings
// decode, an unknown key is refused and the singleton is named after its type.
func TestAdapter(t *testing.T) {
	srv := fixtureServer(t, sourcetest.Results)
	s := providertest.CheckAdapter(t, source.APIVersion, Adapter(), provider.Instance{
		Settings: map[string]any{"base_url": srv.URL, "min_interval": "10ms"},
	}, provider.Deps{})
	if s.Name() != Type {
		t.Fatalf("Name() = %q, want %q", s.Name(), Type)
	}
}
