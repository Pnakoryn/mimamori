// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/clienttest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// contractFake is a stateful fake qBittorrent 5 for the scenario.
func contractFake(sc clienttest.Scenario) *fake {
	f := newFake()
	f.stateful, f.api, f.honour = true, "2.11.4", "stopped"
	f.files = []map[string]any{{"index": 0, "name": "t", "priority": 1, "progress": 0}}
	f.badPass = sc == clienttest.BadCredentials
	return f
}

func TestContract(t *testing.T) {
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"},
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			return fastStop(newClient(t, contractFake(sc)))
		}})
}

// The adapter's client (a Live built by the registry, reading the password through the
// secret resolver under its section name) passes the suite too.
func TestContractAdapter(t *testing.T) {
	var log providertest.Log
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"}, Log: &log,
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			srv := httptest.NewServer(contractFake(sc))
			t.Cleanup(srv.Close)
			return buildAdapter(t, srv.URL, &log)
		}})
}

func buildAdapter(t *testing.T, url string, log *providertest.Log) client.DownloadClient {
	t.Helper()
	deps := provider.Deps{Log: log.Logger(), Secrets: func(_ context.Context, name string) (string, error) {
		if name != "qbittorrent.password" {
			t.Errorf("asked for secret %q", name)
		}
		return "secret", nil
	}}
	return providertest.CheckAdapter(t, client.APIVersion, Adapter(), provider.Instance{
		Settings: map[string]any{"url": url, "username": "admin", "category": "anime",
			"password_file": "/etc/mimamori/qbit.pass", // the core's, skipped by the adapter
			"path_map":      []map[string]any{{"local": "/mnt/anime", "remote": `D:\Anime`}}},
	}, deps)
}
