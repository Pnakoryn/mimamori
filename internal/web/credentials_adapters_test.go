// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// fakeIndexer is a source adapter that declares an API key and an OAuth token, the way a
// Torznab indexer or a list provider would. Its Check passes only with the right key.
type fakeIndexer struct {
	deps provider.Deps
}

func (f *fakeIndexer) Name() string { return "idx" }
func (f *fakeIndexer) Search(context.Context, source.Query) ([]source.Release, error) {
	return nil, nil
}
func (f *fakeIndexer) String() string { return "fakeIndexer" }

func (f *fakeIndexer) Check(ctx context.Context) error {
	key, err := f.deps.SecretValue(ctx, "api_key")
	if err != nil {
		return err
	}
	switch key {
	case "":
		return provider.Unauthorized("no API key")
	case leakMark + "-good-key":
		return nil
	}
	return provider.Unauthorized("the indexer refused the API key")
}

func fakeIndexerAdapter(tokenURL string) source.Adapter {
	return source.Adapter{
		Descriptor: provider.Descriptor{Kind: provider.KindSource, Type: "fakeidx", DisplayName: "Fake Indexer", APIVersion: source.APIVersion,
			Credentials: []provider.Credential{
				{Key: "api_key", Label: "Indexer API key", Kind: provider.CredentialAPIKey, Required: true, Help: "From the indexer's settings."},
				{Key: "client_id", Label: "OAuth client id", Kind: provider.CredentialAPIKey},
				{Key: "client_secret", Label: "OAuth client secret", Kind: provider.CredentialPassword},
				{Key: "token", Label: "Account", Kind: provider.CredentialOAuth,
					OAuth: []string{provider.FlowPin, provider.FlowPKCE, provider.FlowPassword},
					OAuthSpec: &provider.OAuthSpec{AuthURL: "https://auth.example/authorize", TokenURL: tokenURL,
						ClientIDKey: "client_id", ClientSecretKey: "client_secret"}},
			}},
		New: func(_ provider.Instance, d provider.Deps) (source.Source, error) {
			return &fakeIndexer{deps: d}, nil
		},
	}
}

type adapterEnv struct {
	*env
	tokens *httptest.Server
	mu     sync.Mutex
	forms  []url.Values
	logs   *providertest.Log
}

func newAdapterEnv(t *testing.T) *adapterEnv {
	e := newEnv(t)
	a := &adapterEnv{env: e, logs: &providertest.Log{}}
	e.srv.log = a.logs.Logger()
	a.tokens = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		a.mu.Lock()
		a.forms = append(a.forms, r.PostForm)
		a.mu.Unlock()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code", "password":
			_, _ = fmt.Fprint(w, `{"access_token":"`+leakMark+`-access-1","refresh_token":"`+leakMark+`-refresh-1","expires_in":3600}`)
		case "refresh_token":
			_, _ = fmt.Fprint(w, `{"access_token":"`+leakMark+`-access-2","expires_in":7200}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
		}
	}))
	t.Cleanup(a.tokens.Close)
	reg := adapters.Builtin()
	reg.Sources.MustRegister(fakeIndexerAdapter(a.tokens.URL))
	e.srv.o.Adapters = &reg
	e.srv.o.HTTP = a.tokens.Client()
	e.srv.o.Instances = func(ctx context.Context) []provider.Instance {
		return append(adapters.Instances(e.srv.effective(ctx)),
			provider.Instance{Kind: provider.KindSource, Name: "idx", Type: "fakeidx"})
	}
	return a
}

func (a *adapterEnv) status(key string) secrets.CredentialStatus {
	a.t.Helper()
	var body api.CredentialsBody
	a.do("GET", "/api/credentials", nil, 200, &body)
	for _, s := range body.Credentials {
		if s.Key == key {
			return s
		}
	}
	a.t.Fatalf("no credential %s", key)
	return secrets.CredentialStatus{}
}

func TestAdapterCredentialsAreGenerated(t *testing.T) {
	a := newAdapterEnv(t)
	body := a.page("GET", "/settings/sources", nil, 200).Body.String()
	for _, want := range []string{`id="c-sources-idx"`, "idx (Fake Indexer)", "Indexer API key", "From the indexer&#39;s settings.",
		"required, not set", "OAuth client secret", "Test the connection", "/settings/credentials/sources.idx.api_key"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The qBittorrent form is generated from its declaration and keeps its key and anchor.
	st := a.status("qbittorrent.password")
	if st.Group != secrets.GroupQBittorrent || st.Instance != "qbittorrent" {
		t.Errorf("qbittorrent.password = %+v", st.Field)
	}
	st = a.status("sources.idx.api_key")
	if st.Set || !st.Required || st.Kind != secrets.KindAPIKey || st.Group != "sources.idx" {
		t.Errorf("api_key before = %+v", st)
	}

	// Set it: write-only, with source and time.
	if loc := a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {leakMark + "-bad-key"}}); !strings.Contains(loc, "msg=Saved") ||
		!strings.Contains(loc, "#c-sources-idx") {
		t.Fatalf("set: %s", loc)
	}
	st = a.status("sources.idx.api_key")
	if !st.Set || st.Source != secrets.SourceStore || st.UpdatedAt == nil || st.UpdatedBy == "" {
		t.Errorf("api_key after = %+v", st)
	}

	// The test button runs the adapter's Checker with the stored key.
	page := a.page("POST", "/settings/connections/test/sources.idx", url.Values{}, 200).Body.String()
	if !strings.Contains(page, `class="alert bad" role="alert"`) || !strings.Contains(page, "refused the API key") || !strings.Contains(page, "Check the credentials above.") {
		t.Errorf("failing test page:\n%s", page)
	}
	a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {leakMark + "-good-key"}})
	var tb doctor.GroupReport
	a.do("POST", "/api/credentials/test/sources.idx", nil, 200, &tb)
	if tb.Failed || len(tb.Results) != 1 {
		t.Errorf("test = %+v", tb)
	}
	a.do("POST", "/api/credentials/test/sources.nope", nil, 404, nil)

	// The environment wins and the key is then read-only.
	t.Setenv("MIMAMORI_SOURCES_IDX_API_KEY", leakMark+"-env-key")
	st = a.status("sources.idx.api_key")
	if !st.ReadOnly || st.Source != secrets.SourceEnv || st.Ref != "MIMAMORI_SOURCES_IDX_API_KEY" {
		t.Errorf("env status = %+v", st)
	}
	a.do("PUT", "/api/credentials/sources.idx.api_key", map[string]string{"value": "x"}, 409, nil)
	a.do("PUT", "/api/credentials/sources.unknown.api_key", map[string]string{"value": "x"}, 404, nil)

	// Clearing the stored value works for generated keys too.
	a.do("DELETE", "/api/credentials/sources.idx.api_key", nil, 204, nil)
}

func TestAdapterOAuthFlows(t *testing.T) {
	t.Parallel()
	a := newAdapterEnv(t)
	ctx := context.Background()
	const tokenKey = "sources.idx.token"

	// Without a client id and a public address the browser flow explains what is missing.
	body := a.page("GET", "/settings/sources", nil, 200).Body.String()
	if !strings.Contains(body, "address of this service") {
		t.Error("the missing base_url is not explained")
	}
	if loc := a.post("/settings/credentials/"+tokenKey+"/oauth/start", url.Values{}); !strings.Contains(loc, "err=") {
		t.Errorf("start without base_url: %s", loc)
	}
	a.cfg.BaseURL = "https://anime.lan"
	a.post("/settings/credentials/sources.idx.client_id", url.Values{"value": {"client-1"}})
	a.post("/settings/credentials/sources.idx.client_secret", url.Values{"value": {leakMark + "-client-secret"}})

	// Browser flow with PKCE: the redirect carries state and challenge, the callback trades the code.
	loc := a.post("/settings/credentials/"+tokenKey+"/oauth/start", url.Values{})
	u, err := url.Parse(loc)
	if err != nil || u.Host != "auth.example" {
		t.Fatalf("authorization redirect %q", loc)
	}
	q := u.Query()
	if q.Get("client_id") != "client-1" || q.Get("redirect_uri") != "https://anime.lan"+oauthCallbackPath ||
		q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		t.Fatalf("authorization query %v", q)
	}
	cb := a.page("GET", oauthCallbackPath+"?code=THE-CODE&state="+url.QueryEscape(q.Get("state")), nil, http.StatusSeeOther).Header().Get("Location")
	if !strings.Contains(cb, "msg=Connected") {
		t.Fatalf("callback: %s", cb)
	}
	a.mu.Lock()
	ex := a.forms[len(a.forms)-1]
	a.mu.Unlock()
	if ex.Get("code") != "THE-CODE" || ex.Get("client_secret") != leakMark+"-client-secret" ||
		oauth.Challenge(ex.Get("code_verifier"), false) != q.Get("code_challenge") {
		t.Errorf("token request %v", ex)
	}
	st := a.status(tokenKey)
	if !st.Set || st.Token == nil || !st.Token.Connected || !st.Token.Refreshable || st.Token.Expires == nil ||
		!st.Token.Expires.Equal(a.srv.now().Add(time.Hour)) {
		t.Errorf("token status = %+v / %+v", st.Status, st.Token)
	}
	body = a.page("GET", "/settings/sources", nil, 200).Body.String()
	if !strings.Contains(body, "token expires in 1h 0m") || !strings.Contains(body, "refreshed automatically") || !strings.Contains(body, "Refresh now") {
		t.Errorf("expiry is not shown:\n%s", body)
	}
	// The state is single use, and an unknown one is refused.
	if cb := a.page("GET", oauthCallbackPath+"?code=X&state="+url.QueryEscape(q.Get("state")), nil, http.StatusSeeOther).Header().Get("Location"); !strings.Contains(cb, "err=") {
		t.Errorf("replayed state: %s", cb)
	}
	if cb := a.page("GET", oauthCallbackPath+"?code=X&state=nope", nil, http.StatusSeeOther).Header().Get("Location"); !strings.Contains(cb, "err=") {
		t.Errorf("unknown state: %s", cb)
	}

	// Refresh keeps the refresh token and moves the expiry.
	if loc := a.post("/settings/credentials/"+tokenKey+"/oauth/refresh", url.Values{}); !strings.Contains(loc, "msg=Refreshed") {
		t.Fatalf("refresh: %s", loc)
	}
	raw, err := a.vault.Get(ctx, tokenKey)
	if err != nil {
		t.Fatal(err)
	}
	if tok, _ := oauth.Parse(raw); tok.AccessToken != leakMark+"-access-2" || tok.RefreshToken != leakMark+"-refresh-1" ||
		!tok.Expiry.Equal(a.srv.now().Add(2*time.Hour)) {
		t.Errorf("refreshed token = %v", tok.Expiry)
	}

	// The paste flow: the user hands over the address the browser ended on.
	a.post("/settings/credentials/"+tokenKey+"/oauth/start", url.Values{})
	loc = a.post("/settings/credentials/"+tokenKey+"/oauth/paste", url.Values{"flow": {"code"}, "value": {"https://anime.lan/settings/oauth/callback?code=PASTED"}})
	if !strings.Contains(loc, "msg=Connected") {
		t.Errorf("paste code: %s", loc)
	}
	if loc := a.post("/settings/credentials/"+tokenKey+"/oauth/paste", url.Values{"flow": {"code"}, "value": {"PASTED"}}); !strings.Contains(loc, "err=") {
		t.Errorf("paste without a waiting flow: %s", loc)
	}

	// Pin flow: a pasted token, with no expiry.
	loc = a.post("/settings/credentials/"+tokenKey+"/oauth/paste", url.Values{"flow": {"pin"}, "value": {leakMark + "-pin-token\n"}})
	if !strings.Contains(loc, "msg=Connected") {
		t.Errorf("pin: %s", loc)
	}
	if st := a.status(tokenKey); st.Token == nil || st.Token.Expires != nil || st.Token.Refreshable {
		t.Errorf("pinned token = %+v", st.Token)
	}

	// Password flow: the password is exchanged and not kept.
	loc = a.post("/settings/credentials/"+tokenKey+"/oauth/password", url.Values{"username": {"me"}, "password": {leakMark + "-account-password"}})
	if !strings.Contains(loc, "msg=Connected") {
		t.Errorf("password: %s", loc)
	}
	if raw, _ := a.vault.Get(ctx, tokenKey); strings.Contains(raw, "account-password") {
		t.Error("the password was stored")
	}

	// The JSON API takes a token set too, and rejects garbage.
	a.do("PUT", "/api/credentials/"+tokenKey, map[string]string{"value": oauth.Token{AccessToken: "a", Expiry: a.srv.now().Add(-time.Hour)}.Encode()}, 200, nil)
	if st := a.status(tokenKey); st.Token == nil || !st.Token.Expired {
		t.Errorf("expired token = %+v", st.Token)
	}
	if body := a.page("GET", "/settings/sources", nil, 200).Body.String(); !strings.Contains(body, "the token expired") {
		t.Error("an expired token is not flagged")
	}
	a.do("PUT", "/api/credentials/"+tokenKey, map[string]string{"value": `{"refresh_token":"x"}`}, 400, nil)

	// A flow the adapter did not declare is refused.
	if loc := a.post("/settings/credentials/sources.idx.api_key/oauth/paste", url.Values{"flow": {"pin"}, "value": {"x"}}); !strings.Contains(loc, "err=") {
		t.Errorf("pin on a non-oauth credential: %s", loc)
	}
}

// Contract: whatever an adapter's credentials are, they stay out of every page, answer,
// test result and log line of the settings UI.
func TestAdapterCredentialsNeverLeak(t *testing.T) {
	t.Parallel()
	a := newAdapterEnv(t)
	a.cfg.BaseURL = "https://anime.lan"
	secretsSet := map[string]string{
		"sources.idx.api_key":       leakMark + "-bad-key",
		"sources.idx.client_id":     leakMark + "-client-id",
		"sources.idx.client_secret": leakMark + "-client-secret",
	}
	for k, v := range secretsSet {
		a.post("/settings/credentials/"+k, url.Values{"value": {v}})
	}
	a.post("/settings/credentials/sources.idx.token/oauth/paste", url.Values{"flow": {"pin"}, "value": {leakMark + "-pin"}})
	a.post("/settings/credentials/sources.idx.token/oauth/password", url.Values{"username": {"u"}, "password": {leakMark + "-pw"}})
	a.post("/settings/credentials/sources.idx.token/oauth/refresh", url.Values{})
	all := []string{leakMark}

	var out strings.Builder
	for _, p := range []string{"/settings", "/settings/sources", "/doctor"} {
		out.WriteString(a.page("GET", p, nil, 200).Body.String())
	}
	out.WriteString(a.page("POST", "/settings/connections/test/sources.idx", url.Values{}, 200).Body.String())
	rec := a.do("GET", "/api/credentials", nil, 200, nil)
	out.WriteString(rec.Body.String())
	rec = a.do("POST", "/api/credentials/test/sources.idx", nil, 200, nil)
	out.WriteString(rec.Body.String())
	b, _ := json.Marshal(a.srv.statusesForTest(t))
	out.Write(b)
	providertest.NoSecretsIn(t, all, "the settings UI", out.String())
	providertest.NoSecretsIn(t, all, "the log", a.logs.String())
}

func (s *Server) statusesForTest(t *testing.T) []secrets.CredentialStatus {
	t.Helper()
	sts, err := s.statuses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return sts
}

// AniList's declared credentials replace the hand-written fields under the same keys.
func TestAniListCredentialsAreDeclaredOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var body api.CredentialsBody
	e.do("GET", "/api/credentials", nil, 200, &body)
	n := map[string]int{}
	for _, c := range body.Credentials {
		n[c.Key]++
	}
	for _, k := range []string{"anilist.token", "anilist.client_secret"} {
		if n[k] != 1 {
			t.Errorf("%s listed %d times", k, n[k])
		}
	}
	page := e.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(page, `name="anilist_token"`) || strings.Contains(page, "oauth/start") {
		t.Error("the AniList card lost its token field or got generic OAuth controls")
	}
}
