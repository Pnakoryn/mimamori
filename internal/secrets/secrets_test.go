// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const sentinel = "s3ntinel-Value-That-Must-Not-Leak"

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestOpenCreatesKeyOnce(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	if _, err := Load(st, dir); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Load without key: %v", err)
	}
	v, err := Open(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(KeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode().Perm())
	}
	ctx := context.Background()
	if err := v.Set(ctx, "qbittorrent.password", sentinel+"\n", "admin"); err != nil {
		t.Fatal(err)
	}
	// A second Open reads the same key.
	v2, err := Open(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v2.Get(ctx, "qbittorrent.password"); err != nil || got != sentinel {
		t.Errorf("Get = %q, %v", got, err)
	}
}

func TestKeyFileModeChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := t.TempDir()
	st := openStore(t, dir)
	if _, err := Open(st, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(KeyPath(dir), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(st, dir); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("err = %v", err)
	}
}

// The value is encrypted at rest: it appears nowhere in the database files.
func TestValueEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	v, err := Open(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := v.Set(ctx, "notify.webhook.token", sentinel, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(ctx, "notify.webhook.token", sentinel+"-2", "admin"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "mimamori.db*"))
	if len(files) == 0 {
		t.Fatal("no database files")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(sentinel)) {
			t.Errorf("%s contains the plaintext", filepath.Base(f))
		}
	}
	audit, err := v.Audit(ctx, 10)
	if err != nil || len(audit) != 2 || audit[0].Action != store.SecretSet || audit[0].By != "admin" {
		t.Errorf("audit = %+v, %v", audit, err)
	}
}

func TestTamperAndWrongKey(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	ctx := context.Background()
	v, err := New(st, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Set(ctx, "a.b", "one", "t"); err != nil {
		t.Fatal(err)
	}
	other, _ := New(st, bytes.Repeat([]byte{2}, 32))
	if _, err := other.Get(ctx, "a.b"); !errors.Is(err, ErrUnreadable) {
		t.Errorf("wrong key: %v", err)
	}
	// A ciphertext moved to another name does not open: the name is authenticated.
	s, err := st.GetSealedSecret(ctx, "a.b")
	if err != nil {
		t.Fatal(err)
	}
	s.Name = "c.d"
	if err := st.PutSealedSecret(ctx, s); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get(ctx, "c.d"); !errors.Is(err, ErrUnreadable) {
		t.Errorf("moved ciphertext: %v", err)
	}
	list, err := v.List(ctx)
	if err != nil || !list["a.b"].Readable || list["c.d"].Readable {
		t.Errorf("list = %+v, %v", list, err)
	}
	if err := v.Clear(ctx, "c.d", "t"); err != nil {
		t.Fatal(err)
	}
	if err := v.Clear(ctx, "c.d", "t"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second clear: %v", err)
	}
}

func TestSetValidates(t *testing.T) {
	st := openStore(t, t.TempDir())
	v, _ := New(st, bytes.Repeat([]byte{1}, 32))
	ctx := context.Background()
	for _, tc := range []struct{ name, value string }{
		{"Bad Name", "x"}, {"a.b", "  \n"}, {"a.b", "two\nlines"}, {"a.b", strings.Repeat("x", MaxValue+1)},
	} {
		err := v.Set(ctx, tc.name, tc.value, "t")
		if err == nil {
			t.Errorf("Set(%q, %.10q) accepted", tc.name, tc.value)
		} else if tc.value != "x" && strings.Contains(err.Error(), tc.value) {
			t.Errorf("error repeats the value: %v", err)
		}
	}
}

// The configuration wins; the store fills only what it leaves unset; statuses never carry values.
func TestPrecedence(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	v, _ := New(st, bytes.Repeat([]byte{1}, 32))
	ctx := context.Background()
	cfgDir := t.TempDir()
	passFile := filepath.Join(cfgDir, "pass")
	if err := os.WriteFile(passFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "c.toml")
	body := "library_root = " + quote(filepath.ToSlash(cfgDir)) + "\n[qbittorrent]\nurl = \"http://q:1\"\npassword_file = " +
		quote(filepath.ToSlash(passFile)) + "\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, func(k string) (string, bool) {
		if k == "MIMAMORI_NOTIFY_NTFY_URL" {
			return "https://ntfy.example/env-topic", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"qbittorrent.password", "notify.ntfy.url", "notify.discord.url"} {
		if err := v.Set(ctx, k, sentinel+k, "admin"); err != nil {
			t.Fatal(err)
		}
	}

	if got, _ := Value(ctx, v, cfg, "qbittorrent.password"); got != "from-file" {
		t.Errorf("file should win, got %q", got)
	}
	if got, _ := Value(ctx, v, cfg, "notify.ntfy.url"); got != "https://ntfy.example/env-topic" {
		t.Errorf("env should win, got %q", got)
	}
	if got, _ := Value(ctx, v, cfg, "notify.discord.url"); got != sentinel+"notify.discord.url" {
		t.Errorf("store should fill, got %q", got)
	}
	if got, err := Value(ctx, v, cfg, "notify.webhook.url"); got != "" || err != nil {
		t.Errorf("unset: %q %v", got, err)
	}

	filled, err := Fill(ctx, v, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if filled.QBittorrent.Password.Reveal() != "from-file" || filled.Notify.Discord.URL.Reveal() != sentinel+"notify.discord.url" {
		t.Errorf("filled: %+v", filled.Notify.Discord)
	}
	// Clearing the stored value takes effect on the next Fill, also of a filled copy.
	if err := v.Clear(ctx, "notify.discord.url", "admin"); err != nil {
		t.Fatal(err)
	}
	if again, _ := Fill(ctx, v, filled); again.Notify.Discord.URL != "" {
		t.Errorf("cleared value still filled")
	}

	sts, err := Statuses(ctx, v, cfg)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Status{}
	for _, s := range sts {
		byKey[s.Key] = s
	}
	if s := byKey["qbittorrent.password"]; !s.Set || s.Source != SourceFile || !s.ReadOnly || s.Ref != filepath.ToSlash(passFile) || !s.Stored {
		t.Errorf("password status %+v", s)
	}
	if s := byKey["notify.ntfy.url"]; s.Source != SourceEnv || s.Ref != "MIMAMORI_NOTIFY_NTFY_URL" {
		t.Errorf("ntfy status %+v", s)
	}
	if s := byKey["notify.discord.url"]; s.Set || s.Stored || s.Source != SourceUnset {
		t.Errorf("discord status %+v", s)
	}
	if len(sts) != len(config.SecretKeys()) {
		t.Errorf("%d statuses for %d secret keys", len(sts), len(config.SecretKeys()))
	}
}

// Every secret of the configuration is a declared credential, and the other way round.
func TestFieldsMatchConfig(t *testing.T) {
	var keys []string
	for _, f := range Fields() {
		keys = append(keys, f.Key)
	}
	want := config.SecretKeys()
	slices.Sort(keys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Errorf("fields %v, config %v", keys, want)
	}
}

func quote(s string) string { return `"` + s + `"` }

func TestCatalogFromDescriptors(t *testing.T) {
	insts := []provider.Instance{
		{Kind: provider.KindSource, Name: "prowlarr", Type: "torznab"},
		{Kind: provider.KindClient, Name: "qbittorrent", Type: "qbittorrent"},
		{Kind: provider.KindSource, Name: "ghost", Type: "unknown"},
	}
	descs := map[string]provider.Descriptor{
		"torznab": {DisplayName: "Torznab", Credentials: []provider.Credential{
			{Key: "api_key", Label: "API key", Kind: provider.CredentialAPIKey, Required: true},
			{Key: "token", Label: "Account", Kind: provider.CredentialOAuth, OAuth: []string{provider.FlowPin}},
		}},
		"qbittorrent": {DisplayName: "qBittorrent", Credentials: []provider.Credential{
			{Key: "password", Label: "WebUI password (declared)", Kind: provider.CredentialPassword},
		}},
	}
	extra := FieldsFor(insts, func(i provider.Instance) (provider.Descriptor, bool) { d, ok := descs[i.Type]; return d, ok })
	c := NewCatalog(extra)

	f, ok := c.Lookup("sources.prowlarr.api_key")
	if !ok || f.Group != "sources.prowlarr" || f.Title != "prowlarr (Torznab)" || f.Kind != KindAPIKey || !f.Required || f.Instance != "prowlarr" {
		t.Errorf("api_key = %+v, %v", f, ok)
	}
	if f, _ := c.Lookup("sources.prowlarr.token"); f.Kind != KindOAuth || len(f.OAuth) != 1 {
		t.Errorf("token = %+v", f)
	}
	// The built-in name keeps its group and position, and takes the declaration.
	q, _ := c.Lookup("qbittorrent.password")
	if q.Group != GroupQBittorrent || q.Label != "WebUI password (declared)" || q.Instance != "qbittorrent" {
		t.Errorf("qbittorrent.password = %+v", q)
	}
	if c.Fields()[0].Key != "qbittorrent.password" {
		t.Errorf("order = %v", c.Fields())
	}
	if _, ok := c.Lookup("sources.ghost.api_key"); ok {
		t.Error("an instance of an unknown adapter has fields")
	}
	if _, ok := Lookup("sources.prowlarr.api_key"); ok {
		t.Error("the built-in catalog grew")
	}
}

func TestDeclaredCredentialsComeFromTheEnvironmentOrTheStore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	v, err := New(st, bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	const key = "sources.prowlarr.api_key"
	c := NewCatalog([]Field{{Key: key, Group: "sources.prowlarr", Label: "API key", Kind: KindAPIKey}})

	status := func() Status {
		t.Helper()
		sts, err := c.Statuses(ctx, v, &cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sts {
			if s.Key == key {
				return s
			}
		}
		t.Fatal("no status")
		return Status{}
	}
	if s := status(); s.Set {
		t.Errorf("set before anything: %+v", s)
	}
	if err := v.Set(ctx, key, "stored", "test"); err != nil {
		t.Fatal(err)
	}
	if s := status(); !s.Set || s.Source != SourceStore || s.ReadOnly || s.UpdatedAt == nil {
		t.Errorf("stored: %+v", s)
	}
	if got, _ := Value(ctx, v, &cfg, key); got != "stored" {
		t.Errorf("Value = %q", got)
	}
	t.Setenv("MIMAMORI_SOURCES_PROWLARR_API_KEY", "from-env\n")
	if s := status(); s.Source != SourceEnv || !s.ReadOnly || !s.Stored || s.Ref != "MIMAMORI_SOURCES_PROWLARR_API_KEY" {
		t.Errorf("env: %+v", s)
	}
	if got, _ := Value(ctx, v, &cfg, key); got != "from-env" {
		t.Errorf("Value = %q", got)
	}
	t.Setenv("MIMAMORI_SOURCES_PROWLARR_API_KEY", "")
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MIMAMORI_SOURCES_PROWLARR_API_KEY_FILE", file)
	if s := status(); s.Source != SourceFile || s.Ref != file {
		t.Errorf("file: %+v", s)
	}

	// The writer used for refreshed tokens obeys the same precedence.
	w := Writer(v, func() *config.Config { return &cfg }, "refresh")
	if err := w(ctx, key, "x"); err == nil {
		t.Error("the writer overwrote a credential the configuration sets")
	}
	t.Setenv("MIMAMORI_SOURCES_PROWLARR_API_KEY_FILE", "")
	if err := w(ctx, key, "rotated"); err != nil {
		t.Fatal(err)
	}
	if got, _ := Resolver(v, func() *config.Config { return &cfg })(ctx, key); got != "rotated" {
		t.Errorf("Resolver = %q", got)
	}
}
