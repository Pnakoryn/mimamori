// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// leakMark starts every secret value of these tests; no response or log line may hold it.
const leakMark = "LEAKMARK"

// credEnv is an env whose server logs into a buffer and whose credentials point at fakes:
// a qBittorrent that accepts only qbPass, the AniList fake and a webhook receiver.
type credEnv struct {
	*env
	al     *fakeAniList
	qbit   *httptest.Server
	hook   *httptest.Server
	logs   *bytes.Buffer
	qbPass string

	mu     sync.Mutex
	pushed []string
}

func newCredEnv(t *testing.T) *credEnv {
	e, al := anilistEnv(t)
	c := &credEnv{env: e, al: al, logs: &bytes.Buffer{}, qbPass: leakMark + "-qb-right"}
	e.srv.log = slog.New(slog.NewTextHandler(c.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c.qbit = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			c.mu.Lock()
			want := c.qbPass
			c.mu.Unlock()
			if r.PostFormValue("password") != want {
				_, _ = io.WriteString(w, "Fails.")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/app/webapiVersion":
			_, _ = io.WriteString(w, "2.11.2")
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.0.2")
		case "/api/v2/torrents/categories":
			_, _ = io.WriteString(w, `{}`)
		case "/api/v2/torrents/info":
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, "")
		}
	}))
	t.Cleanup(c.qbit.Close)
	c.hook = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.pushed = append(c.pushed, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		c.mu.Unlock()
		if strings.Contains(r.URL.Path, "broken") {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(c.hook.Close)
	e.srv.o.HTTP = &http.Client{}
	e.cfg.DataDir, e.cfg.LibraryRoot = t.TempDir(), t.TempDir()
	return c
}

// noLeak fails when s holds a secret value.
func (c *credEnv) noLeak(what, s string) {
	c.t.Helper()
	if strings.Contains(s, leakMark) {
		i := strings.Index(s, leakMark)
		c.t.Errorf("%s holds a secret value: ...%s...", what, s[max(0, i-80):min(len(s), i+80)])
	}
}

func (c *credEnv) status(key string) secrets.Status {
	c.t.Helper()
	var body api.CredentialsBody
	c.do("GET", "/api/credentials", nil, 200, &body)
	for _, s := range body.Credentials {
		if s.Key == key {
			return s.Status
		}
	}
	c.t.Fatalf("no status for %s", key)
	return secrets.Status{}
}

// Every credential set through the UI or the API stays out of every response, page, test
// result and log line, also when the tests fail.
func TestCredentialsNeverLeak(t *testing.T) {
	t.Parallel()
	c := newCredEnv(t)
	ctx := context.Background()
	alToken := leakMark + "-anilist-token"
	c.al.users[alToken] = "maxanime"

	// The connection settings first, then every secret: by form and by API.
	if loc := c.post("/settings/credentials/connection", url.Values{"qbittorrent_url": {c.qbit.URL}, "qbittorrent_username": {"admin"},
		"anilist_client_id": {"123"}}); strings.Contains(loc, "err=") {
		t.Fatalf("connection: %s", loc)
	}
	values := map[string]string{
		"qbittorrent.password":  c.qbPass,
		"anilist.client_secret": leakMark + "-client-secret",
		"notify.ntfy.url":       c.hook.URL + "/ntfy/" + leakMark,
		"notify.ntfy.token":     leakMark + "-ntfy-token",
		"notify.discord.url":    c.hook.URL + "/discord/" + leakMark,
		"notify.webhook.token":  leakMark + "-hook-token",
	}
	for key, v := range values {
		loc := c.post("/settings/credentials/"+key, url.Values{"value": {v + "\n"}})
		if !strings.Contains(loc, "msg=Saved") {
			t.Fatalf("%s: %s", key, loc)
		}
		c.noLeak("redirect after setting "+key, loc)
	}
	var st secrets.Status
	rec := c.do("PUT", "/api/credentials/notify.webhook.url", map[string]string{"value": c.hook.URL + "/hook/" + leakMark}, 200, &st)
	c.noLeak("PUT answer", rec.Body.String())
	if !st.Set || st.Source != secrets.SourceStore || st.UpdatedBy == "" {
		t.Errorf("status after PUT: %+v", st)
	}
	rec = c.do("PUT", "/api/credentials/anilist.token", map[string]string{"value": alToken}, 200, &st)
	c.noLeak("PUT token answer", rec.Body.String())
	if tok, err := anilist.LoadToken(ctx, c.vault); err != nil || tok.AccessToken != alToken || tok.UserName != "maxanime" {
		t.Fatalf("token record %+v, %v", tok, err)
	}

	// Rejected values: the error never repeats them.
	for key, bad := range map[string]string{"notify.discord.url": "not a url " + leakMark, "anilist.token": leakMark + "-rejected"} {
		var eb route.ErrBody
		c.do("PUT", "/api/credentials/"+key, map[string]string{"value": bad}, 400, &eb)
		c.noLeak("error for "+key, eb.Error)
		loc := c.page("POST", "/settings/credentials/"+key, url.Values{"value": {bad}}, http.StatusSeeOther).Header().Get("Location")
		if !strings.Contains(loc, "err=") {
			t.Errorf("%s accepted %q", key, bad)
		}
		c.noLeak("form error for "+key, loc)
	}

	// Every test button, passing and failing.
	for _, group := range []string{"qbittorrent", "anilist", "notify"} {
		body := c.page("POST", "/settings/connections/test/"+group, url.Values{}, 200).Body.String()
		c.noLeak("test page "+group, body)
		if !strings.Contains(body, "The test passed.") {
			t.Errorf("%s test failed:\n%s", group, body)
		}
		var tb doctor.GroupReport
		rec := c.do("POST", "/api/credentials/test/"+group, nil, 200, &tb)
		c.noLeak("test answer "+group, rec.Body.String())
		if tb.Failed || len(tb.Results) == 0 {
			t.Errorf("%s: %+v", group, tb)
		}
	}
	c.mu.Lock()
	pushed := strings.Join(c.pushed, "\n")
	c.mu.Unlock()
	for _, want := range []string{"/ntfy/", "/discord/", "/hook/", "Bearer " + leakMark + "-hook-token"} {
		if !strings.Contains(pushed, want) {
			t.Errorf("notify test did not reach %q: %s", want, pushed)
		}
	}
	c.mu.Lock()
	c.qbPass = "changed-in-qbittorrent"
	c.mu.Unlock()
	c.post("/settings/credentials/notify.discord.url", url.Values{"value": {c.hook.URL + "/broken/" + leakMark}})
	for _, group := range []string{"qbittorrent", "notify"} {
		body := c.page("POST", "/settings/connections/test/"+group, url.Values{}, 200).Body.String()
		c.noLeak("failing test page "+group, body)
		if !strings.Contains(body, `class="alert bad" role="alert"`) {
			t.Errorf("%s test should fail:\n%s", group, body)
		}
	}

	// Every page and read endpoint.
	for _, p := range []string{"/settings", "/doctor", "/", "/runs"} {
		c.noLeak("page "+p, c.page("GET", p, nil, 200).Body.String())
	}
	c.srv.o.Doctor = nil // the real doctor, with the stored credentials
	for _, p := range []string{"/api/credentials", "/api/settings", "/api/status", "/api/doctor"} {
		c.noLeak(p, c.do("GET", p, nil, 200, nil).Body.String())
	}
	c.noLeak("page /doctor (real doctor)", c.page("GET", "/doctor", nil, 200).Body.String())
	c.noLeak("config check", mustRedacted(t, c.cfg))
	c.noLeak("log", c.logs.String())
	if !strings.Contains(c.logs.String(), "credential changed") {
		t.Errorf("changes are not logged:\n%s", c.logs.String())
	}
}

func mustRedacted(t *testing.T, cfg *config.Config) string {
	t.Helper()
	s, err := cfg.Redacted()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A value set by the configuration wins: read-only in the UI and the API, with its source.
func TestCredentialsConfigWins(t *testing.T) {
	t.Parallel()
	c := newCredEnv(t)
	dir := t.TempDir()
	cfgPath := dir + "/c.toml"
	passFile := dir + "/qbit.pass"
	writeFile(t, passFile, "from-file\n")
	writeFile(t, cfgPath, "library_root = \""+toSlash(dir)+"\"\n[qbittorrent]\nurl = \"http://q:1\"\npassword_file = \""+toSlash(passFile)+"\"\n")
	cfg, err := config.Load(cfgPath, func(k string) (string, bool) {
		if k == "MIMAMORI_NOTIFY_NTFY_TOKEN" {
			return "from-env", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	*c.cfg = *cfg
	c.cfg.Auth.Mode = config.AuthNone

	if s := c.status("qbittorrent.password"); !s.ReadOnly || s.Source != secrets.SourceFile || s.Ref != toSlash(passFile) {
		t.Errorf("file status %+v", s)
	}
	if s := c.status("notify.ntfy.token"); !s.ReadOnly || s.Source != secrets.SourceEnv || s.Ref != "MIMAMORI_NOTIFY_NTFY_TOKEN" {
		t.Errorf("env status %+v", s)
	}
	if s := c.status("notify.discord.url"); s.Set || s.ReadOnly {
		t.Errorf("unset status %+v", s)
	}
	msg := c.errorOf("PUT", "/api/credentials/qbittorrent.password", map[string]string{"value": "x"}, http.StatusConflict)
	if !strings.Contains(msg, "the file "+toSlash(passFile)) {
		t.Errorf("conflict: %s", msg)
	}
	// The qBittorrent password is on Download client, the ntfy token on Notifications.
	body := c.page("GET", clientPath, nil, 200).Body.String() + c.page("GET", notificationsPath, nil, 200).Body.String()
	for _, want := range []string{"the file " + toSlash(passFile), "the environment variable MIMAMORI_NOTIFY_NTFY_TOKEN", "set by the configuration"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "from-file") || strings.Contains(body, "from-env") {
		t.Error("the page shows a configured value")
	}
	if strings.Contains(body, `action="/settings/credentials/qbittorrent.password"`) {
		t.Error("a configured secret can be replaced")
	}
}

// Clear, unknown keys, the audit log and the connection settings.
func TestCredentialsLifecycle(t *testing.T) {
	t.Parallel()
	c := newCredEnv(t)
	ctx := context.Background()
	c.errorOf("PUT", "/api/credentials/no.such.key", map[string]string{"value": "x"}, http.StatusNotFound)
	c.errorOf("DELETE", "/api/credentials/notify.ntfy.token", nil, http.StatusNotFound)
	c.errorOf("PUT", "/api/credentials/notify.ntfy.token", map[string]string{"value": " \n"}, http.StatusBadRequest)
	c.errorOf("PUT", "/api/credentials/notify.ntfy.token", `{"value":"x","extra":1}`, http.StatusBadRequest)

	c.do("PUT", "/api/credentials/notify.ntfy.token", map[string]string{"value": "tok"}, 200, nil)
	if v, err := c.vault.Get(ctx, "notify.ntfy.token"); err != nil || v != "tok" {
		t.Fatalf("stored %q %v", v, err)
	}
	c.do("DELETE", "/api/credentials/notify.ntfy.token", nil, http.StatusNoContent, nil)
	if _, err := c.vault.Get(ctx, "notify.ntfy.token"); err == nil {
		t.Fatal("not cleared")
	}
	audit, err := c.vault.Audit(ctx, 10)
	if err != nil || len(audit) != 2 || audit[0].Action != store.SecretClear || audit[1].Action != store.SecretSet {
		t.Errorf("audit %+v %v", audit, err)
	}
	if body := c.page("GET", systemPath, nil, 200).Body.String(); !strings.Contains(body, "Recent changes") ||
		!strings.Contains(body, "notify.ntfy.token</code> cleared") {
		t.Errorf("audit not shown:\n%s", body)
	}

	// The body's keys are part of the API: decode into a map, since encoding/json matches
	// struct fields case-insensitively.
	var raw map[string]any
	c.do("GET", "/api/credentials", nil, 200, &raw)
	for _, k := range []string{"credentials", "connection"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("GET /api/credentials has no %q key: %v", k, raw)
		}
	}
	if len(raw) != 2 {
		t.Errorf("GET /api/credentials keys %v, want credentials and connection", raw)
	}

	// Connection settings: stored settings.
	c.cfg.QBittorrent.URL = "http://file:8080"
	var cb api.CredentialsBody
	c.do("PATCH", "/api/credentials", map[string]string{"qbittorrent_url": "http://ui:8080/", "anilist_client_id": "99"}, 200, &cb)
	if cb.Connection.QBitURL != "http://ui:8080/" || cb.Connection.AniListClientID != "99" {
		t.Errorf("connection %+v", cb.Connection)
	}
	if eff := c.srv.effective(ctx); eff.QBittorrent.URL != "http://ui:8080/" || eff.AniList.ClientID != "99" {
		t.Errorf("effective %+v", eff.QBittorrent)
	}
	c.errorOf("PATCH", "/api/credentials", map[string]string{"qbittorrent_url": "ftp://x"}, http.StatusBadRequest)
	c.do("PATCH", "/api/credentials", map[string]string{"qbittorrent_url": "http://file:8080"}, 200, &cb)
	if eff := c.srv.effective(ctx); eff.QBittorrent.URL != "http://file:8080" || eff.AniList.ClientID != "99" {
		t.Errorf("effective %+v %q", eff.QBittorrent, eff.AniList.ClientID)
	}
	// The AniList page uses the client id from here.
	if body := c.page("GET", "/settings/lists", nil, 200).Body.String(); !strings.Contains(body, "client_id=99") {
		t.Error("AniList page ignores the client id set here")
	}
	// Resetting the settings page keeps the connection settings.
	c.post("/settings/reset", url.Values{})
	if eff := c.srv.effective(ctx); eff.AniList.ClientID != "99" {
		t.Error("reset dropped the client id")
	}
}

// A browser session needs the CSRF token to change a credential.
func TestCredentialsNeedCSRF(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Auth.Mode = config.AuthPassword
	e.srv = New(Options{Config: e.cfg, Store: e.st, Secrets: e.vault, Now: e.srv.now})
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetAdminPasswordHash(context.Background(), hash, testNow); err != nil {
		t.Fatal(err)
	}
	h := e.srv.Handler()
	login := httptest.NewRequestWithContext(t.Context(), "POST", "/login", strings.NewReader("password=password123"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, login)
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("no session: %d %s", rec.Code, rec.Body.String())
	}
	for _, target := range []string{"/settings/credentials/notify.ntfy.token", "/settings/credentials/notify.ntfy.token/clear"} {
		req := httptest.NewRequestWithContext(t.Context(), "POST", target, strings.NewReader("value=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookies[0])
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", target, rec.Code)
		}
	}
	if _, err := e.vault.Get(context.Background(), "notify.ntfy.token"); err == nil {
		t.Error("stored without CSRF token")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func toSlash(p string) string { return filepath.ToSlash(p) }

// storedSettings returns the settings stored in st.
func storedSettings(t *testing.T, st *store.Store) map[string]json.RawMessage {
	t.Helper()
	rows, err := st.ListSettings(context.Background(), config.SettingKeys())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
