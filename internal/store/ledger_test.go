// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestApplyEpisodeTransitions(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertLocalFile(ctx, LocalFile{Path: "S/01.mkv", SeriesID: ptr(int64(1)), EpFrom: ptr(1.0),
		EpTo: ptr(1.0), Status: FilePresent}); err != nil {
		t.Fatal(err)
	}
	files, _ := s.ListLocalFiles(ctx)
	fid := files[0].ID
	t0 := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	err := s.ApplyEpisodeTransitions(ctx, []EpisodeTransition{
		{SeriesID: 1, Episode: 1, To: EpisodeOnDisk, Actor: "library", Reason: "appeared", LocalFileID: &fid,
			LocalPath: "S/01.mkv", At: t0},
		{SeriesID: 1, Episode: 2, To: EpisodeSkipped, Actor: "user", At: t0},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A stale transition rolls the whole batch back.
	err = s.ApplyEpisodeTransitions(ctx, []EpisodeTransition{
		{SeriesID: 1, Episode: 2, From: EpisodeSkipped, To: EpisodeWanted, Actor: "user", At: t0},
		{SeriesID: 1, Episode: 1, From: EpisodeWanted, To: EpisodeSkipped, Actor: "user", At: t0},
	})
	if !errors.Is(err, ErrStaleTransition) {
		t.Fatalf("stale transition: %v", err)
	}
	recs, _ := s.ListEpisodeStates(ctx, 1)
	if len(recs) != 2 || recs[1].State != EpisodeSkipped {
		t.Fatalf("after rollback: %+v", recs)
	}
	// A relink (From == To) changes the links and records no history.
	if err := s.ApplyEpisodeTransitions(ctx, []EpisodeTransition{
		{SeriesID: 1, Episode: 1, From: EpisodeOnDisk, To: EpisodeOnDisk, LocalFileID: &fid, LocalPath: "S/renamed.mkv"},
	}); err != nil {
		t.Fatal(err)
	}
	// Deleting the file row unlinks the episode but keeps its path.
	if err := s.DeleteLocalFile(ctx, "S/01.mkv"); err != nil {
		t.Fatal(err)
	}
	recs, _ = s.ListEpisodeStates(ctx)
	if r := recs[0]; r.LocalFileID != nil || r.LocalPath != "S/renamed.mkv" || r.Actor != "library" || !r.UpdatedAt.Equal(t0) {
		t.Errorf("episode 1 = %+v", r)
	}
	hist, err := s.ListEpisodeHistory(ctx, 1, 0, 0)
	if err != nil || len(hist) != 2 {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	if hist[0].Episode != 1 || hist[1].To != EpisodeSkipped || hist[1].From != "" {
		t.Errorf("history = %+v", hist)
	}
	if last, _ := s.ListEpisodeHistory(ctx, 1, 2, 1); len(last) != 1 || last[0].Episode != 2 {
		t.Errorf("history of episode 2 = %+v", last)
	}
}

func TestWholeEpisodes(t *testing.T) {
	id := ptr(int64(1))
	cases := []struct {
		f    LocalFile
		want string
	}{
		{LocalFile{Status: FilePresent, SeriesID: id, EpFrom: ptr(1.0), EpTo: ptr(3.0)}, "[1 2 3]"},
		{LocalFile{Status: FilePresent, SeriesID: id, EpFrom: ptr(5.5), EpTo: ptr(5.5)}, "[]"},
		{LocalFile{Status: FilePresent, SeriesID: id, EpFrom: ptr(0.0), EpTo: ptr(0.0)}, "[0]"},
		{LocalFile{Status: FileUnknown, SeriesID: id, EpFrom: ptr(1.0), EpTo: ptr(1.0)}, "[]"},
		{LocalFile{Status: FilePresent, EpFrom: ptr(1.0), EpTo: ptr(1.0)}, "[]"},
	}
	for _, c := range cases {
		if got := fmt.Sprint(c.f.WholeEpisodes()); got != c.want {
			t.Errorf("%+v: %s, want %s", c.f, got, c.want)
		}
	}
}

func TestRedownloadDownload(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	fin := time.Unix(100, 0)
	if err := s.UpsertDownload(ctx, Download{InfoHash: "h", State: DownloadCompleted, AddedAt: time.Unix(50, 0),
		FinishedAt: &fin, Error: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RedownloadDownload(ctx, Download{InfoHash: "h", State: DownloadQueued, AddedAt: time.Unix(200, 0)}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ListDownloads(ctx)
	if d := got[0]; d.State != DownloadQueued || d.AddedAt.Unix() != 200 || d.FinishedAt != nil || d.Error != "" {
		t.Errorf("download = %+v", d)
	}
	if err := s.RedownloadDownload(ctx, Download{InfoHash: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown hash: %v", err)
	}
}
