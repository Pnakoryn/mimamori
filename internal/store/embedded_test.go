// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestEmbeddedTorrents(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	added := time.Unix(1_700_000_000, 0).UTC()
	a := store.EmbeddedTorrent{Instance: "embedded", InfoHash: "AA" + "00000000000000000000000000000000000000", Magnet: "magnet:?xt=urn:btih:aa",
		SavePath: "/dl", Tags: []string{"mimamori"}, Category: "anime", Stopped: true, AddedAt: added}
	if err := s.UpsertEmbeddedTorrent(ctx, a); err != nil {
		t.Fatal(err)
	}
	other := a
	other.Instance = "second"
	if err := s.UpsertEmbeddedTorrent(ctx, other); err != nil {
		t.Fatal(err)
	}
	done := added.Add(time.Hour)
	a.Torrent, a.Name, a.Uploaded, a.Downloaded, a.CompletedAt, a.Seeded = []byte("d4:infod...ee"), "ep.mkv", 7, 9, &done, true
	if err := s.UpsertEmbeddedTorrent(ctx, a); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListEmbeddedTorrents(ctx, "embedded")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	r := rows[0]
	if r.InfoHash != "aa00000000000000000000000000000000000000" || string(r.Torrent) != "d4:infod...ee" || r.Name != "ep.mkv" ||
		r.Uploaded != 7 || r.Downloaded != 9 || !r.Seeded || !r.Stopped || r.CompletedAt == nil || !r.CompletedAt.Equal(done) ||
		!r.AddedAt.Equal(added) || len(r.Tags) != 1 || r.Category != "anime" {
		t.Errorf("row %+v", r)
	}
	if err := s.DeleteEmbeddedTorrent(ctx, "embedded", a.InfoHash); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.ListEmbeddedTorrents(ctx, "embedded"); len(rows) != 0 {
		t.Errorf("after delete: %+v", rows)
	}
	if rows, _ := s.ListEmbeddedTorrents(ctx, "second"); len(rows) != 1 {
		t.Errorf("the other instance's row: %+v", rows)
	}
	kept := func(instance, hash string) []store.EmbeddedKeptFile {
		t.Helper()
		fs, err := s.EmbeddedKeptFiles(ctx, instance, hash)
		if err != nil {
			t.Fatal(err)
		}
		return fs
	}
	const bb = "bb00000000000000000000000000000000000000"
	for _, f := range []store.EmbeddedKeptFile{
		{Instance: "embedded", InfoHash: a.InfoHash, Path: "/dl/1.mkv", Size: 1, ModTime: 10},
		{Instance: "embedded", InfoHash: a.InfoHash, Path: "/dl/2.mkv", Size: 2, ModTime: 20},
		{Instance: "second", InfoHash: a.InfoHash, Path: "/dl/1.mkv", Size: 3, ModTime: 30},
		// The path has one owner: the later record replaces the first.
		{Instance: "embedded", InfoHash: bb, Path: "/dl/2.mkv", Size: 4, ModTime: 40},
	} {
		if err := s.KeepEmbeddedFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	if fs := kept("embedded", a.InfoHash); len(fs) != 1 || fs[0].Path != "/dl/1.mkv" || fs[0].Size != 1 || fs[0].ModTime != 10 {
		t.Errorf("kept files of the first info hash: %+v", fs)
	}
	if fs := kept("embedded", bb); len(fs) != 1 || fs[0].Path != "/dl/2.mkv" || fs[0].Size != 4 {
		t.Errorf("kept files of the second info hash: %+v", fs)
	}
	if err := s.ForgetEmbeddedFiles(ctx, "embedded", a.InfoHash); err != nil {
		t.Fatal(err)
	}
	if len(kept("embedded", a.InfoHash)) != 0 || len(kept("embedded", bb)) != 1 || len(kept("second", a.InfoHash)) != 1 {
		t.Error("forgetting an info hash's kept files touched other records, or left its own")
	}
	a.Verify = true
	if err := s.UpsertEmbeddedTorrent(ctx, a); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.ListEmbeddedTorrents(ctx, "embedded"); len(rows) != 1 || !rows[0].Verify {
		t.Errorf("the pending verification is not stored: %+v", rows)
	}
	if err := s.DeleteEmbeddedTorrent(ctx, "embedded", a.InfoHash); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DownloadStateOf(ctx, a.InfoHash); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("DownloadStateOf an unknown hash: %v", err)
	}
}
