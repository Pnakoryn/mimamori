// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"testing"
)

func titleSet(t *testing.T, s *Store, id int64) map[string]SeriesTitle {
	t.Helper()
	ts, err := s.ListTitles(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]SeriesTitle{}
	for _, ti := range ts {
		out[ti.Title] = ti
	}
	return out
}

func TestReplaceSynonymsOfKeepsOtherProviders(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "Main", Kind: TitleMain, Normalized: "main", Provider: "anilist"}))
	must(s.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "Mine", Kind: TitleUser, Normalized: "mine"}))
	st := func(titles ...string) []SeriesTitle {
		var out []SeriesTitle
		for _, x := range titles {
			out = append(out, SeriesTitle{Title: x, Normalized: x})
		}
		return out
	}
	must(s.ReplaceSynonymsOf(ctx, 1, "anilist", st("A", "Shared")))
	must(s.ReplaceSynonymsOf(ctx, 1, "offline", st("B", "Shared", "Main", "Mine")))

	got := titleSet(t, s, 1)
	// "Main" and "Mine" are other kinds of title: a synonym never replaces them.
	if got["Main"].Kind != TitleMain || got["Main"].Provider != "anilist" || got["Mine"].Kind != TitleUser || got["Mine"].Provider != "" {
		t.Errorf("main/user titles changed: %+v %+v", got["Main"], got["Mine"])
	}
	if got["A"].Provider != "anilist" || got["B"].Provider != "offline" || got["Shared"].Provider != "offline" {
		t.Errorf("provenance = %+v", got)
	}

	// Replacing one provider's synonyms leaves the other's alone; a title it no longer
	// has is gone.
	must(s.ReplaceSynonymsOf(ctx, 1, "offline", st("C")))
	got = titleSet(t, s, 1)
	if _, ok := got["B"]; ok {
		t.Error("B stayed")
	}
	if _, ok := got["Shared"]; ok {
		t.Error("Shared stayed after its provider dropped it")
	}
	if got["A"].Provider != "anilist" || got["C"].Provider != "offline" {
		t.Errorf("titles = %+v", got)
	}
}
