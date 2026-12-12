// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func jwt(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestTokenExpiry(t *testing.T) {
	want := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	if got, ok := TokenExpiry(" " + jwt(fmt.Sprintf(`{"exp":%d,"sub":"1"}`, want.Unix())) + "\n"); !ok || !got.Equal(want) {
		t.Errorf("got %v %v", got, ok)
	}
	for _, bad := range []string{"", "abc", "a.b.c", jwt(`{}`), jwt(`{"exp":0}`), jwt(`not json`)} {
		if _, ok := TokenExpiry(bad); ok {
			t.Errorf("%q has an expiry", bad)
		}
	}
}

type memSettings map[string]string

func (m memSettings) GetSettingJSON(_ context.Context, key string, v any) error {
	s, ok := m[key]
	if !ok {
		return fmt.Errorf("missing")
	}
	return json.Unmarshal([]byte(s), v)
}

func (m memSettings) SetSettingJSON(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	m[key] = string(b)
	return err
}

func (m memSettings) DeleteSetting(_ context.Context, key string) error {
	delete(m, key)
	return nil
}

func (m memSettings) Get(_ context.Context, name string) (string, error) {
	v, ok := m["secret:"+name]
	if !ok {
		return "", store.ErrNotFound
	}
	return v, nil
}

func (m memSettings) Set(_ context.Context, name, value, _ string) error {
	m["secret:"+name] = value
	return nil
}

func (m memSettings) Clear(_ context.Context, name, _ string) error {
	delete(m, "secret:"+name)
	return nil
}

// The record setting never holds the token itself.
func TestSaveTokenKeepsTokenOutOfSettings(t *testing.T) {
	s := memSettings{}
	if err := SaveToken(context.Background(), s, "the-token", "test"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s[SettingToken], "the-token") || s["secret:"+SettingToken] != "the-token" {
		t.Errorf("stored %v", s)
	}
	if err := DeleteToken(context.Background(), s, "test"); err != nil {
		t.Fatal(err)
	}
	if len(s) != 0 {
		t.Errorf("left %v", s)
	}
}

func TestSaveTokenRecordsExpiry(t *testing.T) {
	exp := time.Now().Add(24 * time.Hour).Truncate(time.Second).UTC()
	s := memSettings{}
	if err := SaveToken(context.Background(), s, jwt(fmt.Sprintf(`{"exp":%d}`, exp.Unix())), "test"); err != nil {
		t.Fatal(err)
	}
	st, err := LoadToken(context.Background(), s)
	if err != nil || st.ExpiresAt == nil || !st.ExpiresAt.Equal(exp) {
		t.Errorf("stored %+v, %v", st, err)
	}
	if err := SaveToken(context.Background(), s, "opaque", "test"); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadToken(context.Background(), s); st.ExpiresAt != nil || st.AccessToken != "opaque" {
		t.Errorf("opaque token: %+v", st)
	}
}

func TestAuthorizeCodeURL(t *testing.T) {
	u, err := url.Parse(AuthorizeCodeURL("12", "https://x.test/auth/anilist/callback", "st&te"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "anilist.co" || q.Get("response_type") != "code" || q.Get("client_id") != "12" ||
		q.Get("redirect_uri") != "https://x.test/auth/anilist/callback" || q.Get("state") != "st&te" {
		t.Errorf("%s", u)
	}
}

func TestExchange(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got["code"] != "good" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":"invalid_grant","message":"The authorization code is invalid","hint":"check the code"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"token_type":"Bearer","expires_in":7200,"access_token":"tok"}`)
	}))
	defer srv.Close()
	o := OAuth{ClientID: "1", ClientSecret: "sec", RedirectURI: "https://x.test/cb", TokenURL: srv.URL}
	before := time.Now()
	tok, exp, err := o.Exchange(context.Background(), "good")
	if err != nil || tok != "tok" || exp == nil || exp.Before(before.Add(time.Hour+59*time.Minute)) {
		t.Fatalf("%q %v %v", tok, exp, err)
	}
	if got["grant_type"] != "authorization_code" || got["client_secret"] != "sec" || got["redirect_uri"] != "https://x.test/cb" {
		t.Errorf("request %v", got)
	}
	_, _, err = o.Exchange(context.Background(), "bad")
	if err == nil || !strings.Contains(err.Error(), "authorization code is invalid") || !strings.Contains(err.Error(), "check the code") {
		t.Errorf("error %v", err)
	}
}
