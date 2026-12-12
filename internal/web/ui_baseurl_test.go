// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
)

func TestBaseURLSuggestionAndLiveSetting(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	ctx := context.Background()
	e.cfg.AniList.ClientID, e.cfg.AniList.ClientSecret = "123", "s3cret"

	// Nothing is set: the page offers the address the request came in at.
	body := e.page("GET", systemPath, nil, 200).Body.String()
	for _, w := range []string{"You reached this page at <code>http://example.com</code>", "Use this address"} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q:\n%s", w, body)
		}
	}
	// The AniList card is on Lists.
	body = e.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(body, "local address") {
		t.Errorf("AniList card lacks %q:\n%s", "local address", body)
	}
	if strings.Contains(body, "Connect with AniList</button>") {
		t.Error("connect offered without an address")
	}

	// One click stores it; the callback URL and the connect button appear, no restart.
	// The form answers on System.
	if loc := e.post("/settings/base-url", url.Values{"base_url": {"http://example.com"}, "return": {systemPath}}); strings.Contains(loc, "err=") ||
		!strings.HasPrefix(loc, systemPath+"?") || !strings.HasSuffix(loc, "#address") {
		t.Fatalf("redirect %q, want %s#address", loc, systemPath)
	}
	body = e.page("GET", "/settings/lists", nil, 200).Body.String()
	for _, w := range []string{"http://example.com/auth/anilist/callback", "Connect with AniList</button>"} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(e.page("GET", systemPath, nil, 200).Body.String(), "You reached this page at") {
		t.Error("suggests the address already in use")
	}
	if got := e.srv.effective(ctx).BaseURL; got != "http://example.com" {
		t.Errorf("effective base_url %q", got)
	}
	// Approval links use it too.
	if l := e.srv.links(ctx); !l.Enabled() || !strings.HasPrefix(l.QueueURL(), "http://example.com/") {
		t.Errorf("links %q", l.QueueURL())
	}

	// The settings page shows it, trailing slashes are dropped, junk is refused, empty clears.
	if b := e.page("GET", systemPath, nil, 200).Body.String(); !strings.Contains(b, `name="base_url" value="http://example.com"`) {
		t.Errorf("settings page:\n%s", b)
	}
	e.post("/settings/base-url", url.Values{"base_url": {" http://10.0.0.5:8085/ "}})
	if got := e.srv.effective(ctx).BaseURL; got != "http://10.0.0.5:8085" {
		t.Errorf("effective base_url %q", got)
	}
	bad := e.page("POST", "/settings/base-url", url.Values{"base_url": {"10.0.0.5"}}, 200).Body.String()
	wantFieldError(t, bad, "base_url")
	if !strings.Contains(bad, "<h1>System</h1>") {
		t.Errorf("a refused address is not answered on System:\n%s", bad)
	}
	if got := e.srv.effective(ctx).BaseURL; got != "http://10.0.0.5:8085" {
		t.Errorf("bad address stored: %q", got)
	}
	// A settings reset keeps it.
	e.post("/settings/reset", url.Values{})
	if got := e.srv.effective(ctx).BaseURL; got != "http://10.0.0.5:8085" {
		t.Errorf("reset dropped base_url: %q", got)
	}
	e.post("/settings/base-url", url.Values{"base_url": {""}})
	if got := e.srv.effective(ctx).BaseURL; got != "" {
		t.Errorf("not cleared: %q", got)
	}
}

// base_url is a setting like any other (ADR 0006 §3): the stored value is in force and the
// form stays editable.
func TestStoredBaseURLWins(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	ctx := context.Background()
	e.cfg.BaseURL = "https://anime.lan"
	e.post("/settings/base-url", url.Values{"base_url": {"http://stored.lan/"}})
	if got := e.srv.effective(ctx).BaseURL; got != "http://stored.lan" {
		t.Errorf("effective base_url %q, want the stored one", got)
	}
	if b := e.page("GET", systemPath, nil, 200).Body.String(); !strings.Contains(b, `name="base_url" value="http://stored.lan"`) {
		t.Errorf("the form does not show the stored address:\n%s", b)
	}
}

func TestRequestOrigin(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		host, proto, want string
		tls               bool
	}{
		{"10.0.0.5:8085", "", "http://10.0.0.5:8085", false},
		{"anime.lan", "https", "http://anime.lan", false}, // X-Forwarded-Proto is not read
		{"anime.lan", "javascript", "http://anime.lan", false},
		{"anime.lan", "", "https://anime.lan", true},
	} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		r.Host = c.host
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := requestOrigin(r); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// The AniList card leads with the pin flow; the callback flow is one of "other ways to connect".
// With an address AniList can send the browser back to, it recommends the callback flow, as
// the wizard does, and says which API client the client id belongs to.
func TestAniListCardShowsPinFlowFirst(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	e.cfg.BaseURL = "http://10.0.0.5:8085"
	e.cfg.AniList.ClientID = "123"
	b := e.page("GET", "/settings/lists", nil, 200).Body.String()
	if strings.Contains(b, `Connect by pasting a token <span class="muted">(recommended)</span>`) {
		t.Error("Settings recommends pasting a token while the wizard recommends Connect AniList")
	}
	for _, w := range []string{anilist.PinRedirect, `name="anilist_token"`, "(recommended: Connect with AniList)", "<summary>Other ways to connect",
		"Connect with AniList: an API client with the redirect URL", "http://10.0.0.5:8085" + anilist.CallbackPath} {
		if !strings.Contains(b, w) {
			t.Errorf("card lacks %q", w)
		}
	}
	if strings.Index(b, `name="anilist_token"`) > strings.Index(b, "Other ways to connect") {
		t.Error("the callback flow comes before the recommended one")
	}
}

func TestOAuthProblemWording(t *testing.T) {
	t.Parallel()
	sent := "http://10.0.0.5:8085/auth/anilist/callback"
	for _, c := range []struct {
		got  string
		want []string
	}{
		{oauthProblem("invalid_request", "Redirect URI mismatch", sent), []string{"invalid_request", "Redirect URI mismatch", "redirect URL registered", sent, anilist.PinRedirect}},
		{oauthProblem("unsupported_grant_type", "", sent), []string{"unsupported_grant_type", "pin flow", sent}},
		{oauthProblem("access_denied", "The resource owner denied the request", sent), []string{"access_denied", "denied", "Nothing was stored"}},
		{exchangeProblem(errors.New("anilist token exchange failed: invalid_client"), sent), []string{"invalid_client", sent, "register exactly that"}},
		{exchangeProblem(errors.New("x"), ""), []string{"base_url is not set"}},
	} {
		for _, w := range c.want {
			if !strings.Contains(c.got, w) {
				t.Errorf("%q lacks %q", c.got, w)
			}
		}
	}
	if strings.Contains(oauthProblem("access_denied", "", sent), "register exactly") {
		t.Error("a denial is blamed on the redirect URL")
	}
}

func TestCallbackShowsFriendlyErrors(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	e.cfg.BaseURL = "http://10.0.0.5:8085"
	e.cfg.AniList.ClientID, e.cfg.AniList.ClientSecret = "123", "s3cret"
	start := func() string {
		rec := e.page("POST", "/settings/anilist/connect", url.Values{}, http.StatusSeeOther)
		u, _ := url.Parse(rec.Header().Get("Location"))
		return u.Query().Get("state")
	}
	cb := func(q string) string {
		return e.page("GET", anilist.CallbackPath+"?"+q, nil, http.StatusSeeOther).Header().Get("Location")
	}
	// AniList's error reaches the page with what was sent, even without a matching state.
	msg := redirectErr(t, cb("error=invalid_request&error_description=Redirect+URI+mismatch"))
	if !strings.Contains(msg, "Redirect URI mismatch") || !strings.Contains(msg, "http://10.0.0.5:8085/auth/anilist/callback") {
		t.Errorf("error message %q", msg)
	}
	// A failed exchange explains the likely causes.
	msg = redirectErr(t, cb("code=badcode&state="+start()))
	if !strings.Contains(msg, "redirect URL registered") || !strings.Contains(msg, anilist.PinRedirect) {
		t.Errorf("exchange message %q", msg)
	}
}

func redirectErr(t *testing.T, loc string) string {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get("err") == "" {
		t.Fatalf("no error in redirect %q", loc)
	}
	return u.Query().Get("err")
}
