// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOverrides(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Unix(1000, 0)
	if err := s.UpsertSeries(ctx, Series{ID: 7, UpdatedAt: now, Monitored: true}); err != nil {
		t.Fatal(err)
	}

	// Pins: re-adding the same key moves it; cascade on series delete.
	if err := s.AddPin(ctx, Pin{Kind: PinPrefix, Key: "foo bar", SeriesID: 7}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPin(ctx, Pin{Kind: PinInfoHash, Key: "abc", SeriesID: 7}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPin(ctx, Pin{Kind: PinInfoHash, Key: "zzz", SeriesID: 99}, now); err == nil {
		t.Error("pin to an unknown series should fail")
	}
	pins, err := s.ListPins(ctx)
	if err != nil || len(pins) != 2 || pins[0].Kind != PinInfoHash || pins[1].Key != "foo bar" {
		t.Fatalf("pins = %+v, %v", pins, err)
	}
	if err := s.DeletePin(ctx, PinInfoHash, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing pin = %v", err)
	}
	if err := s.DeletePin(ctx, PinInfoHash, "abc"); err != nil {
		t.Fatal(err)
	}

	// Ignore patterns: duplicates are no-ops, 0 is global.
	for _, sid := range []int64{7, 0, 7} {
		if err := s.AddIgnorePattern(ctx, sid, "dub"); err != nil {
			t.Fatal(err)
		}
	}
	ips, err := s.ListIgnorePatterns(ctx)
	if err != nil || len(ips) != 2 || ips[0].SeriesID != 0 || ips[1].SeriesID != 7 {
		t.Fatalf("ignore patterns = %+v, %v", ips, err)
	}
	if err := s.DeleteIgnorePattern(ctx, 7, "dub"); err != nil {
		t.Fatal(err)
	}

	// Queries.
	if err := s.AddSeriesQuery(ctx, 7, "foo"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSeriesQuery(ctx, 7, "foo"); err != nil {
		t.Fatal(err)
	}
	if qs, err := s.ListSeriesQueries(ctx, 7); err != nil || len(qs) != 1 {
		t.Fatalf("queries = %v, %v", qs, err)
	}
	if err := s.DeleteSeriesQuery(ctx, 7, "bar"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing query = %v", err)
	}

	if err := s.DeleteSeries(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if pins, _ := s.ListPins(ctx); len(pins) != 0 {
		t.Errorf("pins survived series delete: %+v", pins)
	}
}
