// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

var loginKeys = []string{"auth.session_ttl", "auth.cookie_secure", "auth.login_max_failures", "auth.login_window"}

// System: This service, the setup, the login limits and the /mcp switch; Overview keeps none of them.
func TestSystemPagePanels(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	sess := uiSession(a)
	rec := a.do("GET", systemPath, "", sess)
	a.want(rec, http.StatusOK)
	body := mainOf(t, rec.Body.String())
	for _, want := range []string{
		`id="address"`, "This service", `action="/settings/base-url#address"`, "Run the setup again",
		`id="login"`, `action="/settings/auth"`,
		`name="session_ttl" value="7d"`, `<option value="auto" selected>Automatic: when the page is served over HTTPS</option>`,
		`name="login_max_failures" value="5"`, `name="login_window" value="15m"`,
		"API tokens and agent access", `action="/settings/agent"`, `name="mcp" value="1" checked`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("System lacks %q", want)
		}
	}
	if strings.Contains(body, "0m0s") {
		t.Error("System shows a Go-form duration with 0m0s")
	}
	if strings.Index(body, `id="server"`) > strings.Index(body, `id="address"`) {
		t.Error("This service is not after Server")
	}
	if strings.Index(body, `id="password"`) > strings.Index(body, `id="login"`) {
		t.Error("Login is not after Change password")
	}
	overview := mainOf(t, newEnv(t).page("GET", "/settings", nil, 200).Body.String())
	for _, id := range []string{"address", "setup", "audit"} {
		if strings.Contains(overview, `id="`+id+`"`) || strings.Contains(overview, `href="#`+id+`"`) {
			t.Errorf("Overview still has #%s", id)
		}
	}
}

func TestSystemLoginSave(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	sess := uiSession(a)
	ctx := context.Background()
	rec := a.uiPost("/settings/auth", url.Values{"session_ttl": {"24h"}, "cookie_secure": {"always"},
		"login_max_failures": {"10"}, "login_window": {"30m"}}, sess)
	a.want(rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, systemPath+"?") || !strings.HasSuffix(loc, "#login") ||
		!strings.Contains(loc, url.QueryEscape("Saved. It applies after a restart.")) {
		t.Errorf("redirect %q", loc)
	}
	stored, err := settings.Stored(ctx, a.st, loginKeys...)
	if err != nil || len(stored) != 4 {
		t.Fatalf("stored %v %v, want the four login settings", stored, err)
	}
	eff := a.srv.effective(ctx).Auth
	if eff.SessionTTL.String() != "24h0m0s" || eff.CookieSecure != "always" || eff.LoginMaxFailures != 10 || eff.LoginWindow.String() != "30m0s" {
		t.Errorf("effective auth %+v", eff)
	}
	rec = a.do("GET", systemPath, "", sess)
	a.want(rec, http.StatusOK)
	if n := strings.Count(rec.Body.String(), `id="restart-notice"`); n != 1 {
		t.Errorf("%d restart notices, want 1", n)
	}
}

func TestSystemLoginRefused(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	sess := uiSession(a)
	rec := a.uiPost("/settings/auth", url.Values{"session_ttl": {"0s"}, "cookie_secure": {"sometimes"},
		"login_max_failures": {"0"}, "login_window": {"-1m"}}, sess)
	a.want(rec, http.StatusOK)
	body := rec.Body.String()
	for _, f := range []string{"session_ttl", "cookie_secure", "login_max_failures", "login_window"} {
		wantFieldError(t, body, f)
	}
	wantEchoed(t, body, `name="session_ttl" value="0s"`, `name="login_max_failures" value="0"`, `name="login_window" value="-1m"`)
	wantNoSettingKeys(t, body)
	// The one config-file key the card names on purpose: how to switch the login off.
	if strings.Contains(strings.ReplaceAll(body, `auth.mode = "none"`, ""), "auth.") {
		t.Error("the page shows an auth.* setting key")
	}
	if stored, err := settings.Stored(context.Background(), a.st, loginKeys...); err != nil || len(stored) != 0 {
		t.Errorf("stored %v %v after a refused save", stored, err)
	}
}

func TestSystemAgentSwitch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct {
		form url.Values
		want bool
	}{{url.Values{}, false}, {url.Values{"mcp": {"1"}}, true}} {
		if loc := e.post("/settings/agent", c.form); !strings.HasPrefix(loc, systemPath+"?") || !strings.HasSuffix(loc, "#tokens") {
			t.Errorf("redirect %q", loc)
		}
		if got := e.srv.effective(context.Background()).API.MCP; got != c.want {
			t.Errorf("api.mcp %v after %v, want %v", got, c.form, c.want)
		}
	}
	if stored, err := settings.Stored(context.Background(), e.st, "api.mcp"); err != nil || len(stored) != 1 {
		t.Errorf("stored %v %v", stored, err)
	}
}

func TestSystemLoginHiddenWithoutLogin(t *testing.T) {
	t.Parallel()
	e := newEnv(t) // auth mode none
	body := mainOf(t, e.page("GET", systemPath, nil, 200).Body.String())
	if strings.Contains(body, `action="/settings/auth"`) || strings.Contains(body, `name="session_ttl"`) {
		t.Error("the login fields are shown in auth mode none")
	}
	if !strings.Contains(body, "Authentication is off") || !strings.Contains(body, `action="/settings/login"`) {
		t.Error("the Login panel does not say there is no login and offer to require one")
	}
}

func TestSystemFormsNeedAdminAndCSRF(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	c, _ := a.login()
	forms := map[string]url.Values{
		"/settings/auth":  {"session_ttl": {"24h"}, "cookie_secure": {"always"}, "login_max_failures": {"10"}, "login_window": {"30m"}},
		"/settings/agent": {},
	}
	for path, form := range forms {
		a.want(a.uiPost(path, form, cookie(c)), http.StatusForbidden)
		form2 := url.Values{"csrf_token": {"wrong"}}
		for k, v := range form {
			form2[k] = v
		}
		a.want(a.uiPost(path, form2, cookie(c)), http.StatusForbidden)
		for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
			a.want(a.uiPost(path, form, tokens[sc]), http.StatusForbidden)
		}
	}
	if stored, err := settings.Stored(context.Background(), a.st, append(loginKeys, "api.mcp")...); err != nil || len(stored) != 0 {
		t.Errorf("stored %v %v by refused requests", stored, err)
	}
	a.want(a.uiPost("/settings/agent", url.Values{}, tokens[store.ScopeAdmin]), http.StatusSeeOther)
}
