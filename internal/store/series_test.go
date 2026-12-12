// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

// The archive columns round-trip through GetSeries and survive UpsertSeries.
func TestSeriesArchive(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	in := Series{ID: 7, TitleRomaji: "Bocchi the Rock!", ListStatus: "CURRENT", Monitored: true}
	if err := s.UpsertSeries(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSeries(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.ArchivedAt != nil || got.ArchivePath != nil || got.ArchiveNote != "" {
		t.Fatalf("new series archived: %v %v %q", got.ArchivedAt, got.ArchivePath, got.ArchiveNote)
	}

	if err := s.SetSeriesArchiveNote(ctx, 7, "waiting for 2 torrents"); err != nil {
		t.Fatal(err)
	}
	in.ListStatus = "COMPLETED"
	if err := s.UpsertSeries(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetSeries(ctx, 7); err != nil || got.ArchiveNote != "waiting for 2 torrents" {
		t.Fatalf("note %q after upsert (%v)", got.ArchiveNote, err)
	}

	at := time.Date(2026, 11, 21, 18, 30, 0, 0, time.UTC)
	if err := s.SetSeriesArchived(ctx, 7, "/mnt/archive/Bocchi the Rock!", at); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSeries(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetSeries(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.ArchivedAt == nil || !got.ArchivedAt.Equal(at) {
		t.Errorf("archived at %v, want %v", got.ArchivedAt, at)
	}
	if got.ArchivePath == nil || *got.ArchivePath != "/mnt/archive/Bocchi the Rock!" {
		t.Errorf("archive path %v", got.ArchivePath)
	}
	if got.ArchiveNote != "" {
		t.Errorf("note %q not cleared by SetSeriesArchived", got.ArchiveNote)
	}
	if list, err := s.ListSeries(ctx); err != nil || len(list) != 1 || list[0].ArchivePath == nil {
		t.Errorf("ListSeries = %+v (%v)", list, err)
	}

	if err := s.SetSeriesArchived(ctx, 8, "/x", at); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown series: %v", err)
	}
	if err := s.SetSeriesArchiveNote(ctx, 8, "no folder"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown series: %v", err)
	}
}

// Only monitoring marks a series tracked: not an insert, not unmonitoring, and it stays.
func TestSeriesTracked(t *testing.T) {
	ctx := t.Context()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		if err := s.UpsertSeries(ctx, Series{ID: id, Monitored: true}); err != nil {
			t.Fatal(err)
		}
	}
	tracked := func(id int64) bool {
		sr, err := s.GetSeries(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return sr.Tracked
	}
	if tracked(1) || tracked(2) {
		t.Fatal("tracked on insert")
	}
	if err := s.SetSeriesMonitored(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkMonitoredTracked(ctx); err != nil {
		t.Fatal(err)
	}
	if tracked(1) || !tracked(2) {
		t.Errorf("after MarkMonitoredTracked: 1 %v, 2 %v", tracked(1), tracked(2))
	}
	if err := s.SetSeriesMonitored(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSeriesMonitored(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if !tracked(1) {
		t.Error("monitoring did not mark it tracked, or unmonitoring cleared it")
	}
}

// The series list reads one chip's series and counts the rest in one query.
func TestListSeriesByListStatusAndCount(t *testing.T) {
	ctx := t.Context()
	s := openTemp(t)
	for _, sr := range []Series{{ID: 1, ListStatus: "CURRENT", Format: "TV"}, {ID: 2, ListStatus: "REPEATING", Format: "ova"},
		{ID: 3, ListStatus: "COMPLETED", Format: "MOVIE"}, {ID: 4, ListStatus: "COMPLETED", Format: "TV"}, {ID: 5}} {
		if err := s.UpsertSeries(ctx, sr); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(statuses ...string) []int64 {
		got, err := s.ListSeriesByListStatus(ctx, statuses...)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, sr := range got {
			out = append(out, sr.ID)
		}
		return out
	}
	if got := ids("CURRENT", "REPEATING"); !slices.Equal(got, []int64{1, 2}) {
		t.Errorf("watching: %v", got)
	}
	if got := ids(); !slices.Equal(got, []int64{1, 2, 3, 4, 5}) {
		t.Errorf("all: %v", got)
	}
	n, err := s.CountSeries(ctx, "SPECIAL", "OVA", "MOVIE")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"CURRENT": 1, "REPEATING": 1, "COMPLETED": 2, "": 1}
	if !maps.Equal(n.ByListStatus, want) || n.OfFormats != 2 {
		t.Errorf("counts = %+v, want %v and 2 of the formats", n, want)
	}
	if n, err := s.CountSeries(ctx); err != nil || n.OfFormats != 0 || n.ByListStatus["COMPLETED"] != 2 {
		t.Errorf("without formats: %+v %v", n, err)
	}
}
