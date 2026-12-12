// SPDX-License-Identifier: GPL-3.0-or-later

package torznab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/sourcetest"
)

// testKey is the API key of the fixtures; the fake server rejects every other.
const testKey = "test-api-key-1234"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fake is a Prowlarr / Jackett stand-in serving the recorded answers of a scenario. It
// records the query of every request.
type fake struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []url.Values
	// caps and search name the fixtures to answer t=caps and the searches with.
	caps, search string
}

func (f *fake) queries() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.reqs...)
}

// last returns the query of the last request with t=tt.
func (f *fake) last(t *testing.T, tt string) url.Values {
	t.Helper()
	qs := f.queries()
	for i := len(qs) - 1; i >= 0; i-- {
		if qs[i].Get("t") == tt {
			return qs[i]
		}
	}
	t.Fatalf("no request with t=%s in %v", tt, qs)
	return nil
}

func newFake(t *testing.T, sc sourcetest.Scenario) *fake {
	t.Helper()
	f := &fake{caps: "caps.xml", search: "search.xml"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.Query())
		f.mu.Unlock()
		switch sc {
		case sourcetest.Blocked:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(fixture(t, "ddos-challenge.html"))
			return
		case sourcetest.Unavailable:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		default:
			// Results and empty: served below.
		}
		switch {
		case r.URL.Query().Get("apikey") != testKey:
			_, _ = w.Write(fixture(t, "error-auth.xml")) // Jackett answers a wrong key with HTTP 200
		case r.URL.Query().Get("t") == "caps":
			_, _ = w.Write(fixture(t, f.caps))
		case sc == sourcetest.Empty:
			_, _ = w.Write(fixture(t, "empty.xml"))
		default:
			_, _ = w.Write(fixture(t, f.search))
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// newClient builds a client for the fake with the fixtures' key.
func newClient(t *testing.T, f *fake, mod ...func(*Options)) *Client {
	t.Helper()
	o := Options{
		Name: "prowlarr", URL: f.URL + "/1/", MinInterval: time.Millisecond, MaxRetries: -1,
		APIKey: func(context.Context) (string, error) { return testKey, nil },
	}
	for _, m := range mod {
		m(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestContract(t *testing.T) {
	log := &providertest.Log{}
	sourcetest.Run(t, sourcetest.Harness{
		Secrets: []string{testKey}, Log: log,
		New: func(t *testing.T, sc sourcetest.Scenario) source.Source {
			return newClient(t, newFake(t, sc), func(o *Options) { o.Log = log.Logger() })
		}})
}

// The registry builds instances from their settings: several of them, each with its own
// name, and the key is read through the instance's secret name on every call.
func TestAdapter(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	var names []string
	deps := provider.Deps{Secrets: func(_ context.Context, name string) (string, error) {
		names = append(names, name)
		return testKey, nil
	}}
	s := providertest.CheckAdapter(t, source.APIVersion, Adapter(), provider.Instance{
		Name:     "nyaa_prowlarr",
		Settings: map[string]any{"url": f.URL + "/1/", "min_interval": "1ms", "categories": []any{int64(5070), int64(5000)}},
	}, deps)
	c := s.(*Client)
	if c.Name() != "nyaa_prowlarr" || c.opts.Limit != 100 || c.opts.QueryShare != 10 || c.QueryShare() != 10 ||
		c.opts.MinInterval != time.Millisecond || c.opts.Store != nil || len(c.opts.Categories) != 2 {
		t.Fatalf("built %+v", c.opts)
	}
	rels, err := c.Search(context.Background(), source.Query{Text: "frieren"})
	if err != nil || len(rels) == 0 {
		t.Fatalf("Search: %v (%d releases)", err, len(rels))
	}
	if len(names) == 0 || names[0] != "sources.nyaa_prowlarr.api_key" {
		t.Fatalf("secret names read: %v, want sources.nyaa_prowlarr.api_key", names)
	}
	if got := f.last(t, "search").Get("cat"); got != "5070,5000" {
		t.Errorf("cat = %q, want the configured categories", got)
	}
}

func TestAdapterRejectsBadSettings(t *testing.T) {
	reg := source.NewRegistry()
	reg.MustRegister(Adapter())
	for name, settings := range map[string]map[string]any{
		"no url":         {},
		"not http":       {"url": "ftp://prowlarr/1"},
		"key in the url": {"url": "http://prowlarr:9696/1/api?apikey=abc"},
		"user info":      {"url": "http://admin:pw@prowlarr:9696/1/"},
	} {
		_, err := reg.Build(provider.Instance{Kind: provider.KindSource, Name: "p", Type: Type, Settings: settings}, provider.Deps{})
		if err == nil {
			t.Errorf("%s: built without an error", name)
		}
	}
	d := Adapter().Descriptor
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	if d.Singleton || len(d.Credentials) != 1 || d.Credentials[0].Key != "api_key" ||
		d.Credentials[0].Kind != provider.CredentialAPIKey || !d.Credentials[0].Required {
		t.Fatalf("descriptor %+v", d)
	}
}
