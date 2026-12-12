// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestDeleteSeriesDeletesItsFileOverrides(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	for _, id := range []int64{42, 43} {
		if err := s.UpsertSeries(ctx, Series{ID: id, TitleRomaji: "X"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range []FileOverride{
		{Path: "a.mkv", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 1, EpTo: 1},
		{Path: "b.mkv", Kind: OverrideEpisode, SeriesID: 43, EpFrom: 1, EpTo: 1},
		{Path: "c.mkv", Kind: OverrideExtra},
	} {
		if err := s.SetFileOverride(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteSeries(ctx, 42); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListFileOverrides(ctx)
	if err != nil || len(got) != 2 || got["a.mkv"].Path != "" {
		t.Fatalf("after delete = %+v, %v", got, err)
	}
	if err := s.DeleteSeries(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown series: %v", err)
	}
}

func TestFileOverrides(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 42, TitleRomaji: "X"}); err != nil {
		t.Fatal(err)
	}
	ep := FileOverride{Path: "a/b.mkv", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 3, EpTo: 3}
	if err := s.SetFileOverride(ctx, ep); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFileOverride(ctx, FileOverride{Path: "c.mkv", Kind: OverrideExtra}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListFileOverrides(ctx)
	if err != nil || len(got) != 2 || got["a/b.mkv"].SeriesID != 42 || got["a/b.mkv"].EpFrom != 3 || got["c.mkv"].Kind != OverrideExtra {
		t.Fatalf("list = %+v, %v", got, err)
	}
	ep.Kind, ep.SeriesID, ep.EpFrom, ep.EpTo = OverrideIgnore, 0, 0, 0 // replaces the choice
	if err := s.SetFileOverride(ctx, ep); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListFileOverrides(ctx); got["a/b.mkv"].Kind != OverrideIgnore || got["a/b.mkv"].SeriesID != 0 {
		t.Errorf("replaced = %+v", got["a/b.mkv"])
	}
	if err := s.DeleteFileOverride(ctx, "a/b.mkv"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListFileOverrides(ctx); len(got) != 1 {
		t.Errorf("after delete = %+v", got)
	}
}

func TestFileOverrideEpisodeIsChecked(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 42, TitleRomaji: "X"}); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]FileOverride{
		"unknown series": {Path: "a", Kind: OverrideEpisode, SeriesID: 999, EpFrom: 1, EpTo: 1},
		"ep_from 0":      {Path: "a", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 0, EpTo: 1},
		"ep_to < from":   {Path: "a", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 2, EpTo: 1},
		"ep_from NaN":    {Path: "a", Kind: OverrideEpisode, SeriesID: 42, EpFrom: math.NaN(), EpTo: 1},
		"ep_to NaN":      {Path: "a", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 1, EpTo: math.NaN()},
		"ep_to Inf":      {Path: "a", Kind: OverrideEpisode, SeriesID: 42, EpFrom: 1, EpTo: math.Inf(1)},
	} {
		if err := s.SetFileOverride(ctx, o); err == nil {
			t.Errorf("%s: no error", name)
		} else if name == "unknown series" && !strings.Contains(err.Error(), "999") {
			t.Errorf("error does not name the series: %v", err)
		}
	}
}
