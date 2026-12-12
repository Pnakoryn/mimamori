// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUpsertReleaseKeepsFirstSeen(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	pub := time.Unix(1_780_000_000, 0).UTC()
	t1 := time.Unix(1_790_000_000, 0)
	t2 := t1.Add(time.Hour)

	rel := Release{InfoHash: "abc", Source: "nyaa", Title: "t", Link: "l", ViewURL: "v", Size: 5,
		Seeders: 10, Leechers: 2, Trusted: true, PubDate: &pub}
	if err := s.UpsertRelease(ctx, rel, t1); err != nil {
		t.Fatal(err)
	}
	rel.Seeders, rel.Title, rel.Trusted = 99, "t2", false
	if err := s.UpsertRelease(ctx, rel, t2); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRelease(ctx, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Seeders != 99 || got.Title != "t2" || got.Trusted || got.Size != 5 {
		t.Errorf("not refreshed: %+v", got)
	}
	if !got.FirstSeen.Equal(t1) || !got.LastSeen.Equal(t2) {
		t.Errorf("first/last seen = %v / %v, want %v / %v", got.FirstSeen, got.LastSeen, t1, t2)
	}
	if got.PubDate == nil || !got.PubDate.Equal(pub) {
		t.Errorf("pub date = %v", got.PubDate)
	}
}

func TestGetReleaseNotFound(t *testing.T) {
	if _, err := openTemp(t).GetRelease(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
