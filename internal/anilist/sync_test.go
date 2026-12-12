// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// listServer answers Viewer and MediaListCollection requests. chunk(n) returns
// the body for 1-based chunk n.
func listServer(t *testing.T, chunk func(n int) []byte) (testSyncer, *atomic.Int32) {
	t.Helper()
	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(req.Query, "Viewer") {
			_, _ = w.Write(fixture(t, "viewer.json"))
			return
		}
		if req.Variables["userId"] != float64(42) {
			t.Errorf("userId = %v", req.Variables["userId"])
		}
		n := int(req.Variables["chunk"].(float64))
		_, _ = w.Write(chunk(n))
	}))
	t.Cleanup(srv.Close)
	return testSyncer{testList(t, srv.URL, "tok")}, &reqs
}

// testList builds the list adapter against url, with the given token and no real waiting.
func testList(t *testing.T, url, token string) animelist.Provider {
	t.Helper()
	p, err := Adapter(WithSleep(func(context.Context, time.Duration) error { return nil })).New(
		provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"url": url}},
		provider.Deps{Secret: func(context.Context, string) (string, error) { return token, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// testSyncer is what the orchestrator calls: a sync of the list into the catalog.
type testSyncer struct{ p animelist.Provider }

func (s testSyncer) Sync(ctx context.Context, st *store.Store, statuses []string) (listsync.Result, error) {
	return listsync.New(s.p, statuses).Sync(ctx, st)
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func fixtureChunks(t *testing.T) func(int) []byte {
	return func(n int) []byte { return fixture(t, fmt.Sprintf("list_chunk%d.json", n)) }
}

func TestSyncFixtures(t *testing.T) {
	ctx := context.Background()
	c, reqs := listServer(t, fixtureChunks(t))
	st := openStore(t)

	res, err := c.Sync(ctx, st, []string{"CURRENT", "PLANNING"})
	if err != nil {
		t.Fatal(err)
	}
	if res != (listsync.Result{Added: 3}) {
		t.Fatalf("result = %+v", res)
	}
	if got := reqs.Load(); got != 3 { // viewer + two chunks
		t.Fatalf("requests = %d, want 3", got)
	}

	// RELEASING with nextAiringEpisode and episodes: null.
	s, err := st.GetSeries(ctx, 1001)
	if err != nil {
		t.Fatal(err)
	}
	if s.Episodes != nil || s.NextAiringEp == nil || *s.NextAiringEp != 6 ||
		s.NextAiringAt == nil || s.NextAiringAt.Unix() != 1792000000 ||
		s.AiringStatus != "RELEASING" || s.ListStatus != "CURRENT" || s.Progress != 5 || !s.Monitored {
		t.Fatalf("series 1001 = %+v", s)
	}
	if ids := externalIDs(t, st, 1001); ids != "anilist:1001 (entry) mal:2001" {
		t.Fatalf("external IDs of 1001 = %s", ids)
	}
	// Movie not yet released: no mal id, no airing data, no season year (the start
	// year stands in).
	s, _ = st.GetSeries(ctx, 1002)
	if ids := externalIDs(t, st, 1002); ids != "anilist:1002 (entry)" {
		t.Fatalf("external IDs of 1002 = %s", ids)
	}
	if s.SeasonYear == nil || *s.SeasonYear != 2027 || s.NextAiringEp != nil || s.NextAiringAt != nil ||
		s.Episodes == nil || *s.Episodes != 1 || s.TitleEnglish != "" {
		t.Fatalf("series 1002 = %+v", s)
	}

	// Titles: main kinds, non-Latin synonyms, duplicates of a main title dropped.
	ts, err := st.ListTitles(ctx, 1001)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]store.TitleKind{}
	for _, tt := range ts {
		kinds[tt.Title] = tt.Kind
		if tt.Normalized == "" {
			t.Errorf("title %q has no normalized form", tt.Title)
		}
	}
	want := map[string]store.TitleKind{
		"Hoshi no Uta": store.TitleMain, "Song of the Stars": store.TitleMain, "星の歌": store.TitleMain,
		"星の歌 第2期": store.TitleSynonym, "Песня звёзд": store.TitleSynonym, "별의 노래": store.TitleSynonym,
	}
	if len(kinds) != len(want) {
		t.Fatalf("titles = %v", kinds)
	}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("title %q kind = %q, want %q", k, kinds[k], v)
		}
	}

	// Relations, including to a series that is not tracked (900).
	rels, _ := st.ListRelations(ctx, 1001)
	if len(rels) != 2 || rels[1].Namespace != "anilist" || rels[1].RelatedID != "900" || rels[1].RelationType != "PREQUEL" {
		t.Fatalf("relations = %+v", rels)
	}
	// The entry listed twice (custom list) is stored once.
	if all, _ := st.ListSeries(ctx); len(all) != 3 {
		t.Fatalf("series count = %d", len(all))
	}
}

func TestSyncUnmonitorsAndKeepsUserFields(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	folder := "/mnt/anime/Mori"
	for _, s := range []store.Series{
		{ID: 1003, Monitored: true, FolderPath: &folder, FolderLocked: true, UpdatedAt: time.Now()},
		{ID: 5555, Monitored: true}, // left the list
		{ID: 6666, Monitored: false},
	} {
		if err := st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
		storetest.AniListID(ctx, t, st, s.ID)
	}
	c, _ := listServer(t, fixtureChunks(t))
	res, err := c.Sync(ctx, st, []string{"CURRENT"})
	if err != nil {
		t.Fatal(err)
	}
	if res != (listsync.Result{Added: 2, Updated: 1, Unmonitored: 1}) {
		t.Fatalf("result = %+v", res)
	}
	if s, _ := st.GetSeries(ctx, 5555); s.Monitored {
		t.Error("5555 should be unmonitored")
	}
	if _, err := st.GetSeries(ctx, 5555); err != nil {
		t.Error("unmonitored series must not be deleted")
	}
	s, _ := st.GetSeries(ctx, 1003)
	if s.FolderPath == nil || *s.FolderPath != folder || !s.FolderLocked || s.Format != "OVA" {
		t.Fatalf("1003 = %+v", s)
	}

	// A second sync is idempotent.
	res, err = c.Sync(ctx, st, []string{"CURRENT"})
	if err != nil || res != (listsync.Result{Updated: 3}) {
		t.Fatalf("second sync = %+v, %v", res, err)
	}
}

func TestSyncFetchErrorChangesNothing(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	if err := st.UpsertSeries(ctx, store.Series{ID: 5555, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	c, _ := listServer(t, func(n int) []byte {
		if n == 2 {
			return []byte(`{"errors":[{"message":"boom","status":400}]}`)
		}
		return fixture(t, "list_chunk1.json")
	})
	if _, err := c.Sync(ctx, st, []string{"CURRENT"}); err == nil {
		t.Fatal("expected error")
	}
	if all, _ := st.ListSeries(ctx); len(all) != 1 || !all[0].Monitored {
		t.Fatalf("store changed: %+v", all)
	}
}

func TestSyncRequestBudget(t *testing.T) {
	const n = 500
	var b strings.Builder
	b.WriteString(`{"data":{"MediaListCollection":{"hasNextChunk":false,"lists":[{"entries":[`)
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"status":"CURRENT","progress":1,"media":{"id":%d,"idMal":null,`+
			`"title":{"romaji":"Title %d","english":null,"native":null},"synonyms":["Alt %d"],`+
			`"format":"TV","status":"FINISHED","episodes":12,"seasonYear":2020,`+
			`"nextAiringEpisode":null,"relations":{"edges":[{"relationType":"SEQUEL","node":{"id":%d}}]}}}`,
			i, i, i, i+10000)
	}
	b.WriteString(`]}]}}}`)
	c, reqs := listServer(t, func(int) []byte { return []byte(b.String()) })
	st := openStore(t)
	res, err := c.Sync(context.Background(), st, []string{"CURRENT"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != n {
		t.Fatalf("added = %d", res.Added)
	}
	if got := reqs.Load(); got > 5 {
		t.Fatalf("requests = %d, want <= 5", got)
	}
}

func TestSyncNeedsStatuses(t *testing.T) {
	c, _ := listServer(t, fixtureChunks(t))
	if _, err := c.Sync(context.Background(), openStore(t), nil); err == nil {
		t.Fatal("expected error")
	}
}

// externalIDs lists the external IDs of a series as "ns:id (entry) ns:id".
func externalIDs(t *testing.T, st *store.Store, id int64) string {
	t.Helper()
	ids, err := st.ExternalIDsOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ids {
		s := e.String()
		if e.Entry {
			s += " (entry)"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}
