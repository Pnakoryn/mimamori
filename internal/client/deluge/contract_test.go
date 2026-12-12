// SPDX-License-Identifier: GPL-3.0-or-later

package deluge

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/clienttest"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

var testMap = []config.PathMapping{{Local: "/mnt/anime", Remote: "/downloads/anime"}}

// newClient builds a Client against the fake, with the password "secret" unless pass is set.
func newClient(t *testing.T, f *fake, pass ...string) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p := "secret"
	if len(pass) > 0 {
		p = pass[0]
	}
	c, err := New(Options{URL: srv.URL, PathMap: testMap,
		Password: func(context.Context) (string, error) { return p, nil }})
	if err != nil {
		t.Fatal(err)
	}
	c.stopWait, c.stopPoll = 300*time.Millisecond, 5*time.Millisecond
	return c
}

func contractFake(sc clienttest.Scenario) *fake {
	f := newFake()
	f.badPass = sc == clienttest.BadCredentials
	return f
}

func TestContract(t *testing.T) {
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"},
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			return newClient(t, contractFake(sc))
		}})
}

// The adapter's client, built by the registry with the password from the secret resolver,
// passes the suite too.
func TestContractAdapter(t *testing.T) {
	var log providertest.Log
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"}, Log: &log,
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			srv := httptest.NewServer(contractFake(sc))
			t.Cleanup(srv.Close)
			deps := provider.Deps{Log: log.Logger(), Secrets: func(_ context.Context, name string) (string, error) {
				if name != "client.deluge.password" {
					t.Errorf("asked for secret %q", name)
				}
				return "secret", nil
			}}
			return providertest.CheckAdapter(t, client.APIVersion, Adapter(), provider.Instance{
				Settings: map[string]any{"url": srv.URL, "daemon": "127.0.0.1:58846",
					"password_file": "/etc/mimamori/deluge.pass", // the core's, skipped by the adapter
					"path_map":      []map[string]any{{"local": "/mnt/anime", "remote": "/downloads/anime"}}},
			}, deps)
		}})
}
