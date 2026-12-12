// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
)

func TestSaveEntryScoreAndDates(t *testing.T) {
	var vars map[string]any
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&req)
		vars = req.Variables
		_, _ = w.Write([]byte(savedOK))
	}, "tok")
	p := &listProvider{name: Type, c: c}
	score := 8.0
	done := time.Date(2026, 11, 26, 23, 30, 0, 0, time.Local)
	if _, err := p.SaveEntry(context.Background(), frieren, animelist.EntryUpdate{
		Status: animelist.StatusCompleted, Score: &score, CompletedAt: &done}); err != nil {
		t.Fatal(err)
	}
	if vars["score"] != float64(8) {
		t.Errorf("score = %v", vars["score"])
	}
	want := map[string]any{"year": float64(2026), "month": float64(11), "day": float64(26)}
	if !reflect.DeepEqual(vars["completedAt"], want) {
		t.Errorf("completedAt = %v, want %v", vars["completedAt"], want)
	}
	if _, ok := vars["startedAt"]; ok {
		t.Error("startedAt sent though nil")
	}

	if _, err := p.SaveEntry(context.Background(), frieren, animelist.EntryUpdate{Status: animelist.StatusPlanning}); err != nil {
		t.Fatal(err)
	}
	if keys := slices.Sorted(maps.Keys(vars)); !slices.Equal(keys, []string{"mediaId", "status"}) {
		t.Errorf("variables = %v, want only mediaId and status", keys)
	}
}

// TestFuzzyDateLocal: a UTC time (as Jellyfin's played dates arrive) is sent as the local
// calendar day. 23:30 UTC on 26 November is 00:30 on 27 November in UTC+1.
func TestFuzzyDateLocal(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC+1", 3600)
	t.Cleanup(func() { time.Local = old })
	got := fuzzyDate(time.Date(2026, 11, 26, 23, 30, 0, 0, time.UTC))
	if want := map[string]int{"year": 2026, "month": 11, "day": 27}; !reflect.DeepEqual(got, want) {
		t.Errorf("fuzzyDate = %v, want %v", got, want)
	}
}

func TestViewerScoreFormat(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":5,"name":"x","mediaListOptions":{"scoreFormat":"POINT_10"}}}}`))
	}, "tok")
	a, err := (&listProvider{name: Type, c: c}).Viewer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a.ScoreFormat != "POINT_10" {
		t.Errorf("ScoreFormat = %q", a.ScoreFormat)
	}
}
