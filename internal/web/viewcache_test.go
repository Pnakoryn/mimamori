// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// A cached view is computed once per write generation, configuration and viewTTL.
func TestCachedViewKeys(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	now := testNow
	e.srv.now = func() time.Time { return now }
	n := 0
	get := func() int {
		t.Helper()
		v, err := cachedView(ctx, e.srv, "test", func(context.Context) (int, error) { n++; return n, nil })
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// twice gets the view twice; both must be the computation it expects.
	twice := func(want int) {
		t.Helper()
		if a, b := get(), get(); a != want || b != want {
			t.Fatalf("got %d then %d, want %d both times", a, b, want)
		}
	}
	twice(1)
	if err := e.st.SetSeriesMonitored(ctx, 130003, false); err != nil {
		t.Fatal(err)
	}
	if get() != 2 {
		t.Fatal("a write did not invalidate the view")
	}
	e.cfg.LibraryRoot = t.TempDir()
	if get() != 3 {
		t.Fatal("a changed setting did not invalidate the view")
	}
	now = now.Add(viewTTL)
	twice(4) // the age bound: computed again once, then cached
}

// seriesByID returns the series of GET /api/series (the cached series list) by id.
func (e *env) seriesByID() map[int64]api.SeriesView {
	e.t.Helper()
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	out := map[int64]api.SeriesView{}
	for _, v := range list {
		out[v.ID] = v
	}
	return out
}

// The cached views change after the owner's own actions (skip, approve, follow) and after
// what a run writes.
func TestCachedViewsFollowWrites(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	e.approveMode()
	ctx := context.Background()

	// Approve: the download shows on the dashboard's live panel at once.
	ids := e.queue(1)
	before := e.page("GET", "/", nil, 200).Body.String()
	if strings.Contains(before, `id="dl-`) {
		t.Fatalf("a download before the approval:\n%s", before)
	}
	e.do("POST", "/api/approvals/"+itoa(ids[0])+"/approve", nil, 200, nil)
	if b := e.page("GET", "/", nil, 200).Body.String(); !strings.Contains(b, `id="dl-`) {
		t.Errorf("the approved download is not on the dashboard:\n%s", mainOf(t, b))
	}

	// Skip: the wanted episodes leave the series list.
	if v := e.seriesByID()[154587]; v.WantedCount == 0 {
		t.Fatalf("Frieren wants nothing to start with: %+v", v)
	}
	e.do("POST", "/api/series/154587/skip", `{"all":true,"confirm":true}`, 200, nil)
	if v := e.seriesByID()[154587]; v.WantedCount != 0 {
		t.Errorf("after skip all: wanted %d", v.WantedCount)
	}

	// Follow: the new series is in the list.
	if _, ok := e.seriesByID()[182255]; ok {
		t.Fatal("182255 before the follow")
	}
	var fb api.FollowBody
	e.do("POST", "/api/follow", map[string]any{"anilist_id": 182255}, 200, &fb)
	if _, ok := e.seriesByID()[fb.SeriesID]; !ok {
		t.Errorf("the followed series %d is not in the list", fb.SeriesID)
	}

	// A run: what it writes (a finished download) is in the activity feed.
	e.page("GET", "/ui/live", nil, 200)
	fin := testNow
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: strings.Repeat("9", 40), SeriesID: ptr(int64(130003)),
		EpFrom: ptr(9), EpTo: ptr(9), State: store.DownloadCompleted, AddedAt: testNow, FinishedAt: &fin}); err != nil {
		t.Fatal(err)
	}
	if b := e.page("GET", "/ui/live", nil, 200).Body.String(); !strings.Contains(b, "ep 9") {
		t.Errorf("the run's download is not in the feed:\n%s", b)
	}
}

// /ui/live answers its own ETag with 304 while nothing changed, and 200 after a write.
func TestLivePollETag(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	poll := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/ui/live", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	first := poll("")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || first.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("first poll: %d, ETag %q, Cache-Control %q", first.Code, tag, first.Header().Get("Cache-Control"))
	}
	if rec := poll(tag); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != tag {
		t.Fatalf("unchanged poll: %d, %d bytes, ETag %q", rec.Code, rec.Body.Len(), rec.Header().Get("ETag"))
	}
	if rec := poll(`"other", W/` + tag); rec.Code != http.StatusNotModified {
		t.Errorf("a list naming the weak tag: %d", rec.Code)
	}
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: strings.Repeat("7", 40),
		SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3), State: store.DownloadQueued, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	rec := poll(tag)
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") == tag {
		t.Fatalf("after a write: %d, ETag %q (was %q)", rec.Code, rec.Header().Get("ETag"), tag)
	}
}

// unmappedFolders is cached by write generation: a second call reads no library files.
func TestUnmappedFoldersCached(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.srv.unmappedFolders(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Plant a sentinel in the cache entry: a recompute would replace it.
	e.srv.views.mu.Lock()
	ent, ok := e.srv.views.m["unmapped"]
	if !ok {
		e.srv.views.mu.Unlock()
		t.Fatal("unmappedFolders left no cache entry")
	}
	ent.v = []folderRow{{Path: "sentinel"}}
	e.srv.views.m["unmapped"] = ent
	e.srv.views.mu.Unlock()
	rows, err := e.srv.unmappedFolders(ctx, nil)
	if err != nil || len(rows) != 1 || rows[0].Path != "sentinel" {
		t.Fatalf("second call without a write recomputed: %+v, %v", rows, err)
	}
	if err := e.srv.o.Store.UpsertSeries(ctx, store.Series{ID: 990001, TitleRomaji: "Gen bump"}); err != nil {
		t.Fatal(err)
	}
	rows, err = e.srv.unmappedFolders(ctx, nil)
	if err != nil || (len(rows) == 1 && rows[0].Path == "sentinel") {
		t.Fatalf("call after a write served the cache: %+v, %v", rows, err)
	}
}
