// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// seedDuplicate gives the env's series their AniList IDs and adds series 1000000000, the
// MyAnimeList entry of Frieren that says it is AniList 154587: a holding conflict.
func seedDuplicate(t *testing.T, e *env) store.IDConflict {
	t.Helper()
	ctx := context.Background()
	const dup = store.FirstAllocatedID
	if err := e.st.UpsertSeries(ctx, store.Series{ID: dup, TitleRomaji: "Sousou no Frieren", Format: "TV",
		Episodes: ptr(28), ListStatus: "CURRENT", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []store.ExternalID{
		{Namespace: "anilist", ID: "130003", SeriesID: 130003, Source: "list:anilist", Entry: true},
		{Namespace: "anilist", ID: "154587", SeriesID: 154587, Source: "list:anilist", Entry: true},
		{Namespace: "kitsu", ID: "46474", SeriesID: 154587, Source: "offline-db"},
		{Namespace: "mal", ID: "52991", SeriesID: dup, Source: "list:mal", Entry: true},
	} {
		if err := e.st.PutExternalID(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	c, err := e.st.RecordIDConflict(ctx, store.IDConflict{Kind: store.ConflictTaken, Namespace: "anilist", ExternalID: "154587",
		SeriesID: dup, OtherSeriesID: 154587, Source: "list:mal", Hold: true,
		Detail: "the list mal says mal:52991 (series 1000000000) is anilist:154587, which is series 154587"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSeriesExternalIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedDuplicate(t, e)
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	byID := map[int64]api.SeriesView{}
	for _, s := range list {
		byID[s.ID] = s
	}
	fr := byID[154587]
	if fr.AniListID == nil || *fr.AniListID != 154587 || fr.MalID != nil || fr.ExternalIDs["kitsu"] != "46474" {
		t.Fatalf("Frieren = %+v", fr)
	}
	dup := byID[store.FirstAllocatedID]
	if dup.AniListID != nil || dup.MalID == nil || *dup.MalID != 52991 {
		t.Fatalf("duplicate = %+v", dup)
	}
	var ids []api.ExternalIDView
	e.do("GET", "/api/series/154587/ids", nil, 200, &ids)
	if len(ids) != 2 || ids[0].Namespace != "anilist" || !ids[0].Entry || ids[0].URL != "https://anilist.co/anime/154587" ||
		ids[1].Source != "offline-db" {
		t.Fatalf("ids = %+v", ids)
	}
	// Both series of a holding conflict need attention.
	var d api.SeriesDetail
	e.do("GET", fmt.Sprintf("/api/series/%d", store.FirstAllocatedID), nil, 200, &d)
	if len(d.Attention) != 1 || !strings.Contains(d.Attention[0], "ID conflict") || d.MalID == nil {
		t.Fatalf("attention = %q", d.Attention)
	}
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if len(d.Attention) != 1 || d.ExternalIDs["anilist"] != "154587" {
		t.Fatalf("Frieren detail = %+v", d.SeriesView)
	}
}

func TestConflictMerge(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := seedDuplicate(t, e)
	var cs []api.ConflictView
	e.do("GET", "/api/conflicts", nil, 200, &cs)
	if len(cs) != 1 || !cs[0].Hold || !cs[0].Mergeable || cs[0].SeriesTitle != "Sousou no Frieren" || cs[0].OtherSeriesID != 154587 {
		t.Fatalf("conflicts = %+v", cs)
	}
	if msg := e.errorOf("POST", fmt.Sprintf("/api/conflicts/%d/merge", c.ID), map[string]int64{"into": 21}, 400); !strings.Contains(msg, "into must be") {
		t.Fatalf("bad into: %s", msg)
	}
	var got api.ConflictView
	e.do("POST", fmt.Sprintf("/api/conflicts/%d/merge", c.ID), map[string]int64{"into": 154587}, 200, &got)
	if got.Status != "resolved" {
		t.Fatalf("after merge = %+v", got)
	}
	e.do("GET", fmt.Sprintf("/api/series/%d", store.FirstAllocatedID), nil, 404, nil)
	var ids []api.ExternalIDView
	e.do("GET", "/api/series/154587/ids", nil, 200, &ids)
	if len(ids) != 3 {
		t.Fatalf("ids after merge = %+v", ids)
	}
	e.do("GET", "/api/conflicts", nil, 200, &cs)
	if len(cs) != 0 {
		t.Fatalf("open conflicts after merge = %+v", cs)
	}
	e.do("GET", "/api/conflicts?status=all", nil, 200, &cs)
	if len(cs) != 1 {
		t.Fatalf("all conflicts = %+v", cs)
	}
	e.errorOf("POST", fmt.Sprintf("/api/conflicts/%d/merge", c.ID), nil, 409)
	e.errorOf("GET", "/api/conflicts?status=x", nil, 400)
	var d api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if len(d.Attention) != 0 {
		t.Fatalf("still held: %q", d.Attention)
	}
}

func TestConflictDismissAndDetach(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := seedDuplicate(t, e)
	var got api.ConflictView
	e.do("POST", fmt.Sprintf("/api/conflicts/%d/dismiss", c.ID), nil, 200, &got)
	if got.Status != "dismissed" || got.Resolution != "kept apart" {
		t.Fatalf("dismissed = %+v", got)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if len(d.Attention) != 0 {
		t.Fatalf("a dismissed conflict still holds: %q", d.Attention)
	}

	// Detaching an ID removes it and remembers the decision.
	var ids []api.ExternalIDView
	e.do("DELETE", "/api/series/154587/ids/kitsu/46474", nil, 200, &ids)
	if len(ids) != 1 || ids[0].Namespace != "anilist" {
		t.Fatalf("ids after detach = %+v", ids)
	}
	rs, err := e.st.ListRejections(context.Background())
	if err != nil || len(rs) != 1 || rs[0] != (store.Rejection{Namespace: "kitsu", ID: "46474", SeriesID: 154587}) {
		t.Fatalf("rejections = %+v, %v", rs, err)
	}
	e.errorOf("DELETE", "/api/series/154587/ids/kitsu/46474", nil, 404)
	e.errorOf("DELETE", "/api/series/130003/ids/anilist/154587", nil, 404) // another series' ID

	// Merging by hand, without a conflict.
	e.do("POST", "/api/series/154587/merge", map[string]int64{"from": store.FirstAllocatedID}, 200, &d)
	if d.MalID == nil || *d.MalID != 52991 {
		t.Fatalf("after merging by hand = %+v", d.SeriesView)
	}
	e.errorOf("POST", "/api/series/154587/merge", map[string]int64{"from": 154587}, 400)
	e.errorOf("POST", "/api/series/154587/merge", map[string]int64{"from": 99}, 404)
}

func TestConflictUI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := seedDuplicate(t, e)
	body := e.page("GET", "/", nil, 200).Body.String()
	for _, w := range []string{`id="conflicts"`, "on hold", fmt.Sprintf(`action="/conflicts/%d/merge"`, c.ID), "Keep apart"} {
		if !strings.Contains(body, w) {
			t.Errorf("dashboard lacks %q", w)
		}
	}
	body = e.page("GET", "/series/154587?tab=details", nil, 200).Body.String() + e.page("GET", "/series/154587", nil, 200).Body.String()
	for _, w := range []string{`id="ids"`, "anilist:154587", `href="https://anilist.co/anime/154587"`, "ID conflict",
		fmt.Sprintf("Merge series %d into this one", store.FirstAllocatedID), "kitsu:46474", "offline-db"} {
		if !strings.Contains(body, w) {
			t.Errorf("series page lacks %q", w)
		}
	}
	loc := e.post("/series/154587/ids/detach", url.Values{"namespace": {"kitsu"}, "external_id": {"46474"}})
	if !strings.HasPrefix(loc, "/series/154587") {
		t.Errorf("detach redirects to %s", loc)
	}
	loc = e.post(fmt.Sprintf("/conflicts/%d/merge", c.ID), url.Values{"into": {"154587"}})
	if !strings.HasPrefix(loc, "/series/154587") {
		t.Errorf("merge redirects to %s", loc)
	}
	if _, err := e.st.GetSeries(context.Background(), store.FirstAllocatedID); err == nil {
		t.Error("the merged series is still there")
	}
}
