// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSearchState(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 7, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	st := SearchState{SeriesID: 7, Attempts: 2, LastSearchAt: now, NextSearchAt: now.Add(12 * time.Hour),
		Wanted: []int{3, 4}, Note: "no results"}
	if err := s.SaveSearchState(ctx, st); err != nil {
		t.Fatal(err)
	}
	st.Attempts = 3
	if err := s.SaveSearchState(ctx, st); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSearchStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got[7], st) {
		t.Errorf("state = %+v, want %+v", got[7], st)
	}
	if err := s.DeleteSeries(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListSearchStates(ctx); len(got) != 0 {
		t.Errorf("state survived series deletion: %v", got)
	}
}

func TestReleaseMatchAndRecent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	old, now := time.Unix(1_700_000_000, 0), time.Unix(1_700_100_000, 0)
	for _, r := range []struct {
		hash string
		at   time.Time
	}{{"aa", old}, {"bb", now}, {"cc", now}} {
		if err := s.UpsertRelease(ctx, Release{InfoHash: r.hash, Source: "nyaa", Title: r.hash}, r.at); err != nil {
			t.Fatal(err)
		}
	}
	id := int64(1)
	for _, h := range []string{"aa", "bb"} {
		if err := s.SetReleaseMatch(ctx, h, ReleaseMatch{SeriesID: &id, EpFrom: ptr(1), EpTo: ptr(12),
			IsBatch: true, Confidence: 0.9, Parsed: map[string]int{"x": 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetReleaseMatch(ctx, "zz", ReleaseMatch{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown release = %v, want ErrNotFound", err)
	}
	got, err := s.ListRecentReleases(ctx, []int64{1, 2}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].InfoHash != "bb" {
		t.Errorf("recent = %+v, want only bb", got)
	}
	if n, _ := s.MaxReleaseEpisode(ctx, 1); n != 12 {
		t.Errorf("max episode = %d, want 12", n)
	}
	if got, err := s.ListRecentReleases(ctx, nil, old); err != nil || got != nil {
		t.Errorf("no series = %v, %v", got, err)
	}
}
