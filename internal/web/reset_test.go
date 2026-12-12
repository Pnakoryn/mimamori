// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
)

// resetEnv is newAuthEnv with a data folder for the setup-code file and a log to read.
func resetEnv(t *testing.T, mutate func(*config.Config)) (*authEnv, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	a := newAuthEnv(t, func(c *config.Config) {
		c.DataDir = dir
		if mutate != nil {
			mutate(c)
		}
	})
	logs := &bytes.Buffer{}
	a.srv = New(Options{Config: a.cfg, Store: a.st, Now: func() time.Time { return a.now },
		Log: slog.New(slog.NewTextHandler(logs, nil))})
	t.Cleanup(a.srv.Wait)
	return a, filepath.Join(dir, SetupCodeFile), logs
}

// readCode is the code in file, "" when there is none.
func readCode(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func resetPost(a *authEnv, code, pw, again string, opts ...reqOpt) *httptest.ResponseRecorder {
	body := url.Values{"setup_code": {code}, "password": {pw}, "password_again": {again}}
	return a.do("POST", "/login/reset", body.Encode(), append([]reqOpt{formHdr}, opts...)...)
}

// makeCode asks for a reset code and returns the answer's Location.
func makeCode(a *authEnv) string {
	a.t.Helper()
	rec := a.do("POST", "/login/reset/code", "", formHdr)
	a.want(rec, http.StatusSeeOther)
	return rec.Header().Get("Location")
}

func TestPasswordResetCode(t *testing.T) {
	t.Parallel()
	a, file, logs := resetEnv(t, nil)

	if body := a.want(a.do("GET", "/login", ""), 200).Body.String(); !strings.Contains(body, `href="/login/reset"`) {
		t.Errorf("the login page does not link the reset:\n%s", body)
	}
	if body := a.want(a.do("GET", "/login/reset", ""), 200).Body.String(); !strings.Contains(body, `action="/login/reset/code"`) ||
		!strings.Contains(body, `action="/login/reset"`) || !strings.Contains(body, "never shown here") {
		t.Errorf("reset page:\n%s", body)
	}
	if readCode(t, file) != "" {
		t.Fatal("a setup code exists before one was asked for")
	}

	loc := makeCode(a)
	code := readCode(t, file)
	if len(code) != 12 {
		t.Fatalf("setup-code file holds %q", code)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("setup-code file mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if !strings.HasPrefix(loc, "/login/reset?") || strings.Contains(loc, code) {
		t.Errorf("redirect to %q", loc)
	}
	made, until := clock(a.now), clock(a.now.Add(30*time.Minute))
	page := a.want(a.do("GET", loc, ""), 200).Body.String()
	if strings.Contains(page, code) || !strings.Contains(page, "A setup code was made at "+made+"; it is valid until "+until+".") {
		t.Errorf("page after the redirect:\n%s", page)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, code) || strings.Contains(l, "mimamori ") {
		t.Errorf("log of the new code:\n%s", l)
	}

	// Within 30 minutes no new code: a stranger cannot replace the owner's.
	a.now = a.now.Add(29 * time.Minute)
	if loc2 := makeCode(a); loc2 != loc {
		t.Errorf("second ask redirects to %q, want %q", loc2, loc)
	}
	if got := readCode(t, file); got != code {
		t.Errorf("the code changed within 30 minutes: %q", got)
	}
	a.now = a.now.Add(2 * time.Minute) // 31 minutes
	makeCode(a)
	if got := readCode(t, file); got == code || len(got) != 12 {
		t.Errorf("no new code after 31 minutes: %q", got)
	}
}

func TestPasswordResetWithCode(t *testing.T) {
	t.Parallel()
	a, file, logs := resetEnv(t, nil)
	old, _ := a.login()
	makeCode(a)
	code := readCode(t, file)
	const newPW = "battery staple"

	// Passwords that differ: 200 at the field, the right code kept in the form.
	rec := a.want(resetPost(a, code, newPW, "something else"), 200)
	if body := rec.Body.String(); !strings.Contains(body, `value="`+code+`"`) || !strings.Contains(body, `id="err-password_again"`) {
		t.Errorf("refused passwords:\n%s", body)
	}

	rec = a.want(resetPost(a, strings.ToLower(code), newPW, newPW), http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/?") {
		t.Errorf("redirect to %q", loc)
	}
	var fresh *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			fresh = c
		}
	}
	if fresh == nil {
		t.Fatal("no new session cookie")
	}
	a.want(a.do("GET", "/api/auth/session", "", cookie(fresh)), 200)
	a.want(a.do("GET", "/api/auth/session", "", cookie(old)), 401)
	if got := loginStatus(a, testPassword); got != http.StatusUnauthorized {
		t.Errorf("old password: login %d", got)
	}
	if got := loginStatus(a, newPW); got != http.StatusOK {
		t.Errorf("new password: login %d", got)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the setup-code file is still there")
	}
	if !strings.Contains(logs.String(), "admin password reset with a setup code") {
		t.Errorf("no log line of the reset:\n%s", logs.String())
	}
	// The code is spent.
	a.want(resetPost(a, code, "third password", "third password"), 200)
	if got := loginStatus(a, newPW); got != http.StatusOK {
		t.Errorf("a spent code changed the password: login %d", got)
	}
}

func TestPasswordResetRefusals(t *testing.T) {
	t.Parallel()
	a, file, logs := resetEnv(t, func(c *config.Config) { c.Auth.LoginMaxFailures = 3 })
	sess, _ := a.login()

	// No code yet.
	if body := a.want(resetPost(a, "AAAAAAAAAAAA", "battery staple", "battery staple"), 200).Body.String(); !strings.Contains(body, `id="err-setup_code"`) {
		t.Errorf("no code:\n%s", body)
	}

	// An expired code.
	makeCode(a)
	code := readCode(t, file)
	a.now = a.now.Add(31 * time.Minute)
	if body := a.want(resetPost(a, code, "battery staple", "battery staple"), 200).Body.String(); !strings.Contains(body, `id="err-setup_code"`) {
		t.Errorf("expired code:\n%s", body)
	}
	if got := loginStatus(a, testPassword); got != http.StatusOK {
		t.Fatalf("an expired code changed the password: login %d", got)
	}
	a.want(a.do("GET", "/api/auth/session", "", cookie(sess)), 200)

	// Wrong codes from one address: 403 at the field, then the lockout refuses the right one.
	makeCode(a)
	code = readCode(t, file)
	from := remote("203.0.113.7:4000")
	for range a.cfg.Auth.LoginMaxFailures {
		body := a.want(resetPost(a, "WRONGWRONG12", "battery staple", "battery staple", from), http.StatusForbidden).Body.String()
		if !strings.Contains(body, `id="err-setup_code"`) || strings.Contains(body, code) {
			t.Fatalf("wrong code:\n%s", body)
		}
	}
	if !strings.Contains(logs.String(), "wrong setup code") || !strings.Contains(logs.String(), "203.0.113.7") {
		t.Errorf("no log line of the wrong code:\n%s", logs.String())
	}
	rec := a.want(resetPost(a, code, "battery staple", "battery staple", from), http.StatusTooManyRequests)
	if s, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || s <= 0 {
		t.Errorf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	if got := loginStatus(a, testPassword); got != http.StatusOK {
		t.Fatalf("a locked-out request changed the password: login %d", got)
	}
	if readCode(t, file) != code {
		t.Error("a locked-out request spent the code")
	}

	// Another site's page cannot post the reset.
	a.want(resetPost(a, code, "battery staple", "battery staple", header("Origin", "https://evil.example")), http.StatusForbidden)
	if got := loginStatus(a, testPassword); got != http.StatusOK {
		t.Fatalf("a cross-origin request changed the password: login %d", got)
	}
}

// Without a stored password, or in mode none, there is nothing to reset: the wizard's code
// stays the only one, and the reset routes neither answer nor make a code.
func TestPasswordResetOnlyWithPassword(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*config.Config){
		"no password": func(c *config.Config) { c.DataDir = "nopassword" },
		"mode none":   func(c *config.Config) { c.Auth.Mode = config.AuthNone },
	} {
		t.Run(name, func(t *testing.T) {
			a := newAuthEnv(t, mutate)
			want := "/login"
			if name == "no password" {
				want = "/setup"
			}
			rec := a.want(a.do("GET", "/login/reset", "", header("Accept", "text/html")), http.StatusSeeOther)
			if loc := rec.Header().Get("Location"); loc != want {
				t.Errorf("GET /login/reset redirects to %q, want %q", loc, want)
			}
			a.want(a.do("POST", "/login/reset/code", "", formHdr), http.StatusNotFound)
			a.want(resetPost(a, "AAAAAAAAAAAA", "battery staple", "battery staple"), http.StatusNotFound)
			if a.srv.setupCode != "" && !a.srv.setupCodeExp.IsZero() {
				t.Error("a reset code was made")
			}
		})
	}
}
