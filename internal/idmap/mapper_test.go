// SPDX-License-Identifier: GPL-3.0-or-later

package idmap

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func ext(s string) provider.ExternalID {
	ns, id, ok := strings.Cut(s, ":")
	if !ok {
		panic("bad external ID " + s)
	}
	return provider.ExternalID{Namespace: provider.Namespace(ns), ID: id}
}

func ids(ss ...string) provider.IDs {
	var out provider.IDs
	for _, s := range ss {
		out = append(out, ext(s))
	}
	return out
}

// world is a store with a mapper over a small offline database.
type world struct {
	t       *testing.T
	st      *store.Store
	offline *DB
	rel     *DB
}

func newWorld(t *testing.T) *world {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &world{t: t, st: st, offline: newDB("test", []provider.IDs{
		ids("anilist:154587", "mal:52991", "kitsu:46474", "anidb:17617"), // Frieren
		ids("anilist:182255", "mal:59978", "kitsu:49240"),                // Frieren 2nd season
		ids("anilist:21", "mal:21", "kitsu:12"),                          // One Piece
		ids("anilist:500", "mal:600"),                                    // disagrees with a list below
	})}
}

// resolve puts one entry of a list on a series in its own transaction.
func (w *world) resolve(list string, primary string, own ...string) Outcome {
	w.t.Helper()
	var out Outcome
	err := w.st.WithTx(context.Background(), func(tx *store.Tx) error {
		m, err := NewMapper(context.Background(), tx, w.offline, w.rel)
		if err != nil {
			return err
		}
		out, err = m.Resolve(context.Background(), ext(primary), ids(own...), ListSource(list))
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// mapping describes the external IDs of a series: "anilist:1* mal:2(offline-db)" where *
// marks an entry ID and the source is given unless it is a list.
func (w *world) mapping(sid int64) string {
	w.t.Helper()
	es, err := w.st.ExternalIDsOf(context.Background(), sid)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		s := e.String()
		if e.Entry {
			s += "*"
		}
		if !strings.HasPrefix(e.Source, "list:") {
			s += "(" + e.Source + ")"
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (w *world) conflicts() []store.IDConflict {
	w.t.Helper()
	cs, err := w.st.ListIDConflicts(context.Background(), store.ConflictOpen)
	if err != nil {
		w.t.Fatal(err)
	}
	return cs
}

func TestSameShowFromTwoListsIsOneSeries(t *testing.T) {
	w := newWorld(t)
	a := w.resolve("anilist", "anilist:154587", "mal:52991")
	if !a.Created || a.SeriesID != 154587 || len(a.Conflicts) != 0 {
		t.Fatalf("anilist entry: %+v", a)
	}
	if got := w.mapping(154587); got != "anidb:17617(offline-db) anilist:154587* kitsu:46474(offline-db) mal:52991" {
		t.Fatalf("mapping = %s", got)
	}
	// The MyAnimeList entry of the same show: its own ID is known as a cross reference.
	m := w.resolve("mal", "mal:52991")
	if m.Created || m.SeriesID != 154587 || len(m.Conflicts) != 0 {
		t.Fatalf("mal entry: %+v", m)
	}
	if got := w.mapping(154587); !strings.Contains(got, "mal:52991*") {
		t.Fatalf("the MAL ID is the series' entry there now: %s", got)
	}
	// A Kitsu entry that gives no cross reference finds it through the offline database.
	k := w.resolve("kitsu", "kitsu:46474")
	if k.Created || k.SeriesID != 154587 {
		t.Fatalf("kitsu entry: %+v", k)
	}
	// The reverse order: a MAL-only entry first, AniList's later.
	s2 := w.resolve("mal", "mal:59978")
	if !s2.Created || s2.SeriesID != 182255 {
		t.Fatalf("mal entry of the 2nd season: %+v (it takes its free AniList ID)", s2)
	}
	a2 := w.resolve("anilist", "anilist:182255", "mal:59978")
	if a2.Created || a2.SeriesID != 182255 || len(w.conflicts()) != 0 {
		t.Fatalf("anilist entry of the 2nd season: %+v, %+v", a2, w.conflicts())
	}
}

func TestMappingWithoutTheOfflineDatabase(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	// The MAL entry comes first and knows nothing else: a series of its own.
	m := w.resolve("mal", "mal:52991")
	if !m.Created || m.SeriesID != store.FirstAllocatedID {
		t.Fatalf("mal entry: %+v", m)
	}
	// AniList's entry names the MAL ID: same series, and it gains its AniList ID.
	a := w.resolve("anilist", "anilist:154587", "mal:52991")
	if a.Created || a.SeriesID != store.FirstAllocatedID {
		t.Fatalf("anilist entry: %+v", a)
	}
	if got := w.mapping(a.SeriesID); got != "anilist:154587* mal:52991*" {
		t.Fatalf("mapping = %s", got)
	}
}

func TestAnimeRelationsCrossReferences(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	tab, err := relations.Parse(strings.NewReader("::rules\n- 10|20|30:1-12 -> 11|21|31:1-12\n"))
	if err != nil {
		t.Fatal(err)
	}
	w.rel = RelationsDB(tab)
	a := w.resolve("anilist", "anilist:31")
	m := w.resolve("mal", "mal:11")
	if a.SeriesID != m.SeriesID || m.Created {
		t.Fatalf("anime-relations does not join them: %+v %+v", a, m)
	}
	if got := w.mapping(a.SeriesID); got != "anilist:31* kitsu:21(anime-relations) mal:11*" {
		t.Fatalf("mapping = %s", got)
	}
}

func TestTwoAniListEntriesSharingAMALIDAreReportedNotHeld(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	w.resolve("anilist", "anilist:100", "mal:777")
	b := w.resolve("anilist", "anilist:101", "mal:777")
	if !b.Created || b.SeriesID != 101 {
		t.Fatalf("second entry: %+v", b)
	}
	cs := w.conflicts()
	if len(cs) != 1 || cs[0].Kind != store.ConflictTaken || cs[0].SeriesID != 101 || cs[0].OtherSeriesID != 100 || cs[0].Hold {
		t.Fatalf("conflicts = %+v", cs)
	}
	if held, _ := w.st.HeldSeries(context.Background()); len(held) != 0 {
		t.Fatalf("held = %v", held)
	}
	// Syncing again reports the same conflict once.
	w.resolve("anilist", "anilist:101", "mal:777")
	if cs := w.conflicts(); len(cs) != 1 {
		t.Fatalf("conflicts after a second sync = %+v", cs)
	}
}

func TestAListEntryClaimingAnotherListsEntryHoldsBoth(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	// Kitsu has two entries that both say they are AniList 154587.
	k1 := w.resolve("kitsu", "kitsu:1", "anilist:154587")
	k2 := w.resolve("kitsu", "kitsu:2", "anilist:154587")
	if !k2.Created || k2.SeriesID == k1.SeriesID {
		t.Fatalf("the second Kitsu entry must not join the first: %+v %+v", k1, k2)
	}
	cs := w.conflicts()
	if len(cs) != 1 || cs[0].Kind != store.ConflictTaken || cs[0].Hold || !strings.Contains(cs[0].Detail, "(kitsu:1)") {
		// anilist:154587 is only a cross reference of the first series: reported only.
		t.Fatalf("conflicts = %+v", cs)
	}
	// AniList's own entry is the first series; now a Kitsu entry claiming it is a
	// possible duplicate: both are held.
	a := w.resolve("anilist", "anilist:154587")
	if a.SeriesID != k1.SeriesID {
		t.Fatalf("anilist entry: %+v", a)
	}
	k3 := w.resolve("kitsu", "kitsu:3", "anilist:154587")
	held, _ := w.st.HeldSeries(context.Background())
	if !k3.Created || len(held[k1.SeriesID]) == 0 || len(held[k3.SeriesID]) == 0 {
		t.Fatalf("held = %v (k3 %+v)", held, k3)
	}
}

func TestOwnCrossReferenceOfAnotherSeriesEntryHolds(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	w.resolve("anilist", "anilist:154587")
	m := w.resolve("mal", "mal:52991")
	if !m.Created {
		t.Fatalf("mal entry: %+v", m)
	}
	// Later MAL's entry says it is AniList 154587, which is the other series' entry.
	out := w.resolve("mal", "mal:52991", "anilist:154587")
	if out.SeriesID != m.SeriesID || len(out.Conflicts) != 1 || !out.Conflicts[0].Hold ||
		out.Conflicts[0].Kind != store.ConflictTaken || out.Conflicts[0].OtherSeriesID != 154587 {
		t.Fatalf("outcome = %+v", out)
	}
	// The user merges them; the next sync has nothing to report.
	if err := w.st.WithTx(context.Background(), func(tx *store.Tx) error {
		return tx.MergeSeries(context.Background(), 154587, m.SeriesID)
	}); err != nil {
		t.Fatal(err)
	}
	again := w.resolve("mal", "mal:52991", "anilist:154587")
	if again.SeriesID != 154587 || len(again.Conflicts) != 0 || len(w.conflicts()) != 0 {
		t.Fatalf("after the merge: %+v, %+v", again, w.conflicts())
	}
}

func TestProviderOverrulesOfflineDatabase(t *testing.T) {
	w := newWorld(t)
	a := w.resolve("anilist", "anilist:500")
	if got := w.mapping(a.SeriesID); got != "anilist:500* mal:600(offline-db)" {
		t.Fatalf("mapping = %s", got)
	}
	// AniList itself says the MAL ID is 601.
	w.resolve("anilist", "anilist:500", "mal:601")
	if got := w.mapping(a.SeriesID); got != "anilist:500* mal:601" || len(w.conflicts()) != 0 {
		t.Fatalf("mapping = %s, conflicts %+v", got, w.conflicts())
	}
	// The offline database cannot take it back: the list's ID stays, nothing to report
	// (the offline claim is not even made for a namespace the entry gives).
	w.resolve("anilist", "anilist:500", "mal:601")
	if got := w.mapping(a.SeriesID); got != "anilist:500* mal:601" {
		t.Fatalf("mapping = %s", got)
	}
}

func TestDetachedIDGetsItsOwnSeries(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	w.resolve("anilist", "anilist:154587", "mal:52991")
	ctx := context.Background()
	// The user says mal:52991 is not this series.
	if err := w.st.DeleteExternalID(ctx, "mal", "52991"); err != nil {
		t.Fatal(err)
	}
	if err := w.st.RejectExternalID(ctx, "mal", "52991", 154587); err != nil {
		t.Fatal(err)
	}
	m := w.resolve("mal", "mal:52991", "anilist:154587")
	if !m.Created || m.SeriesID == 154587 {
		t.Fatalf("mal entry: %+v", m)
	}
	// And AniList's entry does not put it back.
	w.resolve("anilist", "anilist:154587", "mal:52991")
	if got := w.mapping(154587); got != "anilist:154587*" {
		t.Fatalf("mapping = %s", got)
	}
}

func TestFindAndExpand(t *testing.T) {
	w := newWorld(t)
	w.resolve("anilist", "anilist:154587")
	err := w.st.WithTx(context.Background(), func(tx *store.Tx) error {
		m, err := NewMapper(context.Background(), tx, w.offline, nil)
		if err != nil {
			return err
		}
		if sid, err := m.Find(context.Background(), ext("kitsu:46474"), nil, ListSource("kitsu")); err != nil || sid != 154587 {
			t.Errorf("find = %d, %v", sid, err)
		}
		if sid, _ := m.Find(context.Background(), ext("kitsu:1"), nil, ""); sid != 0 {
			t.Errorf("find unknown = %d", sid)
		}
		if got := m.Expand(ext("mal:21"), nil); len(got) != 3 {
			t.Errorf("expand = %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRank(t *testing.T) {
	order := []string{SourceOffline, SourceRelations, MetadataSource("anilist"), ListSource("mal"), SourceUser}
	for i := 1; i < len(order); i++ {
		if Rank(order[i-1]) >= Rank(order[i]) {
			t.Errorf("%s ranks %d, %s %d", order[i-1], Rank(order[i-1]), order[i], Rank(order[i]))
		}
	}
}

func TestLookedUpMedia(t *testing.T) {
	w := newWorld(t)
	w.offline = nil
	w.resolve("anilist", "anilist:154587", "mal:52991")
	w.resolve("mal", "mal:52991") // 154587 is MAL 52991's entry now
	looked := func(primary, media string, mids ...string) Outcome {
		t.Helper()
		var out Outcome
		err := w.st.WithTx(context.Background(), func(tx *store.Tx) error {
			m, err := NewMapper(context.Background(), tx, nil, nil)
			if err != nil {
				return err
			}
			out, err = m.ResolveLooked(context.Background(), ext(primary), ids(primary), ListSource("mal"),
				ext(media), ids(mids...), MetadataSource("anilist"))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// A metadata provider gave another MAL entry the media of AniList 154587 (MAL splits
	// what AniList has as one entry, or the mapping was wrong): a second series with the
	// same media would be planned twice, so both are held.
	out := looked("mal:1", "anilist:154587", "anilist:154587", "anidb:5")
	if !out.Created || out.SeriesID == 154587 || len(out.Conflicts) != 1 || !out.Conflicts[0].Hold {
		t.Fatalf("outcome = %+v", out)
	}
	if got := w.mapping(out.SeriesID); got != "anidb:5(metadata:anilist) mal:1*" {
		t.Fatalf("mapping = %s", got)
	}
	// The media's cross references only fill gaps: one that is taken is not reported.
	out2 := looked("mal:2", "anilist:7", "anilist:7", "anidb:5")
	if !out2.Created || len(out2.Conflicts) != 0 {
		t.Fatalf("taken cross reference of looked-up media reported: %+v", out2)
	}
}
