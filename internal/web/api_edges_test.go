// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func TestCalendarWindowIncludesLastDay(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	sr, err := e.st.GetSeries(ctx, 154587)
	if err != nil {
		t.Fatal(err)
	}
	sr.NextAiringAt = ptr(time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC))
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	var p route.Page[ledger.CalendarItem]
	e.do("GET", "/api/calendar?from=2026-10-20&to=2026-10-20", nil, 200, &p)
	if p.Total != 1 || p.Items[0].SeriesID != 154587 {
		t.Fatalf("calendar of the day: %+v", p)
	}
	m, _ := e.call(e.session("r", store.ScopeRead), "get_calendar", map[string]any{"from": "2026-10-20", "to": "2026-10-20"})
	if m["total"] != float64(1) {
		t.Errorf("tool: %v", m)
	}
}

// A window of 42 days between the two dates is accepted though "to" ends at 23:59:59; 43 is refused.
func TestCalendarSpanOfSixWeeksByDay(t *testing.T) {
	e := newEnv(t)
	var p route.Page[ledger.CalendarItem]
	e.do("GET", "/api/calendar?from=2026-10-01&to=2026-11-12", nil, 200, &p)
	e.do("GET", "/api/calendar?from=2026-10-01&to=2026-11-13", nil, 400, nil)
}

func TestPutGatesNullWithNewline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PUT", "/api/gates", `{"look_ahead":{"enabled":true,"max":2}}`, 200, nil)
	var g api.GatesBody
	e.do("PUT", "/api/gates", "null\n", 200, &g)
	if len(g.Overrides) != 0 {
		t.Errorf("overrides after null: %+v", g.Overrides)
	}
}

func TestUnknownDownloadState(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	msg := e.errorOf("GET", "/api/downloads?state=complete", nil, 400)
	if !strings.Contains(msg, "completed") || !strings.Contains(msg, "downloading") {
		t.Errorf("message %q", msg)
	}
	if got := e.callErr(e.session("r", store.ScopeRead), "list_downloads", map[string]any{"state": "complete"}); !strings.Contains(got, "completed") {
		t.Errorf("tool message %q", got)
	}
}

func TestTitlesFallBackToEnglish(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 77, TitleEnglish: "English Only", Format: "TV", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "dd", SeriesID: ptr(int64(77)), State: store.DownloadQueued, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	var ds []api.DownloadView
	e.do("GET", "/api/downloads", nil, 200, &ds)
	if len(ds) != 1 || ds[0].SeriesTitle != "English Only" {
		t.Errorf("downloads %+v", ds)
	}
	from, to := 1, 1
	if _, err := e.st.InsertApproval(ctx, store.Approval{SeriesID: 77, InfoHash: strings.Repeat("e", 40), Title: "x",
		Episodes: []int{1}, EpFrom: &from, EpTo: &to, CreatedAt: testNow, ExpiresAt: testNow.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	as, err := api.ApprovalViews(ctx, e.st, mustApprovals(t, e.st))
	if err != nil || len(as) != 1 || as[0].SeriesTitle != "English Only" {
		t.Errorf("approvals %+v %v", as, err)
	}
}

func mustApprovals(t *testing.T, st *store.Store) []store.Approval {
	t.Helper()
	as, err := st.ListApprovals(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

func TestSeriesNotFoundAndFollowMessage(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	if msg := e.errorOf("GET", "/api/series/999", nil, 404); msg != "series not found" {
		t.Errorf("message %q", msg)
	}
	msg := e.callErr(e.session("a", store.ScopeAct), "follow_series", map[string]any{})
	if !strings.Contains(msg, "anilist_id") || !strings.Contains(msg, "series_id") {
		t.Errorf("follow message %q", msg)
	}
}
