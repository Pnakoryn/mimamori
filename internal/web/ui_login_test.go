// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// loginOffEnv is an authEnv in auth mode none with no admin password and an empty data folder.
func loginOffEnv(t *testing.T) *authEnv {
	t.Helper()
	a := newAuthEnv(t, func(c *config.Config) {
		c.Auth.Mode = config.AuthNone
		c.DataDir = "nopassword"
	})
	a.cfg.DataDir = t.TempDir()
	a.open()
	return a
}

func loginOnForm(pw, again string) url.Values {
	return url.Values{"password": {pw}, "password_again": {again}}
}

func noPasswordStored(t *testing.T, a *authEnv) {
	t.Helper()
	if _, err := a.st.AdminPasswordHash(t.Context()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a password is stored (%v)", err)
	}
}

func noMarker(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, LoginRequiredFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists (%v)", LoginRequiredFile, err)
	}
}

// switchOn posts "Require a login" with newPassword twice and returns the session cookie it set.
func switchOn(t *testing.T, a *authEnv) *http.Cookie {
	t.Helper()
	rec := a.uiPost("/settings/login", loginOnForm(newPassword, newPassword))
	a.want(rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, systemPath+"?") || !strings.HasSuffix(loc, "#login") ||
		!strings.Contains(loc, url.QueryEscape("The login is on. This browser is signed in; every other one has to log in.")) {
		t.Errorf("redirect %q", loc)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c
		}
	}
	t.Fatal("no session cookie after switching the login on")
	return nil
}

func TestLoginOnFromSystem(t *testing.T) {
	t.Parallel()
	a := loginOffEnv(t)
	body := mainOf(t, a.do("GET", systemPath, "", header("Accept", "text/html")).Body.String())
	for _, want := range []string{"Authentication is off: anyone who can reach this port controls the service.",
		"Require a login", `action="/settings/login"`, "8 to 72 characters.", "Set the password and require a login"} {
		if !strings.Contains(body, want) {
			t.Errorf("System in mode none lacks %q", want)
		}
	}

	sess := switchOn(t, a)
	if got := a.srv.auth.Mode(); got != config.AuthPassword {
		t.Errorf("mode %q after the switch", got)
	}
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)
	rec := a.do("GET", "/", "", header("Accept", "text/html"))
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("GET / without a session: %d %q, want a redirect to /login", rec.Code, rec.Header().Get("Location"))
	}
	if got := pageStatus(a, sess); got != http.StatusOK {
		t.Errorf("this browser's session: %d, want 200", got)
	}
	fi, err := os.Stat(filepath.Join(a.cfg.DataDir, LoginRequiredFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("marker %v %v, want a file of mode 0600", fi, err)
	}
	if got := loginStatus(a, newPassword); got != http.StatusOK {
		t.Errorf("login with the new password: %d, want 200", got)
	}
	found := false
	for _, e := range auditRows(t, a) {
		found = found || (e.Action == "auth.login_on" && e.Result == "ok")
		for _, col := range []string{e.Target, string(e.Args), e.Detail} {
			if strings.Contains(col, newPassword) {
				t.Errorf("audit row %+v holds the password", e)
			}
		}
	}
	if !found {
		t.Error("no auth.login_on audit row")
	}

	// The page now says how to switch it off, and offers no form for it.
	body = mainOf(t, a.do("GET", systemPath, "", cookie(sess)).Body.String())
	if !strings.Contains(body, "To switch the login off, delete the file <code>login-required</code>") ||
		strings.Contains(body, `action="/settings/login"`) {
		t.Errorf("System after the switch:\n%s", body)
	}
}

func TestLoginOnRefused(t *testing.T) {
	t.Parallel()
	a := loginOffEnv(t)
	for name, c := range map[string]struct {
		form  url.Values
		field string
	}{
		"different": {loginOnForm(newPassword, newPassword+"x"), "password_again"},
		"too short": {loginOnForm("1234567", "1234567"), "password"},
	} {
		rec := a.uiPost("/settings/login", c.form)
		a.want(rec, http.StatusOK)
		body := rec.Body.String()
		wantFieldError(t, body, c.field)
		if strings.Contains(body, newPassword) || strings.Contains(body, "1234567") {
			t.Errorf("%s: the page echoes a password", name)
		}
		if got := a.srv.auth.Mode(); got != config.AuthNone {
			t.Errorf("%s: mode %q", name, got)
		}
		noMarker(t, a.cfg.DataDir)
		noPasswordStored(t, a)
	}
}

func TestLoginOnIsOneWay(t *testing.T) {
	t.Parallel()
	a := loginOffEnv(t)
	c := switchOn(t, a)
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	rec := a.do("GET", "/api/auth/session", "", cookie(c))
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.CSRF == "" {
		t.Fatalf("session %d %s (%v)", rec.Code, rec.Body, err)
	}
	who := func(r *http.Request) { cookie(c)(r); r.Header.Set(csrfHeader, out.CSRF) }
	a.want(a.uiPost("/settings/login", loginOnForm("another password", "another password"), who), http.StatusConflict)
	if got := loginStatus(a, newPassword); got != http.StatusOK {
		t.Errorf("the password changed after a refused second switch: %d", got)
	}
	rec = a.do("PUT", "/api/settings", `{"auth.mode":"none"}`, who)
	if rec.Code < 400 {
		t.Errorf("PUT auth.mode: %d %s, want a refusal", rec.Code, rec.Body)
	}
	if got := a.srv.auth.Mode(); got != config.AuthPassword {
		t.Errorf("mode %q after PUT auth.mode", got)
	}
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)

	// A restart keeps it on: the marker wins over auth.mode = "none" in the file.
	a.open()
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)
}

func TestLoginOnInModePassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = t.TempDir() })
	a.want(a.uiPost("/settings/login", loginOnForm(newPassword, newPassword), uiSession(a)), http.StatusConflict)
	if got := loginStatus(a, testPassword); got != http.StatusOK {
		t.Errorf("the password changed: login %d", got)
	}
	noMarker(t, a.cfg.DataDir)
	tokens := scopeTokens(t, a)
	a.want(a.uiPost("/settings/login", loginOnForm(newPassword, newPassword), tokens[store.ScopeRead]), http.StatusForbidden)
}

func TestLoginRequiredFileAtStart(t *testing.T) {
	t.Parallel()
	a := loginOffEnv(t)
	if err := os.WriteFile(filepath.Join(a.cfg.DataDir, LoginRequiredFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.open()
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)

	// A data folder that cannot be checked (a regular file) fails closed too.
	file := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.cfg.DataDir = file
	a.open()
	if got := a.srv.auth.Mode(); got != config.AuthPassword {
		t.Errorf("mode %q with an uncheckable data folder", got)
	}
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)
}

// TestLoginOnModeNoneRace switches the login on while other requests read the mode (-race).
func TestLoginOnModeNoneRace(t *testing.T) {
	t.Parallel()
	a := loginOffEnv(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				_ = a.do("GET", "/api/status", "")
			}
		})
	}
	switchOn(t, a)
	wg.Wait()
	a.want(a.do("GET", "/api/status", ""), http.StatusUnauthorized)
}

// TestLoginOnModeNoneRefusesForeign: in mode none a cross-origin post or one with a foreign
// Host cannot switch the login on.
func TestLoginOnModeNoneRefusesForeign(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.DataDir = t.TempDir()
	form := loginOnForm(newPassword, newPassword).Encode()
	for _, opts := range [][]reqOpt{
		{header("Origin", "http://evil.example")},
		{header("Sec-Fetch-Site", "cross-site")},
		{arrivedOn("10.0.0.5"), hostIs("evil.example:8099")},
	} {
		if rec := noneDo(e, "POST", "/settings/login", form, formCT, opts...); rec.Code != http.StatusForbidden {
			t.Errorf("foreign post: %d %s", rec.Code, rec.Body)
		}
	}
	if got := e.srv.auth.Mode(); got != config.AuthNone {
		t.Errorf("mode %q after refused posts", got)
	}
	noMarker(t, e.cfg.DataDir)
	if _, err := e.st.AdminPasswordHash(t.Context()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a password is stored (%v)", err)
	}
}
