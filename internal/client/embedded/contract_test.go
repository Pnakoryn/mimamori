// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/clienttest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// loopback are the settings that keep an engine on 127.0.0.1 without DHT.
func loopback() map[string]any {
	return map[string]any{"bind_address": "127.0.0.1", "listen_port": 0, "dht": false}
}

// buildAdapter builds the client through the registry, as the core does, and closes it at
// the end of the test.
func buildAdapter(t *testing.T, settings map[string]any, deps provider.Deps) *Client {
	t.Helper()
	if deps.Store == nil {
		deps.Store = newStore(t)
	}
	if deps.DataDir == "" {
		deps.DataDir = t.TempDir()
	}
	c := providertest.CheckAdapter(t, client.APIVersion, Adapter(), provider.Instance{Settings: settings}, deps)
	t.Cleanup(func() { _ = c.(*Client).Close() })
	return c.(*Client)
}

func TestContract(t *testing.T) {
	var log providertest.Log
	clienttest.Run(t, clienttest.Harness{SaveRoot: t.TempDir(), Secrets: []string{"proxy-secret"}, Log: &log,
		NoCredentials: true,
		New: func(t *testing.T, _ clienttest.Scenario) client.DownloadClient {
			s := loopback()
			s["category"] = "anime"
			s["proxy_password_file"] = "/etc/mimamori/proxy.pass" // the core's, skipped by the adapter
			return buildAdapter(t, s, provider.Deps{Log: log.Logger()})
		}})
}

func TestSettingsDefaultsAndErrors(t *testing.T) {
	o, err := settings{}.options()
	if err != nil {
		t.Fatal(err)
	}
	if o.ListenPort != DefaultListenPort || !o.DHT || !o.PEX || o.UTP || o.UPnP || o.Encryption != EncryptionPrefer ||
		o.MaxActive != DefaultMaxActive || o.Ratio != DefaultRatio || o.SeedTime != DefaultSeedTime || o.SeedAction != SeedRemove {
		t.Errorf("defaults: %+v", o)
	}
	for name, s := range map[string]map[string]any{
		"encryption":       {"encryption": "maybe"},
		"seed_action":      {"seed_action": "delete"},
		"listen_port":      {"listen_port": 70000},
		"ratio":            {"ratio": -1.0},
		"proxy scheme":     {"proxy": "http://proxy:8080"},
		"proxy password":   {"proxy": "socks5://me:secret@proxy:1080"},
		"proxy and bind":   {"proxy": "socks5://proxy:1080", "bind_address": "10.8.0.2"},
		"bind_address":     {"bind_address": "vpn0"},
		"unknown":          {"listen_host": "0.0.0.0"},
		"pex is fixed":     {"pex": false},
		"utp is fixed":     {"utp": true},
		"limit not a size": {"download_limit": "fast"},
	} {
		inst := provider.Instance{Kind: provider.KindClient, Type: Type, Name: Type, Settings: s}
		if _, err := Adapter().New(inst, provider.Deps{}); err == nil {
			t.Errorf("%s: %v was accepted", name, s)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
	inst := provider.Instance{Kind: provider.KindClient, Type: Type, Name: Type, Settings: map[string]any{
		"download_limit": "5MiB", "upload_limit": "512KiB", "seed_time": "48h", "ratio": 0, "max_active": 0,
		"encryption": "require", "seed_action": "stop", "proxy": "socks5://me@proxy.lan:1080"}}
	c, err := Adapter().New(inst, provider.Deps{DataDir: "/var/lib/mimamori"})
	if err != nil {
		t.Fatal(err)
	}
	o = c.(*Client).opts
	if o.DownloadLimit != 5<<20 || o.UploadLimit != 512<<10 || o.SeedTime != 48*time.Hour || o.Ratio != 0 ||
		o.MaxActive != 0 || o.Proxy == nil || o.Proxy.Username != "me" || o.Proxy.Addr != "proxy.lan:1080" {
		t.Errorf("parsed: %+v", o)
	}
	if !strings.HasSuffix(strings.ReplaceAll(o.Dir, `\`, "/"), "/var/lib/mimamori/embedded") {
		t.Errorf("Dir = %q, want data_dir/<instance>", o.Dir)
	}
}

// Building starts nothing; the first call starts the engine, Close stops it for good, and two
// clients of one folder share one engine.
func TestLazyStartSharedEngineAndClose(t *testing.T) {
	ctx := context.Background()
	deps := provider.Deps{Store: newStore(t), DataDir: t.TempDir()}
	a := buildAdapter(t, loopback(), deps)
	if _, ok := a.Status(); ok {
		t.Fatal("building started the engine")
	}
	b := buildAdapter(t, loopback(), deps)
	if _, err := a.List(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Status(); !ok {
		t.Fatal("a second client of the same folder does not see the running engine")
	}
	if a.running() != b.running() {
		t.Fatal("two engines for one folder")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.List(ctx, ""); !errors.Is(err, errClosed) {
		t.Errorf("List after Close: %v", err)
	}
}

func TestProbes(t *testing.T) {
	ctx := context.Background()
	c := buildAdapter(t, loopback(), provider.Deps{})
	probes := c.Probes(ctx)
	if len(probes) != 3 {
		t.Fatalf("probes: %+v", probes)
	}
	for _, p := range probes {
		if p.Status != client.ProbePass {
			t.Errorf("before the start: %+v", p)
		}
	}
	if err := c.Check(ctx); err != nil {
		t.Errorf("Check: %v", err)
	}
	if _, ok := c.Status(); ok {
		t.Fatal("the probes started the engine")
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if p := c.Probes(ctx); !strings.Contains(p[0].Detail, "running") || !strings.Contains(p[1].Detail, "listening on") {
		t.Errorf("while running: %+v", p)
	}
}

func TestProbeProxy(t *testing.T) {
	ctx := context.Background()
	px := startSOCKS5(t, &socks5{user: "me", pwd: "proxy-secret"})
	var log providertest.Log
	pass := "wrong"
	deps := provider.Deps{Log: log.Logger(), Secrets: func(_ context.Context, name string) (string, error) {
		if name != "client.embedded.proxy_password" {
			t.Errorf("asked for secret %q", name)
		}
		return pass, nil
	}}
	c := buildAdapter(t, map[string]any{"proxy": "socks5://me@" + px.addr, "dht": false}, deps)
	err := c.Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Errorf("a wrong proxy password: %v", err)
	}
	providertest.NoSecrets(t, []string{"proxy-secret"}, "the error", err, c)
	pass = "proxy-secret"
	if err := c.Check(ctx); err != nil {
		t.Errorf("the right proxy password: %v", err)
	}
	providertest.NoSecretsIn(t, []string{"proxy-secret"}, "the log", log.String())
}
