// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// mediaLess is a list of the mal namespace whose entries carry no media.
type mediaLess struct {
	entries []animelist.Entry
	err     error
}

func (mediaLess) Name() string                         { return "mal" }
func (mediaLess) Namespace() provider.Namespace        { return provider.NSMAL }
func (mediaLess) Capabilities() animelist.Capabilities { return animelist.Capabilities{} }
func (mediaLess) Viewer(context.Context) (animelist.Account, error) {
	return animelist.Account{}, nil
}
func (l mediaLess) List(context.Context, []animelist.Status) ([]animelist.Entry, error) {
	return l.entries, l.err
}

func malEntry(id string, progress int) animelist.Entry {
	e := provider.ExternalID{Namespace: provider.NSMAL, ID: id}
	return animelist.Entry{ID: e, IDs: provider.IDs{e}, Status: animelist.StatusCurrent, Progress: progress}
}

func anilistEntry(m metadata.Media, progress int) animelist.Entry {
	return animelist.Entry{ID: m.ID, IDs: m.IDs, Status: animelist.StatusCurrent, Progress: progress, Media: &m}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestTwoListsOneSeries(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	al := animelisttest.NewFake(animelist.Account{}, anilistEntry(sample[0], 3))
	s := New(al, []string{"CURRENT"})
	// MyAnimeList's entry of the same show, without media, and one of the sequel, which only
	// the offline database can map.
	s.Add(mediaLess{entries: []animelist.Entry{malEntry("52991", 7), malEntry("59978", 1)}}, []string{"CURRENT"})
	s.Metadata = []metadata.Provider{metadatatest.NewFake(sample...)}
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Titles.Series != 0 {
		t.Errorf("titles were merged from the provider that supplied the media: %+v", res.Titles)
	}
	if res != (Result{Added: 2, Merged: 1}) {
		t.Fatalf("result = %+v", res)
	}
	all, _ := st.ListSeries(ctx)
	if len(all) != 2 || all[0].ID != 154587 || all[1].ID != 182255 {
		t.Fatalf("series = %+v", all)
	}
	// Both lists are CURRENT: the lesser progress (3, MyAnimeList's 7) is the default merge.
	if all[0].Progress != 3 || all[1].TitleRomaji != "Sousou no Frieren 2nd Season" || all[1].Progress != 1 {
		t.Fatalf("series fields = %+v", all)
	}
	ids, _ := st.ExternalIDsOf(ctx, 154587)
	var got []string
	for _, e := range ids {
		got = append(got, e.String())
	}
	if s := strings.Join(got, " "); s != "anidb:17617 anilist:154587 kitsu:46474 mal:52991" {
		t.Fatalf("ids = %s", s)
	}
	// The sequel's AniList ID came from the metadata provider's media, not from the list.
	if e, err := st.GetExternalID(ctx, "anilist", "182255"); err != nil || e.Source != "metadata:fake" || e.Entry {
		t.Fatalf("anilist:182255 = %+v, %v", e, err)
	}
	if e, _ := st.GetExternalID(ctx, "mal", "59978"); e.Source != "list:mal" || !e.Entry {
		t.Fatalf("mal:59978 = %+v", e)
	}
	if !strings.Contains(res.String(), "1 on several lists") {
		t.Errorf("summary %q", res.String())
	}

	// A list that fails fails the sync and changes nothing.
	s.Lists[1].Provider = mediaLess{err: errors.New("down")}
	if _, err := s.Sync(ctx, st); err == nil || !strings.Contains(err.Error(), "list mal: down") {
		t.Fatalf("sync with a failing list: %v", err)
	}
	if s, _ := st.GetSeries(ctx, 182255); !s.Monitored {
		t.Error("a failed sync unmonitored a series")
	}
}

// The first list has the series without media, a later one has it: the media comes from the
// later list, the status and progress stay the first list's.
func TestMediaFromLaterList(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	m := metadatatest.Sample()[0]
	m.Status, m.Episodes = metadata.StatusReleasing, 12
	m.NextAiring = &metadata.Airing{Episode: 5, At: time.Unix(1_800_000_000, 0)}
	m.Titles = []metadata.Title{{Text: "Later Romaji", Kind: metadata.TitleRomaji}}
	s := New(mediaLess{entries: []animelist.Entry{malEntry("52991", 7)}}, []string{"CURRENT"})
	s.Add(animelisttest.NewFake(animelist.Account{}, anilistEntry(m, 3)), []string{"CURRENT"})
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListSeries(ctx)
	if len(all) != 1 {
		t.Fatalf("series = %+v", all)
	}
	got := all[0]
	if got.AiringStatus != string(metadata.StatusReleasing) || got.Episodes == nil || *got.Episodes != 12 ||
		got.NextAiringAt == nil || got.NextAiringAt.Unix() != 1_800_000_000 || got.TitleRomaji != "Later Romaji" {
		t.Fatalf("media of the later list not stored: %+v", got)
	}
}

func TestEntryWithoutMediaOrMapping(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	s := New(mediaLess{entries: []animelist.Entry{malEntry("1", 0)}}, []string{"CURRENT"})
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{Unresolved: 1}) {
		t.Fatalf("result = %+v", res)
	}
	if all, _ := st.ListSeries(ctx); len(all) != 0 {
		t.Fatalf("an empty series was created: %+v", all)
	}
	// A metadata provider that fails fails the sync.
	f := metadatatest.NewFake(metadatatest.Sample()...)
	f.SetUnavailable(true)
	s.Metadata = []metadata.Provider{f}
	if _, err := s.Sync(ctx, st); err == nil {
		t.Fatal("a failed lookup did not fail the sync")
	}
}

func TestConflictsAreCounted(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	a, b := sample[0], sample[0]
	b.ID = provider.ExternalID{Namespace: provider.NSAniList, ID: "999"}
	b.IDs = provider.IDs{b.ID, {Namespace: provider.NSMAL, ID: "52991"}} // shares the MAL ID
	b.Relations = nil
	s := New(animelisttest.NewFake(animelist.Account{}, anilistEntry(a, 0), anilistEntry(b, 0)), []string{"CURRENT"})
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.Conflicts != 1 || !strings.Contains(res.String(), "1 ID conflicts") {
		t.Fatalf("result = %+v", res)
	}
}

func offlineEmbedded(st *store.Store) *idmap.Offline {
	o := idmap.NewOffline(st)
	o.URL = ""
	return o
}

// Completed returns the catalog series that are COMPLETED on a list, once each, and
// writes nothing: an entry the catalog does not know creates no series.
func TestCompleted(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	frieren, sequel := sample[0], sample[1]
	done := anilistEntry(frieren, 28)
	done.Status = animelist.StatusCompleted
	current := anilistEntry(sequel, 1)
	al := newAccount("anilist", done, current)
	s := catalogSyncer(st, al)
	s.Lists[0].Statuses = append(s.Lists[0].Statuses, animelist.StatusCompleted)
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	before, err := st.ListSeries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := s.Completed(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	want, err := st.SeriesOfExternalID(ctx, string(frieren.ID.Namespace), frieren.ID.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != want {
		t.Fatalf("completed = %v, want [%d]", ids, want)
	}
	if after, _ := st.ListSeries(ctx); len(after) != len(before) {
		t.Fatalf("series %d -> %d", len(before), len(after))
	}
}

func TestChangedCoverURLClearsCoverFile(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	m := metadatatest.Sample()[0]
	m.Cover = "https://s4.anilist.co/a.jpg"
	al := animelisttest.NewFake(animelist.Account{}, anilistEntry(m, 3))
	s := New(al, []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	id := int64(154587)
	if got, _ := st.GetSeries(ctx, id); got.CoverURL != m.Cover {
		t.Fatalf("cover_url = %q", got.CoverURL)
	}
	if err := st.SetSeriesCoverFile(ctx, id, m.Cover, "154587.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(ctx, st); err != nil { // same URL: the file stays
		t.Fatal(err)
	}
	if got, _ := st.GetSeries(ctx, id); got.CoverFile != "154587.jpg" {
		t.Errorf("unchanged URL cleared cover_file: %q", got.CoverFile)
	}
	m.Cover = "https://s4.anilist.co/b.jpg"
	s = New(animelisttest.NewFake(animelist.Account{}, anilistEntry(m, 3)), []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetSeries(ctx, id); got.CoverURL != m.Cover || got.CoverFile != "" {
		t.Errorf("after a new URL: %+v", got)
	}
}

// seriesState is the series' list status, progress and monitored flag.
func seriesState(t *testing.T, st *store.Store, sid int64) (string, int, bool) {
	t.Helper()
	sr, err := st.GetSeries(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	return sr.ListStatus, sr.Progress, sr.Monitored
}

// The sync fetches every status: a COMPLETED or DROPPED entry is stored with its
// status and unmonitored; the `statuses` setting only says which statuses are monitored.
func TestSyncStoresEveryStatus(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	done := anilistEntry(sample[0], 28)
	done.Status = animelist.StatusCompleted
	dropped := anilistEntry(sample[1], 2)
	dropped.Status = animelist.StatusDropped
	s := New(newAccount("anilist", done, dropped), []string{"CURRENT", "REPEATING", "PLANNING"})
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 {
		t.Fatalf("result = %+v", res)
	}
	if status, progress, monitored := seriesState(t, st, 154587); status != "COMPLETED" || progress != 28 || monitored {
		t.Errorf("completed series: %s %d monitored=%v", status, progress, monitored)
	}
	if status, _, monitored := seriesState(t, st, 182255); status != "DROPPED" || monitored {
		t.Errorf("dropped series: %s monitored=%v", status, monitored)
	}
	if got := entriesOf(t, st, 154587); got["anilist"] != "COMPLETED" {
		t.Errorf("list entries = %v", got)
	}
}

// A show finished between two syncs shows COMPLETED with the list's progress and is
// unmonitored.
func TestSyncCurrentToCompleted(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	frieren := metadatatest.Sample()[0]
	al := newAccount("anilist", anilistEntry(frieren, 20))
	s := New(al, []string{"CURRENT", "REPEATING", "PLANNING"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if status, _, monitored := seriesState(t, st, 154587); status != "CURRENT" || !monitored {
		t.Fatalf("before: %s monitored=%v", status, monitored)
	}
	full := 28
	if _, err := al.SaveEntry(ctx, frieren.ID, animelist.EntryUpdate{Status: animelist.StatusCompleted, Progress: &full}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Unmonitored != 1 {
		t.Errorf("result = %+v", res)
	}
	if status, progress, monitored := seriesState(t, st, 154587); status != "COMPLETED" || progress != 28 || monitored {
		t.Errorf("after: %s %d monitored=%v", status, progress, monitored)
	}
}

// An entry deleted from the list leaves no stale state: the series is on no list ("").
func TestSyncEntryDeleted(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	frieren, other := metadatatest.Sample()[0], metadatatest.Sample()[1]
	// The other series stays on the list: an empty answer is refused.
	al := newAccount("anilist", anilistEntry(frieren, 20), anilistEntry(other, 1))
	s := New(al, []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := al.DeleteEntry(ctx, frieren.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if status, progress, monitored := seriesState(t, st, 154587); status != "" || progress != 0 || monitored {
		t.Errorf("after the delete: %q %d monitored=%v", status, progress, monitored)
	}
	if got := entriesOf(t, st, 154587); len(got) != 0 {
		t.Errorf("list entries = %v", got)
	}
}

// A list configured with statuses = ["CURRENT"] syncs: PLANNING is stored and unmonitored,
// CURRENT monitored.
func TestSyncExplicitStatusesSetting(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	planned := anilistEntry(sample[1], 0)
	planned.Status = animelist.StatusPlanning
	s := New(newAccount("anilist", anilistEntry(sample[0], 3), planned), []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if status, _, monitored := seriesState(t, st, 154587); status != "CURRENT" || !monitored {
		t.Errorf("current: %s monitored=%v", status, monitored)
	}
	if status, _, monitored := seriesState(t, st, 182255); status != "PLANNING" || monitored {
		t.Errorf("planning: %s monitored=%v", status, monitored)
	}
}

// RecordEntry, the path of watchdone.Complete, moves the series to COMPLETED at once.
func TestRecordEntryCompleted(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	frieren := metadatatest.Sample()[0]
	s := New(newAccount("anilist", anilistEntry(frieren, 27)), []string{"CURRENT", "REPEATING", "PLANNING"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEntry(ctx, st, store.ListEntry{SeriesID: 154587, Instance: "anilist", Status: "COMPLETED", Progress: 28}); err != nil {
		t.Fatal(err)
	}
	if status, progress, _ := seriesState(t, st, 154587); status != "COMPLETED" || progress != 28 {
		t.Errorf("after completing: %s %d", status, progress)
	}
}

// An empty answer while series are on a list is refused and changes nothing.
func TestApplyRefusesEmptyList(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	s := New(newAccount("anilist", anilistEntry(sample[0], 3), anilistEntry(sample[1], 2)), []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	_, err := Apply(ctx, st, s.Mapping, s.Progress, Batch{Instance: "anilist"})
	if !errors.Is(err, ErrEmptyList) {
		t.Fatalf("err = %v, want ErrEmptyList", err)
	}
	for _, sid := range []int64{154587, 182255} {
		if status, _, monitored := seriesState(t, st, sid); status != "CURRENT" || !monitored {
			t.Errorf("series %d: %s monitored=%v", sid, status, monitored)
		}
		if es, _ := st.ListEntriesOf(ctx, sid); len(es) != 1 {
			t.Errorf("series %d entries = %v", sid, es)
		}
	}
}

// No series on a list: an empty answer is fine.
func TestApplyEmptyListOnEmptyStore(t *testing.T) {
	st := openStore(t)
	if _, err := Apply(context.Background(), st, Mapping{}, "", Batch{Instance: "anilist"}); err != nil {
		t.Fatal(err)
	}
}

// viewerList counts Viewer calls; it fails them while err is set.
type viewerList struct {
	animelist.Provider
	calls int
	err   error
}

func (v *viewerList) Name() string { return "anilist" }
func (v *viewerList) Viewer(context.Context) (animelist.Account, error) {
	v.calls++
	return animelist.Account{ScoreFormat: "POINT_10"}, v.err
}

func TestScoreFormatCache(t *testing.T) {
	ctx := context.Background()
	clock := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	s := &Syncer{now: func() time.Time { return clock }}
	v := &viewerList{err: errors.New("down")}
	l := List{Provider: v}

	if _, err := s.ScoreFormat(ctx, l); err == nil {
		t.Fatal("want the Viewer error")
	}
	v.err = nil
	for range 2 {
		if f, err := s.ScoreFormat(ctx, l); err != nil || f != "POINT_10" {
			t.Fatalf("format %q, err %v", f, err)
		}
	}
	if v.calls != 2 { // the failed call, then one for both successes
		t.Errorf("%d Viewer calls, want 2 (an error is not cached; a success is, for an hour)", v.calls)
	}
	clock = clock.Add(61 * time.Minute)
	if _, err := s.ScoreFormat(ctx, l); err != nil || v.calls != 3 {
		t.Errorf("after 61 minutes: %d Viewer calls, err %v, want 3", v.calls, err)
	}
}
