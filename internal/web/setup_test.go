// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// wizard drives the setup wizard of a fresh instance like a browser would.
type wizard struct {
	t      *testing.T
	srv    *Server
	run    *fakeRunner
	cookie *http.Cookie
	csrf   string
}

func (w *wizard) do(method, target string, form url.Values) *httptest.ResponseRecorder {
	w.t.Helper()
	if form != nil && w.csrf != "" {
		form.Set(csrfField, w.csrf)
	}
	req := httptest.NewRequestWithContext(w.t.Context(), method, target, strings.NewReader(form.Encode()))
	req.Header.Set("Accept", "text/html")
	if w.csrf != "" {
		req.Header.Set(csrfHeader, w.csrf)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if w.cookie != nil {
		req.AddCookie(w.cookie)
	}
	rec := httptest.NewRecorder()
	w.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (w *wizard) want(rec *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	return rec
}

func (w *wizard) setupStatus() setup.Status {
	w.t.Helper()
	rec := w.want(w.do("GET", "/api/status", nil), 200)
	var out struct {
		Setup setup.Status `json:"setup"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		w.t.Fatal(err)
	}
	return out.Setup
}

// freshWizard is a fresh install (password mode, no password, nothing else) driven like a
// browser, with AniList faked; library is a folder with one series in it.
func freshWizard(t *testing.T) (w *wizard, f *fakeAniList, e *env, library string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	vault, err := secrets.New(st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.DataDir = t.TempDir()
	run := &fakeRunner{}
	srv := New(Options{Config: &cfg, Store: st, Secrets: vault, Runner: run, Version: "test", Now: func() time.Time { return testNow },
		Doctor: func(context.Context) *doctor.Report { return &doctor.Report{} },
		QBitTest: func(context.Context) *doctor.Report {
			return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: doctor.Pass, Detail: "logged in"}}}
		}})
	t.Cleanup(srv.Wait)
	f = newFakeAniList(t)
	srv.o.AniListURL = f.srv.URL + "/graphql"
	library = t.TempDir()
	if err := os.MkdirAll(filepath.Join(library, "Frieren"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(library, "Frieren", "01.mkv"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &wizard{t: t, srv: srv, run: run}, f, &env{t: t, st: st, vault: vault, cfg: &cfg, run: run, srv: srv}, library
}

// signIn is step 1 with the setup code: it sets the password and keeps the session.
func (w *wizard) signIn() {
	w.t.Helper()
	rec := w.want(w.do("POST", "/setup/1", url.Values{"setup_code": {w.srv.setupCode}, "password": {"hunter22hunter"},
		"password_again": {"hunter22hunter"}}), http.StatusSeeOther)
	if wizardStep(rec.Header().Get("Location")) != "2" {
		w.t.Fatalf("step 1 redirects to %q", rec.Header().Get("Location"))
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			w.cookie = c
		}
	}
	if w.cookie == nil {
		w.t.Fatal("no session after step 1")
	}
	var sess struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(w.want(w.do("GET", "/api/auth/session", nil), 200).Body.Bytes(), &sess)
	w.csrf = sess.CSRF
}

func TestSetupWizardWalkthrough(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, f, e, library := freshWizard(t)
	srv, st, vault, cfg, run := w.srv, e.st, e.vault, *e.cfg, w.run

	// Nothing but the wizard answers before a password exists.
	if loc := w.want(w.do("GET", "/", nil), http.StatusSeeOther).Header().Get("Location"); loc != "/setup" {
		t.Errorf("dashboard redirects to %q", loc)
	}
	w.want(w.do("GET", "/api/status", nil), http.StatusUnauthorized)
	w.want(w.do("GET", "/series", nil), http.StatusSeeOther)
	body := w.want(w.do("GET", "/setup", nil), 200).Body.String()
	if !strings.Contains(body, "setup code") || !strings.Contains(body, "Password again") {
		t.Fatalf("step 1:\n%s", body)
	}
	code := srv.setupCode
	if len(code) != 12 {
		t.Fatalf("setup code %q", code)
	}
	if b, err := os.ReadFile(filepath.Join(cfg.DataDir, SetupCodeFile)); err != nil || strings.TrimSpace(string(b)) != code {
		t.Fatalf("setup-code file %q (%v)", b, err)
	}
	w.want(w.do("POST", "/setup/2", url.Values{}), http.StatusUnauthorized) // only step 1 is public

	// A wrong code, then mismatching and short passwords, set nothing.
	// Refusals show the form: 403 for the code (it counts against the lockout), 200 otherwise.
	wants := []int{http.StatusForbidden, http.StatusOK, http.StatusOK}
	for i, f := range []url.Values{
		{"setup_code": {"WRONGWRONG12"}, "password": {"hunter22hunter"}, "password_again": {"hunter22hunter"}},
		{"setup_code": {code}, "password": {"hunter22hunter"}, "password_again": {"different"}},
		{"setup_code": {code}, "password": {"short"}, "password_again": {"short"}},
	} {
		if rec := w.do("POST", "/setup/1", f); rec.Code != wants[i] {
			t.Fatalf("step 1 answered %d for %v, want %d", rec.Code, f, wants[i])
		}
	}
	if _, err := st.AdminPasswordHash(ctx); err == nil {
		t.Fatal("a password was set without the right inputs")
	}

	// Step 1: the right code sets the password and signs in.
	rec := w.want(w.do("POST", "/setup/1", url.Values{"setup_code": {strings.ToLower(code)}, "password": {"hunter22hunter"},
		"password_again": {"hunter22hunter"}, "base_url": {"https://anime.lan/"}}), http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/setup?step=2") {
		t.Errorf("step 1 redirects to %q", loc)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			w.cookie = c
		}
	}
	if w.cookie == nil {
		t.Fatal("no session after step 1")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, SetupCodeFile)); err == nil {
		t.Error("the setup code file is still there")
	}
	if srv.baseURL(ctx) != "https://anime.lan" {
		t.Errorf("base_url %q", srv.baseURL(ctx))
	}
	var sess struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(w.want(w.do("GET", "/api/auth/session", nil), 200).Body.Bytes(), &sess)
	w.csrf = sess.CSRF
	// The code is single use and step 1 is no longer public.
	w.cookie, w.csrf = nil, ""
	w.want(w.do("POST", "/setup/1", url.Values{"setup_code": {code}, "password": {"takeover-pw"}, "password_again": {"takeover-pw"}}),
		http.StatusConflict)
	w.want(w.do("GET", "/setup", nil), http.StatusSeeOther)
	w.cookie, w.csrf = rec.Result().Cookies()[0], sess.CSRF

	// Not set up yet: the status says what is missing, runs are refused, the dashboard guides.
	if st := w.setupStatus(); st.Complete || strings.Join(st.Missing, ",") != "list,client,library" {
		t.Fatalf("setup status %+v", st)
	}
	w.want(w.do("POST", "/api/runs", nil), http.StatusConflict)
	w.want(w.do("POST", "/api/debug/plan", nil), http.StatusConflict)
	w.want(w.do("POST", "/plan/run", url.Values{}), http.StatusConflict)
	if len(run.runs()) != 0 {
		t.Fatal("a run started before the setup")
	}
	dash := w.want(w.do("GET", "/", nil), 200).Body.String()
	for _, want := range []string{"Finish setup", "your anime list", "a download client", "the library folder", "/setup?step=2"} {
		if !strings.Contains(dash, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
	if strings.Contains(dash, "Needs you") || strings.Contains(dash, "/ui/health") {
		t.Error("the dashboard shows the empty counters")
	}
	// No status block and no week guide either: there is nothing to say before the setup.
	if strings.Contains(dash, `id="status"`) || strings.Contains(dash, `id="week"`) {
		t.Error("the dashboard shows the status block or the week guide before the setup")
	}

	// Step 2 is the AniList card of Settings, Lists: no Continue until a list's test passed.
	// The card's Save checks the token with AniList before it is stored, and comes back here.
	const cont2 = `<a class="btn primary" href="/setup?step=3" data-continue>Continue</a>`
	if body := mainOf(t, w.want(w.do("GET", "/setup?step=2", nil), 200).Body.String()); strings.Contains(body, cont2) ||
		!strings.Contains(body, `id="setup-wait"`) || !strings.Contains(body, `id="c-anilist"`) {
		t.Errorf("step 2 before a list passed:\n%s", body)
	}
	aniList := func(token string) url.Values {
		return url.Values{"anilist_client_id": {"123"}, "anilist_token": {token}, "return": {"/setup?step=2"}}
	}
	if body := w.want(w.do("POST", "/settings/anilist", aniList("nope")), 200).Body.String(); !strings.Contains(body, `id="step-2"`) ||
		!strings.Contains(body, `id="err-anilist_token"`) || strings.Contains(body, cont2) {
		t.Errorf("rejected token:\n%s", body)
	}
	f.users["tok-ok"] = "maxanime"
	loc := w.want(w.do("POST", "/settings/anilist", aniList("tok-ok")), http.StatusSeeOther).Header().Get("Location")
	if wizardStep(loc) != "2" || !strings.Contains(loc, "Connected+as+maxanime") {
		t.Errorf("the AniList card redirects to %q", loc)
	}
	if body := mainOf(t, w.want(w.do("GET", loc, nil), 200).Body.String()); !strings.Contains(body, cont2) || !strings.Contains(body, "maxanime") {
		t.Errorf("step 2 after AniList accepted the token:\n%s", body)
	}

	// Step 3: qBittorrent is chosen, its card stores the address and passes its test; only then
	// is Continue offered.
	const cont3 = `<a class="btn primary" href="/setup?step=4" data-continue>Continue with the library folder</a>`
	loc = w.want(w.do("POST", "/setup/3", url.Values{"client": {"qbittorrent"}}), http.StatusSeeOther).Header().Get("Location")
	if !strings.Contains(loc, "step=3") || !strings.Contains(loc, "client=qbittorrent") {
		t.Errorf("choosing qBittorrent redirects to %q", loc)
	}
	if body := mainOf(t, w.want(w.do("GET", loc, nil), 200).Body.String()); strings.Contains(body, cont3) {
		t.Errorf("step 3 offers Continue before the client's test:\n%s", body)
	}
	loc = w.want(w.do("POST", "/setup/3/card", url.Values{"group": {"qbittorrent"}, "qbittorrent_url": {"http://10.0.0.7:8080"},
		"qbittorrent_username": {"admin"}}), http.StatusSeeOther).Header().Get("Location")
	test := w.want(w.do("GET", loc, nil), 200).Body.String()
	if !strings.Contains(test, `id="step-3"`) || !strings.Contains(test, "The test passed") || !strings.Contains(test, cont3) {
		t.Errorf("client step:\n%s", test)
	}
	if got := srv.effective(ctx).QBittorrent.URL; got != "http://10.0.0.7:8080" {
		t.Errorf("qBittorrent address %q", got)
	}

	// Step 4: the Folders form of Settings, Library. A folder that does not exist is refused
	// at its field, without Continue; a real one goes on and the step shows the preview.
	const cont4 = `href="/setup?step=5" data-continue>Continue</a>`
	body = w.want(w.do("POST", "/setup/4", url.Values{"library_root": {filepath.Join(library, "nope")}}), 200).Body.String()
	wantMarked(t, body, "library_root", filepath.Join(library, "nope"))
	if strings.Contains(body, cont4) || inputTag(body, "download_dir") == "" || inputTag(body, "archive_root") == "" {
		t.Errorf("step 4 refused:\n%s", mainOf(t, body))
	}
	if loc := w.want(w.do("POST", "/setup/4", url.Values{"library_root": {library}, "download_dir": {""}, "archive_root": {""}}),
		http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "5" {
		t.Errorf("step 4 redirects to %q", loc)
	}
	page := w.want(w.do("GET", "/setup?step=4", nil), 200).Body.String()
	if !strings.Contains(page, "1 folders and 1 video files") || !strings.Contains(page, "Frieren") || !strings.Contains(page, cont4) {
		t.Errorf("library preview:\n%s", page)
	}
	if st := w.setupStatus(); !st.Complete {
		t.Fatalf("setup status after step 4: %+v", st)
	}

	// Step 5: what to download and the mode (approve or dry run, never auto), one Save.
	page = w.want(w.do("GET", "/setup?step=5", nil), 200).Body.String()
	for _, want := range []string{"Everything missing", "Only new episodes", "Keep pace with what I watch", `name="per_day"`,
		`name="mode" value="approve" checked`, `name="mode" value="dry_run"`} {
		if !strings.Contains(page, want) {
			t.Errorf("step 5 lacks %q", want)
		}
	}
	if strings.Contains(page, `value="auto"`) || strings.Contains(page, ">Skip<") {
		t.Error("step 5 offers auto mode or a Skip")
	}
	w.want(w.do("POST", "/setup/5", url.Values{"preset": {"keep_pace"}, "per_day": {"10"}, "mode": {"approve"}}), http.StatusSeeOther)
	if cfg, _, err := srv.globalGates(ctx); err != nil || gates.DownloadPresetOf(cfg) != gates.DownloadKeepPace || cfg.RunCaps.PerDay != 10 {
		t.Errorf("step 5 stored %+v, %v", cfg, err)
	}
	if body := w.want(w.do("POST", "/setup/5", url.Values{"preset": {"after_progress"}}), 200).Body.String(); !strings.Contains(body, `id="err-preset"`) {
		t.Errorf("a former policy is accepted:\n%s", body)
	}
	if body := w.want(w.do("POST", "/setup/5", url.Values{"preset": {"all_missing"}, "mode": {"auto"}}), 200).Body.String(); !strings.Contains(body, `id="err-mode"`) ||
		srv.effective(ctx).EffectiveMode() == config.ModeAuto {
		t.Errorf("auto mode is accepted in the wizard:\n%s", mainOf(t, body))
	}
	w.want(w.do("POST", "/setup/5", url.Values{"preset": {"all_missing"}, "mode": {"approve"}}), http.StatusSeeOther)

	// Step 6: Finish waits for a first preview; the panel polls in the wizard and reloads the
	// step once the preview ended.
	page = mainOf(t, w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String())
	if !strings.Contains(page, `type="submit" disabled>Finish setup</button>`) || !strings.Contains(page, "Run a first preview</button>") ||
		!strings.Contains(page, `name="return" value="/setup?step=6"`) {
		t.Errorf("step 6 before a preview:\n%s", page)
	}
	if body := w.want(w.do("POST", "/setup/6", url.Values{}), http.StatusConflict).Body.String(); !strings.Contains(body, "Run a first preview") {
		t.Errorf("finishing without a preview:\n%s", mainOf(t, body))
	}
	loc = w.want(w.do("POST", "/plan/preview", url.Values{"return": {"/setup?step=6"}}), http.StatusSeeOther).Header().Get("Location")
	if wizardStep(loc) != "6" || !strings.Contains(loc, "Preview+started") {
		t.Errorf("the preview redirects to %q", loc)
	}
	srv.Wait()
	panel := w.do("GET", "/plan/panel?setup=1", nil)
	if panel.Code != 200 || panel.Header().Get("HX-Refresh") != "true" {
		t.Errorf("the ended preview in the wizard: %d, HX-Refresh %q", panel.Code, panel.Header().Get("HX-Refresh"))
	}
	page = mainOf(t, w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String())
	if !strings.Contains(page, `type="submit">Finish setup</button>`) || !strings.Contains(page, `id="preview"`) || !strings.Contains(page, "Would download") {
		t.Errorf("step 6 after a preview:\n%s", page)
	}
	loc = w.want(w.do("POST", "/setup/6", url.Values{}), http.StatusSeeOther).Header().Get("Location")
	if !strings.HasPrefix(loc, "/?") || !strings.Contains(loc, "Setup+is+done") {
		t.Errorf("finish redirects to %q", loc)
	}
	if got := srv.effective(ctx).EffectiveMode(); got != config.ModeApprove {
		t.Errorf("mode %q", got)
	}
	if at, _ := srv.setup.Latched(ctx); !at {
		t.Error("setup was not latched")
	}
	w.want(w.do("POST", "/api/runs", nil), http.StatusAccepted)
	srv.Wait()
	if !strings.Contains(w.want(w.do("GET", "/", nil), 200).Body.String(), "series") {
		t.Error("dashboard after setup")
	}

	// The wizard stays reachable, and a later breakage does not undo the latch.
	if err := vault.Clear(ctx, "anilist.token", "test"); err != nil {
		t.Fatal(err)
	}
	if st := w.setupStatus(); !st.Complete {
		t.Errorf("latched setup became incomplete: %+v", st)
	}
	w.want(w.do("GET", "/setup?step=3", nil), 200)
	if !strings.Contains(w.want(w.do("GET", systemPath, nil), 200).Body.String(), "Run the setup again") {
		t.Error("Settings has no link to the wizard")
	}
}

func TestSetupNoneMode(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) {
		c.Auth.Mode = config.AuthNone
		c.DataDir = "nopassword"
	})
	rec := a.do("GET", "/setup?step=1", "", header("Accept", "text/html"))
	a.want(rec, 200)
	body := rec.Body.String()
	if strings.Contains(body, "setup_code") || strings.Contains(body, `name="password"`) {
		t.Errorf("none mode asks for a password:\n%s", body)
	}
	if !strings.Contains(body, "Authentication is off") {
		t.Error("none mode shows no warning")
	}
	if !strings.Contains(body, `<a href="/settings/system#login">Require a login under Settings, System.</a>`) ||
		strings.Contains(body, "in the config file") {
		t.Error("none mode does not link to Settings, System for the login")
	}
}

// The setup wizard is its own page, not one of the Settings tabs, so the main nav
// highlights no item on it.
func TestSetupNavHighlightsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/setup", nil, 200).Body.String()
	if strings.Contains(body, `aria-current="page"`) {
		t.Errorf("the nav highlights a page on /setup:\n%s", body)
	}
}

// lockedBuffer is a bytes.Buffer that the server goroutine and the test may share.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The setup code over a real loopback listener (ADR 0006 §2): announced at the start, file
// 0600 replacing an old one, required on loopback, 403 for a missing or wrong code, lockout,
// only step 1 public, and spent once the password is set.
func TestSetupCodeOnLoopback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.DataDir = t.TempDir()
	cfg.Listen = "127.0.0.1:0"
	cfg.Auth.LoginMaxFailures = 3
	file := filepath.Join(cfg.DataDir, SetupCodeFile)
	if err := os.WriteFile(file, []byte("STALESTALE12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := testNow
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	start := func() (base string, stdout, logs *lockedBuffer, stop func()) {
		stdout, logs = &lockedBuffer{}, &lockedBuffer{}
		srv := New(Options{Config: &cfg, Store: st, Version: "test", Now: clock, Stdout: stdout,
			Log: slog.New(slog.NewTextHandler(logs, nil))})
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", cfg.Listen)
		if err != nil {
			t.Fatal(err)
		}
		sctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- srv.ServeListener(sctx, ln) }()
		// ServeListener announces before it waits; the "http api listening" line comes first.
		for i := 0; !strings.Contains(logs.String(), "http api listening"); i++ {
			if i > 500 {
				t.Fatal("the server did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // let the announcement after it land
		return "http://" + ln.Addr().String(), stdout, logs, func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("serve: %v", err)
			}
			srv.Wait()
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// answer is what the test looks at in a response; the body is closed already.
	type answer struct {
		path    string
		status  int
		header  http.Header
		cookies []*http.Cookie
	}
	post := func(base, path string, form url.Values) answer {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return answer{path, resp.StatusCode, resp.Header, resp.Cookies()}
	}
	wantStatus := func(a answer, status int) {
		t.Helper()
		if a.status != status {
			t.Fatalf("%s = %d, want %d", a.path, a.status, status)
		}
	}

	base, stdout, logs, stop := start()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	code := strings.TrimSpace(string(b))
	if len(code) != 12 || code == "STALESTALE12" {
		t.Fatalf("setup-code file holds %q: not a new code", code)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("setup-code file mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if !strings.Contains(stdout.String(), code) {
		t.Errorf("stdout lacks the code:\n%s", stdout.String())
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), code) {
		t.Errorf("no WARN log line with the code:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "set-password") || strings.Contains(stdout.String(), "set-password") {
		t.Errorf("the announcement names a command:\n%s", logs.String())
	}

	// Before a password exists only GET /setup and the step-1 post answer without a session.
	for _, p := range []string{"/setup/0", "/setup/2", "/setup/3", "/setup/4", "/setup/5", "/setup/6", "/setup/7",
		"/setup/1/test", "/setup/2/test", "/setup/3/test", "/api/auth/logout", "/settings"} {
		wantStatus(post(base, p, url.Values{"setup_code": {code}}), http.StatusUnauthorized)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/setup", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /setup = %d, want 200", resp.StatusCode)
	}

	pw := url.Values{"password": {"hunter22hunter"}, "password_again": {"hunter22hunter"}}
	with := func(c string) url.Values {
		f := url.Values{"setup_code": {c}}
		for k, v := range pw {
			f[k] = v
		}
		return f
	}
	// No code and a wrong code: 403, counted towards the lockout, then 429 even for the right one.
	wantStatus(post(base, "/setup/1", pw), http.StatusForbidden)
	for range cfg.Auth.LoginMaxFailures - 1 {
		wantStatus(post(base, "/setup/1", with("WRONGWRONG12")), http.StatusForbidden)
	}
	locked := post(base, "/setup/1", with(code))
	wantStatus(locked, http.StatusTooManyRequests)
	if locked.header.Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	if _, err := st.AdminPasswordHash(ctx); err == nil {
		t.Fatal("a password was set without the right code")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the setup-code file went away early: %v", err)
	}

	// After the lockout the right code sets the password, signs in and is spent.
	advance(time.Hour)
	set := post(base, "/setup/1", with(code))
	wantStatus(set, http.StatusSeeOther)
	signedIn := false
	for _, c := range set.cookies {
		signedIn = signedIn || (c.Name == sessionCookie && c.Value != "")
	}
	if !signedIn {
		t.Error("no session cookie after the password was set")
	}
	if _, err := st.AdminPasswordHash(ctx); err != nil {
		t.Fatalf("no password after the right code: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the setup-code file is still there: %v", err)
	}
	wantStatus(post(base, "/setup/1", url.Values{"setup_code": {code}, "password": {"takeover-pw"},
		"password_again": {"takeover-pw"}}), http.StatusConflict)
	stop()

	// A start with a password stored makes no code and removes a leftover file.
	if err := os.WriteFile(file, []byte(code+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, stdout, logs, stop = start()
	defer stop()
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a leftover setup-code file survived the start: %v", err)
	}
	if stdout.String() != "" || strings.Contains(logs.String(), "setup code") {
		t.Errorf("a code was announced with a password set:\nstdout: %s\nlog: %s", stdout.String(), logs.String())
	}
	wantStatus(post(base, "/setup/1", url.Values{"setup_code": {code}, "password": {"takeover-pw"},
		"password_again": {"takeover-pw"}}), http.StatusConflict)
}

// Step 3 starts with the choice of the client: the built-in one is preselected on a
// fresh install, and choosing it stores the embedded client and completes the step. Choosing
// qBittorrent shows the download-client card, and the step waits until its test has passed.
func TestSetupClientChoice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if err := e.st.DeleteSetting(ctx, setup.Setting); err != nil { // not set up yet
		t.Fatal(err)
	}
	status := doctor.Fail
	e.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: status, Detail: "login"}}}
	}
	const done = `3. Download client</strong> <span class="badge ok">done</span>`
	const card = `action="/setup/3/card#c-qbittorrent"`
	clientMissing := func() bool {
		t.Helper()
		st, err := e.srv.wizardStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(st.Missing, setup.Client)
	}

	page := e.page("GET", "/setup?step=3", nil, 200).Body.String()
	if !strings.Contains(page, `value="embedded" checked`) || !strings.Contains(page, `value="qbittorrent">`) {
		t.Errorf("step 3 does not offer both clients with the built-in one preselected:\n%s", page)
	}
	if strings.Contains(page, card) || strings.Contains(page, done) || !clientMissing() {
		t.Errorf("a fresh step 3 is done or shows a card:\n%s", page)
	}

	// qBittorrent: its card, a failed test leaves the step open, a passed one completes it.
	loc := e.post("/setup/3", url.Values{"client": {"qbittorrent"}})
	if !strings.Contains(loc, "step=3") || !strings.Contains(loc, "client=qbittorrent") {
		t.Fatalf("choosing qBittorrent redirects to %q", loc)
	}
	page = e.page("GET", loc, nil, 200).Body.String()
	if !strings.Contains(page, `value="qbittorrent" checked`) || !strings.Contains(page, card) ||
		!strings.Contains(page, `name="return" value="/setup?step=3"`) {
		t.Errorf("step 3 with qBittorrent chosen shows no card:\n%s", page)
	}
	form := url.Values{"group": {"qbittorrent"}, "qbittorrent_url": {"http://10.0.0.7:8080"}}
	loc = e.post("/setup/3/card", form)
	if wizardStep(loc) != "3" {
		t.Fatalf("a saved card redirects to %q", loc)
	}
	page = e.page("GET", loc, nil, 200).Body.String()
	if !strings.Contains(page, `id="step-3"`) || !strings.Contains(page, `class="alert bad" role="alert"`) || !clientMissing() {
		t.Errorf("a failed test completes the step or is not shown:\n%s", page)
	}
	status = doctor.Pass
	page = e.page("GET", e.post("/setup/3/card", form), nil, 200).Body.String()
	if !strings.Contains(page, "The test passed") || !strings.Contains(page, done) || clientMissing() {
		t.Errorf("a passed test does not complete the step:\n%s", page)
	}

	// Built-in: stored as the client, the step is done without a test, nothing to connect.
	if loc := e.post("/setup/3", url.Values{"client": {"embedded"}}); wizardStep(loc) != "3" {
		t.Errorf("choosing the built-in client redirects to %q", loc)
	}
	if typ, _ := e.srv.effective(ctx).Client["type"].(string); typ != "embedded" {
		t.Errorf("client setting %+v", e.srv.effective(ctx).Client)
	}
	page = e.page("GET", "/setup?step=3", nil, 200).Body.String()
	if !strings.Contains(page, `value="embedded" checked`) || !strings.Contains(page, done) || strings.Contains(page, card) || clientMissing() {
		t.Errorf("the built-in client does not complete the step:\n%s", page)
	}

	// Back to qBittorrent: [client] is removed again; a frozen client is not offered.
	e.post("/setup/3", url.Values{"client": {"qbittorrent"}})
	if c := e.srv.effective(ctx).Client; c != nil {
		t.Errorf("client setting after choosing qBittorrent: %+v", c)
	}
	if loc := e.post("/setup/3", url.Values{"client": {"transmission"}}); !strings.Contains(loc, "err=") {
		t.Errorf("a frozen client is accepted: %q", loc)
	}
}

// Step 3 has one way forward: the choice saves on change (no button but the one in
// noscript), "Save and test" of the card is the one primary button until its test passed, then
// Continue is a primary button as well, and the card's save answers inside the wizard,
// refused or saved.
func TestSetupStep3OneWayForward(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: doctor.Pass, Detail: "login"}}}
	}
	primary := regexp.MustCompile(`<(?:button|a)\b[^>]*\bclass="[^"]*\bprimary\b[^"]*"[^>]*>([^<]*)<`)
	noscript := regexp.MustCompile(`(?s)<noscript>.*?</noscript>`)
	cont := regexp.MustCompile(`<a class="btn primary" href="/setup\?step=4" data-continue>Continue with the library folder</a>`)

	// Choosing qBittorrent stores it and answers with the step and its card.
	loc := e.post("/setup/3", url.Values{"client": {"qbittorrent"}})
	if wizardStep(loc) != "3" {
		t.Fatalf("choosing qBittorrent redirects to %q", loc)
	}
	if c := e.srv.effective(ctx).Client; c != nil {
		t.Errorf("client setting after choosing qBittorrent: %+v", c)
	}
	page := e.page("GET", loc, nil, 200).Body.String()
	main := mainOf(t, page)
	if m := primary.FindAllStringSubmatch(main, -1); len(m) != 1 || m[0][1] != "Save and test" {
		t.Errorf("step 3 with qBittorrent has the primary buttons %q:\n%s", m, main)
	}
	if !strings.Contains(main, `hx-trigger="change"`) || !strings.Contains(main, `action="/setup/3/card#c-qbittorrent"`) {
		t.Errorf("the choice does not save on change or the card does not post to the wizard:\n%s", main)
	}
	if strings.Contains(noscript.ReplaceAllString(page, ""), "Use the chosen client") || !strings.Contains(page, "Use the chosen client") {
		t.Errorf("the choice button is shown with scripts or missing without them:\n%s", main)
	}
	if cont.MatchString(main) || !strings.Contains(main, `id="setup-wait"`) {
		t.Errorf("step 3 offers Continue before the client's test passed:\n%s", main)
	}

	// A refused save stays in the wizard with what was typed, marked at its field.
	rec := e.page("POST", "/setup/3/card", url.Values{"group": {"qbittorrent"}, "qbittorrent_url": {"not a url"}}, 200)
	if l := rec.Header().Get("Location"); strings.Contains(l, "/settings/") {
		t.Errorf("a refused save points to %q", l)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<nav aria-label="Setup steps">`) || !strings.Contains(body, `id="step-3"`) {
		t.Errorf("a refused save leaves the wizard:\n%s", body)
	}
	wantMarked(t, body, "qbittorrent_url", "not a url")

	// A saved card redirects to the step.
	loc = e.post("/setup/3/card", url.Values{"group": {"qbittorrent"}, "qbittorrent_url": {"http://10.0.0.7:8080"}})
	if !strings.HasPrefix(loc, "/setup?") || wizardStep(loc) != "3" {
		t.Errorf("a saved card redirects to %q", loc)
	}
	if got := e.srv.effective(ctx).QBittorrent.URL; got != "http://10.0.0.7:8080" {
		t.Errorf("qBittorrent address %q", got)
	}
	if main = mainOf(t, e.page("GET", loc, nil, 200).Body.String()); !cont.MatchString(main) {
		t.Errorf("step 3 offers no Continue after the client's test passed:\n%s", main)
	}

	// Changing to the built-in client stores it and shows the step without a card; Continue
	// is then the step's one primary button.
	loc = e.post("/setup/3", url.Values{"client": {"embedded"}})
	if typ, _ := e.srv.effective(ctx).Client["type"].(string); typ != "embedded" || wizardStep(loc) != "3" {
		t.Errorf("choosing the built-in client: %+v, redirect %q", e.srv.effective(ctx).Client, loc)
	}
	main = mainOf(t, e.page("GET", loc, nil, 200).Body.String())
	if strings.Contains(main, "/setup/3/card") || !strings.Contains(main, `value="embedded" checked`) {
		t.Errorf("the built-in client shows a card:\n%s", main)
	}
	if m := primary.FindAllStringSubmatch(main, -1); len(m) != 1 || m[0][1] != "Continue with the library folder" {
		t.Errorf("step 3 with the built-in client has the primary buttons %q", m)
	}

	// And back: qBittorrent's card again.
	loc = e.post("/setup/3", url.Values{"client": {"qbittorrent"}})
	if main = mainOf(t, e.page("GET", loc, nil, 200).Body.String()); !strings.Contains(main, `action="/setup/3/card#c-qbittorrent"`) {
		t.Errorf("choosing qBittorrent again shows no card:\n%s", main)
	}
}

// Step 6 offers a Restart while a restart setting waits, and only then: choosing another
// download client in step 3 is one (the client is built at start).
func TestSetupFinishRestart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Restart = func() {}
	const text = "The download client you chose starts after a restart."
	const button = `action="/api/restart"`
	page := e.page("GET", "/setup?step=6", nil, 200).Body.String()
	if strings.Contains(page, button) || strings.Contains(page, text) || !strings.Contains(page, "<h2>6. First preview</h2>") {
		t.Errorf("step 6 offers a restart with nothing pending:\n%s", page)
	}
	if loc := e.post("/setup/3", url.Values{"client": {"embedded"}}); wizardStep(loc) != "3" {
		t.Fatalf("choosing the built-in client redirects to %q", loc)
	}
	page = e.page("GET", "/setup?step=6", nil, 200).Body.String()
	if !strings.Contains(page, button) || !strings.Contains(page, `id="restart-button"`) || !strings.Contains(page, text) {
		t.Errorf("step 6 after choosing another client has no Restart:\n%s", page)
	}
}

// Step 2 is the AniList card of Settings, Lists, its forms coming back to the step: with
// an address, the card's Save stores the client id and secret, Connect with AniList is then
// offered, and the callback comes back to step 2 with the account shown and Continue.
func TestSetupStep2ConnectAniList(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	e.cfg.BaseURL = "https://anime.lan"
	f.codes["goodcode"] = "tok-from-code"
	f.users["tok-from-code"] = "codeuser"

	body := mainOf(t, e.page("GET", "/setup?step=2", nil, 200).Body.String())
	for _, w := range []string{`id="c-anilist"`, `action="/settings/anilist#c-anilist"`, "https://anime.lan" + anilist.CallbackPath,
		`name="return" value="/setup?step=2"`, `name="anilist_token"`, `name="anilist_client_secret"`} {
		if !strings.Contains(body, w) {
			t.Errorf("step 2 lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, `id="anilist-paste"`) || strings.Contains(body, `action="/setup/2"`) {
		t.Errorf("step 2 keeps a form of its own:\n%s", body)
	}

	// The card's Save stores the id and secret and comes back to the step, which offers Connect.
	if loc := e.post("/settings/anilist", url.Values{"anilist_client_id": {"123"}, "anilist_client_secret": {"s3cret"},
		"return": {"/setup?step=2"}}); wizardStep(loc) != "2" {
		t.Fatalf("the card's Save redirects to %q", loc)
	}
	if got, _ := e.srv.secretValue(context.Background(), "anilist.client_secret"); got != "s3cret" || e.srv.effective(context.Background()).AniList.ClientID != "123" {
		t.Fatalf("client id %q, secret stored %v", e.srv.effective(context.Background()).AniList.ClientID, got != "")
	}
	if body = e.page("GET", "/setup?step=2", nil, 200).Body.String(); !strings.Contains(body, `action="/settings/anilist/connect"`) {
		t.Fatalf("step 2 offers no Connect with AniList:\n%s", mainOf(t, body))
	}
	rec := e.page("POST", "/settings/anilist/connect", url.Values{"return": {"/setup?step=2"}}, http.StatusSeeOther)
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || u.Host != "anilist.co" || u.Query().Get("redirect_uri") != "https://anime.lan"+anilist.CallbackPath {
		t.Fatalf("connect redirects to %q", rec.Header().Get("Location"))
	}

	// The callback with the valid state returns to step 2; the token never goes on a URL.
	loc := e.page("GET", anilist.CallbackPath+"?code=goodcode&state="+u.Query().Get("state"), nil, http.StatusSeeOther).Header().Get("Location")
	if wizardStep(loc) != "2" || !strings.Contains(loc, "Connected+as+codeuser") || strings.Contains(loc, "tok-from-code") {
		t.Fatalf("callback redirects to %q", loc)
	}
	body = mainOf(t, e.page("GET", "/setup?step=2", nil, 200).Body.String())
	if !strings.Contains(body, "<dd>codeuser") || !strings.Contains(body, `href="/setup?step=3" data-continue>Continue</a>`) {
		t.Errorf("step 2 does not show the account or Continue:\n%s", body)
	}

	// A forged state goes back to step 2 as well (the stored state says where), with an error.
	e.page("POST", "/settings/anilist/connect", url.Values{"return": {"/setup?step=2"}}, http.StatusSeeOther)
	if loc := e.page("GET", anilist.CallbackPath+"?code=goodcode&state=forged", nil, http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "2" || !strings.Contains(loc, "err=") {
		t.Errorf("forged state redirects to %q", loc)
	}
}

// Step 2 without a passed list test offers no Continue but one sentence. A pasted token
// AniList refuses on the card stays on step 2, marked, with nothing stored; one it accepts
// comes back to step 2 with the account and Continue. Step 2 has no post of its own.
func TestSetupStep2PasteFallback(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	const cont = `<a class="btn primary" href="/setup?step=3" data-continue>Continue</a>`
	body := mainOf(t, e.page("GET", "/setup?step=2", nil, 200).Body.String())
	if strings.Contains(body, cont) || !strings.Contains(body, `id="setup-wait"`) || inputTag(body, "anilist_token") == "" {
		t.Errorf("step 2 before a list passed:\n%s", body)
	}

	paste := func(token string) url.Values {
		return url.Values{"anilist_client_id": {"123"}, "anilist_token": {token}, "return": {"/setup?step=2"}}
	}
	body = e.page("POST", "/settings/anilist", paste("nope"), 200).Body.String()
	wantMarked(t, body, "anilist_token", "")
	if main := mainOf(t, body); !strings.Contains(main, `id="step-2"`) || strings.Contains(main, cont) ||
		!strings.Contains(inputTag(main, "anilist_client_id"), `value="123"`) || strings.Contains(inputTag(main, "anilist_token"), "value=") {
		t.Errorf("rejected token:\n%s", main)
	}
	if _, err := anilist.LoadToken(context.Background(), e.vault); err == nil {
		t.Fatal("a rejected token was stored")
	}
	if id := e.srv.effective(context.Background()).AniList.ClientID; id != "" {
		t.Errorf("a rejected paste stored the client id %q", id)
	}

	f.users["tok-ok"] = "maxanime"
	loc := e.post("/settings/anilist", paste("tok-ok"))
	if wizardStep(loc) != "2" || !strings.Contains(loc, "Connected+as+maxanime") {
		t.Errorf("paste redirects to %q", loc)
	}
	if body := mainOf(t, e.page("GET", loc, nil, 200).Body.String()); !strings.Contains(body, "<dd>maxanime") || !strings.Contains(body, cont) {
		t.Errorf("step 2 after the paste:\n%s", body)
	}
	e.page("POST", "/setup/2", url.Values{}, http.StatusNotFound)
}

// wizardStep is the step a redirect goes to, "" when it does not go to the wizard.
func wizardStep(loc string) string {
	u, err := url.Parse(loc)
	if err != nil || u.Path != "/setup" {
		return ""
	}
	return u.Query().Get("step")
}

// readyWizard makes newEnv's instance pass the wizard's steps but the download client's: an AniList token whose check passed, a library folder, step 5 saved in approve mode,
// and a first preview that finished.
func readyWizard(t *testing.T, e *env) {
	t.Helper()
	e.cfg.LibraryRoot = t.TempDir()
	e.cfg.AniList.Token = config.Secret("tok")
	e.srv.noteAniList(nil)
	if loc := e.post("/setup/5", url.Values{"preset": {"all_missing"}, "mode": {"approve"}}); wizardStep(loc) != "6" {
		t.Fatalf("step 5 redirects to %q", loc)
	}
	if loc := e.post("/plan/preview", url.Values{"return": {"/setup?step=6"}}); wizardStep(loc) != "6" {
		t.Fatalf("the preview redirects to %q", loc)
	}
	e.srv.Wait()
	if j := e.srv.planStatus(); !j.previewPassed() {
		t.Fatalf("the preview did not pass: %+v", j)
	}
}

// A fresh install from step 1 to a finished setup with the built-in client and a pasted
// AniList token. On the way, step 6 refuses to finish while a step is open, naming
// it; once all passed, a failed preview shows its error and keeps Finish disabled, a passed one
// enables it.
func TestSetupWalkthroughBuiltInClient(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, f, _, library := freshWizard(t)
	srv := w.srv
	const finish = `type="submit" disabled>Finish setup</button>`
	refused := func(missing string) {
		t.Helper()
		page := w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String()
		if !strings.Contains(page, finish) || !strings.Contains(page, missing) {
			t.Errorf("step 6 with %s missing:\n%s", missing, page)
		}
		body := w.want(w.do("POST", "/setup/6", url.Values{}), http.StatusConflict).Body.String()
		if !strings.Contains(body, "Still missing") || !strings.Contains(body, missing) {
			t.Errorf("refused finish says:\n%s", body)
		}
	}

	// Step 1: the setup code and the password.
	w.want(w.do("GET", "/setup", nil), 200)
	w.signIn()

	// Nothing but the admin is in place: finish is refused.
	refused("your anime list")
	if at, _ := srv.setup.Latched(ctx); at {
		t.Fatal("a refused finish latched the setup")
	}

	// Step 2: the pasted token on the AniList card; Continue once AniList accepted it.
	page := w.want(w.do("GET", "/setup?step=2", nil), 200).Body.String()
	if !strings.Contains(page, `/static/unsaved.js`) || strings.Contains(page, `data-continue>Continue</a>`) {
		t.Errorf("step 2 before the paste:\n%s", mainOf(t, page))
	}
	f.users["tok-ok"] = "maxanime"
	if loc := w.want(w.do("POST", "/settings/anilist", url.Values{"anilist_client_id": {"123"}, "anilist_token": {"tok-ok"}, "return": {"/setup?step=2"}}),
		http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "2" || !strings.Contains(loc, "Connected+as+maxanime") {
		t.Fatalf("paste redirects to %q", loc)
	}
	if page := w.want(w.do("GET", "/setup?step=2", nil), 200).Body.String(); !strings.Contains(page, `href="/setup?step=3" data-continue>Continue</a>`) {
		t.Fatalf("step 2 after the paste offers no Continue:\n%s", mainOf(t, page))
	}
	refused("a download client")

	// Step 3: the built-in client needs no test; step 4: the library folder.
	if loc := w.want(w.do("POST", "/setup/3", url.Values{"client": {"embedded"}}), http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "3" {
		t.Fatalf("step 3 redirects to %q", loc)
	}
	if page := w.want(w.do("GET", "/setup?step=3", nil), 200).Body.String(); !strings.Contains(page, `<a class="btn primary" href="/setup?step=4" data-continue>`) {
		t.Errorf("step 3 with the built-in client offers no Continue:\n%s", mainOf(t, page))
	}
	refused("the library folder")
	if loc := w.want(w.do("POST", "/setup/4", url.Values{"library_root": {library}}), http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "5" {
		t.Fatalf("step 4 redirects to %q", loc)
	}
	refused("what to download")

	// Step 5, then step 6 with every step passed: Finish waits for a first preview.
	w.want(w.do("POST", "/setup/5", url.Values{"preset": {"all_missing"}, "mode": {"approve"}}), http.StatusSeeOther)
	page = w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String()
	if !strings.Contains(page, finish) || strings.Contains(page, "Still missing") || !strings.Contains(page, `id="setup-finish-wait"`) {
		t.Errorf("step 6 before a preview:\n%s", mainOf(t, page))
	}

	// A preview that fails shows its error and keeps Finish disabled.
	w.run.mu.Lock()
	w.run.err = errors.New("the release source did not answer")
	w.run.mu.Unlock()
	w.want(w.do("POST", "/plan/preview", url.Values{"return": {"/setup?step=6"}}), http.StatusSeeOther)
	srv.Wait()
	page = mainOf(t, w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String())
	if !strings.Contains(page, "The preview could not run: the release source did not answer") || !strings.Contains(page, finish) {
		t.Errorf("step 6 after a failed preview:\n%s", page)
	}
	w.want(w.do("POST", "/setup/6", url.Values{}), http.StatusConflict)

	// One that finishes enables it.
	w.run.mu.Lock()
	w.run.err = nil
	w.run.mu.Unlock()
	w.want(w.do("POST", "/plan/preview", url.Values{"return": {"/setup?step=6"}}), http.StatusSeeOther)
	srv.Wait()
	page = mainOf(t, w.want(w.do("GET", "/setup?step=6", nil), 200).Body.String())
	if strings.Contains(page, finish) || !strings.Contains(page, `type="submit">Finish setup</button>`) || !strings.Contains(page, "Run the preview again") {
		t.Errorf("step 6 after a preview:\n%s", page)
	}
	loc := w.want(w.do("POST", "/setup/6", url.Values{}), http.StatusSeeOther).Header().Get("Location")
	if !strings.HasPrefix(loc, "/?") || !strings.Contains(loc, "Setup+is+done") {
		t.Errorf("finish redirects to %q", loc)
	}
	if got := srv.effective(ctx).EffectiveMode(); got != config.ModeApprove {
		t.Errorf("mode %q", got)
	}
	if typ, _ := srv.effective(ctx).Client["type"].(string); typ != "embedded" {
		t.Errorf("client %+v", srv.effective(ctx).Client)
	}
	if at, _ := srv.setup.Latched(ctx); !at {
		t.Error("setup was not latched")
	}
	if st := w.setupStatus(); !st.Complete {
		t.Errorf("setup status %+v", st)
	}
	dash := w.want(w.do("GET", "/", nil), 200).Body.String()
	if strings.Contains(dash, "Finish setup") {
		t.Errorf("the dashboard still asks to finish the setup:\n%s", dash)
	}
	// A dry run chosen on a revisit stays selected.
	w.want(w.do("POST", "/setup/5", url.Values{"preset": {"all_missing"}, "mode": {"dry_run"}}), http.StatusSeeOther)
	if page := w.want(w.do("GET", "/setup?step=5", nil), 200).Body.String(); !strings.Contains(page, `value="dry_run" checked`) ||
		srv.effective(ctx).EffectiveMode() != config.ModeDryRun {
		t.Errorf("step 5 after choosing a dry run:\n%s", mainOf(t, page))
	}
	if js := w.want(w.do("GET", "/static/unsaved.js", nil), 200).Body.String(); !strings.Contains(js, "data-continue") || !strings.Contains(js, "defaultValue") {
		t.Errorf("unsaved.js:\n%s", js)
	}
}

// A card the wizard embeds has one Save, which stores what was typed and tests.
func TestSetupCardOneSave(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	e.cfg.Lists = []map[string]any{{"type": "anilist", "name": "work", "url": f.srv.URL + "/graphql"}}
	page := e.page("GET", "/setup?step=2", nil, 200).Body.String()
	if n := strings.Count(page, `action="/setup/2/card`); n != 1 {
		t.Fatalf("%d card forms on step 2:\n%s", n, page)
	}
	// The AniList card keeps its own form, as on Settings, Lists.
	if !strings.Contains(page, `id="c-anilist"`) || !strings.Contains(page, `action="/settings/anilist#c-anilist"`) {
		t.Errorf("step 2 lacks the AniList card's form:\n%s", mainOf(t, page))
	}
	_, card, _ := strings.Cut(page, `<section class="panel" id="c-lists-work">`)
	card, _, _ = strings.Cut(card, "</section>")
	if strings.Count(card, ">Save") != 1 || !strings.Contains(card, `action="/setup/2/card`) || strings.Contains(card, "oauth/paste") ||
		strings.Contains(card, "/settings/connections/test/") || strings.Contains(card, `action="/settings/credentials/lists.work.client_secret"`) {
		t.Errorf("the card has more than one Save or a test of its own:\n%s", card)
	}
	for _, want := range []string{`name="group" value="lists.work"`, `name="lists.work.token"`, `name="lists.work.client_secret"`} {
		if !strings.Contains(card, want) {
			t.Errorf("the card's form lacks %q", want)
		}
	}

	// The token is in place; the one Save stores the secret typed and tests the account.
	ctx := context.Background()
	if err := e.vault.Set(ctx, "lists.work.token", "work-tok", "test"); err != nil {
		t.Fatal(err)
	}
	f.users["work-tok"] = "workuser"
	body := e.page("POST", "/setup/2/card", url.Values{"group": {"lists.work"}, "lists.work.client_secret": {"s3cret"}}, 200).Body.String()
	if !strings.Contains(body, `id="step-2"`) || !strings.Contains(body, `<div id="test-c-lists-work" aria-live="polite">
  <p class="alert ok">`) || !strings.Contains(body, "The test passed.") {
		t.Errorf("save and test:\n%s", body)
	}
	if v, _ := e.srv.secretValue(ctx, "lists.work.client_secret"); v != "s3cret" {
		t.Errorf("client secret %q", v)
	}
	if v, _ := e.srv.secretValue(ctx, "lists.work.token"); v != "work-tok" {
		t.Errorf("an empty field changed the token to %q", v)
	}
	e.page("POST", "/setup/2/card", url.Values{"group": {"nope"}}, http.StatusNotFound)
}

// inputTag is the <input> of the page named name, "" when there is none.
func inputTag(body, name string) string {
	return regexp.MustCompile(`<input[^>]*\bname="` + regexp.QuoteMeta(name) + `"[^>]*>`).FindString(body)
}

// wantMarked checks that the input name holds value, is marked invalid and points at its
// message (docs/UI.md, Form errors).
func wantMarked(t *testing.T, body, name, value string) {
	t.Helper()
	in := inputTag(body, name)
	if in == "" {
		t.Fatalf("no input %q:\n%s", name, body)
	}
	if value != "" && !strings.Contains(in, `value="`+value+`"`) {
		t.Errorf("%s lost its value %q: %s", name, value, in)
	}
	if !strings.Contains(in, `aria-invalid="true"`) || !strings.Contains(in, `aria-describedby="err-`+name+`"`) {
		t.Errorf("%s is not marked: %s", name, in)
	}
	if !strings.Contains(body, `id="err-`+name+`"`) {
		t.Errorf("no message with id err-%s", name)
	}
	for _, key := range []string{"base_url:", "library_root:", "per_day:", "run_caps"} {
		if strings.Contains(body, key) {
			t.Errorf("the page names the setting key %q", key)
		}
	}
}

// A refused wizard step shows the step again (200) with what was typed and the error at its
// field. The first password never comes back, the setup code only after a right one.
func TestSetupRefusalsKeepInput(t *testing.T) {
	t.Parallel()
	w, f, _, library := freshWizard(t)
	ctx := context.Background()
	w.want(w.do("GET", "/setup", nil), 200)
	code := w.srv.setupCode
	pw := func(code, a, b string) url.Values {
		return url.Values{"setup_code": {code}, "password": {a}, "password_again": {b}, "base_url": {"http://anime.lan:8085"}}
	}

	// A wrong code: 403 (and counted), the code field marked and empty, nothing echoed.
	body := w.want(w.do("POST", "/setup/1", pw("WRONGWRONG12", "hunter22hunter", "hunter22hunter")), http.StatusForbidden).Body.String()
	wantMarked(t, body, "setup_code", "")
	if in := inputTag(body, "setup_code"); strings.Contains(in, "WRONGWRONG12") || strings.Contains(in, code) {
		t.Errorf("a wrong code came back: %s", in)
	}
	// The two passwords differ: the right code stays, no password is echoed, "Password again" is marked.
	body = w.want(w.do("POST", "/setup/1", pw(code, "hunter22hunter", "different-pw")), 200).Body.String()
	wantMarked(t, body, "password_again", "")
	if in := inputTag(body, "setup_code"); !strings.Contains(in, `value="`+code+`"`) || strings.Contains(in, "aria-invalid") {
		t.Errorf("the setup code field: %s", in)
	}
	for _, name := range []string{"password", "password_again"} {
		if in := inputTag(body, name); strings.Contains(in, "value=") {
			t.Errorf("%s was echoed: %s", name, in)
		}
	}
	if strings.Contains(body, "hunter22hunter") || strings.Contains(body, "different-pw") {
		t.Error("a password is in the page")
	}
	if !strings.Contains(body, `value="http://anime.lan:8085"`) {
		t.Error("the address was lost")
	}
	// Too short: marked at "Password".
	body = w.want(w.do("POST", "/setup/1", pw(code, "short", "short")), 200).Body.String()
	wantMarked(t, body, "password", "")
	if _, err := w.srv.o.Store.AdminPasswordHash(ctx); err == nil {
		t.Fatal("a password was stored by a refused save")
	}

	// A right code and password with an invalid address: the password is set and the browser is
	// signed in, the page keeps the address and carries the new session's CSRF token.
	bad := pw(code, "hunter22hunter", "hunter22hunter")
	bad.Set("base_url", "not an address")
	rec := w.want(w.do("POST", "/setup/1", bad), 200)
	wantMarked(t, rec.Body.String(), "base_url", "not an address")
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			w.cookie = c
		}
	}
	if w.cookie == nil {
		t.Fatal("no session after the password was set")
	}
	var sess struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(w.want(w.do("GET", "/api/auth/session", nil), 200).Body.Bytes(), &sess)
	w.csrf = sess.CSRF
	if w.csrf == "" || !strings.Contains(rec.Body.String(), `name="csrf_token" value="`+w.csrf+`"`) {
		t.Errorf("the page lacks the new session's CSRF token %q", w.csrf)
	}
	// A signed-in step 1: an invalid address again, then a valid one.
	wantMarked(t, w.want(w.do("POST", "/setup/1", url.Values{"base_url": {"ftp://x"}}), 200).Body.String(), "base_url", "ftp://x")
	if loc := w.want(w.do("POST", "/setup/1", url.Values{"base_url": {"http://anime.lan:8085"}}), http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "2" {
		t.Errorf("step 1 redirects to %q", loc)
	}

	// Step 2 (the AniList card, posted from the step): a refused token keeps the client id and
	// stays on the step, the token is marked and not echoed.
	body = w.want(w.do("POST", "/settings/anilist", url.Values{"anilist_client_id": {"123456"}, "anilist_token": {"nope"}, "return": {"/setup?step=2"}}), 200).Body.String()
	wantMarked(t, body, "anilist_token", "")
	if !strings.Contains(body, `id="step-2"`) || !strings.Contains(inputTag(body, "anilist_client_id"), `value="123456"`) || strings.Contains(inputTag(body, "anilist_token"), "value=") {
		t.Errorf("step 2 inputs: %s / %s", inputTag(body, "anilist_client_id"), inputTag(body, "anilist_token"))
	}
	f.users["tok-ok"] = "maxanime"
	if loc := w.want(w.do("POST", "/settings/anilist", url.Values{"anilist_client_id": {"123456"}, "anilist_token": {"tok-ok"}, "return": {"/setup?step=2"}}),
		http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "2" {
		t.Errorf("step 2 redirects to %q", loc)
	}

	// Step 4: a missing, a relative and an empty folder keep what was typed, in every field of
	// the Folders form; a download folder that does not exist is marked at its own field.
	missing := filepath.Join(library, "nope")
	folders := func(lib, dl string) url.Values {
		return url.Values{"library_root": {lib}, "download_dir": {dl}, "archive_root": {""}}
	}
	wantMarked(t, w.want(w.do("POST", "/setup/4", folders(missing, "")), 200).Body.String(), "library_root", missing)
	wantMarked(t, w.want(w.do("POST", "/setup/4", folders("relative/dir", "")), 200).Body.String(), "library_root", "relative/dir")
	wantMarked(t, w.want(w.do("POST", "/setup/4", folders("", "")), 200).Body.String(), "library_root", "")
	body = w.want(w.do("POST", "/setup/4", folders(library, missing)), 200).Body.String()
	wantMarked(t, body, "download_dir", missing)
	if in := inputTag(body, "library_root"); !strings.Contains(in, `value="`+library+`"`) || strings.Contains(in, "aria-invalid") {
		t.Errorf("the library folder field: %s", in)
	}
	if v := w.srv.effective(ctx).LibraryRoot; v != "" {
		t.Errorf("a refused step 4 stored the library folder %q", v)
	}
	if loc := w.want(w.do("POST", "/setup/4", folders(library, "")), http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "5" {
		t.Errorf("step 4 redirects to %q", loc)
	}

	// Step 5: an invalid limit keeps what was typed and the chosen preset.
	body = w.want(w.do("POST", "/setup/5", url.Values{"preset": {"new_only"}, "per_day": {"lots"}}), 200).Body.String()
	wantMarked(t, body, "per_day", "lots")
	if !strings.Contains(inputTag(body, "preset"), `value="all_missing"`) || !regexp.MustCompile(`value="new_only" checked`).MatchString(body) {
		t.Errorf("the preset was not kept:\n%s", body)
	}
	if loc := w.want(w.do("POST", "/setup/5", url.Values{"preset": {"new_only"}, "per_day": {"10"}}), http.StatusSeeOther).Header().Get("Location"); wizardStep(loc) != "6" {
		t.Errorf("step 5 redirects to %q", loc)
	}
}

// Steps 2 to 5 render the partials their Settings pages render: the wizard is those
// forms in a fixed order, with no form of its own.
func TestSetupStepsUseSettingsPartials(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		t.Helper()
		b, err := fs.ReadFile(uiFS, "ui/templates/"+name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	partial := regexp.MustCompile(`\{\{template "([a-z]+)"`)
	wizard := read("setup.html")
	pages := map[int]string{2: "lists.html", 3: "client.html", 4: "library.html", 5: "downloads.html"}
	for step := 2; step <= 5; step++ {
		_, sec, ok := strings.Cut(wizard, "{{else if eq .Step "+strconv.Itoa(step)+"}}")
		if !ok {
			t.Fatalf("setup.html has no step %d", step)
		}
		sec, _, _ = strings.Cut(sec, "{{else")
		page := read(pages[step])
		var names []string
		for _, m := range partial.FindAllStringSubmatch(sec, -1) {
			if m[1] == "csrf" {
				continue
			}
			names = append(names, m[1])
			if !strings.Contains(page, `{{template "`+m[1]+`"`) {
				t.Errorf("step %d renders %q, which %s does not", step, m[1], pages[step])
			}
		}
		if len(names) == 0 {
			t.Errorf("step %d renders no partial of %s", step, pages[step])
		}
		// Step 3's client choice is the wizard's; steps 2, 4 and 5 post only through the partials.
		if step != 3 && strings.Contains(sec, "<input") {
			t.Errorf("step %d has an input of its own:\n%s", step, sec)
		}
	}
}

// The step list is one line; the full list waits in a closed <details>.
func TestSetupStepListCollapsed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/setup?step=3", nil, 200).Body.String())
	if !strings.Contains(body, "Step 3 of 6: Download client") {
		t.Errorf("no step line:\n%s", body)
	}
	_, list, ok := strings.Cut(body, "<details>\n    <summary>All steps</summary>")
	list, _, _ = strings.Cut(list, "</details>")
	if !ok {
		t.Fatalf("no closed step list:\n%s", body)
	}
	for _, p := range setupSteps {
		if !strings.Contains(list, strconv.Itoa(p.N)+". "+p.Title) {
			t.Errorf("the step list lacks %q", p.Title)
		}
	}
	if n := strings.Count(body, `aria-current="step"`); n != 1 || !strings.Contains(list, `<strong aria-current="step">3. Download client</strong>`) {
		t.Errorf("%d current steps, want step 3 in the list", n)
	}
}

// Step 5 shows as done once saved: with gates that differ from the config file (stored) and
// with the defaults (nothing to store).
func TestSetupStep5DoneAfterSave(t *testing.T) {
	t.Parallel()
	const done = `5. What to download</a> <span class="badge ok">done</span>`
	for _, preset := range []string{"", "keep_pace"} {
		e := newEnv(t)
		if body := e.page("GET", "/setup?step=6", nil, 200).Body.String(); strings.Contains(body, done) {
			t.Fatalf("step 5 done before it was saved:\n%s", mainOf(t, body))
		}
		loc := e.post("/setup/5", url.Values{"preset": {preset}})
		if wizardStep(loc) != "6" {
			t.Fatalf("step 5 redirects to %q", loc)
		}
		if body := e.page("GET", loc, nil, 200).Body.String(); !strings.Contains(body, done) {
			t.Errorf("preset %q: step 5 is not done after the save:\n%s", preset, mainOf(t, body))
		}
		// Back through the step list: "done" comes from what is stored, not from the URL.
		if body := e.page("GET", "/setup?step=2", nil, 200).Body.String(); !strings.Contains(body, done) {
			t.Errorf("preset %q: step 5 is not done on step 2 after the save:\n%s", preset, mainOf(t, body))
		}
	}
}

// pwOnRead is a step-1 form body that sets the admin password when the handler starts to
// read it: the request got past withAuth while no password existed.
type pwOnRead struct {
	r   *strings.Reader
	set func()
	sync.Once
}

func (b *pwOnRead) Read(p []byte) (int, error) {
	b.Do(b.set)
	return b.r.Read(p)
}

// A step-1 post that raced the first password, without session or setup code, stores
// nothing.
func TestSetupAdminRefusesAfterPasswordSet(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = "nopassword" })
	a.cfg.DataDir = t.TempDir()
	body := &pwOnRead{r: strings.NewReader(url.Values{"base_url": {"https://evil.example"}}.Encode()), set: func() {
		hash, err := HashPassword(testPassword)
		if err == nil {
			err = a.st.SetAdminPasswordHash(context.Background(), hash, a.now)
		}
		if err != nil {
			t.Error(err)
		}
	}}
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/setup/1", body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	a.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict && rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 409 or 401: %s", rec.Code, rec.Body.String())
	}
	if got := a.srv.baseURL(t.Context()); got != "" {
		t.Errorf("base_url = %q, want unchanged", got)
	}
}

// Without a session the wizard shows step 1 only, whatever ?step= says; with one every step
// .
func TestSetupStepsNeedSession(t *testing.T) {
	t.Parallel()
	lib := filepath.Join(t.TempDir(), "secret-library")
	const qbit = "http://qbit-host.example:8080"
	a := newAuthEnv(t, func(c *config.Config) {
		c.DataDir = "nopassword"
		c.LibraryRoot = lib
		c.QBittorrent.URL = qbit
	})
	a.cfg.DataDir = t.TempDir()
	vault, err := secrets.New(a.st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a.srv.o.Secrets = vault // step 2 reads the AniList secrets
	for _, step := range []string{"3", "4"} {
		rec := a.do("GET", "/setup?step="+step, "", header("Accept", "text/html"))
		a.want(rec, 200)
		body := rec.Body.String()
		if !strings.Contains(body, `aria-current="step">1. `) || !strings.Contains(body, `name="setup_code"`) {
			t.Errorf("step=%s without a session: not step 1", step)
		}
		if strings.Contains(body, lib) || strings.Contains(body, "qbit-host.example") {
			t.Errorf("step=%s without a session shows the library or the client address", step)
		}
	}

	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.st.SetAdminPasswordHash(context.Background(), hash, a.now); err != nil {
		t.Fatal(err)
	}
	c, _ := a.login()
	for i := range setupSteps {
		step := strconv.Itoa(i + 1)
		rec := a.do("GET", "/setup?step="+step, "", header("Accept", "text/html"), cookie(c))
		if rec.Code != 200 {
			t.Fatalf("step %s: status %d: %s", step, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `aria-current="step">`+step+". ") {
			t.Fatalf("?step=%s with a session shows another step", step)
		}
		switch step {
		case "3":
			if !strings.Contains(body, "qbit-host.example") {
				t.Errorf("step 3 with a session lacks the client address")
			}
		case "4":
			if !strings.Contains(body, lib) {
				t.Errorf("step 4 with a session lacks the library path")
			}
		}
	}
}
