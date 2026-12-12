// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
)

var submitButton = regexp.MustCompile(`<button[^>]*type="submit"[^>]*>([^<]*)</button>`)

// The AniList card has one Save, and it stores the client id, the secret and the token and
// verifies the token in force; there is no separate Test or Verify.
func TestAniListCardHasOneSave(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	ctx := context.Background()
	card := func() string {
		body := e.page("GET", "/settings/lists", nil, 200).Body.String()
		i := strings.Index(body, `<section class="panel" id="c-anilist">`)
		if i < 0 {
			t.Fatalf("no AniList card:\n%s", body)
		}
		return body[i : i+strings.Index(body[i:], "</section>")]
	}
	saves := 0
	for _, m := range submitButton.FindAllStringSubmatch(card(), -1) {
		label := strings.TrimSpace(m[1])
		if strings.Contains(label, "Save") || strings.Contains(label, "Verify") || strings.Contains(label, "Test") {
			saves++
			if label != "Save" {
				t.Errorf("submit %q", label)
			}
		}
	}
	if saves != 1 {
		t.Errorf("%d saving submits on the AniList card:\n%s", saves, card())
	}

	tok := "tok-card"
	f.users[tok] = "carduser"
	loc := e.post("/settings/anilist", url.Values{"anilist_client_id": {"123"}, "anilist_client_secret": {"s3cret"}, "anilist_token": {tok}})
	if !strings.Contains(loc, "Connected+as+carduser") {
		t.Fatalf("save redirects to %q", loc)
	}
	if st, err := anilist.LoadToken(ctx, e.vault); err != nil || st.AccessToken != tok || st.UserName != "carduser" {
		t.Errorf("stored token %+v, %v", st, err)
	}
	if got, _ := e.srv.secretValue(ctx, "anilist.client_secret"); got != "s3cret" || e.srv.effective(ctx).AniList.ClientID != "123" {
		t.Error("the client id or secret was not saved")
	}

	// An empty token and secret keep the stored ones; the Save verifies the token in force.
	if loc := e.post("/settings/anilist", url.Values{"anilist_client_id": {"123"}, "anilist_client_secret": {""}, "anilist_token": {""}}); !strings.Contains(loc, "Connected+as+carduser") {
		t.Errorf("save without changes redirects to %q", loc)
	}
	delete(f.users, tok) // revoked at AniList
	body := e.page("POST", "/settings/anilist", url.Values{"anilist_client_id": {"123"}}, 200).Body.String()
	if !strings.Contains(body, "AniList did not accept the token in use") || !strings.Contains(body, `role="alert"`) {
		t.Errorf("save with a revoked token shows no error:\n%s", body)
	}
	if got, _ := e.srv.secretValue(ctx, "anilist.client_secret"); got != "s3cret" {
		t.Error("an empty secret field cleared the secret")
	}
}

func TestLoopbackHost(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"127.0.0.1:8099": true, "localhost": true, "LOCALHOST:80": true, "[::1]:8085": true, "app.localhost:1": true,
		"10.0.0.5:8085": false, "anime.lan": false, "example.com:443": false, "": false, "[::]:80": false,
	} {
		if got := loopbackHost(host); got != want {
			t.Errorf("loopbackHost(%q) = %v", host, got)
		}
	}
}
