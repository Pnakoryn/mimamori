// SPDX-License-Identifier: GPL-3.0-or-later

package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/mediaserver/mediaservertest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

const testKey = "jf-test-key-1234"

// fake is a Jellyfin stand-in (shapes follow the 10.8 API). It sees Jellyfin's paths
// (/media/anime), not the local ones (/mnt/anime).
type fake struct {
	*httptest.Server
	mu      sync.Mutex
	users   string // the /Users answer
	items   []string
	reqs    []string // "METHOD path?query"
	bodies  []string
	badAuth bool

	itemsStatus int    // when set, /Items answers this status
	itemsBody   string // with this body
}

const oneUser = `[{"Name":"alice","Id":"u1"}]`

func newFake(t *testing.T, badAuth bool) *fake {
	t.Helper()
	f := &fake{users: oneUser, badAuth: badAuth}
	// 1200 filler episodes after the real ones exercise paging.
	f.items = append(f.items,
		`{"Path":"/media/anime/Frieren/Frieren - 01.mkv","UserData":{"Played":true,"LastPlayedDate":"2026-03-01T20:00:00.0000000Z"}}`,
		`{"Path":"/media/anime/Frieren/Frieren - 02.mkv","UserData":{"Played":false}}`,
		`{"Path":"/media/other/Elsewhere - 01.mkv","UserData":{"Played":true}}`,
		`{"UserData":{"Played":true}}`,
		`{"Path":"/media/anime/Frieren/Frieren - 01.mkv","UserData":{"Played":true}}`)
	for i := range 1200 {
		f.items = append(f.items, fmt.Sprintf(`{"Path":"/media/anime/Filler/Filler - %04d.mkv","UserData":{"Played":false}}`, i))
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI())
		f.bodies = append(f.bodies, string(b))
		f.mu.Unlock()
		if f.badAuth || r.Header.Get("Authorization") != `MediaBrowser Token="`+testKey+`"` {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/System/Info":
			_, _ = w.Write([]byte(`{"ServerName":"jf","Version":"10.8.13"}`))
		case "/Users":
			_, _ = w.Write([]byte(f.users))
		// Jellyfin 12 has only GET /Items?userId= (no /Users/{id}/Items): the old path
		// falls through to the 404 below.
		case "/Items":
			if f.itemsStatus != 0 {
				w.WriteHeader(f.itemsStatus)
				_, _ = w.Write([]byte(f.itemsBody))
				return
			}
			if r.URL.Query().Get("userId") != "u1" || !r.URL.Query().Has("isPlayed") { // TestPlayed checks isPlayed=true
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			end := min(start+limit, len(f.items))
			_, _ = fmt.Fprintf(w, `{"Items":[%s],"TotalRecordCount":%d}`, strings.Join(f.items[start:end], ","), len(f.items))
		case "/Library/Refresh", "/Library/Media/Updated":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func build(t *testing.T, f *fake, settings map[string]any, key string, log *providertest.Log) mediaserver.Server {
	t.Helper()
	s := map[string]any{"url": f.URL, "path_map": []map[string]any{{"local": "/mnt/anime", "remote": "/media/anime"}}}
	for k, v := range settings {
		s[k] = v
	}
	deps := provider.Deps{Secrets: func(_ context.Context, name string) (string, error) {
		if name != "media_servers.jf.api_key" {
			t.Errorf("asked for secret %q", name)
		}
		return key, nil
	}}
	if log != nil {
		deps.Log = log.Logger()
	}
	return providertest.CheckAdapter(t, mediaserver.APIVersion, Adapter(), provider.Instance{Name: "jf", Settings: s}, deps)
}

func TestContract(t *testing.T) {
	var log providertest.Log
	mediaservertest.Run(t, mediaservertest.Harness{Root: "/mnt/anime",
		Secrets: []string{testKey}, Log: &log,
		New: func(t *testing.T, sc mediaservertest.Scenario) mediaserver.Server {
			return build(t, newFake(t, sc == mediaservertest.Unauthorized), nil, testKey, &log)
		}})
}

func TestRefresh(t *testing.T) {
	f := newFake(t, false)
	s := build(t, f, nil, testKey, nil)
	ctx := context.Background()
	if err := s.Refresh(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(ctx, []string{"/mnt/anime/Frieren"}); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); len(got) != 2 || got[0] != "POST /Library/Refresh" || got[1] != "POST /Library/Media/Updated" {
		t.Fatalf("requests = %v", got)
	}
	var body struct {
		Updates []struct{ Path, UpdateType string }
	}
	if err := json.Unmarshal([]byte(f.bodies[1]), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Updates) != 1 || body.Updates[0].Path != "/media/anime/Frieren" || body.Updates[0].UpdateType != "Modified" {
		t.Errorf("body = %s", f.bodies[1])
	}
}

func TestPlayed(t *testing.T) {
	f := newFake(t, false)
	f.users = `[{"Name":"other","Id":"u2"},{"Name":"Max","Id":"u1"}]`
	pr, ok := build(t, f, map[string]any{"user": "mAx"}, testKey, nil).(mediaserver.PlayedReader)
	if !ok {
		t.Fatal("not a PlayedReader")
	}
	got, err := pr.Played(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 1205 items over three pages; the one without a path is skipped.
	if want := 1204; len(got) != want {
		t.Fatalf("got %d items, want %d", len(got), want)
	}
	if got[0].Path != "/mnt/anime/Frieren/Frieren - 01.mkv" || got[0].PlayedAt.Format("2006-01-02T15:04") != "2026-03-01T20:00" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Path != "/mnt/anime/Frieren/Frieren - 02.mkv" || !got[1].PlayedAt.IsZero() {
		t.Errorf("second = %+v", got[1])
	}
	var pages int
	for _, r := range f.requests() {
		if strings.HasPrefix(r, "GET /Items?") {
			pages++
			if !strings.Contains(r, "isPlayed=true") || !strings.Contains(r, "userId=u1") {
				t.Errorf("request lacks isPlayed=true or userId=u1: %s", r)
			}
		}
	}
	if pages != 3 {
		t.Errorf("pages = %d, want 3", pages)
	}
}

func TestPlayedFailsClosed(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, false)
	if _, err := build(t, f, nil, testKey, nil).(mediaserver.PlayedReader).Played(ctx); !errors.Is(err, mediaserver.ErrNoUser) {
		t.Errorf("no user: err = %v", err)
	}
	_, err := build(t, f, map[string]any{"user": "ghost"}, testKey, nil).(mediaserver.PlayedReader).Played(ctx)
	if err == nil || !strings.Contains(err.Error(), `no user named "ghost"`) {
		t.Errorf("unknown user: err = %v", err)
	}
	f.users = `not json`
	if _, err := build(t, f, map[string]any{"user": "alice"}, testKey, nil).(mediaserver.PlayedReader).Played(ctx); err == nil {
		t.Error("non-JSON /Users: no error")
	}
	if _, err := build(t, newFake(t, true), map[string]any{"user": "alice"}, testKey, nil).(mediaserver.PlayedReader).Played(ctx); err == nil {
		t.Error("401: no error")
	}
	// /Users succeeds; the items endpoint fails.
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"401": {http.StatusUnauthorized, ""}, "non-JSON": {http.StatusOK, "<html>"},
		// JSON that is not an items answer (what Jellyfin 12 gave for /Users/{id}/Items).
		"no TotalRecordCount": {http.StatusOK, `{"Name":"alice","Id":"u1"}`},
	} {
		f := newFake(t, false)
		f.itemsStatus, f.itemsBody = c.status, c.body
		got, err := build(t, f, map[string]any{"user": "alice"}, testKey, nil).(mediaserver.PlayedReader).Played(ctx)
		if err == nil || len(got) != 0 {
			t.Errorf("items %s: got %d items, err = %v", name, len(got), err)
		}
		var reachedItems bool
		for _, r := range f.requests() {
			reachedItems = reachedItems || strings.HasPrefix(r, "GET /Items?")
		}
		if !reachedItems {
			t.Errorf("items %s: never reached the items endpoint", name)
		}
	}
}

func TestCheck(t *testing.T) {
	c, ok := build(t, newFake(t, false), nil, testKey, nil).(provider.Checker)
	if !ok {
		t.Fatal("the server has no connection test")
	}
	if err := c.Check(context.Background()); err != nil {
		t.Errorf("Check: %v", err)
	}
	c = build(t, newFake(t, false), nil, "wrong", nil).(provider.Checker)
	if err := c.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("a wrong key gave %v", err)
	}
	c = build(t, newFake(t, false), nil, "", nil).(provider.Checker)
	if err := c.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("no key gave %v", err)
	}
}

func TestBuildRefuses(t *testing.T) {
	a := Adapter()
	for name, settings := range map[string]map[string]any{
		"no url":      {},
		"not http":    {"url": "ftp://jf"},
		"credentials": {"url": "http://admin:secret@jf:8096"},
	} {
		_, err := a.New(provider.Instance{Name: "jf", Kind: provider.KindMediaServer, Type: Type, Settings: settings}, provider.Deps{})
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}
