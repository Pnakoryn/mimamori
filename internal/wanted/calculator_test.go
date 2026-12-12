// SPDX-License-Identifier: GPL-3.0-or-later

package wanted

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

type fakeClient struct {
	torrents []client.Torrent
	err      error
}

func (f *fakeClient) Add(context.Context, client.AddRequest) error { return nil }
func (f *fakeClient) Remove(context.Context, string, bool) error   { return nil }
func (f *fakeClient) List(context.Context, string) ([]client.Torrent, error) {
	return f.torrents, f.err
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func addSeries(t *testing.T, s *store.Store, id int64, status string, eps, next *int, progress int) {
	t.Helper()
	err := s.UpsertSeries(context.Background(), store.Series{
		ID: id, TitleRomaji: "Show", AiringStatus: status, Episodes: eps, NextAiringEp: next,
		Progress: progress, Monitored: true,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func addFile(t *testing.T, s *store.Store, series int64, path string, ep float64) {
	t.Helper()
	id := series
	err := s.UpsertLocalFile(context.Background(), store.LocalFile{
		Path: path, SeriesID: &id, EpFrom: &ep, EpTo: &ep, Status: store.FilePresent,
		Version: 1, ScannedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func addDownload(t *testing.T, s *store.Store, series int64, hash string, from, to int, state store.DownloadState, finished *time.Time) {
	t.Helper()
	err := s.UpsertDownload(context.Background(), store.Download{
		InfoHash: hash, SeriesID: &series, EpFrom: &from, EpTo: &to, State: state,
		AddedAt: time.Now().Add(-72 * time.Hour), FinishedAt: finished,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCalculatorEndToEnd(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	addSeries(t, s, 1, "RELEASING", ip(12), ip(9), 0) // expected 1..8
	addSeries(t, s, 2, "FINISHED", ip(3), nil, 2)
	addSeries(t, s, 3, "NOT_YET_RELEASED", nil, nil, 0)

	addFile(t, s, 1, "a/01.mkv", 1)
	addFile(t, s, 1, "a/02.mkv", 2)
	addDownload(t, s, 1, "aaa", 3, 4, store.DownloadDownloading, nil) // in flight (db)
	addDownload(t, s, 1, "bbb", 5, 5, store.DownloadQueued, nil)      // client says completed
	recent := time.Now().Add(-time.Hour)
	addDownload(t, s, 1, "ccc", 6, 6, store.DownloadCompleted, &recent) // archived, recent
	old := time.Now().Add(-100 * time.Hour)
	addDownload(t, s, 1, "ddd", 7, 7, store.DownloadCompleted, &old) // archived, expired
	addDownload(t, s, 1, "eee", 8, 8, store.DownloadFailed, nil)     // failed: wanted again

	fc := &fakeClient{torrents: []client.Torrent{
		{Hash: "AAA", State: client.StateDownloading},
		{Hash: "bbb", State: client.StateCompleted},
	}}
	c := New(s, fc)

	r1, err := c.Series(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{7, 8}; !reflect.DeepEqual(r1.Wanted, want) {
		t.Errorf("series 1 wanted = %v, want %v", r1.Wanted, want)
	}
	if got := r1.ExcludedBy(ReasonInFlight); !reflect.DeepEqual(got, []int{3, 4}) {
		t.Errorf("in flight = %v", got)
	}
	if got := r1.ExcludedBy(ReasonArchived); !reflect.DeepEqual(got, []int{5, 6}) {
		t.Errorf("archived = %v", got)
	}

	// Per-series override: series 2 follows progress 2, globally nothing changes.
	if err := s.SetSeriesGates(ctx, 2, []byte(`{"list_progress":{"enabled":true}}`)); err != nil {
		t.Fatal(err)
	}
	all, err := c.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("All returned %d results", len(all))
	}
	if all[1].Policy != AfterProgress || !reflect.DeepEqual(all[1].Wanted, []int{3}) {
		t.Errorf("series 2 = %+v", all[1])
	}
	if len(all[2].Expected) != 0 {
		t.Errorf("series 3 expected = %v", all[2].Expected)
	}

	// Global policy applies to series without override; clearing the override reverts.
	if err := s.SetSettingJSON(ctx, SettingGates, gates.Patch{"list_progress": map[string]any{"enabled": true}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearSeriesGates(ctx, 2); err != nil {
		t.Fatal(err)
	}
	r2, _ := c.Series(ctx, 2)
	if r2.Policy != AfterProgress || !reflect.DeepEqual(r2.Wanted, []int{3}) {
		t.Errorf("series 2 after global policy = %+v", r2)
	}
	if err := s.SetSeriesGates(ctx, 2, []byte(`{"list_progress":{"enabled":false}}`)); err != nil {
		t.Fatal(err)
	}
	r2, _ = c.Series(ctx, 2)
	if !reflect.DeepEqual(r2.Wanted, []int{1, 2, 3}) {
		t.Errorf("override all_missing wanted = %v", r2.Wanted)
	}

	// Only series with something wanted.
	w, err := c.Wanted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(w) != 2 {
		t.Errorf("Wanted returned %d series, want 2", len(w))
	}
}

func TestCalculatorClientErrorAborts(t *testing.T) {
	s := openStore(t)
	addSeries(t, s, 1, "FINISHED", ip(1), nil, 0)
	boom := errors.New("boom")
	_, err := New(s, &fakeClient{err: boom}).All(context.Background())
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want wrapped boom", err)
	}
}

func TestGlobalSettings(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	g, err := Grace(ctx, s)
	if err != nil || g != DefaultGrace {
		t.Fatalf("default grace = %v %v", g, err)
	}
	cfg, err := GlobalGates(ctx, s, gates.Default())
	if err != nil || PresetOf(cfg) != AllMissing {
		t.Fatalf("default gates = %+v %v", cfg, err)
	}
	_ = s.SetSettingJSON(ctx, SettingGrace, "6h")
	if g, _ = Grace(ctx, s); g != 6*time.Hour {
		t.Errorf("grace = %v", g)
	}
	_ = s.SetSettingJSON(ctx, SettingGates, gates.Patch{"look_ahead": map[string]any{"enabled": true, "max": 2}})
	if cfg, err = GlobalGates(ctx, s, gates.Default()); err != nil || !cfg.LookAhead.Enabled || cfg.LookAhead.Max != 2 {
		t.Errorf("stored gates = %+v %v", cfg.LookAhead, err)
	}
	// A stored override that does not fit is an error, never silently ignored.
	_ = s.SetSettingJSON(ctx, SettingGates, gates.Patch{"look_ahead": map[string]any{"bogus": 1}})
	if _, err := GlobalGates(ctx, s, gates.Default()); err == nil {
		t.Error("broken stored gates accepted")
	}
}

func TestCalculatorReadsLedger(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	addSeries(t, s, 1, "FINISHED", ip(4), nil, 0)
	at := time.Now()
	err := s.ApplyEpisodeTransitions(ctx, []store.EpisodeTransition{
		{SeriesID: 1, Episode: 1, To: store.EpisodeAcquiredRemoved, Actor: "library", At: at},
		{SeriesID: 1, Episode: 2, To: store.EpisodeWanted, Actor: "dispatch", Reason: "stalled", At: at},
		{SeriesID: 1, Episode: 3, To: store.EpisodeWanted, Actor: "user", Reason: "requested again", At: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(s, nil).Series(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Wanted, []int{2, 3, 4}) || !reflect.DeepEqual(r.Requested, []int{3}) ||
		!reflect.DeepEqual(r.ExcludedBy(ReasonAcquiredRemoved), []int{1}) {
		t.Errorf("wanted %v requested %v excluded %v", r.Wanted, r.Requested, r.Excluded)
	}
}

// Rejecting a whole season and undoing it with "download again" returns the episodes to
// plain missing: the series' download choice applies to them again.
func TestCalculatorUndoneRejectFollowsChoice(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	at := time.Now()
	next := at.Add(24 * time.Hour) // episode 8 aired 6 days ago, 7 13 days ago, 6 20 days ago
	if err := s.UpsertSeries(ctx, store.Series{ID: 1, TitleRomaji: "Show", AiringStatus: "RELEASING", Episodes: ip(12),
		NextAiringEp: ip(9), NextAiringAt: &next, ListStatus: "CURRENT", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	season := []int{1, 2, 3, 4, 5, 6, 7, 8}
	if _, err := ledger.Set(ctx, s, 1, season, ledger.Skipped, "approval", "rejected in the approval queue", at); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Unskip(ctx, s, 1, season, "", at); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		choice string
		wanted []int
	}{
		{gates.SeriesAllMissing, season},
		{gates.SeriesNothing, nil},
		{gates.SeriesNewOnly, []int{7, 8}},
	} {
		p, err := gates.SeriesChoicePatch(tc.choice)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetSeriesGates(ctx, 1, p.JSON()); err != nil {
			t.Fatal(err)
		}
		r, err := New(s, nil).Series(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r.Wanted, tc.wanted) || len(r.Requested) != 0 {
			t.Errorf("%s: wanted %v requested %v, want %v", tc.choice, r.Wanted, r.Requested, tc.wanted)
		}
	}
}
