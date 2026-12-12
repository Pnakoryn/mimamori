// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// writableAccount gives a writable fake list another instance name.
type writableAccount struct {
	*animelisttest.Fake
	name string
}

func (a writableAccount) Name() string { return a.name }

func newAccount(name string, es ...animelist.Entry) writableAccount {
	f := animelisttest.NewFake(animelist.Account{ID: name, Name: name}, es...)
	f.AddMedia(metadatatest.Sample()...)
	return writableAccount{f, name}
}

func onList(t *testing.T, p animelist.Provider, id provider.ExternalID) (animelist.Entry, bool) {
	t.Helper()
	es, err := p.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(es, func(e animelist.Entry) bool { return e.ID == id })
	if i < 0 {
		return animelist.Entry{}, false
	}
	return es[i], true
}

func entriesOf(t *testing.T, st *store.Store, sid int64) map[string]string {
	t.Helper()
	es, err := st.ListEntriesOf(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range es {
		out[e.Instance] = e.Status
	}
	return out
}

// One call puts the show on the list and in the catalog, monitored, without a sync and
// without unmonitoring what the last sync stored.
func TestFollow(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	frieren, sequel := sample[0], sample[1]
	al := newAccount("anilist", anilistEntry(frieren, 28))
	s := New(al, []string{"CURRENT", "PLANNING"})
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}

	res, err := s.Follow(ctx, st, FollowRequest{ID: sequel.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res.Account != "anilist" || !res.Added || res.Entry.Status != animelist.StatusCurrent || res.Entry.Progress != 0 {
		t.Fatalf("result = %+v", res)
	}
	if e, ok := onList(t, al, sequel.ID); !ok || e.Status != animelist.StatusCurrent {
		t.Fatalf("the list has %+v (%v)", e, ok)
	}
	sr, err := st.GetSeries(ctx, res.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	if !sr.Monitored || sr.ListStatus != "CURRENT" || sr.TitleRomaji != "Sousou no Frieren 2nd Season" {
		t.Fatalf("series = %+v", sr)
	}
	if got := entriesOf(t, st, res.SeriesID); got["anilist"] != "CURRENT" {
		t.Fatalf("list entries = %v", got)
	}
	if first, _ := st.GetSeries(ctx, 154587); !first.Monitored {
		t.Error("Follow unmonitored the series already on the list")
	}

	// A series the user unmonitored is monitored again; its progress stays.
	if err := st.SetSeriesMonitored(ctx, 154587, false); err != nil {
		t.Fatal(err)
	}
	res, err = s.Follow(ctx, st, FollowRequest{SeriesID: 154587, Status: animelist.StatusPlanning})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added || res.SeriesID != 154587 || res.Entry.Progress != 28 {
		t.Fatalf("result = %+v", res)
	}
	if sr, _ := st.GetSeries(ctx, 154587); !sr.Monitored || sr.ListStatus != "PLANNING" || sr.Progress != 28 {
		t.Fatalf("series = %+v", sr)
	}

	// The next sync agrees with the write-through.
	if r, err := s.Sync(ctx, st); err != nil || r.Added != 0 || r.Unmonitored != 0 {
		t.Fatalf("sync after the follows: %+v, %v", r, err)
	}
}

// What Follow refuses it does not write.
func TestFollowRefused(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sequel := metadatatest.Sample()[1]
	al := newAccount("anilist")
	s := New(al, []string{"CURRENT"})
	for name, req := range map[string]FollowRequest{
		"status not synced": {ID: sequel.ID, Status: animelist.StatusPlanning},
		"status":            {ID: sequel.ID, Status: animelist.StatusCompleted},
		"namespace":         {ID: provider.ExternalID{Namespace: provider.NSMAL, ID: "1"}},
		"no anime":          {},
		"both":              {ID: sequel.ID, SeriesID: 1},
		"unknown series":    {SeriesID: 1},
		"unknown account":   {ID: sequel.ID, Account: "nobody"},
	} {
		if _, err := s.Follow(ctx, st, req); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want ErrRefused", name, err)
		}
	}
	if _, ok := onList(t, al, sequel.ID); ok {
		t.Fatal("a refused follow was written to the list")
	}
	if all, _ := st.ListSeries(ctx); len(all) != 0 {
		t.Fatalf("a refused follow was written to the catalog: %+v", all)
	}
	// The list's own refusal keeps its meaning.
	_, err := s.Follow(ctx, st, FollowRequest{ID: provider.ExternalID{Namespace: provider.NSAniList, ID: animelisttest.UnknownID}})
	if !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("unknown anime: %v, want provider.ErrNotFound", err)
	}
}

// The account a follow goes to: the argument, the stored target, the only writable one;
// several and no choice is refused with their names.
func TestWriteTarget(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	s := New(mediaLess{}, []string{"CURRENT"})
	if _, _, err := s.WriteTarget(ctx, st, ""); !errors.Is(err, ErrNoWritableList) || !errors.Is(err, ErrRefused) {
		t.Fatalf("no writable list: %v", err)
	}
	if _, _, err := s.WriteTarget(ctx, st, "mal"); !errors.Is(err, ErrRefused) {
		t.Fatalf("a list that cannot write: %v", err)
	}
	s.Add(newAccount("anilist"), []string{"CURRENT"})
	name := func(account string) string {
		t.Helper()
		l, w, err := s.WriteTarget(ctx, st, account)
		if err != nil {
			t.Fatalf("WriteTarget(%q): %v", account, err)
		}
		if w == nil {
			t.Fatal("no writer")
		}
		return l.Provider.Name()
	}
	if got := name(""); got != "anilist" {
		t.Fatalf("the only writable account: %s", got)
	}

	s.Add(newAccount("anilist-partner"), []string{"CURRENT"})
	_, _, err := s.WriteTarget(ctx, st, "")
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "anilist, anilist-partner") {
		t.Fatalf("two writable accounts: %v", err)
	}
	if got := name("anilist-partner"); got != "anilist-partner" {
		t.Fatalf("the account asked for: %s", got)
	}
	if err := s.SetFollowTarget(ctx, st, "mal"); !errors.Is(err, ErrRefused) {
		t.Fatalf("a follow target that cannot write: %v", err)
	}
	if err := s.SetFollowTarget(ctx, st, "anilist-partner"); err != nil {
		t.Fatal(err)
	}
	if got, _ := FollowTarget(ctx, st); got != "anilist-partner" {
		t.Fatalf("stored target %q", got)
	}
	if got := name(""); got != "anilist-partner" {
		t.Fatalf("the follow target: %s", got)
	}
	if got := name("anilist"); got != "anilist" {
		t.Fatalf("the argument goes before the target: %s", got)
	}

	// A target that can no longer write is refused, not passed over.
	if err := st.SetSettingJSON(ctx, FollowTargetSetting, "gone"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.WriteTarget(ctx, st, ""); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("a stale follow target: %v", err)
	}
	if err := s.SetFollowTarget(ctx, st, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := FollowTarget(ctx, st); got != "" {
		t.Fatalf("cleared target %q", got)
	}
}

// Unfollowing says whether another account still wants the show, and unmonitors it only
// when none does.
func TestUnfollow(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	frieren := metadatatest.Sample()[0]
	mine := newAccount("anilist", anilistEntry(frieren, 3))
	partner := newAccount("anilist-partner", anilistEntry(frieren, 5))
	s := New(mine, []string{"CURRENT"})
	s.Add(partner, []string{"CURRENT", "PAUSED"})
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	const sid = 154587

	if _, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid}); !errors.Is(err, ErrRefused) {
		t.Fatalf("two accounts, no choice: %v", err)
	}
	res, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != animelist.StatusPaused || !res.Monitored || !slices.Equal(res.WantedBy, []string{"anilist-partner"}) {
		t.Fatalf("pause: %+v", res)
	}
	if e, _ := onList(t, mine, frieren.ID); e.Status != animelist.StatusPaused || e.Progress != 3 {
		t.Fatalf("my entry = %+v", e)
	}
	// anilist does not monitor PAUSED: its entry stays in the catalog as PAUSED, and
	// the series takes the partner's state, which wants episodes most.
	if got := entriesOf(t, st, sid); len(got) != 2 || got["anilist"] != "PAUSED" || got["anilist-partner"] != "CURRENT" {
		t.Fatalf("list entries = %v", got)
	}
	if sr, _ := st.GetSeries(ctx, sid); sr.ListStatus != "CURRENT" || sr.Progress != 5 {
		t.Errorf("the series did not take the partner's state: %+v", sr)
	}
	res, err = s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist", How: UnfollowDrop})
	if err != nil || res.Status != animelist.StatusDropped {
		t.Fatalf("drop: %+v, %v", res, err)
	}
	if got := entriesOf(t, st, sid); got["anilist"] != "DROPPED" {
		t.Fatalf("list entries = %v", got)
	}

	if _, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist-partner", How: UnfollowRemove}); !errors.Is(err, ErrRefused) {
		t.Fatalf("remove without confirm: %v", err)
	}
	if _, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist-partner", How: "forget"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("an unknown way: %v", err)
	}
	if _, ok := onList(t, partner, frieren.ID); !ok {
		t.Fatal("a refused unfollow changed the list")
	}
	res, err = s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist-partner", How: UnfollowRemove, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "" || res.Monitored || len(res.WantedBy) != 0 {
		t.Fatalf("remove: %+v", res)
	}
	if _, ok := onList(t, partner, frieren.ID); ok {
		t.Fatal("the entry is still on the partner's list")
	}
	if sr, _ := st.GetSeries(ctx, sid); sr.Monitored || sr.ListStatus != "DROPPED" || sr.Progress != 3 {
		t.Fatalf("no account wants the series, mine dropped it: %+v", sr)
	}
	// Pausing on an account that does not have it would add an entry: refused.
	if _, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: sid, Account: "anilist-partner"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("pause on an account without the series: %v", err)
	}
	if r, err := s.Sync(ctx, st); err != nil || r.Unmonitored != 0 || r.Added != 0 {
		t.Fatalf("sync after the unfollows: %+v, %v", r, err)
	}
}

// A paused entry of an account that syncs PAUSED still counts as wanting the show.
func TestUnfollowPauseKeepsSyncedStatus(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	frieren := metadatatest.Sample()[0]
	al := newAccount("anilist", anilistEntry(frieren, 3))
	s := New(al, []string{"CURRENT", "PAUSED"})
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	res, err := s.Unfollow(ctx, st, UnfollowRequest{SeriesID: 154587})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Monitored || len(res.WantedBy) != 0 || res.Status != animelist.StatusPaused {
		t.Fatalf("result = %+v", res)
	}
	if sr, _ := st.GetSeries(ctx, 154587); sr.ListStatus != "PAUSED" {
		t.Fatalf("series = %+v", sr)
	}
}

func catalogSyncer(st *store.Store, al animelist.Provider) *Syncer {
	s := New(al, []string{"CURRENT", "PLANNING"})
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}
	s.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	return s
}

// A library-only series is a catalog row: unmonitored, on no list.
func TestAddToCatalog(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	frieren, sequel := sample[0], sample[1]
	al := newAccount("anilist", anilistEntry(frieren, 28))
	s := catalogSyncer(st, al)
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}

	res, err := s.AddToCatalog(ctx, st, sequel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Added || res.SeriesID == 0 {
		t.Fatalf("result = %+v", res)
	}
	sr, err := st.GetSeries(ctx, res.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	if sr.Monitored || sr.ListStatus != "" || sr.TitleRomaji != "Sousou no Frieren 2nd Season" {
		t.Fatalf("series = %+v", sr)
	}
	if got := entriesOf(t, st, res.SeriesID); len(got) != 0 {
		t.Fatalf("list entries = %v", got)
	}
	if _, ok := onList(t, al, sequel.ID); ok {
		t.Fatal("AddToCatalog wrote to the list")
	}

	// Already stored and monitored: unchanged.
	again, err := s.AddToCatalog(ctx, st, frieren.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Added || again.SeriesID != 154587 {
		t.Fatalf("result = %+v", again)
	}
	if sr, _ := st.GetSeries(ctx, 154587); !sr.Monitored || sr.ListStatus != "CURRENT" || sr.Progress != 28 {
		t.Fatalf("series = %+v", sr)
	}
	if got := entriesOf(t, st, 154587); got["anilist"] != "CURRENT" {
		t.Fatalf("list entries = %v", got)
	}

	// A sync whose lists lack the show keeps the row, unmonitored.
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if sr, err := st.GetSeries(ctx, res.SeriesID); err != nil || sr.Monitored {
		t.Fatalf("after sync: %+v, %v", sr, err)
	}
}

func TestAddToCatalogUnknown(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	s := catalogSyncer(st, newAccount("anilist"))
	_, err := s.AddToCatalog(ctx, st, provider.ExternalID{Namespace: provider.NSAniList, ID: "999999999"})
	if err == nil || !strings.Contains(err.Error(), "no metadata provider knows") {
		t.Fatalf("err = %v", err)
	}
	if all, _ := st.ListSeries(ctx); len(all) != 0 {
		t.Fatalf("catalog = %+v", all)
	}
}
