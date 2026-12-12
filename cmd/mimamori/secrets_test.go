// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// liveFixture is a pipeline whose credentials come only from the secret store, with fakes
// that record which credentials reached them. The qBittorrent fake can hold a request so
// that a change can be made while a run is in progress.
type liveFixture struct {
	cfg   *config.Config
	st    *store.Store
	vault *secrets.Vault
	logs  *bytes.Buffer

	mu       sync.Mutex
	logins   []string // passwords qBittorrent saw at login
	bearers  []string // tokens AniList saw
	hold     chan struct{}
	entered  chan struct{}
	notified []string // bodies the webhook got
	hookURL  string
}

func (f *liveFixture) record(dst *[]string, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*dst = append(*dst, v)
}

func (f *liveFixture) seen(src *[]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), *src...)
}

func newLiveFixture(t *testing.T) *liveFixture {
	t.Helper()
	f := &liveFixture{logs: &bytes.Buffer{}}
	qbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			f.record(&f.logins, r.PostFormValue("password"))
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-" + r.PostFormValue("password"), Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/torrents/info":
			f.mu.Lock()
			hold, entered := f.hold, f.entered
			f.hold, f.entered = nil, nil
			f.mu.Unlock()
			if hold != nil {
				close(entered)
				<-hold
			}
			_, _ = io.WriteString(w, "[]")
		default:
			_, _ = io.WriteString(w, "Ok.")
		}
	}))
	t.Cleanup(qbit.Close)
	al := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.record(&f.bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Viewer") {
			_, _ = io.WriteString(w, `{"data":{"Viewer":{"id":7,"name":"alice"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"MediaListCollection":{"hasNextChunk":false,"lists":[]}}}`)
	}))
	t.Cleanup(al.Close)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.record(&f.notified, string(b))
	}))
	t.Cleanup(hook.Close)
	offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(offline.Close)
	oldAL, oldRel := anilistURL, relationsURL
	anilistURL, relationsURL = al.URL, offline.URL
	t.Cleanup(func() { anilistURL, relationsURL = oldAL, oldRel })

	dir := t.TempDir()
	path := filepath.Join(dir, "c.toml")
	body := fmt.Sprintf("library_root = %q\ndata_dir = %q\nmode = \"auto\"\n[qbittorrent]\nurl = %q\nusername = \"admin\"\n",
		filepath.ToSlash(dir), filepath.ToSlash(filepath.Join(dir, "data")), qbit.URL)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	f.cfg = cfg
	ctx := context.Background()
	if f.st, err = store.Open(ctx, cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.st.Close() })
	if f.vault, err = openVault(cfg, f.st); err != nil {
		t.Fatal(err)
	}
	f.hookURL = hook.URL
	return f
}

func (f *liveFixture) set(t *testing.T, key, value string) {
	t.Helper()
	if err := f.vault.Set(context.Background(), key, value, "test"); err != nil {
		t.Fatal(err)
	}
}

// A password changed while a run is in progress: the run finishes with the client it
// started with, the next run logs in with the new password. No restart, no new pipeline.
func TestQBittorrentPasswordChangeAppliesToNextRun(t *testing.T) {
	f := newLiveFixture(t)
	f.set(t, "qbittorrent.password", "old-pass")
	orc, _, _, err := newPipeline(f.cfg, f.st, f.vault, slog.New(slog.NewTextHandler(f.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer orc.Close(time.Second)
	ctx := context.Background()

	hold, entered := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.hold, f.entered = hold, entered
	f.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		res, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindTrack))
		if err == nil && res.Err != nil {
			err = res.Err
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never reached qBittorrent")
	}
	// The run is inside qBittorrent's torrents/info now.
	f.set(t, "qbittorrent.password", "new-pass")
	close(hold)
	if err := <-done; err != nil {
		t.Fatalf("run in progress: %v", err)
	}
	if got := f.seen(&f.logins); len(got) != 1 || got[0] != "old-pass" {
		t.Fatalf("logins during the first run: %v", got)
	}

	if _, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindTrack)); err != nil {
		t.Fatal(err)
	}
	if got := f.seen(&f.logins); len(got) != 2 || got[1] != "new-pass" {
		t.Errorf("logins: %v", got)
	}
	// A third run keeps the session: nothing changed.
	if _, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindTrack)); err != nil {
		t.Fatal(err)
	}
	if got := f.seen(&f.logins); len(got) != 2 {
		t.Errorf("logged in again without a change: %v", got)
	}
	if strings.Contains(f.logs.String(), "old-pass") || strings.Contains(f.logs.String(), "new-pass") {
		t.Errorf("a password reached the log:\n%s", f.logs.String())
	}
}

// jwt is an AniList-like token that expires at exp.
func jwt(name string, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d,"sub":%q}`, exp.Unix(), name))) + ".sig"
}

// The AniList token and the notification channels set in the store apply to the next run.
func TestAniListTokenAndChannelsApplyToNextRun(t *testing.T) {
	f := newLiveFixture(t)
	orc, _, _, err := newPipeline(f.cfg, f.st, f.vault, slog.New(slog.NewTextHandler(f.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// No token yet: the sync degrades without asking AniList.
	if _, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindSync)); err != nil {
		t.Fatal(err)
	}
	if got := f.seen(&f.bearers); len(got) != 0 {
		t.Fatalf("AniList asked without a token: %v", got)
	}

	one, two := jwt("one", time.Now().Add(48*time.Hour)), jwt("two", time.Now().Add(48*time.Hour))
	f.set(t, "anilist.token", one)
	if _, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindSync)); err != nil {
		t.Fatal(err)
	}
	if got := f.seen(&f.bearers); len(got) == 0 || got[len(got)-1] != one {
		t.Fatalf("tokens AniList saw: %v", got)
	}
	// A webhook set now gets the expiry reminder of the next sync, which uses the new token.
	f.set(t, "anilist.token", two)
	f.set(t, "notify.webhook.url", f.hookURL)
	if _, err := orc.Run(ctx, orchestrator.OptionsFor(orchestrator.KindSync)); err != nil {
		t.Fatal(err)
	}
	orc.Close(5 * time.Second) // delivers what is queued
	got := f.seen(&f.bearers)
	if got[len(got)-1] != two {
		t.Errorf("tokens AniList saw: %v", got)
	}
	for _, b := range got {
		if b != one && b != two {
			t.Errorf("unexpected token %q", b)
		}
	}
	if n := f.seen(&f.notified); len(n) != 1 || !strings.Contains(n[0], "AniList token expires") {
		t.Errorf("webhook got %q", n)
	}
	for _, secret := range []string{one, two, f.hookURL} {
		if strings.Contains(f.logs.String(), secret) {
			t.Errorf("a secret reached the log:\n%s", f.logs.String())
		}
	}
}

// config check and doctor never print a credential, whether it comes from the
// environment or the secret store.
func TestCLIOutputsHideSecrets(t *testing.T) {
	const mark = "CLIMARK"
	f := newLiveFixture(t)
	f.set(t, "anilist.token", mark+"-token")
	f.set(t, "notify.discord.url", f.hookURL+"/"+mark)
	f.set(t, "notify.webhook.token", mark+"-hook")
	_ = f.st.Close()
	t.Setenv("MIMAMORI_QBITTORRENT_PASSWORD", mark+"-env-pass")
	dir := t.TempDir()
	path := filepath.Join(dir, "c.toml")
	body := fmt.Sprintf("library_root = %q\ndata_dir = %q\n[nyaa]\nbase_url = %q\n", filepath.ToSlash(f.cfg.LibraryRoot),
		filepath.ToSlash(f.cfg.DataDir), f.hookURL)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"config", "check"}, {"doctor"}} {
		var out, errb bytes.Buffer
		run(append(args, "--config", path), &out, &errb)
		all := out.String() + errb.String()
		if strings.Contains(all, mark) {
			t.Errorf("%v prints a secret:\n%s", args, all)
		}
	}
}
