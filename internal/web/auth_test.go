// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const testPassword = "correct horse"

type authEnv struct {
	t   *testing.T
	dir string
	st  *store.Store
	cfg *config.Config
	srv *Server
	now time.Time
}

func newAuthEnv(t *testing.T, mutate func(*config.Config)) *authEnv {
	t.Helper()
	a := &authEnv{t: t, dir: storetest.Dir(t), now: testNow}
	cfg := config.Defaults()
	if mutate != nil {
		mutate(&cfg)
	}
	a.cfg = &cfg
	a.open()
	if cfg.DataDir == "nopassword" {
		return a
	}
	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.st.SetAdminPasswordHash(context.Background(), hash, a.now); err != nil {
		t.Fatal(err)
	}
	return a
}

// open (re)opens the store and builds a server on it, like a service restart.
func (a *authEnv) open() {
	if a.st != nil {
		_ = a.st.Close()
	}
	st, err := store.Open(context.Background(), a.dir)
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = st.Close() })
	a.st = st
	vault, err := secrets.New(st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		a.t.Fatal(err)
	}
	a.srv = New(Options{Config: a.cfg, Store: st, Secrets: vault, Now: func() time.Time { return a.now }})
	a.t.Cleanup(a.srv.Wait)
}

type reqOpt func(*http.Request)

func header(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func remote(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = addr } }
func cookie(c *http.Cookie) reqOpt {
	return func(r *http.Request) {
		if c != nil {
			r.AddCookie(c)
		}
	}
}

func (a *authEnv) do(method, target, body string, opts ...reqOpt) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(a.t.Context(), method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	a.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (a *authEnv) want(rec *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	a.t.Helper()
	if rec.Code != status {
		a.t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	return rec
}

// login logs in and returns the session cookie and CSRF token.
func (a *authEnv) login(opts ...reqOpt) (*http.Cookie, string) {
	a.t.Helper()
	rec := a.do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`, opts...)
	a.want(rec, 200)
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.CSRF == "" {
		a.t.Fatalf("login answer %s (%v)", rec.Body.String(), err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c, out.CSRF
		}
	}
	a.t.Fatal("no session cookie")
	return nil, ""
}

func TestUnauthenticatedRequestsAreRefused(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/status"}, {"GET", "/api/series"}, {"PUT", "/api/settings"}, {"POST", "/api/runs"},
		{"GET", "/api/nope"}, {"POST", "/api/auth/logout"}, {"GET", "/api/auth/session"},
	} {
		if rec := a.do(c.method, c.path, ""); rec.Code != 401 {
			t.Errorf("%s %s = %d, want 401", c.method, c.path, rec.Code)
		}
	}
	a.want(a.do("GET", "/api/status", "", header("Authorization", "Bearer mmr_bogus")), 401)
	a.want(a.do("GET", "/api/status", "", cookie(&http.Cookie{Name: sessionCookie, Value: "bogus"})), 401)
	a.want(a.do("GET", "/healthz", ""), 200)

	// A browser asking for a page is sent to the login page.
	rec := a.do("GET", "/", "", header("Accept", "text/html"))
	a.want(rec, 303)
	if loc := rec.Header().Get("Location"); loc != "/login" {
		t.Errorf("redirect to %q", loc)
	}
}

func TestLoginSessionAndCookieAttributes(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 7*24*3600 {
		t.Errorf("cookie %+v", c)
	}
	if c.Secure {
		t.Error("cookie is Secure on a plain HTTP request in cookie_secure=auto")
	}
	a.want(a.do("GET", "/api/status", "", cookie(c)), 200)
	rec := a.do("GET", "/api/auth/session", "", cookie(c))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), csrf) {
		t.Errorf("session answer lacks the CSRF token: %s", rec.Body.String())
	}

	// The cookie value itself is not what is stored.
	if _, err := a.st.GetSession(context.Background(), c.Value, a.now); err == nil {
		t.Error("the session id is stored in the clear")
	}
	if _, err := a.st.GetSession(context.Background(), HashToken(c.Value), a.now); err != nil {
		t.Errorf("the hashed session id is not stored: %v", err)
	}

	a.want(a.do("POST", "/api/auth/logout", "", cookie(c), header(csrfHeader, csrf)), 204)
	a.want(a.do("GET", "/api/status", "", cookie(c)), 401)
}

func TestSecureCookie(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	if c, _ := a.login(header("X-Forwarded-Proto", "https")); c.Secure {
		t.Error("X-Forwarded-Proto made the cookie Secure")
	}
	if c, _ := a.login(func(r *http.Request) { r.TLS = &tls.ConnectionState{} }); !c.Secure {
		t.Error("cookie not Secure over TLS")
	}

	a = newAuthEnv(t, func(c *config.Config) { c.BaseURL = "https://anime.example" })
	if c, _ := a.login(); !c.Secure {
		t.Error("cookie not Secure with an https base_url")
	}
	a = newAuthEnv(t, func(c *config.Config) { c.BaseURL = "http://anime.example" })
	if c, _ := a.login(); c.Secure {
		t.Error("cookie Secure with an http base_url over plain HTTP")
	}

	a = newAuthEnv(t, func(c *config.Config) { c.Auth.CookieSecure = "always" })
	if c, _ := a.login(); !c.Secure {
		t.Error("cookie_secure=always: cookie not Secure")
	}
}

func TestSessionSurvivesRestart(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	a.open()
	a.want(a.do("GET", "/api/status", "", cookie(c)), 200)
	a.want(a.do("PUT", "/api/settings", `{"wanted_policy":"all_missing"}`, cookie(c), header(csrfHeader, csrf)), 200)
}

func TestSessionExpires(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.SessionTTL = config.Duration(time.Hour) })
	c, _ := a.login()
	a.now = a.now.Add(59 * time.Minute)
	a.want(a.do("GET", "/api/status", "", cookie(c)), 200)
	a.now = a.now.Add(2 * time.Minute)
	a.want(a.do("GET", "/api/status", "", cookie(c)), 401)
}

func TestCSRFIsEnforced(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	body := `{"wanted_policy":"all_missing"}`
	a.want(a.do("PUT", "/api/settings", body, cookie(c)), 403)
	a.want(a.do("PUT", "/api/settings", body, cookie(c), header(csrfHeader, "wrong")), 403)
	a.want(a.do("PUT", "/api/settings", body, cookie(c), header(csrfHeader, csrf)), 200)
	a.want(a.do("PUT", "/api/settings", body, cookie(c), header(csrfHeader, csrf), header("Origin", "http://evil.example")), 403)
	a.want(a.do("PUT", "/api/settings", body, cookie(c), header(csrfHeader, csrf), header("Origin", "http://example.com")), 200)
	// A form post carries the token in a field.
	form := func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	a.want(a.do("POST", "/api/auth/logout", "csrf_token=wrong", cookie(c), form), 403)
	// Reading needs no token.
	a.want(a.do("GET", "/api/settings", "", cookie(c)), 200)
}

func TestFormPostCarriesCSRFField(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	form := func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }
	a.want(a.do("POST", "/api/auth/logout", "csrf_token="+csrf, cookie(c), form), 204)
}

func TestLoginFormAndWrongPassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	form := func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }
	a.want(a.do("POST", "/api/auth/login", "password=nope", form), 401)
	a.want(a.do("POST", "/api/auth/login", "password="+testPassword, form), 200)
	a.want(a.do("POST", "/api/auth/login", `{"password":"x"}`, header("Origin", "http://evil.example")), 403)
}

func TestLoginRateLimit(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.LoginMaxFailures = 3; c.Auth.LoginWindow = config.Duration(time.Minute) })
	bad := `{"password":"wrong"}`
	for i := 0; i < 3; i++ {
		a.want(a.do("POST", "/api/auth/login", bad), 401)
	}
	rec := a.do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`)
	a.want(rec, 429) // even the right password waits
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// Another address is not affected.
	a.want(a.do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`, remote("192.0.2.9:1234")), 200)
	// The lock ends with the window.
	a.now = a.now.Add(61 * time.Second)
	a.want(a.do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`), 200)
}

func TestLoginRateLimitIgnoresForwardedFor(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.LoginMaxFailures = 2 })
	bad := `{"password":"wrong"}`
	// X-Forwarded-For is never read: a changing header does not dodge the limit, from any peer.
	for _, peer := range []string{"192.0.2.1:1234", "10.0.0.1:4000"} {
		for i, xff := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
			want := 401
			if i == 2 {
				want = 429
			}
			a.want(a.do("POST", "/api/auth/login", bad, remote(peer), header("X-Forwarded-For", xff)), want)
		}
	}
}

func TestLoginWithoutAdminPassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = "nopassword" })
	rec := a.do("POST", "/api/auth/login", `{"password":"anything"}`)
	a.want(rec, 503)
	if body := rec.Body.String(); !strings.Contains(body, "/setup") || strings.Contains(body, "set-password") {
		t.Errorf("want a hint to /setup and no command: %s", body)
	}
}

// The login page leads to the wizard while no password exists, and checks nothing.
func TestLoginPageLeadsToSetupWithoutPassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = "nopassword"; c.Auth.LoginMaxFailures = 1 })
	form := header("Content-Type", "application/x-www-form-urlencoded")
	for _, rec := range []*httptest.ResponseRecorder{
		a.do("GET", "/login", ""),
		a.do("POST", "/login", "password=wrong", form),
		a.do("POST", "/login", "password=wrong", form),
	} {
		a.want(rec, http.StatusSeeOther)
		if loc := rec.Header().Get("Location"); loc != "/setup" {
			t.Errorf("Location %q, want /setup", loc)
		}
	}
	if n := len(a.srv.auth.limit.fails); n != 0 {
		t.Errorf("%d addresses counted as failed logins, want 0", n)
	}
}

func TestLoginPageWithPassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	rec := a.do("GET", "/login", "")
	a.want(rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, `name="password"`) || strings.Contains(body, "set-password") {
		t.Errorf("want the form and no command: %s", body)
	}
	form := header("Content-Type", "application/x-www-form-urlencoded")
	rec = a.do("POST", "/login", "password=wrong", form)
	a.want(rec, http.StatusUnauthorized)
	// The wrong password is an error of the password field, not a lower-case alert.
	if body := rec.Body.String(); !strings.Contains(body, `aria-invalid="true" aria-describedby="err-password"`) ||
		!strings.Contains(body, `<span class="field-error" id="err-password">Wrong password.</span>`) || strings.Contains(body, "invalid password") {
		t.Errorf("no field error for the password: %s", mainOf(t, body))
	}
	rec = a.do("POST", "/login", "password="+url.QueryEscape(testPassword), form)
	a.want(rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("Location %q, want /", loc)
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Error("no session cookie")
	}
}

func TestLoginReturnsToTheRequestedPage(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	rec := a.do("GET", "/settings/system", "", header("Accept", "text/html"))
	a.want(rec, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	if loc != "/login?next=%2Fsettings%2Fsystem" {
		t.Fatalf("Location %q, want the login with the page", loc)
	}
	body := func(rec *httptest.ResponseRecorder, status int) string {
		a.want(rec, status)
		return rec.Body.String()
	}
	if body := body(a.do("GET", loc, ""), http.StatusOK); !strings.Contains(body, `<input type="hidden" name="next" value="/settings/system">`) {
		t.Errorf("the login form does not carry the page: %s", mainOf(t, body))
	}
	form := header("Content-Type", "application/x-www-form-urlencoded")
	pw := "password=" + url.QueryEscape(testPassword)
	for next, want := range map[string]string{
		"/settings/system":     "/settings/system",
		"//evil.example":       "/",
		"https://evil.example": "/",
		"http://evil.example":  "/",
		`/\evil.example`:       "/",
		"javascript:alert(1)":  "/",
		"%2F%2Fevil.example":   "/",
		"/\t/evil.example":     "/",
		// Percent-encoded slash after the first: a path on this server, not a host.
		"/%2Fevil.example": "/%2Fevil.example",
		"":                 "/",
	} {
		rec := a.do("POST", "/login", pw+"&next="+url.QueryEscape(next), form)
		a.want(rec, http.StatusSeeOther)
		if got := rec.Header().Get("Location"); got != want {
			t.Errorf("next %q: Location %q, want %q", next, got, want)
		}
	}
	// A refused login keeps the page, an outside one is dropped.
	if body := body(a.do("POST", "/login", "password=wrong&next=%2Fsettings%2Fsystem", form), http.StatusUnauthorized); !strings.Contains(body, `name="next" value="/settings/system"`) {
		t.Errorf("the refused login lost the page: %s", mainOf(t, body))
	}
	if body := body(a.do("GET", "/login?next=https%3A%2F%2Fevil.example", ""), http.StatusOK); strings.Contains(body, "evil.example") {
		t.Errorf("the login carries an outside address: %s", mainOf(t, body))
	}
}

func TestChangingThePasswordEndsSessions(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	if err := a.st.SetAdminPasswordHash(context.Background(), "$2a$10$x", a.now); err != nil {
		t.Fatal(err)
	}
	a.want(a.do("GET", "/api/status", "", cookie(c)), 401)
}

func TestAPITokens(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tok, hash, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, tokenPrefix) {
		t.Errorf("token %q", tok)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), "script", hash, store.ScopeAdmin, a.now); err != nil {
		t.Fatal(err)
	}
	bearer := header("Authorization", "Bearer "+tok)
	a.want(a.do("GET", "/api/status", "", bearer), 200)
	// A token needs no CSRF token.
	a.want(a.do("PUT", "/api/settings", `{"wanted_policy":"all_missing"}`, bearer), 200)
	a.want(a.do("GET", "/api/status", "", header("Authorization", "bearer "+tok)), 200)
	a.want(a.do("GET", "/api/status", "", header("Authorization", "Basic "+tok)), 401)
	ts, err := a.st.ListAPITokens(context.Background())
	if err != nil || len(ts) != 1 || ts[0].LastUsedAt == nil {
		t.Fatalf("tokens %+v (%v)", ts, err)
	}
	if err := a.st.RevokeAPIToken(context.Background(), "script"); err != nil {
		t.Fatal(err)
	}
	a.want(a.do("GET", "/api/status", "", bearer), 401)
}

// /api/auth/session says what scope the request came in with: a token shows its own,
// and every other way in is admin.
func TestAuthSessionShowsScope(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tok, hash, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), "script", hash, store.ScopeAct, a.now); err != nil {
		t.Fatal(err)
	}
	rec := a.do("GET", "/api/auth/session", "", header("Authorization", "Bearer "+tok))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), `"scope": "act"`) {
		t.Errorf("token answer %s", rec.Body.String())
	}
	c, _ := a.login()
	rec = a.do("GET", "/api/auth/session", "", cookie(c))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), `"scope": "admin"`) {
		t.Errorf("session answer %s", rec.Body.String())
	}
}

func TestModeNone(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.Mode = config.AuthNone })
	a.want(a.do("GET", "/api/status", ""), 200)
	a.want(a.do("PUT", "/api/settings", `{"wanted_policy":"all_missing"}`), 200)
	a.want(a.do("POST", "/api/auth/login", `{"password":"x"}`), 400)
	if rec := a.do("GET", "/api/auth/session", ""); !strings.Contains(rec.Body.String(), `"scope": "admin"`) {
		t.Errorf("mode none: session %s", rec.Body.String())
	}
}

func TestHashPassword(t *testing.T) {
	t.Parallel()
	if _, err := HashPassword("short"); err == nil {
		t.Error("short password accepted")
	}
	if _, err := HashPassword(strings.Repeat("x", 73)); err == nil {
		t.Error("73-byte password accepted")
	}
	if h, err := HashPassword("long enough"); err != nil || strings.Contains(h, "long enough") {
		t.Errorf("hash %q, %v", h, err)
	}
}

// TestTokensAPI covers the three /api/tokens endpoints: list, create, delete.
func TestTokensAPI(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	admin := header("Authorization", "Bearer "+createAdmin(a, t))

	// GET /api/tokens: the admin token we just created is there.
	rec := a.do("GET", "/api/tokens", "", admin)
	a.want(rec, 200)
	var list []struct {
		Name       string  `json:"name"`
		Scope      string  `json:"scope"`
		CreatedAt  *string `json:"created_at"`
		LastUsedAt *string `json:"last_used_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "admin-token" {
		t.Errorf("expected [admin-token], got %v", list)
	}

	// POST /api/tokens: create with default scope (read).
	rec = a.do("POST", "/api/tokens", `{"name":"read-token"}`, admin)
	a.want(rec, 201)
	var created struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Name != "read-token" || created.Scope != "read" || created.Token == "" {
		t.Errorf("create answer %s", rec.Body.String())
	}
	if !strings.HasPrefix(created.Token, "mmr_") {
		t.Errorf("token prefix %q", created.Token[:min(4, len(created.Token))])
	}

	// POST /api/tokens: create with explicit scope.
	rec = a.do("POST", "/api/tokens", `{"name":"act-token","scope":"act"}`, admin)
	a.want(rec, 201)
	var created2 struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created2); err != nil {
		t.Fatal(err)
	}
	if created2.Scope != "act" {
		t.Errorf("scope %q", created2.Scope)
	}

	// POST /api/tokens: scope "read,act" → stores act.
	rec = a.do("POST", "/api/tokens", `{"name":"combo-token","scope":"read,act"}`, admin)
	a.want(rec, 201)
	var created3 struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created3); err != nil {
		t.Fatal(err)
	}
	if created3.Scope != "act" {
		t.Errorf("combo scope %q", created3.Scope)
	}

	// Duplicate name is 409.
	rec = a.do("POST", "/api/tokens", `{"name":"read-token"}`, admin)
	if rec.Code != 409 {
		t.Errorf("duplicate: %d %s", rec.Code, rec.Body.String())
	}

	// Bad names are 400.
	for _, name := range []string{"", "a b", "a\tb", "-x", strings.Repeat("a", 65)} {
		body := fmt.Sprintf(`{"name":%q}`, name)
		rec = a.do("POST", "/api/tokens", body, admin)
		if rec.Code != 400 {
			t.Errorf("name %q: %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}

	// Bad scope is 400.
	rec = a.do("POST", "/api/tokens", `{"name":"bad-scope","scope":"owner"}`, admin)
	if rec.Code != 400 {
		t.Errorf("bad scope: %d %s", rec.Code, rec.Body.String())
	}

	// GET /api/tokens: four tokens listed (admin + 3 created), oldest first.
	rec = a.do("GET", "/api/tokens", "", admin)
	a.want(rec, 200)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("expected 4 tokens, got %d", len(list))
	}
	// Verify no token value is in the list.
	body := rec.Body.String()
	if strings.Contains(body, "mmr_") {
		t.Error("token value leaked in GET /api/tokens")
	}

	// The created token authenticates with its scope.
	rec = a.do("GET", "/api/auth/session", "", header("Authorization", "Bearer "+created.Token))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), `"scope": "read"`) {
		t.Errorf("session for created token: %s", rec.Body.String())
	}

	// DELETE /api/tokens/{name}: revoke, then the token gets 401.
	rec = a.do("DELETE", "/api/tokens/read-token", "", admin)
	a.want(rec, 204)
	rec = a.do("GET", "/api/auth/session", "", header("Authorization", "Bearer "+created.Token))
	if rec.Code != 401 {
		t.Errorf("revoked token: %d %s, want 401", rec.Code, rec.Body.String())
	}

	// DELETE unknown name is 404.
	rec = a.do("DELETE", "/api/tokens/no-such-token", "", admin)
	if rec.Code != 404 {
		t.Errorf("delete unknown: %d %s, want 404", rec.Code, rec.Body.String())
	}
}

// createAdmin creates an admin-scoped token and returns its value.
func createAdmin(a *authEnv, t *testing.T) string {
	t.Helper()
	tok, hash, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), "admin-token", hash, store.ScopeAdmin, a.now); err != nil {
		t.Fatal(err)
	}
	return tok
}

// arrivedOn makes the request look received on a connection to addr, as net/http marks it.
func arrivedOn(addr string) reqOpt {
	return func(r *http.Request) {
		*r = *r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{
			IP: net.ParseIP(hostOnly(addr)), Port: 8099})))
	}
}

func hostIs(h string) reqOpt { return func(r *http.Request) { r.Host = h } }

// noneDo sends a request to the mode-none env e with Content-Type ct (none when empty).
func noneDo(e *env, method, target, body, ct string, opts ...reqOpt) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func tokenCount(e *env) int {
	e.t.Helper()
	ts, err := e.st.ListAPITokens(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	return len(ts)
}

const formCT = "application/x-www-form-urlencoded"

// TestModeNoneRefusesCrossSite: in mode none a browser's cross-origin POST is refused on
// forms and the API and changes nothing; same-origin and non-browser POSTs pass.
func TestModeNoneRefusesCrossSite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for _, h := range []reqOpt{header("Origin", "http://evil.example"), header("Sec-Fetch-Site", "cross-site")} {
		if rec := noneDo(e, "POST", "/settings/mode", "mode=approve&confirm=yes", formCT, h); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site form: %d %s", rec.Code, rec.Body)
		}
		if rec := noneDo(e, "POST", "/api/tokens", `{"name":"evil","scope":"admin"}`, "application/json", h); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site API: %d %s", rec.Code, rec.Body)
		}
	}
	if m := e.srv.effective(ctx).EffectiveMode(); m != config.ModeDryRun {
		t.Errorf("mode %q after refused posts", m)
	}
	if n := tokenCount(e); n != 0 {
		t.Errorf("%d tokens after refused posts", n)
	}

	// Same-origin (Origin matches Host, or Sec-Fetch-Site says so) and header-less pass.
	if rec := noneDo(e, "POST", "/settings/mode", "mode=approve&confirm=yes", formCT,
		header("Origin", "http://example.com")); rec.Code != http.StatusSeeOther {
		t.Errorf("same-origin form: %d %s", rec.Code, rec.Body)
	}
	if m := e.srv.effective(ctx).EffectiveMode(); m != config.ModeApprove {
		t.Errorf("mode %q after same-origin post", m)
	}
	for i, opts := range [][]reqOpt{{header("Sec-Fetch-Site", "same-origin")}, {header("Origin", "http://example.com")}, nil} {
		body := fmt.Sprintf(`{"name":"ok-%d"}`, i)
		if rec := noneDo(e, "POST", "/api/tokens", body, "application/json", opts...); rec.Code != http.StatusCreated {
			t.Errorf("POST %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

// TestModeNoneHostCheck: in mode none a Host that is not this instance is refused on every
// method (DNS rebinding); loopback, base_url, listen and the local address pass.
func TestModeNoneHostCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Listen = "192.0.2.7:8099"
	e.cfg.BaseURL = "https://anime.lan"
	on := arrivedOn("10.0.0.5")
	for _, method := range []string{"GET", "POST"} {
		rec := noneDo(e, method, "/api/tokens", `{"name":"evil"}`, "application/json", on, hostIs("evil.example:8099"))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "evil.example") ||
			!strings.Contains(rec.Body.String(), "base_url") {
			t.Errorf("%s with foreign Host: %d %s", method, rec.Code, rec.Body)
		}
	}
	if n := tokenCount(e); n != 0 {
		t.Errorf("%d tokens after a refused post", n)
	}
	for i, h := range []string{"localhost:8099", "127.0.0.1:8099", "[::1]:8099", "Anime.lan", "192.0.2.7:8099", "10.0.0.5:8099"} {
		if rec := noneDo(e, "GET", "/api/tokens", "", "", on, hostIs(h)); rec.Code != http.StatusOK {
			t.Errorf("GET Host %s: %d %s", h, rec.Code, rec.Body)
		}
		body := fmt.Sprintf(`{"name":"ok-%d"}`, i)
		if rec := noneDo(e, "POST", "/api/tokens", body, "application/json", on, hostIs(h)); rec.Code != http.StatusCreated {
			t.Errorf("POST Host %s: %d %s", h, rec.Code, rec.Body)
		}
	}
}

// TestAPIRefusesNonJSONBody: a JSON body sent as text/plain or a form (which a browser posts
// cross-site without a preflight) answers 415; no Content-Type still decodes.
func TestAPIRefusesNonJSONBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, ct := range []string{"text/plain", "text/plain;charset=UTF-8", formCT, "multipart/form-data; boundary=x"} {
		if rec := noneDo(e, "POST", "/api/tokens", `{"name":"plain"}`, ct); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: %d %s", ct, rec.Code, rec.Body)
		}
	}
	if n := tokenCount(e); n != 0 {
		t.Errorf("%d tokens after 415s", n)
	}
	for i, ct := range []string{"", "application/json; charset=utf-8"} {
		if rec := noneDo(e, "POST", "/api/tokens", fmt.Sprintf(`{"name":"j-%d"}`, i), ct); rec.Code != http.StatusCreated {
			t.Errorf("%q: %d %s", ct, rec.Code, rec.Body)
		}
	}
}

// The AniList card reads the token from the secret store: newAuthEnv has one, so these pages render under login.
func TestAuthEnvRendersConnectionCards(t *testing.T) {
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	for _, p := range []string{"/settings", "/settings/lists"} {
		a.want(a.do("GET", p, "", cookie(c)), 200)
	}
}
