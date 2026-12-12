// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// A week centuries away is bounded: the projected time must not overflow into an endless loop.
func TestCalendarFarWeekIsBounded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	next := testNow.Add(48 * time.Hour)
	fr := store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV", AiringStatus: "RELEASING",
		NextAiringEp: ptr(5), NextAiringAt: &next, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}
	if err := e.st.UpsertSeries(ctx, fr); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		start := weekStart(time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC))
		if _, err := e.srv.calendarDays(ctx, start, 7); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("calendarDays for 2400-01-01 did not return")
	}

	body := e.page("GET", "/calendar?week=2400-01-01", nil, 200).Body.String()
	if !strings.Contains(body, "more than 5 years from today") {
		t.Errorf("no refusal on the page:\n%s", body)
	}
	e.errorOf("GET", "/api/calendar?from=2400-01-01&to=2400-01-08", nil, 400)
}

func TestCalendarFarWeekTool(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("r", store.ScopeRead)
	if msg := e.callErr(cs, "get_calendar", map[string]any{"from": "2400-01-01", "to": "2400-01-08"}); !strings.Contains(msg, "years") {
		t.Errorf("tool: %q", msg)
	}
}
