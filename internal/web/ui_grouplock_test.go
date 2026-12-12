// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestSeriesPageGroupLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "not locked") ||
		!strings.Contains(body, "Lock to group") {
		t.Error("unlocked series page")
	}
	for i, c := range []struct{ origin, want string }{
		{store.LockOriginSchedule, "from SubsPlease&#39;s schedule"},
		{store.LockOriginDownload, "from the first download"},
		{store.LockOriginInferred, "inferred from earlier downloads"},
	} {
		origin, want := c.origin, c.want
		id := int64(100 + i)
		if err := e.st.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: "Origin " + origin, Format: "TV",
			AiringStatus: "FINISHED", ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.LockGroupIfUnset(ctx, id, "SubsPlease", origin, testNow); err != nil {
			t.Fatal(err)
		}
		body := e.page("GET", "/series/"+strconv.FormatInt(id, 10)+"?tab=settings", nil, 200).Body.String()
		if !strings.Contains(body, "SubsPlease (locked)") || !strings.Contains(body, want) || !strings.Contains(body, "Remove") {
			t.Errorf("%s: row missing %q", origin, want)
		}
	}
	e.page("POST", "/series/130003/group-lock", url.Values{"group": {"Erai-raws"}}, 303)
	l, err := e.st.GroupLock(ctx, 130003)
	if err != nil || l.Group != "Erai-raws" || l.Origin != store.LockOriginManual {
		t.Fatalf("after Lock to group: %+v %v", l, err)
	}
	if body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "Erai-raws (locked)") ||
		!strings.Contains(body, "set by hand") {
		t.Error("manual lock text")
	}
	e.page("POST", "/series/130003/group-unlock", url.Values{}, 303)
	if l, _ = e.st.GroupLock(ctx, 130003); l.Origin != store.LockOriginUnlocked {
		t.Errorf("after Remove: %+v", l)
	}
	loc := e.page("POST", "/series/130003/group-lock", url.Values{"group": {"  "}}, 303).Header().Get("Location")
	if !strings.Contains(loc, "err=") {
		t.Errorf("empty group: %q", loc)
	}
}

func TestAPIGroupLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.do("PUT", "/api/series/130003/group-lock", `{"group":"Zorro"}`, 200, nil)
	if l, _ := e.st.GroupLock(ctx, 130003); l.Group != "Zorro" || l.Origin != store.LockOriginManual {
		t.Errorf("PUT: %+v", l)
	}
	e.do("PUT", "/api/series/130003/group-lock", `{"group":""}`, 400, nil)
	e.do("DELETE", "/api/series/130003/group-lock", nil, 200, nil)
	if l, _ := e.st.GroupLock(ctx, 130003); l.Origin != store.LockOriginUnlocked {
		t.Errorf("DELETE: %+v", l)
	}
	e.do("PUT", "/api/series/999999/group-lock", `{"group":"Zorro"}`, 404, nil)
}

func TestCalendarShowsPlannedGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	next := testNow.Add(48 * time.Hour) // 12:00 UTC
	for _, s := range []store.Series{
		{ID: 1, TitleRomaji: "Locked Show", Format: "TV", AiringStatus: "RELEASING", NextAiringEp: ptr(5), NextAiringAt: &next,
			ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow},
		{ID: 2, TitleRomaji: "Free Show", Format: "TV", AiringStatus: "RELEASING", NextAiringEp: ptr(5), NextAiringAt: &next,
			ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow},
	} {
		if err := e.st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.SetGroupLock(ctx, 1, "SubsPlease", testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ReplaceGroupPriority(ctx, 2, []string{"Erai-raws", "Other"}); err != nil {
		t.Fatal(err)
	}
	times, _ := json.Marshal(map[string]map[string]string{"1": {"Weekday": "x", "Time": "03:17"}})
	if err := e.st.CacheSet(ctx, "subsplease:schedule:times", times, 0); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	for _, w := range []string{"SubsPlease (locked)", "Erai-raws", "03:17"} {
		if !strings.Contains(body, w) {
			t.Errorf("calendar misses %q", w)
		}
	}
	if strings.Contains(body, "Other<") {
		t.Error("calendar shows more than the top group")
	}
}

func TestSourcesCardUnmatched(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	body := e.page("GET", "/settings/sources", nil, 200).Body.String()
	if strings.Contains(body, "Not matched in SubsPlease") {
		t.Error("block shown without unmatched titles")
	}
	if err := e.st.CacheSet(ctx, "subsplease:schedule:unmatched", []byte(`["Odd Show","Other Show"]`), 0); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/settings/sources", nil, 200).Body.String()
	for _, w := range []string{"Not matched in SubsPlease's schedule: Odd Show, Other Show", "lock the series by hand on its page"} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
}

func TestSeriesPageNamesLockWhenNothingFromItQualifies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	// Bocchi wants episodes 3 to 12. Its only release of episode 3 is a failed one of the locked group.
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "aa", Source: "nyaa", Title: "[GroupA] Bocchi - 03"}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseMatch(ctx, "aa", store.ReleaseMatch{SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
		Confidence: 1, Parsed: map[string]string{"Group": "GroupA"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetGroupLock(ctx, 130003, "GroupA", testNow); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	if strings.Contains(body, "nothing from it qualifies") {
		t.Fatal("named the lock while a release of the locked group is still free")
	}
	id := int64(130003)
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "aa", SeriesID: &id, State: store.DownloadFailed, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series/130003", nil, 200).Body.String()
	for _, want := range []string{"locked to GroupA and nothing from it qualifies", "Remove the lock", ">Search</a>"} {
		if !strings.Contains(body, want) {
			t.Errorf("series page lacks %q", want)
		}
	}
	if dash := e.dashboard(); !strings.Contains(dash, "locked to GroupA and nothing from it qualifies") {
		t.Error("the dashboard's Needs you does not list the series")
	}
}
