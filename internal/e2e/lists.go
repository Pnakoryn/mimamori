// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/offline"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// A second list: a MyAnimeList-like list in memory. Its entries carry their own ID
// and, like Kitsu's mappings, optionally an AniList cross reference, but no media: the
// sync looks the media up through the cross-provider mapping (the embedded offline
// database) and the AniList metadata adapter, which asks the fake AniList server.

// MALEntry is one entry of the second list.
type MALEntry struct {
	ID       int    `yaml:"id"`
	Status   string `yaml:"status"` // default CURRENT
	Progress int    `yaml:"progress"`
	// AniList is the AniList ID the entry says it is (a cross reference); 0: none.
	AniList int `yaml:"anilist"`
}

// malList serves the world's second list as an animelist.Provider of the mal namespace.
type malList struct{ w *world }

func (malList) Name() string                         { return "mal" }
func (malList) Namespace() provider.Namespace        { return provider.NSMAL }
func (malList) Capabilities() animelist.Capabilities { return animelist.Capabilities{} }

func (malList) Viewer(context.Context) (animelist.Account, error) {
	return animelist.Account{ID: "1", Name: "e2e"}, nil
}

func (l malList) List(ctx context.Context, statuses []animelist.Status) ([]animelist.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	if l.w.malDown {
		return nil, fmt.Errorf("fake MyAnimeList: down")
	}
	var out []animelist.Entry
	for _, e := range l.w.mal {
		status := animelist.Status(e.Status)
		if status == "" {
			status = animelist.StatusCurrent
		}
		if len(statuses) > 0 && !slices.Contains(statuses, status) {
			continue
		}
		id := provider.ExternalID{Namespace: provider.NSMAL, ID: strconv.Itoa(e.ID)}
		ids := provider.IDs{id}
		if e.AniList > 0 {
			ids = ids.With(provider.NSAniList, strconv.Itoa(e.AniList))
		}
		out = append(out, animelist.Entry{ID: id, IDs: ids, Status: status, Progress: e.Progress})
	}
	return out, nil
}

// serveLookup answers the AniList metadata adapter's lookup by AniList ID (id_in) from the
// catalog; it reports whether the request was one. Call it with w.mu held.
func (w *world) serveLookup(body []byte) ([]byte, bool) {
	var req struct {
		Query     string `json:"query"`
		Variables struct {
			IDs []int `json:"ids"`
		} `json:"variables"`
	}
	if json.Unmarshal(body, &req) != nil || !strings.Contains(req.Query, "id_in") {
		return nil, false
	}
	w.lookups += len(req.Variables.IDs)
	media := []any{}
	for _, id := range req.Variables.IDs {
		if m := w.catalog[id]; m != nil {
			media = append(media, m)
		}
	}
	out, _ := json.Marshal(map[string]any{"data": map[string]any{"Page": map[string]any{"media": media}}})
	return out, true
}

// resolveConflicts decides every open ID conflict as the user does on the dashboard:
// "merge" keeps the series that was there first (the conflict's other series) and merges
// the other into it, "keep" keeps them apart.
func resolveConflicts(ctx context.Context, t *testing.T, st *store.Store, how string) {
	t.Helper()
	cs, err := st.ListIDConflicts(ctx, store.ConflictOpen)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		switch how {
		case "merge":
			if c.OtherSeriesID == 0 {
				continue
			}
			if err := st.WithTx(ctx, func(tx *store.Tx) error { return tx.MergeSeries(ctx, c.OtherSeriesID, c.SeriesID) }); err != nil {
				t.Fatalf("merge %d into %d: %v", c.SeriesID, c.OtherSeriesID, err)
			}
			if err := st.SetIDConflictStatus(ctx, c.ID, store.ConflictResolved, "merged"); err != nil {
				t.Fatal(err)
			}
		case "keep":
			if err := st.SetIDConflictStatus(ctx, c.ID, store.ConflictDismissed, "kept apart"); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("resolve_conflicts: %q is not merge or keep", how)
		}
	}
}

// checkIdentity checks the catalog's series, their external IDs and the open conflicts.
func checkIdentity(ctx context.Context, t *testing.T, st *store.Store, ex Expect, fail func(string, ...any)) {
	t.Helper()
	if ex.SeriesCount != nil {
		all, err := st.ListSeries(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != *ex.SeriesCount {
			var ids []int64
			for _, s := range all {
				ids = append(ids, s.ID)
			}
			fail("%d series %v, want %d", len(all), ids, *ex.SeriesCount)
		}
	}
	for sid, want := range ex.ExternalIDs {
		got, err := st.ExternalIDsOf(ctx, int64(sid))
		if err != nil {
			t.Fatal(err)
		}
		var have []string
		for _, e := range got {
			have = append(have, e.String())
		}
		for _, id := range strings.Fields(want) {
			if !slices.Contains(have, id) {
				fail("series %d has external IDs %v, missing %s", sid, have, id)
			}
		}
	}
	if ex.Conflicts != nil {
		cs, err := st.ListIDConflicts(ctx, store.ConflictOpen)
		if err != nil {
			t.Fatal(err)
		}
		if len(cs) != *ex.Conflicts {
			var ds []string
			for _, c := range cs {
				ds = append(ds, c.Detail)
			}
			fail("%d open ID conflicts %q, want %d", len(cs), ds, *ex.Conflicts)
		}
	}
}

// malToken is the access token the fake MyAnimeList API accepts.
const malToken = "e2e-mal-token" //nolint:gosec // G101: fake token of the test MyAnimeList API

// malPageSize is how many entries a page of the fake MyAnimeList API holds, whatever limit
// is asked for (the real one caps it too), so a listing takes several requests.
const malPageSize = 2

// serveMAL answers like the MyAnimeList API v2: /users/@me and the paged animelist, in
// MyAnimeList's statuses. It is down (HTTP 503) when the step says so.
func (w *world) serveMAL(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.malDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+malToken {
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(rw, `{"error":"invalid_token","message":"token is invalid"}`)
		return
	}
	switch r.URL.Path {
	case "/users/@me":
		_, _ = io.WriteString(rw, `{"id":1,"name":"e2e"}`)
	case "/users/@me/animelist":
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		offset = min(max(offset, 0), len(w.mal))
		end := min(offset+malPageSize, len(w.mal))
		data := []any{}
		for _, e := range w.mal[offset:end] {
			status, rewatch := "watching", false
			switch e.Status {
			case "PLANNING":
				status = "plan_to_watch"
			case "PAUSED":
				status = "on_hold"
			case "COMPLETED":
				status = "completed"
			case "DROPPED":
				status = "dropped"
			case "REPEATING":
				rewatch = true
			}
			data = append(data, map[string]any{
				"node": map[string]any{"id": e.ID, "title": "e2e " + strconv.Itoa(e.ID)},
				"list_status": map[string]any{"status": status, "num_episodes_watched": e.Progress,
					"is_rewatching": rewatch, "updated_at": "2026-01-01T00:00:00+00:00"},
			})
		}
		paging := map[string]any{}
		if end < len(w.mal) {
			paging["next"] = "https://api.myanimelist.net/v2/users/@me/animelist?offset=" + strconv.Itoa(end)
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"data": data, "paging": paging})
	default:
		http.NotFound(rw, r)
	}
}

// OfflineEntry is one anime of the offline database the offline metadata adapter reads.
type OfflineEntry struct {
	AniList  int      `yaml:"anilist"`
	MAL      int      `yaml:"mal"`
	Title    string   `yaml:"title"`
	Synonyms []string `yaml:"synonyms"`
}

// offlineProvider writes entries as an anime-offline-database file in dir and returns the
// offline metadata adapter over it, built through the registry like the core does.
func offlineProvider(dir string, entries []OfflineEntry, d provider.Deps) (metadata.Provider, error) {
	var b strings.Builder
	b.WriteString(`{"license":{"name":"Open Data Commons Open Database License (ODbL) v1.0"},"lastUpdate":"2026-07-04"}` + "\n")
	for _, e := range entries {
		var src []string
		if e.AniList > 0 {
			src = append(src, "https://anilist.co/anime/"+strconv.Itoa(e.AniList))
		}
		if e.MAL > 0 {
			src = append(src, "https://myanimelist.net/anime/"+strconv.Itoa(e.MAL))
		}
		line, err := json.Marshal(map[string]any{"sources": src, "title": e.Title, "type": "TV", "synonyms": e.Synonyms})
		if err != nil {
			return nil, err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	path := filepath.Join(dir, offline.FileName)
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return nil, err
	}
	reg := metadata.NewRegistry()
	reg.MustRegister(offline.Adapter())
	return reg.Build(provider.Instance{Kind: provider.KindMetadata, Name: offline.Type, Type: offline.Type,
		Settings: map[string]any{"path": path}}, d)
}
