// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/kitsu"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// A Kitsu list: the real adapter (internal/kitsu) against a fake of Kitsu's JSON:API
// that answers with the shapes recorded in internal/kitsu/testdata. The entry's mappings are
// the cross references of the sync, as in the real service.

// KitsuEntry is one library entry of the fake Kitsu account.
type KitsuEntry struct {
	// ID is the Kitsu anime ID.
	ID       int    `yaml:"id"`
	Status   string `yaml:"status"` // Kitsu's: current (default), planned, completed, on_hold, dropped
	Progress int    `yaml:"progress"`
	// Mappings are the entry's mappings to other sites; 0: none.
	AniList int `yaml:"anilist"`
	MAL     int `yaml:"mal"`
	AniDB   int `yaml:"anidb"`
}

const kitsuToken = "e2e-kitsu-token" //nolint:gosec // G101: fake token of the test Kitsu API

// startKitsu starts the fake Kitsu and returns the list provider that reads it.
func (w *world) startKitsu(t *testing.T, now func() time.Time, sleep func(context.Context, time.Duration) error) animelist.Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(w.serveKitsu))
	t.Cleanup(srv.Close)
	token := oauth.Token{AccessToken: kitsuToken, RefreshToken: "unused", Expiry: now().Add(30 * 24 * time.Hour)}.Encode()
	inst := provider.Instance{Kind: provider.KindList, Name: kitsu.Type, Type: kitsu.Type,
		Settings: map[string]any{"url": srv.URL}}
	reg := animelist.NewRegistry()
	reg.MustRegister(kitsu.Adapter(kitsu.WithSleep(sleep)))
	p, err := reg.Build(inst, provider.Deps{Now: now,
		Secrets: func(context.Context, string) (string, error) { return token, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (w *world) serveKitsu(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rw.Header().Set("Content-Type", "application/vnd.api+json")
	if w.kitsuDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	authed := r.Header.Get("Authorization") == "Bearer "+kitsuToken
	q := r.URL.Query()
	switch r.URL.Path {
	case "/users":
		if !authed {
			_, _ = rw.Write([]byte(`{"data":[]}`))
			return
		}
		_, _ = rw.Write([]byte(`{"data":[{"id":"1","type":"users","attributes":{"name":"e2e","slug":"e2e"}}]}`))
	case "/library-entries":
		if !authed {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rows []KitsuEntry
		for _, e := range w.kitsu {
			if e.Status == "" {
				e.Status = "current"
			}
			if want := q.Get("filter[status]"); want == "" || strings.Contains(","+want+",", ","+e.Status+",") {
				rows = append(rows, e)
			}
		}
		limit, _ := strconv.Atoi(q.Get("page[limit]"))
		offset, _ := strconv.Atoi(q.Get("page[offset]"))
		end := min(offset+max(limit, 1), len(rows))
		doc := map[string]any{"data": []any{}, "included": []any{}, "links": map[string]any{}}
		var data, included []any
		for _, e := range rows[min(offset, end):end] {
			id := strconv.Itoa(e.ID)
			var refs []any
			for _, m := range []struct {
				site string
				id   int
			}{{"myanimelist/anime", e.MAL}, {"anilist/anime", e.AniList}, {"anidb", e.AniDB}} {
				if m.id > 0 {
					mid := "m" + id + "-" + m.site
					refs = append(refs, map[string]any{"type": "mappings", "id": mid})
					included = append(included, map[string]any{"type": "mappings", "id": mid,
						"attributes": map[string]any{"externalSite": m.site, "externalId": strconv.Itoa(m.id)}})
				}
			}
			included = append(included, map[string]any{"type": "anime", "id": id,
				"relationships": map[string]any{"mappings": map[string]any{"data": refs}}})
			data = append(data, map[string]any{"type": "libraryEntries", "id": "le" + id,
				"attributes":    map[string]any{"status": e.Status, "progress": e.Progress, "reconsuming": false},
				"relationships": map[string]any{"anime": map[string]any{"data": map[string]any{"type": "anime", "id": id}}}})
		}
		doc["data"], doc["included"] = data, included
		if end < len(rows) {
			doc["links"] = map[string]any{"next": "https://kitsu.invalid/next"}
		}
		_ = json.NewEncoder(rw).Encode(doc)
	default:
		http.NotFound(rw, r)
	}
}
