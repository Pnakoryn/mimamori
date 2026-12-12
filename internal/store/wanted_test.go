// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSeriesGatesAndDownloads(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSeriesGates(ctx, 1, []byte(`{"list_progress":{"enabled":true}}`)); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.ListSeriesGates(ctx); string(m[1]) != `{"list_progress":{"enabled":true}}` {
		t.Errorf("gates = %v", m)
	}
	for _, bad := range []string{`not json`, `[1]`} {
		if err := s.SetSeriesGates(ctx, 1, []byte(bad)); err == nil {
			t.Errorf("gates %q accepted", bad)
		}
	}
	if err := s.ClearSeriesGates(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearSeriesGates(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("second clear = %v, want ErrNotFound", err)
	}

	d := Download{InfoHash: "abc", SeriesID: ptr(int64(1)), EpFrom: ptr(1), EpTo: ptr(3), State: DownloadQueued,
		AddedAt: time.Unix(1000, 0)}
	if err := s.UpsertDownload(ctx, d); err != nil {
		t.Fatal(err)
	}
	fin := time.Now()
	d.State, d.FinishedAt = DownloadCompleted, &fin
	if err := s.UpsertDownload(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListDownloads(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("downloads = %v, %v", got, err)
	}
	if got[0].State != DownloadCompleted || got[0].FinishedAt == nil || *got[0].EpTo != 3 {
		t.Errorf("download = %+v", got[0])
	}
	for at, want := range map[int64]int{1000: 1, 1001: 0} {
		if n, err := s.CountDownloadsSince(ctx, time.Unix(at, 0)); err != nil || n != want {
			t.Errorf("since %d = %d, %v; want %d", at, n, err, want)
		}
	}
}

func TestEpisodeFirstSeen(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	rel := func(hash string, from, to int, batch, remake bool, pub int64) {
		t.Helper()
		p := time.Unix(pub, 0)
		if err := s.UpsertRelease(ctx, Release{InfoHash: hash, Source: "t", Title: hash, PubDate: &p, Remake: remake}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.w.ExecContext(ctx, `UPDATE releases SET series_id = 1, ep_from = ?, ep_to = ?, is_batch = ? WHERE infohash = ?`,
			from, to, batch, hash); err != nil {
			t.Fatal(err)
		}
	}
	rel("a", 1, 1, false, false, 500)
	rel("b", 1, 1, false, false, 300) // a later group, earlier upload
	rel("c", 2, 2, false, true, 100)  // remake: ignored
	rel("d", 1, 12, true, false, 50)  // batch: ignored
	rel("e", 3, 3, false, false, 700)
	got, err := s.EpisodeFirstSeen(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Unix() != 300 || got[3].Unix() != 700 {
		t.Errorf("first seen = %v", got)
	}
}

func TestMaxReleaseEpisode(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MaxReleaseEpisode(ctx, 1); err != nil || n != 0 {
		t.Fatalf("empty = %d, %v", n, err)
	}
	for hash, ep := range map[string]int{"a": 3, "b": 12} {
		if err := s.UpsertRelease(ctx, Release{InfoHash: hash, Source: "t", Title: hash}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.w.ExecContext(ctx,
			`UPDATE releases SET series_id = 1, ep_from = 1, ep_to = ? WHERE infohash = ?`, ep, hash); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := s.MaxReleaseEpisode(ctx, 1); n != 12 {
		t.Errorf("max = %d, want 12", n)
	}
}
