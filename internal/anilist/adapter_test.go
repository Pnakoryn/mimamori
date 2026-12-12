// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

const secretToken = "test-token-4711"

// listEntry is the state of one anime on the fake service's list.
type listEntry struct {
	status   string
	progress float64
}

// entryOffset turns a media ID into the fake's list entry ID, which AniList keeps apart.
const entryOffset = 100000

// notFoundBody is AniList's answer for a media or list entry that does not exist.
const notFoundBody = `{"errors":[{"message":"Not Found.","status":404}],"data":null}`

// fakeService answers like AniList from the recorded fixtures: Viewer, the list in chunks
// (filtered by status), media lookups by id_in / idMal_in, and the list writes
// (SaveMediaListEntry, MediaList by user and media, DeleteMediaListEntry by entry ID) on a
// copy of the fixture list, whose anime are the ones it knows. It is down (HTTP 503) when up
// is false, and rejects any token but secretToken.
func fakeService(t *testing.T, up bool) string {
	t.Helper()
	type listFile struct {
		Data struct {
			Collection struct {
				HasNextChunk bool `json:"hasNextChunk"`
				Lists        []struct {
					Entries []map[string]any `json:"entries"`
				} `json:"lists"`
			} `json:"MediaListCollection"`
		} `json:"data"`
	}
	var chunks []listFile
	for _, name := range []string{"list_chunk1.json", "list_chunk2.json"} {
		var f listFile
		if err := json.Unmarshal(fixture(t, name), &f); err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, f)
	}
	var mu sync.Mutex
	state := map[float64]listEntry{}
	known := map[float64]map[string]any{}
	for _, f := range chunks {
		for _, l := range f.Data.Collection.Lists {
			for _, e := range l.Entries {
				m := e["media"].(map[string]any)
				state[m["id"].(float64)] = listEntry{e["status"].(string), e["progress"].(float64)}
				known[m["id"].(float64)] = m
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !up {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		authed := r.Header.Get("Authorization") == "Bearer "+secretToken
		writes := []string{"SaveMediaListEntry", "DeleteMediaListEntry", "MediaList("}
		if !authed && slices.ContainsFunc(writes, func(s string) bool { return strings.Contains(req.Query, s) }) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.Contains(req.Query, "SaveMediaListEntry"):
			id, _ := req.Variables["mediaId"].(float64)
			m, ok := known[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(notFoundBody))
				return
			}
			e := state[id] // a new entry starts at 0
			e.status = req.Variables["status"].(string)
			if p, ok := req.Variables["progress"].(float64); ok {
				e.progress = p
			}
			state[id] = e
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"SaveMediaListEntry": map[string]any{
				"id": id + entryOffset, "status": e.status, "progress": e.progress, "media": m}}})
		case strings.Contains(req.Query, "DeleteMediaListEntry"):
			id, _ := req.Variables["id"].(float64)
			if _, ok := state[id-entryOffset]; !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(notFoundBody))
				return
			}
			delete(state, id-entryOffset)
			_, _ = w.Write([]byte(`{"data":{"DeleteMediaListEntry":{"deleted":true}}}`))
		case strings.Contains(req.Query, "MediaList("):
			id, _ := req.Variables["mediaId"].(float64)
			if _, ok := state[id]; !ok || req.Variables["userId"] != float64(42) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(notFoundBody))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"MediaList": map[string]any{"id": id + entryOffset}}})
		case strings.Contains(req.Query, "Viewer"):
			if !authed {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write(fixture(t, "viewer.json"))
		case strings.Contains(req.Query, "MediaListCollection"):
			if !authed {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			n := int(req.Variables["chunk"].(float64))
			want, _ := req.Variables["statuses"].([]any)
			out := chunks[n-1]
			lists := make([]struct {
				Entries []map[string]any `json:"entries"`
			}, len(out.Data.Collection.Lists))
			for i, l := range out.Data.Collection.Lists {
				for _, e := range l.Entries {
					s, ok := state[e["media"].(map[string]any)["id"].(float64)]
					if ok && (len(want) == 0 || slices.Contains(want, any(s.status))) {
						lists[i].Entries = append(lists[i].Entries, map[string]any{
							"status": s.status, "progress": s.progress, "media": e["media"]})
					}
				}
			}
			out.Data.Collection.Lists = lists
			_ = json.NewEncoder(w).Encode(out)
		case strings.Contains(req.Query, "search:"):
			q, _ := req.Variables["q"].(string)
			var media []any
			for _, f := range chunks {
				for _, l := range f.Data.Collection.Lists {
					for _, e := range l.Entries {
						m := e["media"].(map[string]any)
						english, _ := m["title"].(map[string]any)["english"].(string)
						if strings.Contains(strings.ToLower(english), strings.ToLower(q)) {
							media = append(media, m)
						}
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"Page": map[string]any{"media": media}}})
		case strings.Contains(req.Query, "media("):
			var media []any
			for _, f := range chunks {
				for _, l := range f.Data.Collection.Lists {
					for _, e := range l.Entries {
						m := e["media"].(map[string]any)
						if matches(req.Variables["ids"], m["id"]) || matches(req.Variables["malIds"], m["idMal"]) {
							media = append(media, m)
						}
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"Page": map[string]any{"media": media}}})
		default:
			t.Errorf("unexpected query %q", req.Query)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func matches(ids, id any) bool {
	list, _ := ids.([]any)
	return id != nil && slices.Contains(list, id)
}

func noSleep(context.Context, time.Duration) error { return nil }

func TestListContract(t *testing.T) {
	animelisttest.Run(t, animelisttest.Harness{
		Secrets:  []string{secretToken},
		Writable: true,
		New: func(t *testing.T, sc animelisttest.Scenario) animelist.Provider {
			token := secretToken
			if sc == animelisttest.Unauthorized {
				token = "rejected"
			}
			inst := provider.Instance{Kind: provider.KindList, Name: Type, Type: Type,
				Settings: map[string]any{"url": fakeService(t, true)}}
			return providertest.CheckAdapter(t, animelist.APIVersion, Adapter(WithSleep(noSleep)), inst, provider.Deps{
				Secrets: func(_ context.Context, name string) (string, error) {
					if name != "anilist.token" {
						t.Errorf("secret %q asked for, want the section name anilist.token", name)
					}
					return token, nil
				}})
		},
	})
}

func TestMetadataContract(t *testing.T) {
	metadatatest.Run(t, metadatatest.Harness{
		Known: []provider.ExternalID{
			{Namespace: provider.NSAniList, ID: "1001"},
			{Namespace: provider.NSMAL, ID: "2001"}, // the same entry by its MyAnimeList ID
			{Namespace: provider.NSAniList, ID: "1002"},
		},
		Unknown:     provider.ExternalID{Namespace: provider.NSAniList, ID: "999999999"},
		SearchQuery: "song of the",
		New: func(t *testing.T, sc metadatatest.Scenario) metadata.Provider {
			inst := provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type,
				Settings: map[string]any{"url": fakeService(t, sc == metadatatest.Normal)}}
			return providertest.CheckAdapter(t, metadata.APIVersion, MetadataAdapter(WithSleep(noSleep)), inst, provider.Deps{})
		},
	})
}

// The fixture entries come back in the shared vocabulary: both IDs, titles by kind, the
// start year standing in for a missing season, the next episode to air and the relations.
func TestListEntries(t *testing.T) {
	p := testList(t, fakeService(t, true), secretToken)
	es, err := p.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 3 {
		t.Fatalf("entries = %d, want 3 (the custom-list duplicate once)", len(es))
	}
	byID := map[string]animelist.Entry{}
	for _, e := range es {
		byID[e.ID.ID] = e
	}
	e := byID["1001"]
	if e.ID.String() != "anilist:1001" || e.Status != animelist.StatusCurrent || e.Progress != 5 {
		t.Fatalf("entry = %+v", e)
	}
	if mal, _ := e.IDs.Get(provider.NSMAL); mal != "2001" {
		t.Errorf("IDs = %v, want mal:2001", e.IDs)
	}
	m := e.Media
	if m.Episodes != 0 || m.Year != 2026 || m.NextAiring == nil || m.NextAiring.Episode != 6 || m.NextAiring.At.Unix() != 1792000000 ||
		m.Status != metadata.StatusReleasing || m.Format != metadata.FormatTV {
		t.Errorf("media = %+v", m)
	}
	if len(m.Relations) != 2 || m.Relations[0].Type != metadata.RelationPrequel || m.Relations[0].Target.String() != "anilist:900" {
		t.Errorf("relations = %+v", m.Relations)
	}
	if y := byID["1002"].Media.Year; y != 2027 {
		t.Errorf("1002 year = %d, want the start year 2027", y)
	}
	if _, ok := byID["1002"].IDs.Get(provider.NSMAL); ok {
		t.Errorf("1002 has no MyAnimeList ID, got %v", byID["1002"].IDs)
	}
}

// The account carries the token's expiry.
func TestViewerExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":42,"name":"alice"}}}`))
	}))
	defer srv.Close()
	exp := time.Unix(1_900_000_000, 0).UTC()
	a, err := testList(t, srv.URL, jwt(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))).Viewer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "42" || a.Name != "alice" || !a.Expires.Equal(exp) {
		t.Fatalf("account = %+v, want 42, max, expiring %v", a, exp)
	}
}

// A missing token is a rejected one, and both errors keep their meaning for the core.
func TestMissingToken(t *testing.T) {
	_, err := testList(t, fakeService(t, true), "").Viewer(context.Background())
	if !errors.Is(err, ErrNoToken) || !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("no token gave %v, want ErrNoToken, which is provider.ErrUnauthorized", err)
	}
	if !errors.Is(ErrUnauthorized, provider.ErrUnauthorized) {
		t.Fatal("ErrUnauthorized is not provider.ErrUnauthorized")
	}
}

// The stored token is a bare token or the JSON record of a second account's OAuth flow.
func TestStoredTokenShapes(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":42,"name":"alice"}}}`))
	}))
	defer srv.Close()
	for name, stored := range map[string]string{
		"json record": oauth.Token{AccessToken: "abc"}.Encode(),
		"bare token":  "abc",
	} {
		got = ""
		if _, err := testList(t, srv.URL, stored).Viewer(context.Background()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != "Bearer abc" {
			t.Errorf("%s: Authorization = %q, want Bearer abc", name, got)
		}
	}
	got = ""
	_, err := testList(t, srv.URL, "{broken").Viewer(context.Background())
	if !errors.Is(err, ErrNoToken) {
		t.Fatalf("broken record gave %v, want ErrNoToken", err)
	}
	if got != "" {
		t.Errorf("a request was sent with %q", got)
	}
}

func TestLookupBatches(t *testing.T) {
	var asked []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&req)
		ids, _ := req.Variables["ids"].([]any)
		asked = append(asked, len(ids))
		_, _ = w.Write([]byte(`{"data":{"Page":{"media":[]}}}`))
	}))
	defer srv.Close()
	p, err := MetadataAdapter(WithSleep(noSleep)).New(
		provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type, Settings: map[string]any{"url": srv.URL}}, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []provider.ExternalID
	for i := 1; i <= 120; i++ {
		ids = append(ids, provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.Itoa(i)})
	}
	if _, err := p.Lookup(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 3 || asked[0] != 50 || asked[1] != 50 || asked[2] != 20 {
		t.Fatalf("batch sizes = %v, want 50, 50, 20", asked)
	}
}

// The title search asks AniList for the query without a token and returns what the recorded
// answer holds: Sousou no Frieren with its AniList ID.
func TestSearchFrieren(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if r.Header.Get("Authorization") != "" || req.Variables["q"] != "frieren" || !strings.Contains(req.Query, "search: $q") {
			t.Errorf("unexpected request: auth %q, query %q, variables %v", r.Header.Get("Authorization"), req.Query, req.Variables)
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"media":[{"id":154587,"idMal":52991,
 "title":{"romaji":"Sousou no Frieren","english":"Frieren: Beyond Journey's End","native":"葬送のフリーレン"},
 "synonyms":["Frieren at the Funeral"],"format":"TV","status":"FINISHED","episodes":28,"seasonYear":2023,
 "nextAiringEpisode":null,"relations":{"edges":[]}}]}}}`))
	}))
	defer srv.Close()
	p, err := MetadataAdapter(WithSleep(noSleep)).New(
		provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type, Settings: map[string]any{"url": srv.URL}}, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := p.(metadata.Searcher)
	if !ok {
		t.Fatal("the AniList metadata provider does not implement metadata.Searcher")
	}
	ms, err := s.Search(context.Background(), "frieren")
	if err != nil || len(ms) != 1 {
		t.Fatalf("Search = %v, %v; want one hit", ms, err)
	}
	if id, _ := ms[0].IDs.Get(provider.NSAniList); id != "154587" || !strings.Contains(ms[0].Titles[0].Text+ms[0].Titles[1].Text, "Frieren") {
		t.Errorf("hit = %+v", ms[0])
	}
}

func TestAdapterRejectsBadSettings(t *testing.T) {
	_, err := Adapter().New(provider.Instance{Kind: provider.KindList, Name: Type, Type: Type,
		Settings: map[string]any{"statuses": []string{"WATCHING"}}}, provider.Deps{})
	if err == nil || !strings.Contains(err.Error(), "WATCHING") {
		t.Fatalf("unknown status: %v", err)
	}
}
