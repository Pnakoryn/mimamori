// SPDX-License-Identifier: GPL-3.0-or-later

package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// tokenServer answers the token endpoint with the handler and records the last form.
func tokenServer(t *testing.T, h func(form url.Values) (int, string)) (*httptest.Server, *url.Values) {
	t.Helper()
	var last url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		last = r.PostForm
		code, body := h(r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func TestPKCEChallenge(t *testing.T) {
	// RFC 7636 appendix B.
	if got := Challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", false); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Errorf("S256 challenge = %s", got)
	}
	if got := Challenge("abc", true); got != "abc" {
		t.Errorf("plain challenge = %s", got)
	}
	v, err := NewVerifier()
	if err != nil || len(v) != 64 {
		t.Errorf("verifier %q, %v", v, err)
	}
}

func TestAuthCodeURL(t *testing.T) {
	c := &Client{ClientID: "id1", AuthURL: "https://auth.example/authorize", RedirectURL: "https://me/cb", Scopes: []string{"a", "b"}}
	u, err := c.AuthCodeURL("st", "ver")
	if err != nil {
		t.Fatal(err)
	}
	q := mustParse(t, u).Query()
	for k, want := range map[string]string{"response_type": "code", "client_id": "id1", "redirect_uri": "https://me/cb",
		"scope": "a b", "state": "st", "code_challenge": Challenge("ver", false), "code_challenge_method": "S256"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	c.PKCEPlain = true
	u, _ = c.AuthCodeURL("st", "ver")
	if q := mustParse(t, u).Query(); q.Get("code_challenge_method") != "plain" || q.Get("code_challenge") != "ver" {
		t.Errorf("plain: %v", q)
	}
	u, _ = c.AuthCodeURL("st", "")
	if mustParse(t, u).Query().Has("code_challenge") {
		t.Error("no verifier, but a challenge")
	}
}

func mustParse(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestExchangeRefreshPassword(t *testing.T) {
	srv, last := tokenServer(t, func(f url.Values) (int, string) {
		switch f.Get("grant_type") {
		case "authorization_code":
			return 200, `{"access_token":"A1","refresh_token":"R1","token_type":"Bearer","expires_in":3600}`
		case "refresh_token":
			return 200, `{"access_token":"A2","expires_in":"7200"}`
		case "password":
			return 200, `{"access_token":"A3"}`
		}
		return 400, `{"error":"unsupported_grant_type"}`
	})
	c := &Client{ClientID: "id", ClientSecret: "sec", TokenURL: srv.URL, RedirectURL: "https://me/cb", HTTP: srv.Client(), Now: func() time.Time { return t0 }}

	tok, err := c.Exchange(context.Background(), "the-code", "ver")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "A1" || tok.RefreshToken != "R1" || !tok.Expiry.Equal(t0.Add(time.Hour)) {
		t.Errorf("exchange = %+v", tok)
	}
	if f := *last; f.Get("code") != "the-code" || f.Get("code_verifier") != "ver" || f.Get("client_id") != "id" ||
		f.Get("client_secret") != "sec" || f.Get("redirect_uri") != "https://me/cb" {
		t.Errorf("exchange form = %v", f)
	}

	tok, err = c.Refresh(context.Background(), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "A2" || tok.RefreshToken != "R1" || !tok.Expiry.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("refresh = %+v (refresh token kept, string expires_in)", tok)
	}

	tok, err = c.Password(context.Background(), "me", "pw")
	if err != nil || tok.AccessToken != "A3" || tok.Expires() {
		t.Errorf("password = %+v, %v", tok, err)
	}
	if f := *last; f.Get("username") != "me" || f.Get("password") != "pw" {
		t.Errorf("password form = %v", f)
	}
}

func TestTokenErrorsNeverEchoSecrets(t *testing.T) {
	srv, _ := tokenServer(t, func(url.Values) (int, string) {
		return 400, `{"error":"invalid_grant","error_description":"code expired"}`
	})
	c := &Client{ClientID: "id", ClientSecret: "CLIENT-SECRET", TokenURL: srv.URL, HTTP: srv.Client()}
	_, err := c.Password(context.Background(), "me", "HUNTER2")
	var oe *Error
	if !errors.As(err, &oe) || !oe.Rejected() || oe.Code != "invalid_grant" {
		t.Fatalf("err = %v", err)
	}
	for _, s := range []string{"CLIENT-SECRET", "HUNTER2"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the error contains %s", s)
		}
	}
}

func TestTokenRedaction(t *testing.T) {
	tok := Token{AccessToken: "SECRET-A", RefreshToken: "SECRET-R"}
	for _, v := range []string{fmt.Sprintf("%v", tok), fmt.Sprintf("%+v", tok), fmt.Sprintf("%#v", tok), tok.String(),
		fmt.Sprintf("%v", &tok), fmt.Sprint(tok.LogValue())} {
		if strings.Contains(v, "SECRET") {
			t.Errorf("formatted token leaks: %s", v)
		}
	}
}

func TestParseDescribe(t *testing.T) {
	if _, err := Parse("  "); err == nil {
		t.Error("empty accepted")
	}
	if _, err := Parse(`{"refresh_token":"x"}`); err == nil {
		t.Error("JSON without access_token accepted")
	}
	bare, err := Parse("pasted-token\n")
	if err != nil || bare.AccessToken != "pasted-token" || bare.Expires() {
		t.Errorf("bare = %+v, %v", bare, err)
	}
	tok := Token{AccessToken: "a", RefreshToken: "r", Expiry: t0.Add(time.Hour), SavedAt: t0}
	rt, err := Parse(tok.Encode())
	if err != nil || rt != tok {
		t.Errorf("round trip = %+v, %v", rt, err)
	}
	in := Describe(tok.Encode(), t0)
	if !in.Connected || in.Expired || !in.Refreshable || in.Expires == nil || !in.Expires.Equal(t0.Add(time.Hour)) {
		t.Errorf("info = %+v", in)
	}
	if in := Describe(tok.Encode(), t0.Add(2*time.Hour)); !in.Expired {
		t.Error("an old token is not expired")
	}
	if Describe("", t0).Connected || Describe("{bad", t0).Connected {
		t.Error("unreadable value is connected")
	}
}

func TestParsePaste(t *testing.T) {
	for _, tc := range []struct{ in, code, state string }{
		{"abc123", "abc123", ""},
		{" abc123\n", "abc123", ""},
		{"https://me/cb?code=C1&state=S1", "C1", "S1"},
		{"code=C2&state=S2", "C2", "S2"},
		{"?code=C3", "C3", ""},
	} {
		code, state, err := ParsePaste(tc.in)
		if err != nil || code != tc.code || state != tc.state {
			t.Errorf("ParsePaste(%q) = %q, %q, %v", tc.in, code, state, err)
		}
	}
	for _, in := range []string{"", "two words", "https://me/cb?state=S", "https://me/cb?error=access_denied"} {
		if _, _, err := ParsePaste(in); err == nil {
			t.Errorf("ParsePaste(%q) succeeded", in)
		}
	}
}

func TestFlows(t *testing.T) {
	now := t0
	f := &Flows{Now: func() time.Time { return now }}
	s1, err := f.Begin("a", "v1")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s2, _ := f.Begin("a", "v2")
	if got, ok := f.Latest("a"); !ok || got != s2 {
		t.Errorf("latest = %q, %v", got, ok)
	}
	if p, ok := f.Take(s1); !ok || p.Verifier != "v1" || p.Key != "a" {
		t.Errorf("take = %+v, %v", p, ok)
	}
	if _, ok := f.Take(s1); ok {
		t.Error("a flow can be taken twice")
	}
	now = now.Add(FlowTTL)
	if _, ok := f.Take(s2); ok {
		t.Error("an expired flow was taken")
	}
	if _, ok := f.Latest("a"); ok {
		t.Error("an expired flow is latest")
	}
	for i := 0; i < maxPending; i++ {
		if _, err := f.Begin("k", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Begin("k", ""); err == nil {
		t.Error("unbounded flows")
	}
}

func TestSourceRefreshesAndPersists(t *testing.T) {
	srv, _ := tokenServer(t, func(f url.Values) (int, string) {
		if f.Get("refresh_token") != "R1" {
			return 400, `{"error":"invalid_grant"}`
		}
		return 200, `{"access_token":"NEW","refresh_token":"R2","expires_in":3600}`
	})
	now := t0
	stored := Token{AccessToken: "OLD", RefreshToken: "R1", Expiry: t0.Add(30 * time.Second)}.Encode()
	puts := 0
	s := &Source{
		Get: func(context.Context) (string, error) { return stored, nil },
		Put: func(_ context.Context, v string) error { stored = v; puts++; return nil },
		Client: func(context.Context) (*Client, error) {
			return &Client{ClientID: "id", TokenURL: srv.URL, HTTP: srv.Client(), Now: func() time.Time { return now }}, nil
		},
		Now: func() time.Time { return now },
	}
	got, err := s.Token(context.Background())
	if err != nil || got != "NEW" || puts != 1 {
		t.Fatalf("Token = %q, %v (puts %d)", got, err, puts)
	}
	if tok, _ := Parse(stored); tok.RefreshToken != "R2" || !tok.Expiry.Equal(t0.Add(time.Hour)) {
		t.Errorf("stored = %+v", tok)
	}
	if got, _ := s.Token(context.Background()); got != "NEW" || puts != 1 {
		t.Errorf("a fresh token was refreshed again (puts %d)", puts)
	}

	// A revoked refresh token on an expired access token: connect again.
	stored = Token{AccessToken: "OLD", RefreshToken: "BAD", Expiry: t0.Add(-time.Hour)}.Encode()
	if _, err := s.Token(context.Background()); !errors.Is(err, ErrExpired) {
		t.Errorf("err = %v, want ErrExpired", err)
	}
	// A transient failure while the access token still works falls back to it.
	srv.Close()
	stored = Token{AccessToken: "STILL", RefreshToken: "R1", Expiry: t0.Add(30 * time.Second)}.Encode()
	if got, err := s.Token(context.Background()); err != nil || got != "STILL" {
		t.Errorf("Token = %q, %v", got, err)
	}
}

func TestSourceNotConnectedAndNoExpiry(t *testing.T) {
	stored := ""
	s := &Source{Get: func(context.Context) (string, error) { return stored, nil }}
	if _, err := s.Token(context.Background()); !errors.Is(err, ErrNotConnected) {
		t.Errorf("err = %v", err)
	}
	stored = "bare-token"
	if got, err := s.Token(context.Background()); err != nil || got != "bare-token" {
		t.Errorf("Token = %q, %v", got, err)
	}
	stored = Token{AccessToken: "x", Expiry: t0.Add(-time.Hour)}.Encode()
	s.Now = func() time.Time { return t0 }
	if _, err := s.Token(context.Background()); !errors.Is(err, ErrExpired) {
		t.Errorf("err = %v, want ErrExpired", err)
	}
}

// A client without an id sends none: Kitsu's public client is the default, and an empty
// client_id is refused as an unknown client.
func TestNoClientIDIsOmitted(t *testing.T) {
	srv, last := tokenServer(t, func(url.Values) (int, string) { return 200, `{"access_token":"A"}` })
	c := &Client{TokenURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Password(context.Background(), "me", "pw"); err != nil {
		t.Fatal(err)
	}
	if _, ok := (*last)["client_id"]; ok {
		t.Errorf("form = %v, want no client_id", last)
	}
	if _, ok := (*last)["client_secret"]; ok {
		t.Errorf("form = %v, want no client_secret", last)
	}
}
