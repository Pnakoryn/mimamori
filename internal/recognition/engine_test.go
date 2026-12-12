// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// A small hand-made catalog with invented IDs; the real-data tests use testdata/catalog.
func testCatalog() []Series {
	main := func(ts ...string) []Title {
		out := make([]Title, len(ts))
		for i, t := range ts {
			out[i] = Title{Text: t, Kind: store.TitleMain}
		}
		return out
	}
	tv := func(id int64, eps, year int, titles []Title, prequels, sequels []int64) Series {
		return Series{ID: id, Format: "TV", Status: "FINISHED", Episodes: eps, Year: year,
			Titles: titles, Prequels: prequels, Sequels: sequels}
	}
	frierenS2 := tv(2, 0, 2026, main("Sousou no Frieren 2nd Season", "Frieren: Beyond Journey's End Season 2"), []int64{1}, nil)
	frierenS2.Status, frierenS2.NextAiringEp = "RELEASING", 11
	jjk3 := tv(72, 12, 2026, main("Jujutsu Kaisen: Shimetsu Kaiyuu - Zenpen"), []int64{71}, nil)
	jjk3.Status, jjk3.NextAiringEp = "RELEASING", 13
	dunmeshi := tv(40, 24, 2024, main("Dungeon Meshi", "Delicious in Dungeon"), nil, nil)
	dunmeshi.Titles = append(dunmeshi.Titles, Title{Text: "DunMeshi", Kind: store.TitleUser})
	return []Series{
		tv(1, 28, 2023, main("Sousou no Frieren", "Frieren: Beyond Journey's End"), nil, []int64{2}),
		frierenS2,
		tv(10, 24, 2011, main("Steins;Gate"), nil, []int64{11}),
		tv(11, 23, 2018, main("Steins;Gate 0"), []int64{10}, nil),
		tv(20, 13, 2013, main("Hataraku Maou-sama!", "The Devil is a Part-Timer!"), nil, []int64{21}),
		tv(21, 12, 2022, main("Hataraku Maou-sama!!", "The Devil is a Part-Timer! Season 2"), []int64{20}, nil),
		tv(30, 25, 2013, main("Shingeki no Kyojin", "Attack on Titan"), nil, []int64{31}),
		tv(31, 12, 2017, main("Shingeki no Kyojin Season 2"), []int64{30}, []int64{32}),
		tv(32, 12, 2018, main("Shingeki no Kyojin Season 3"), []int64{31}, []int64{33}),
		tv(33, 10, 2019, main("Shingeki no Kyojin Season 3 Part 2"), []int64{32}, []int64{34}),
		tv(34, 16, 2020, main("Shingeki no Kyojin: The Final Season"), []int64{33}, nil),
		dunmeshi,
		tv(50, 12, 2019, main("Kaguya-sama wa Kokurasetai: Tensai-tachi no Renai Zunousen", "Kaguya-sama: Love is War"), nil, []int64{51}),
		tv(51, 12, 2020, main("Kaguya-sama wa Kokurasetai? Tensai-tachi no Renai Zunousen", "Kaguya-sama: Love is War Season 2"), []int64{50}, nil),
		tv(60, 26, 2001, main("Fruits Basket"), nil, nil),
		tv(61, 25, 2019, main("Fruits Basket (2019)"), nil, nil),
		tv(62, 25, 2006, main("Ghost Hunt"), nil, nil),
		tv(63, 12, 2020, main("Ghost Hunt"), nil, nil),
		tv(70, 24, 2020, main("Jujutsu Kaisen"), nil, []int64{71}),
		tv(71, 23, 2023, main("Jujutsu Kaisen 2nd Season"), []int64{70}, []int64{72}),
		jjk3,
		{ID: 80, Format: "MOVIE", Status: "FINISHED", Episodes: 1, Year: 2020,
			Titles: main("Kimetsu no Yaiba Movie: Mugen Ressha-hen", "Demon Slayer: Mugen Train")},
		tv(100, 12, 2016, main("Mob Psycho 100"), nil, []int64{101}),
		tv(101, 13, 2019, main("Mob Psycho 100 II"), []int64{100}, []int64{102}),
		tv(102, 12, 2022, main("Mob Psycho 100 III"), []int64{101}, nil),
	}
}

// fakeRelations redirects JJK's absolute numbering 48-59 to season 3.
type fakeRelations struct{}

func (fakeRelations) Redirect(id, ep int) (int, int, bool) {
	if id == 70 && ep >= 48 && ep <= 59 {
		return 72, ep - 47, true
	}
	return id, ep, false
}

func eps(first, last float64) *release.Episodes { return &release.Episodes{First: first, Last: last} }

func TestIdentify(t *testing.T) {
	e := NewEngine(Options{Relations: fakeRelations{}}, testCatalog()...)
	tests := []struct {
		name       string
		info       release.Info
		id         int64
		eps        *release.Episodes
		method     Method
		identified bool
	}{
		{"exact main", release.Info{Title: "Sousou no Frieren", Episodes: eps(5, 5)}, 1, eps(5, 5), MethodExact, true},
		{"exact english", release.Info{Title: "Frieren - Beyond Journey's End", Episodes: eps(5, 5)}, 1, eps(5, 5), MethodExact, true},
		{"user title", release.Info{Title: "DunMeshi", Episodes: eps(3, 3)}, 40, eps(3, 3), MethodExact, true},
		{"season extension", release.Info{Title: "Sousou no Frieren", Season: 2, Episodes: eps(10, 10)}, 2, eps(10, 10), MethodSeason, true},
		{"season not aired yet", release.Info{Title: "Sousou no Frieren", Season: 2, Episodes: eps(14, 14)}, 2, eps(14, 14), MethodSeason, false},
		{"sequel chain", release.Info{Title: "Jujutsu Kaisen", Season: 3, Episodes: eps(2, 2)}, 72, eps(2, 2), MethodSequel, true},
		{"season skips split cour", release.Info{Title: "Shingeki no Kyojin", Season: 4, Episodes: eps(1, 1)}, 34, eps(1, 1), MethodSequel, true},
		{"season part", release.Info{Title: "Shingeki no Kyojin", Season: 3, Part: 2, Episodes: eps(1, 1)}, 33, eps(1, 1), MethodSeason, true},
		{"relations redirect", release.Info{Title: "Jujutsu Kaisen", Episodes: eps(50, 50)}, 72, eps(3, 3), MethodExact, true},
		{"absolute along chain", release.Info{Title: "Jujutsu Kaisen", Episodes: eps(30, 30)}, 71, eps(6, 6), MethodExact, true},
		{"merged title number", release.Info{Title: "Mob Psycho", Episodes: eps(100, 100)}, 100, nil, MethodMerged, true},
		{"title ends in number", release.Info{Title: "Steins;Gate 0", Episodes: eps(4, 4)}, 11, eps(4, 4), MethodExact, true},
		{"roman numeral", release.Info{Title: "Mob Psycho 100 III", Episodes: eps(4, 4)}, 102, eps(4, 4), MethodExact, true},
		{"punctuation decides", release.Info{Title: "Hataraku Maou-sama!!", Episodes: eps(4, 4)}, 21, eps(4, 4), MethodExact, true},
		{"english season title", release.Info{Title: "Kaguya-sama - Love is War", Season: 2, Episodes: eps(4, 4)}, 51, eps(4, 4), MethodSeason, true},
		{"plain title beats a bracketed one", release.Info{Title: "Fruits Basket", Episodes: eps(5, 5)}, 60, eps(5, 5), MethodExact, true},
		{"year picks the remake", release.Info{Title: "Fruits Basket", Year: 2019, Episodes: eps(5, 5)}, 61, eps(5, 5), MethodExact, true},
		{"tie is unidentified", release.Info{Title: "Ghost Hunt", Episodes: eps(5, 5)}, 0, eps(5, 5), MethodExact, false},
		{"year breaks the tie", release.Info{Title: "Ghost Hunt", Year: 2020, Episodes: eps(5, 5)}, 63, eps(5, 5), MethodExact, true},
		{"movie", release.Info{Title: "Demon Slayer - Mugen Train", Type: release.TypeMovie}, 80, eps(1, 1), MethodExact, true},
		{"batch covers the season", release.Info{Title: "Dungeon Meshi", IsBatch: true}, 40, eps(1, 24), MethodExact, true},
		{"episode out of range", release.Info{Title: "Dungeon Meshi", Episodes: eps(30, 30)}, 40, eps(30, 30), MethodExact, false},
		{"season missing", release.Info{Title: "Dungeon Meshi", Season: 2, Episodes: eps(1, 1)}, 40, eps(1, 1), MethodExact, false},
		{"year mismatch", release.Info{Title: "Dungeon Meshi", Year: 2010, Episodes: eps(1, 1)}, 40, eps(1, 1), MethodExact, false},
		{"movie name for a series", release.Info{Title: "Dungeon Meshi", Type: release.TypeMovie}, 40, nil, MethodExact, false},
		{"alt title only", release.Info{Title: "Dungeon Gohan", AltTitles: []string{"Delicious in Dungeon"}, Episodes: eps(2, 2)}, 40, eps(2, 2), MethodExact, false},
		{"alt title with the year", release.Info{Title: "Fruits Basket", AltTitles: []string{"Fruits Basket (2019)"}, Year: 2019, Episodes: eps(2, 2)}, 61, eps(2, 2), MethodExact, true},
		{"franchise prefix and sequel chain", release.Info{Title: "Kaguya-sama wa Kokurasetai", Season: 2, Episodes: eps(3, 3)}, 51, eps(3, 3), MethodSequel, true},
		{"unique franchise prefix", release.Info{Title: "Kaguya-sama wa Kokurasetai", Episodes: eps(3, 3)}, 50, eps(3, 3), MethodExact, true},
		{"shared franchise prefix", release.Info{Title: "Shingeki no Kyojin: The Final Season - Kanketsu-hen", Episodes: eps(1, 1)}, 0, nil, "", false},
		{"special by fraction", release.Info{Title: "Dungeon Meshi", Type: release.TypeSpecial, Episodes: eps(12.5, 12.5)}, 40, eps(12.5, 12.5), MethodExact, true},
		{"special on a TV entry", release.Info{Title: "Dungeon Meshi", Type: release.TypeSpecial, Episodes: eps(1, 1)}, 40, eps(1, 1), MethodExact, false},
		{"episode title names a special", release.Info{Title: "Kimetsu no Yaiba Movie", EpisodeTitle: "Mugen Ressha-hen", Type: release.TypeMovie}, 80, eps(1, 1), MethodExact, true},
		{"fuzzy", release.Info{Title: "Sousou no Frieren Beyond", Episodes: eps(2, 2)}, 1, eps(2, 2), MethodFuzzy, false},
		{"unknown", release.Info{Title: "Completely Different Show", Episodes: eps(2, 2)}, 0, nil, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := e.Identify(tt.info)
			if m.Identified != tt.identified {
				t.Errorf("identified = %v (confidence %.2f), want %v; %+v", m.Identified, m.Confidence, tt.identified, m)
			}
			if tt.id != 0 && m.SeriesID != tt.id {
				t.Fatalf("series = %d, want %d; %+v", m.SeriesID, tt.id, m)
			}
			if tt.id == 0 {
				return
			}
			if (m.Episodes == nil) != (tt.eps == nil) || (m.Episodes != nil && *m.Episodes != *tt.eps) {
				t.Errorf("episodes = %v, want %v", m.Episodes, tt.eps)
			}
			if tt.method != "" && m.Method != tt.method {
				t.Errorf("method = %s, want %s", m.Method, tt.method)
			}
			if m.Identified != (m.Confidence >= e.Threshold()) {
				t.Errorf("Identified disagrees with confidence %.2f", m.Confidence)
			}
		})
	}
}

func TestIdentifyNameAndTitle(t *testing.T) {
	e := NewEngine(Options{}, testCatalog()...)
	m := e.IdentifyName("[SubsPlease] Sousou no Frieren S2 - 10 (1080p) [7D35515E].mkv")
	if m.SeriesID != 2 || !m.Identified || m.Episodes == nil || m.Episodes.First != 10 {
		t.Errorf("IdentifyName = %+v", m)
	}
	// A folder name keeps its trailing number.
	if m := e.IdentifyTitle("Mob Psycho 100"); m.SeriesID != 100 || !m.Identified || m.Episodes != nil {
		t.Errorf("IdentifyTitle = %+v", m)
	}
	if m := e.IdentifyTitle(""); m.Method != MethodNone || m.Identified {
		t.Errorf("empty title = %+v", m)
	}
}

func TestAlternativesAndNotes(t *testing.T) {
	e := NewEngine(Options{}, testCatalog()...)
	m := e.Identify(release.Info{Title: "Ghost Hunt", Episodes: eps(5, 5)})
	if len(m.Alternatives) != 1 || m.Confidence > ambiguousCap {
		t.Fatalf("tie: %+v", m)
	}
	ids := map[int64]bool{m.SeriesID: true, m.Alternatives[0].SeriesID: true}
	if !ids[62] || !ids[63] {
		t.Errorf("tie candidates = %+v", m)
	}
	if !strings.Contains(strings.Join(m.Notes, "; "), "tied") {
		t.Errorf("notes = %v", m.Notes)
	}
}

func TestIncrementalIndex(t *testing.T) {
	cat := testCatalog()
	e := NewEngine(Options{Threshold: 0.9}, cat...)
	if e.Threshold() != 0.9 || e.Len() != len(cat) {
		t.Fatalf("threshold %v, len %d", e.Threshold(), e.Len())
	}
	frieren := release.Info{Title: "Sousou no Frieren", Season: 2, Episodes: eps(3, 3)}
	if m := e.Identify(frieren); m.SeriesID != 2 {
		t.Fatalf("before: %+v", m)
	}
	e.Remove(2)
	if m := e.Identify(frieren); m.Identified || m.SeriesID == 2 {
		t.Errorf("after remove: %+v", m)
	}
	// Renaming a series replaces its old titles.
	s := cat[2] // Steins;Gate
	s.Titles = []Title{{Text: "Steins Gate Renamed", Kind: store.TitleUser}}
	e.Upsert(s)
	if m := e.IdentifyTitle("Steins;Gate"); m.Identified {
		t.Errorf("old title still indexed: %+v", m)
	}
	if m := e.IdentifyTitle("Steins Gate Renamed"); m.SeriesID != 10 || !m.Identified {
		t.Errorf("new title: %+v", m)
	}
	e.Remove(10, 999)
	if e.Len() != len(cat)-2 {
		t.Errorf("len = %d", e.Len())
	}
	for k, ps := range e.lookup {
		for _, p := range ps {
			if p.series == 10 || p.series == 2 {
				t.Errorf("stale posting %q -> %d", k, p.series)
			}
		}
	}
	for g, rs := range e.grams {
		for _, r := range rs {
			if r.series == 10 || r.series == 2 {
				t.Errorf("stale gram %q -> %d", g, r.series)
			}
		}
	}
}

func TestLoadCatalog(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	eps, next, year := 28, 0, 2023
	_ = next
	for _, s := range []store.Series{
		{ID: 1, TitleRomaji: "Sousou no Frieren", Format: "TV", AiringStatus: "FINISHED", Episodes: &eps, SeasonYear: &year},
		{ID: 2, TitleRomaji: "Sousou no Frieren 2nd Season", Format: "TV", AiringStatus: "RELEASING"},
	} {
		if err := st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	for _, ti := range []store.SeriesTitle{
		{SeriesID: 1, Title: "Sousou no Frieren", Kind: store.TitleMain},
		{SeriesID: 1, Title: "Frieren", Kind: store.TitleSynonym},
		{SeriesID: 2, Title: "Sousou no Frieren 2nd Season", Kind: store.TitleMain},
	} {
		if err := st.UpsertTitle(ctx, ti); err != nil {
			t.Fatal(err)
		}
	}
	// Series IDs are internal; relations name AniList (or other) entries, which LoadCatalog
	// maps through the external IDs.
	for _, x := range []store.ExternalID{
		{Namespace: "anilist", ID: "154587", SeriesID: 1, Source: "list:anilist", Entry: true},
		{Namespace: "mal", ID: "52991", SeriesID: 1, Source: "list:anilist"},
		{Namespace: "mal", ID: "59978", SeriesID: 2, Source: "list:mal", Entry: true},
	} {
		if err := st.PutExternalID(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReplaceRelations(ctx, 1, []store.Relation{
		{Namespace: "mal", RelatedID: "59978", RelationType: "SEQUEL"},
		{Namespace: "anilist", RelatedID: "9", RelationType: "SIDE_STORY"},
		{Namespace: "anilist", RelatedID: "170068", RelationType: "PREQUEL"}, // untracked
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRelations(ctx, 2, []store.Relation{{Namespace: "anilist", RelatedID: "154587", RelationType: "PREQUEL"},
		{Namespace: "kitsu", RelatedID: "1", RelationType: "SEQUEL"}}); err != nil {
		t.Fatal(err)
	}
	cat, err := LoadCatalog(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat) != 2 || cat[0].Episodes != 28 || cat[0].Year != 2023 || len(cat[0].Titles) != 2 ||
		!slices.Equal(cat[0].Sequels, []int64{2}) || !slices.Equal(cat[0].Prequels, []int64{Untracked(170068)}) ||
		!slices.Equal(cat[1].Prequels, []int64{1}) || len(cat[1].Sequels) != 1 || cat[1].Sequels[0] >= 0 ||
		cat[1].Sequels[0] == Untracked(1) || cat[1].Episodes != 0 {
		t.Fatalf("catalog = %+v", cat)
	}
	if ids := cat[0].IDs; len(ids) != 2 || ids[0].String() != "anilist:154587" || ids[1].String() != "mal:52991" {
		t.Fatalf("external IDs = %v", ids)
	}
	e := NewEngine(Options{}, cat...)
	if m := e.IdentifyName("[SubsPlease] Sousou no Frieren S2 - 03 (1080p).mkv"); m.SeriesID != 2 || !m.Identified {
		t.Errorf("identify from store catalog: %+v", m)
	}
}
