// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/backup"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const newPassword = "battery staple"

var formHdr = header("Content-Type", formCT)

// postPassword posts the "Change password" form with session c.
func postPassword(a *authEnv, c *http.Cookie, csrf, current, pw, again string) *httptest.ResponseRecorder {
	body := url.Values{"csrf_token": {csrf}, "current_password": {current}, "password": {pw}, "password_again": {again}}
	return a.do("POST", "/settings/password", body.Encode(), formHdr, cookie(c))
}

func loginStatus(a *authEnv, pw string) int {
	return a.do("POST", "/api/auth/login", `{"password":"`+pw+`"}`).Code
}

func pageStatus(a *authEnv, c *http.Cookie) int {
	return a.do("GET", "/settings/system", "", cookie(c)).Code
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	cur, csrf := a.login()
	other, _ := a.login()

	rec := postPassword(a, cur, csrf, testPassword, newPassword, newPassword)
	a.want(rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "Password+changed") {
		t.Errorf("redirect %q has no confirmation", loc)
	}
	var renewed *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			renewed = c
		}
	}
	if renewed == nil || renewed.Value == cur.Value {
		t.Fatalf("no new session id for the current browser: %+v", renewed)
	}
	if got := pageStatus(a, renewed); got != http.StatusOK {
		t.Errorf("the current browser with its new session: %d, want 200", got)
	}
	if got := pageStatus(a, other); got == http.StatusOK {
		t.Error("the second session still works")
	}
	if got := pageStatus(a, cur); got == http.StatusOK {
		t.Error("the old session id still works")
	}
	if got := loginStatus(a, testPassword); got != http.StatusUnauthorized {
		t.Errorf("old password logs in: %d", got)
	}
	if got := loginStatus(a, newPassword); got != http.StatusOK {
		t.Errorf("new password: %d, want 200", got)
	}

	found := false
	for _, e := range auditRows(t, a) {
		found = found || (e.Action == "auth.password_change" && e.Result == "ok")
		for _, col := range []string{e.Target, string(e.Args), e.Detail} {
			if strings.Contains(col, newPassword) || strings.Contains(col, testPassword) {
				t.Errorf("audit row %+v holds a password", e)
			}
		}
	}
	if !found {
		t.Error("no auth.password_change audit row")
	}
}

func TestChangePasswordRefused(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.LoginMaxFailures = 2 })
	cur, csrf := a.login()
	other, _ := a.login()

	for _, c := range []struct{ current, pw, again, field string }{
		{"wrong password", newPassword, newPassword, "current_password"},
		{testPassword, newPassword, newPassword + "x", "password_again"},
		{testPassword, "short", "short", "password"},
	} {
		rec := postPassword(a, cur, csrf, c.current, c.pw, c.again)
		a.want(rec, http.StatusOK)
		body := rec.Body.String()
		wantFieldError(t, body, c.field)
		for _, in := range regexp.MustCompile(`<input[^>]*type="password"[^>]*>`).FindAllString(body, -1) {
			if strings.Contains(in, "value=") {
				t.Errorf("password input carries a value: %s", in)
			}
		}
		if strings.Contains(body, newPassword) || strings.Contains(body, "wrong password") {
			t.Errorf("%s: the page echoes a typed password", c.field)
		}
	}
	// Nothing changed: the old password and both sessions still work.
	if got := pageStatus(a, other); got != http.StatusOK {
		t.Errorf("second session after refusals: %d", got)
	}
	if got := pageStatus(a, cur); got != http.StatusOK {
		t.Errorf("current session after refusals: %d", got)
	}
	if got := loginStatus(a, newPassword); got != http.StatusUnauthorized {
		t.Errorf("new password logs in: %d", got)
	}
	// The wrong current password and the failed login above are two failures: locked out.
	if got := loginStatus(a, testPassword); got != http.StatusTooManyRequests {
		t.Errorf("login after a wrong current password and a wrong login: %d, want 429", got)
	}
	a.want(postPassword(a, cur, csrf, testPassword, newPassword, newPassword), http.StatusTooManyRequests)
}

func TestBackupNow(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	a.cfg.DataDir = a.dir
	dir := filepath.Join(t.TempDir(), "backups")
	a.cfg.Backup.Dir = dir
	c, csrf := a.login()
	post := func() *httptest.ResponseRecorder {
		return a.do("POST", "/settings/backup/now", "csrf_token="+url.QueryEscape(csrf), formHdr, cookie(c))
	}

	rec := post()
	a.want(rec, http.StatusSeeOther)
	list, err := backup.List(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("backups %v (%v), want 1", list, err)
	}
	b := list[0]
	if _, err := os.Stat(filepath.Join(b.Path, "data", "mimamori.db")); err != nil {
		t.Errorf("no database in the backup: %v", err)
	}
	if b.Meta.Kind != backup.KindManual || b.Meta.IncludesSecrets || b.Size <= 0 {
		t.Errorf("backup %+v", b)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, url.QueryEscape(b.Path)) {
		t.Errorf("redirect %q does not name %s", loc, b.Path)
	}

	page := a.do("GET", "/settings/system", "", cookie(c))
	a.want(page, http.StatusOK)
	body := page.Body.String()
	if !strings.Contains(body, b.Path) || !strings.Contains(body, sizeString(b.Size)) {
		t.Errorf("the list does not show %s with size %s", b.Path, sizeString(b.Size))
	}
	if regexp.MustCompile(`mimamori [a-z]`).MatchString(mainOf(t, body)) {
		t.Error("the Advanced page names a command")
	}

	// A second post while one runs is refused and writes nothing.
	a.srv.backupBusy.Lock()
	rec = post()
	a.srv.backupBusy.Unlock()
	a.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "running already") {
		t.Error("no refusal while a backup runs")
	}
	if list, _ := backup.List(dir); len(list) != 1 {
		t.Errorf("%d backups after a refused post, want 1", len(list))
	}
}

func TestMaintenanceRoutesNeedAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	a.cfg.DataDir = a.dir
	tokens := scopeTokens(t, a)
	c, _ := a.login()
	for _, path := range []string{"/settings/password", "/settings/backup/now"} {
		body := url.Values{"current_password": {testPassword}, "password": {newPassword}, "password_again": {newPassword}}.Encode()
		a.want(a.do("POST", path, body, formHdr, cookie(c)), http.StatusForbidden)
		a.want(a.do("POST", path, "csrf_token=wrong&"+body, formHdr, cookie(c)), http.StatusForbidden)
		for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
			a.want(a.do("POST", path, body, formHdr, tokens[sc]), http.StatusForbidden)
		}
	}
	if got := loginStatus(a, testPassword); got != http.StatusOK {
		t.Errorf("password changed by a refused request: login %d", got)
	}
	if list, _ := backup.List(backup.DefaultDir(a.dir)); len(list) != 0 {
		t.Errorf("%d backups written by refused requests", len(list))
	}
}

func TestLoginPageNamesNoCommand(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	rec := a.do("GET", "/login", "")
	a.want(rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "set-password") {
		t.Error("the login page names set-password")
	}
}
