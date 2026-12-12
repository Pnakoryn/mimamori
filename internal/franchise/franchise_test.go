// SPDX-License-Identifier: GPL-3.0-or-later

package franchise

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func media(id int64, format string, year int, title string, prequels ...int64) anilist.Media {
	var m anilist.Media
	m.ID, m.Format, m.SeasonYear, m.Title.Romaji = id, format, &year, title
	for _, p := range prequels {
		m.Relations.Edges = append(m.Relations.Edges, struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID int64 `json:"id"`
			} `json:"node"`
		}{RelationType: "PREQUEL", Node: struct {
			ID int64 `json:"id"`
		}{ID: p}})
	}
	return m
}

func setup(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertSeries(ctx, store.Series{ID: 11, TitleRomaji: "Honzuki no Gekokujou: Ryoushu no Youjo", Format: "TV"}); err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		return tx.ReplaceRelations(ctx, 11, []store.Relation{{Namespace: "anilist", RelatedID: "93", RelationType: "PREQUEL"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

type fake struct {
	data  map[int64]anilist.Media
	asked [][]int64
	err   error
}

func (f *fake) fetch(_ context.Context, ids []int64) ([]anilist.Media, error) {
	f.asked = append(f.asked, slices.Clone(ids))
	if f.err != nil {
		return nil, f.err
	}
	var out []anilist.Media
	for _, id := range ids {
		if m, ok := f.data[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func chain() map[int64]anilist.Media {
	return map[int64]anilist.Media{
		93: media(93, "TV", 2024, "Honzuki no Gekokujou: Shisho ni Naru Tame ni wa Shudan wo Erandeiraremasen 3rd", 92),
		92: media(92, "OVA", 2023, "Honzuki OVA", 91),
		91: media(91, "TV", 2019, "Honzuki no Gekokujou: Shisho ni Naru Tame ni wa Shudan wo Erandeiraremasen"),
	}
}

func TestResolveWalksChain(t *testing.T) {
	ctx := context.Background()
	st := setup(t)
	f := &fake{data: chain()}
	n, err := Resolve(ctx, st, f.fetch)
	if err != nil || n != 3 {
		t.Fatalf("fetched %d, %v", n, err)
	}
	rows, _ := st.ListAniListMedia(ctx)
	if len(rows) != 3 || rows[0].AniListID != 91 || rows[0].SeasonYear == nil || *rows[0].SeasonYear != 2019 ||
		!slices.Equal(rows[1].Prequels, []int64{91}) || rows[2].Format != "TV" {
		t.Fatalf("rows %+v", rows)
	}
	f.asked = nil
	if n, err := Resolve(ctx, st, f.fetch); err != nil || n != 0 || len(f.asked) != 0 {
		t.Fatalf("second run fetched %d, asked %v, %v", n, f.asked, err)
	}
}

func TestResolveMissingIDStoredEmpty(t *testing.T) {
	ctx := context.Background()
	st := setup(t)
	f := &fake{data: map[int64]anilist.Media{}}
	if n, err := Resolve(ctx, st, f.fetch); err != nil || n != 1 {
		t.Fatalf("fetched %d, %v", n, err)
	}
	rows, _ := st.ListAniListMedia(ctx)
	if len(rows) != 1 || rows[0].AniListID != 93 || rows[0].Format != "" {
		t.Fatalf("rows %+v", rows)
	}
	f.asked = nil
	if n, _ := Resolve(ctx, st, f.fetch); n != 0 || len(f.asked) != 0 {
		t.Fatalf("asked again: %v", f.asked)
	}
}

func TestResolveErrorKeepsRows(t *testing.T) {
	ctx := context.Background()
	st := setup(t)
	calls := 0
	boom := errors.New("boom")
	d := chain()
	fetch := func(c context.Context, ids []int64) ([]anilist.Media, error) {
		calls++
		if calls == 2 {
			return nil, boom
		}
		return (&fake{data: d}).fetch(c, ids)
	}
	n, err := Resolve(ctx, st, fetch)
	if !errors.Is(err, boom) || n != 1 {
		t.Fatalf("fetched %d, %v", n, err)
	}
	rows, _ := st.ListAniListMedia(ctx)
	if len(rows) != 1 || rows[0].AniListID != 93 {
		t.Fatalf("rows %+v", rows)
	}
	// the next run continues from the cached row's prequels
	if n, err := Resolve(ctx, st, (&fake{data: d}).fetch); err != nil || n != 2 {
		t.Fatalf("resume fetched %d, %v", n, err)
	}
}
