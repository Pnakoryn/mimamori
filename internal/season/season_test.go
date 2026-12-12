// SPDX-License-Identifier: GPL-3.0-or-later

package season

import (
	"context"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestOf(t *testing.T) {
	for _, c := range []struct {
		m, d int
		want string
	}{{1, 1, "WINTER"}, {3, 31, "WINTER"}, {4, 1, "SPRING"}, {6, 30, "SPRING"}, {7, 1, "SUMMER"},
		{9, 30, "SUMMER"}, {10, 1, "FALL"}, {12, 31, "FALL"}} {
		got := Of(time.Date(2026, time.Month(c.m), c.d, 0, 0, 0, 0, time.UTC))
		if got.Name != c.want || got.Year != 2026 {
			t.Errorf("%d/%d = %+v, want %s", c.m, c.d, got, c.want)
		}
	}
}

func TestNextPrev(t *testing.T) {
	if got := (Season{"FALL", 2026}).Next(); got != (Season{"WINTER", 2027}) {
		t.Errorf("Next = %+v", got)
	}
	if got := (Season{"WINTER", 2027}).Prev(); got != (Season{"FALL", 2026}) {
		t.Errorf("Prev = %+v", got)
	}
	if got := (Season{"SPRING", 2027}).Next(); got != (Season{"SUMMER", 2027}) {
		t.Errorf("Next = %+v", got)
	}
	if s := (Season{"WINTER", 2027}).String(); s != "Winter 2027" {
		t.Errorf("String = %q", s)
	}
}

func TestParse(t *testing.T) {
	if s, err := Parse("2027-Winter"); err != nil || s != (Season{"WINTER", 2027}) {
		t.Errorf("Parse = %+v, %v", s, err)
	}
	for _, bad := range []string{"2027-autumn", "winter", "", "x-winter"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

type fakeLister struct {
	calls   int
	entries []metadata.SeasonEntry
}

func (f *fakeLister) Season(context.Context, string, int) ([]metadata.SeasonEntry, error) {
	f.calls++
	return f.entries, nil
}

func aniMedia(id string, prequel string) metadata.SeasonEntry {
	m := metadata.Media{ID: provider.ExternalID{Namespace: provider.NSAniList, ID: id},
		Titles: []metadata.Title{{Text: "T" + id, Kind: metadata.TitleRomaji}}}
	if prequel != "" {
		m.Relations = []metadata.Relation{{Type: metadata.RelationPrequel,
			Target: provider.ExternalID{Namespace: provider.NSAniList, ID: prequel}}}
	}
	return metadata.SeasonEntry{Media: m}
}

func TestGetCachesAndClassifies(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	statuses := []string{"COMPLETED", "CURRENT", "REPEATING", "PAUSED", "DROPPED", "PLANNING"}
	l := &fakeLister{}
	for i, status := range statuses {
		id := int64(100 + i)
		if err := st.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: "Prev " + status, ListStatus: status}); err != nil {
			t.Fatal(err)
		}
		aid := string(rune('a' + i)) // prequel AniList IDs a..f
		if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: aid, SeriesID: id, Source: "user"}); err != nil {
			t.Fatal(err)
		}
		l.entries = append(l.entries, aniMedia("s"+aid, aid))
	}
	l.entries = append(l.entries, aniMedia("plain", ""))
	// The season entry "plain" is itself in the catalog, on the list.
	if err := st.UpsertSeries(ctx, store.Series{ID: 200, TitleRomaji: "Plain", ListStatus: "PLANNING"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: "plain", SeriesID: 200, Source: "user"}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := Season{"WINTER", 2027}
	res, err := Get(ctx, st, l, s, now)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := Get(ctx, st, l, s, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if l.calls != 1 {
		t.Fatalf("lister called %d times, want 1", l.calls)
	}
	if !res2.FetchedAt.Equal(now) {
		t.Errorf("FetchedAt = %v, want %v", res2.FetchedAt, now)
	}
	if len(res.Sequels) != 3 || len(res.Others) != 4 {
		t.Fatalf("%d sequels, %d others; want 3 and 4", len(res.Sequels), len(res.Others))
	}
	for i, want := range []string{"Prev COMPLETED", "Prev CURRENT", "Prev REPEATING"} {
		if res.Sequels[i].SequelOf != want {
			t.Errorf("sequel %d of %q, want %q", i, res.Sequels[i].SequelOf, want)
		}
	}
	last := res.Others[3]
	if last.Media.ID.ID != "plain" || !last.OnList || last.SeriesID != 200 || last.SequelOf != "" {
		t.Errorf("plain = %+v", last)
	}
	if res.Others[0].OnList || res.Others[0].SeriesID != 0 {
		t.Errorf("uncatalogued entry = %+v", res.Others[0])
	}
}
