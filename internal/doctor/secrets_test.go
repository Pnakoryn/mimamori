// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func storeSecrets(t *testing.T, dataDir string, values map[string]string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	v, err := secrets.Open(st, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for k, val := range values {
		if err := v.Set(ctx, k, val, "test"); err != nil {
			t.Fatal(err)
		}
	}
}

// Doctor tests the credentials the service uses: those set in the web UI count.
func TestUsesStoredCredentials(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.AniList.Token, cfg.QBittorrent.Password = "", ""
	storeSecrets(t, cfg.DataDir, map[string]string{"anilist.token": "good", "qbittorrent.password": "pw"})
	rep := f.run(cfg)
	want(t, rep, "secret store", Pass, "2 stored in the web UI, all readable: anilist.token, qbittorrent.password")
	want(t, rep, "anilist token", Pass, "alice")
	want(t, rep, "qbittorrent login", Pass, "v5.0.2")
	var out bytes.Buffer
	rep.Write(&out)
	if strings.Contains(out.String(), `"good"`) || strings.Contains(out.String(), " pw") {
		t.Errorf("output shows a credential:\n%s", out.String())
	}
}

// Without secret.key, doctor never creates one; stored values without it fail loudly.
func TestSecretKey(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	rep := f.run(cfg)
	want(t, rep, "secret store", Pass, "no credentials stored")
	if _, err := os.Stat(secrets.KeyPath(cfg.DataDir)); err == nil {
		t.Error("doctor created secret.key")
	}

	storeSecrets(t, cfg.DataDir, map[string]string{"notify.ntfy.token": "x"})
	if err := os.Remove(secrets.KeyPath(cfg.DataDir)); err != nil {
		t.Fatal(err)
	}
	rep = f.run(cfg)
	want(t, rep, "secret store", Fail, "1 credentials are stored but")

	// Another key: the stored value is unreadable.
	storeSecrets(t, cfg.DataDir, nil)
	rep = f.run(cfg)
	want(t, rep, "secret store", Fail, "cannot decrypt notify.ntfy.token")
}

func TestOnlyAniListAndNotify(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	var (
		mu     sync.Mutex
		pushed []string
	)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		pushed = append(pushed, string(b))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/gone") {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hook.Close()
	ctx := context.Background()
	rep := Run(ctx, Options{Config: cfg, AniListURL: f.anilist.URL, Only: []string{CheckAniList}})
	want(t, rep, "anilist token", Pass, "alice")
	if len(rep.Results) != 2 {
		t.Errorf("results %+v", rep.Results)
	}

	rep = Run(ctx, Options{Config: cfg, Only: []string{CheckNotify}})
	want(t, rep, "notifications", Fail, "no notification channel")

	cfg.Notify.Webhook.URL = "" // set below from the store
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	v, err := secrets.Open(st, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Set(ctx, "notify.webhook.url", hook.URL+"/ok", "test"); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(ctx, "notify.discord.url", hook.URL+"/gone", "test"); err != nil {
		t.Fatal(err)
	}
	rep = Run(ctx, Options{Config: cfg, Store: st, Secrets: v, Only: []string{CheckNotify}})
	want(t, rep, "notify webhook", Pass, "delivered")
	res := want(t, rep, "notify discord", Fail, "404")
	if strings.Contains(res.Detail, hook.URL) {
		t.Errorf("the detail shows the URL: %s", res.Detail)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(pushed) != 2 {
		t.Errorf("pushed %q", pushed)
	}
}

// The AniList check names the connect flow chosen on the AniList page.
func TestAniListCheckNamesFlow(t *testing.T) {
	for _, c := range []struct{ flow, base, want string }{
		{"", "", "no flow chosen yet"},
		{anilist.FlowPin, "", "pin flow"},
		{anilist.FlowCallback, "", "base_url is not set"},
		{anilist.FlowCallback, "http://10.0.0.5:8085/", "http://10.0.0.5:8085" + anilist.CallbackPath},
	} {
		f := newFakes(t)
		cfg := f.config(t)
		cfg.BaseURL = c.base
		if c.flow != "" {
			st, err := store.Open(context.Background(), cfg.DataDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := anilist.SaveFlow(context.Background(), st, c.flow); err != nil {
				t.Fatal(err)
			}
			_ = st.Close()
		}
		want(t, f.run(cfg), "anilist token", Pass, c.want)
	}
}
