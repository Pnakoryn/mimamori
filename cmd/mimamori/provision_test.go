// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const canary = "s3cr3t-CANARY-value-9f2c"

type provEnv struct {
	cfgPath, dataDir string
}

func newProvEnv(t *testing.T, extra string) provEnv {
	t.Helper()
	dataDir := storetest.Dir(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg := "library_root = \"" + filepath.ToSlash(dataDir) + "\"\ndata_dir = \"" + filepath.ToSlash(dataDir) + "\"\n" + extra
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return provEnv{cfgPath, dataDir}
}

// secretsCmd runs "secrets ..." and returns everything it wrote.
func (e provEnv) secretsCmd(t *testing.T, stdin string, args ...string) (out string, err error) {
	t.Helper()
	var o, eb bytes.Buffer
	err = cmdSecrets(append(args, "--config", e.cfgPath), strings.NewReader(stdin), &o, &eb)
	out = o.String() + eb.String()
	if err != nil {
		out += err.Error()
	}
	if strings.Contains(out, canary) {
		t.Fatalf("a secret value leaked into the output of %v: %q", args, out)
	}
	return out, err
}

func (e provEnv) settingsCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var o, eb bytes.Buffer
	err := cmdSettings(append(args, "--config", e.cfgPath), &o, &eb)
	out := o.String() + eb.String()
	if err != nil {
		out += err.Error()
	}
	return out, err
}

func (e provEnv) audit(t *testing.T) []store.SecretAudit {
	t.Helper()
	st, err := store.Open(context.Background(), e.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a, err := st.ListSecretAudit(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e provEnv) stored(t *testing.T, key string) string {
	t.Helper()
	st, err := store.Open(context.Background(), e.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	v, err := secrets.Load(st, e.dataDir)
	if err != nil {
		return "" // no key file: nothing stored
	}
	val, err := v.Get(context.Background(), key)
	if err != nil {
		return ""
	}
	return val
}

func TestSecretsSetEnsureAndClear(t *testing.T) {
	e := newProvEnv(t, "")
	key := "qbittorrent.password"

	out, err := e.secretsCmd(t, canary+"\n", "set", key, "--stdin")
	if err != nil || !strings.Contains(out, key+": set") {
		t.Fatalf("set: %v %q", err, out)
	}
	if got := e.stored(t, key); got != canary {
		t.Fatalf("stored value = %q", got)
	}
	if a := e.audit(t); len(a) != 1 || a[0].By != "cli" || a[0].Action != "set" || a[0].Name != key {
		t.Fatalf("audit = %+v", a)
	}

	// The same value again, and --if-missing with another one: unchanged, no new audit row.
	for _, args := range [][]string{{"set", key, "--stdin"}, {"set", key, "--stdin", "--if-missing"}} {
		in := canary + "\n"
		if len(args) == 4 {
			in = "other-value\n"
		}
		out, err := e.secretsCmd(t, in, args...)
		if err != nil || !strings.Contains(out, "unchanged") {
			t.Fatalf("%v: %v %q", args, err, out)
		}
	}
	if got := e.stored(t, key); got != canary {
		t.Fatal("--if-missing replaced a value")
	}
	if a := e.audit(t); len(a) != 1 {
		t.Fatalf("idempotent runs wrote audit rows: %+v", a)
	}

	// A different value without --if-missing replaces it.
	if out, err := e.secretsCmd(t, "other-value", "set", "--stdin", key); err != nil || !strings.Contains(out, ": set") {
		t.Fatalf("replace: %v %q", err, out)
	}

	out, err = e.secretsCmd(t, "", "clear", key)
	if err != nil || !strings.Contains(out, "cleared") {
		t.Fatalf("clear: %v %q", err, out)
	}
	out, err = e.secretsCmd(t, "", "clear", key)
	if err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("second clear: %v %q", err, out)
	}
}

func TestSecretsSetFromFile(t *testing.T) {
	e := newProvEnv(t, "")
	f := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(f, []byte(canary+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.secretsCmd(t, "", "set", "qbittorrent.password", "--file", f); err != nil {
		t.Fatal(err)
	}
	if got := e.stored(t, "qbittorrent.password"); got != canary {
		t.Fatalf("stored = %q", got)
	}
	if _, err := e.secretsCmd(t, "", "set", "qbittorrent.password", "--file", f+".missing"); err == nil {
		t.Fatal("a missing file was accepted")
	}
}

func TestSecretsSetRefusals(t *testing.T) {
	e := newProvEnv(t, "")
	for name, tc := range map[string]struct {
		stdin string
		args  []string
	}{
		"unknown key":    {canary, []string{"set", "nope", "--stdin"}},
		"no source":      {canary, []string{"set", "qbittorrent.password"}},
		"both sources":   {canary, []string{"set", "qbittorrent.password", "--stdin", "--file", "x"}},
		"empty":          {"\n", []string{"set", "qbittorrent.password", "--stdin"}},
		"multi-line":     {canary + "\n" + canary + "\n", []string{"set", "qbittorrent.password", "--stdin"}},
		"not a url":      {canary, []string{"set", "notify.discord.url", "--stdin"}},
		"too long":       {strings.Repeat(canary, 2000), []string{"set", "qbittorrent.password", "--stdin"}},
		"extra argument": {canary, []string{"set", "qbittorrent.password", canary, "--stdin"}},
	} {
		if out, err := e.secretsCmd(t, tc.stdin, tc.args...); err == nil {
			t.Errorf("%s: accepted (%q)", name, out)
		}
	}
	if got := e.stored(t, "qbittorrent.password"); got != "" {
		t.Fatal("a refused value was stored")
	}
}

func TestSecretsConfigWins(t *testing.T) {
	t.Setenv("MIMAMORI_QBITTORRENT_PASSWORD", canary)
	e := newProvEnv(t, "")
	out, err := e.secretsCmd(t, "x", "set", "qbittorrent.password", "--stdin")
	if err == nil {
		t.Fatalf("overrode the environment: %q", out)
	}
	out, err = e.secretsCmd(t, "x", "set", "qbittorrent.password", "--stdin", "--if-missing")
	if err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
	out, err = e.secretsCmd(t, "", "status")
	if err != nil || !strings.Contains(out, "MIMAMORI_QBITTORRENT_PASSWORD") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestSecretsStatus(t *testing.T) {
	e := newProvEnv(t, "")
	if _, err := e.secretsCmd(t, "", "status"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(secrets.KeyPath(e.dataDir)); err == nil {
		t.Fatal("status created the key file")
	}
	if _, err := e.secretsCmd(t, canary, "set", "notify.ntfy.token", "--stdin"); err != nil {
		t.Fatal(err)
	}
	out, err := e.secretsCmd(t, "", "status")
	if err != nil || !strings.Contains(out, "notify.ntfy.token") || !strings.Contains(out, "store") || !strings.Contains(out, "cli") {
		t.Fatalf("%v %q", err, out)
	}
	out, err = e.secretsCmd(t, "", "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var sts []secrets.Status
	if err := json.Unmarshal([]byte(out), &sts); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	set := 0
	for _, s := range sts {
		if s.Set {
			set++
			if s.Key != "notify.ntfy.token" || s.Source != secrets.SourceStore || s.UpdatedAt == nil {
				t.Errorf("status = %+v", s)
			}
		}
	}
	if set != 1 {
		t.Fatalf("%d credentials set", set)
	}
}

func TestSecretsAniListTokenVerified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+canary {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Invalid token"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":7,"name":"alice"}}}`))
	}))
	t.Cleanup(srv.Close)
	old := anilistURL
	anilistURL = srv.URL
	t.Cleanup(func() { anilistURL = old })

	e := newProvEnv(t, "")
	if out, err := e.secretsCmd(t, "wrong-"+canary, "set", "anilist.token", "--stdin"); err == nil {
		t.Fatalf("a refused token was stored: %q", out)
	}
	if e.stored(t, "anilist.token") != "" {
		t.Fatal("stored a refused token")
	}
	if out, err := e.secretsCmd(t, canary, "set", "anilist.token", "--stdin"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	if e.stored(t, "anilist.token") != canary {
		t.Fatal("token not stored")
	}
	if out, err := e.secretsCmd(t, "", "clear", "anilist.token"); err != nil || !strings.Contains(out, "cleared") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestSettingsEnsureAndGuards(t *testing.T) {
	e := newProvEnv(t, "")

	out, err := e.settingsCmd(t, "set", "base_url", "http://10.0.0.5:8085/")
	if err != nil || !strings.Contains(out, "set") || !strings.Contains(out, "http://10.0.0.5:8085)") {
		t.Fatalf("%v %q", err, out)
	}
	out, err = e.settingsCmd(t, "set", "base_url", "http://10.0.0.5:8085")
	if err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
	out, err = e.settingsCmd(t, "set", "base_url", "http://other:1", "--if-missing")
	if err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
	if out, _ = e.settingsCmd(t, "get", "base_url"); !strings.Contains(out, "base_url = http://10.0.0.5:8085 (stored)") {
		t.Fatalf("%q", out)
	}
	if _, err = e.settingsCmd(t, "set", "base_url", "ftp://x"); err == nil {
		t.Fatal("bad base_url accepted")
	}

	// Another setting keeps the first.
	if out, err = e.settingsCmd(t, "set", "schedule.track", "7m"); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("%v %q", err, out)
	}
	if out, _ = e.settingsCmd(t, "get"); !strings.Contains(out, "schedule.track = 7m0s (stored)") || !strings.Contains(out, "base_url = http://10.0.0.5:8085") {
		t.Fatalf("%q", out)
	}
	if _, err = e.settingsCmd(t, "set", "schedule.track", "0s"); err == nil {
		t.Fatal("invalid track accepted")
	}
	if _, err = e.settingsCmd(t, "set", "nope", "1"); err == nil {
		t.Fatal("unknown key accepted")
	}

	// mode needs the flag.
	for _, args := range [][]string{{"set", "mode", "auto"}} {
		if _, err := e.settingsCmd(t, args...); err == nil || !strings.Contains(err.Error(), "--allow-mode-change") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if out, err = e.settingsCmd(t, "set", "mode", "approve", "--allow-mode-change"); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("%v %q", err, out)
	}
	if out, _ = e.settingsCmd(t, "get", "mode"); !strings.Contains(out, "mode = approve (stored)") {
		t.Fatalf("%q", out)
	}
}

// The configuration's base_url is imported once; after that the stored value is the one in
// force, and the file's is ignored (ADR 0006 §4).
func TestSettingsBaseURLFromConfigIsImported(t *testing.T) {
	e := newProvEnv(t, "base_url = \"http://cfg:8085\"\n")
	if out, _ := e.settingsCmd(t, "get", "base_url"); !strings.Contains(out, "base_url = http://cfg:8085 (stored)") {
		t.Fatalf("%q", out)
	}
	if out, err := e.settingsCmd(t, "set", "base_url", "http://x:1", "--if-missing"); err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
	if out, err := e.settingsCmd(t, "set", "base_url", "http://x:1"); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("%v %q", err, out)
	}
	if out, _ := e.settingsCmd(t, "get", "base_url"); !strings.Contains(out, "base_url = http://x:1 (stored)") {
		t.Fatalf("the file's value came back: %q", out)
	}
}

func TestSettingsConnectionIfMissing(t *testing.T) {
	e := newProvEnv(t, "[qbittorrent]\nurl = \"http://localhost:8080\"\n")
	if out, err := e.settingsCmd(t, "set", "qbittorrent.url", "http://elsewhere:1", "--if-missing"); err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
	if out, err := e.settingsCmd(t, "set", "qbittorrent.username", "admin", "--if-missing"); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("%v %q", err, out)
	}
	if out, err := e.settingsCmd(t, "set", "qbittorrent.username", "other", "--if-missing"); err != nil || !strings.Contains(out, "unchanged") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestProvisionUsage(t *testing.T) {
	var o bytes.Buffer
	if cmdSecrets(nil, strings.NewReader(""), &o, &o) == nil || cmdSettings(nil, &o, &o) == nil {
		t.Fatal("no usage error")
	}
	if cmdSecrets([]string{"bogus"}, strings.NewReader(""), &o, &o) == nil {
		t.Fatal("bogus subcommand accepted")
	}
}

// The CLI manages every credential the configured adapters declare, not only the built-in ones.
func TestSecretCatalogHasAdapterCredentials(t *testing.T) {
	cfg := config.Defaults()
	c := secretCatalog(&cfg)
	if f, ok := c.Lookup("qbittorrent.password"); !ok || f.Instance != "qbittorrent" || f.Group != secrets.GroupQBittorrent {
		t.Errorf("qbittorrent.password = %+v, %v", f, ok)
	}
	if _, err := lookupSecret(&cfg, "sources.nope.api_key"); err == nil || !strings.Contains(err.Error(), "qbittorrent.password") {
		t.Errorf("unknown key error = %v", err)
	}
}

// An unset client, like any unset key, reads "(not set)", never "null".
func TestSettingsGetUnsetReadsNotSet(t *testing.T) {
	e := newProvEnv(t, "")
	out, err := runCmd(t, func(a []string, o, eb *bytes.Buffer) error { return cmdSettings(a, o, eb) },
		"get", "--config", e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"client = (not set) (default", "base_url = (not set) (default)"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in %s", w, out)
		}
	}
	if strings.Contains(out, "= null") || strings.Contains(out, " =  (") {
		t.Errorf("an unset key prints null or nothing: %s", out)
	}
}
