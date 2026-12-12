// SPDX-License-Identifier: GPL-3.0-or-later

package watchsync

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const root = "/lib"

type fakeServer struct {
	items []mediaserver.Played
	err   error
}

func (f *fakeServer) Name() string                                         { return "jf" }
func (f *fakeServer) Refresh(context.Context, []string) error              { return nil }
func (f *fakeServer) Played(context.Context) ([]mediaserver.Played, error) { return f.items, f.err }

type save struct {
	id provider.ExternalID
	u  animelist.EntryUpdate
}

type fakeList struct {
	saves []save
	err   error
}

func (f *fakeList) Name() string                  { return "anilist" }
func (f *fakeList) Namespace() provider.Namespace { return provider.NSAniList }
func (f *fakeList) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{WriteList: true, WriteProgress: true}
}
func (f *fakeList) Viewer(context.Context) (animelist.Account, error) {
	return animelist.Account{}, nil
}
func (f *fakeList) List(context.Context, []animelist.Status) ([]animelist.Entry, error) {
	return nil, nil
}
func (f *fakeList) DeleteEntry(context.Context, provider.ExternalID) error { return nil }
func (f *fakeList) SaveEntry(_ context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	f.saves = append(f.saves, save{id, u})
	if f.err != nil {
		return animelist.Entry{}, f.err
	}
	return animelist.Entry{ID: id, Status: u.Status, Progress: *u.Progress}, nil
}

func ep(v float64) *float64 { return &v }

type file struct {
	path     string
	from, to *float64
	at       time.Time
}

type env struct {
	st   *store.Store
	list *fakeList
	srv  *fakeServer
	log  *bytes.Buffer
	deps Deps
}

var (
	day1 = time.Date(2026, 3, 1, 20, 0, 0, 0, time.Local)
	day2 = time.Date(2026, 3, 5, 20, 0, 0, 0, time.Local)
	now  = time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local)
)

// setup stores series 1 (AniList 101) with the given list entry (status "" is none) and
// episode count, and its files as played on the fake server.
func setup(t *testing.T, status string, progress, episodes int, files []file) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := store.Series{ID: 1, TitleRomaji: "Show", ListStatus: status, Progress: progress, Monitored: true}
	if episodes > 0 {
		s.Episodes = &episodes
	}
	if err := st.UpsertSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: "101", SeriesID: 1, Source: "list", Entry: true}); err != nil {
		t.Fatal(err)
	}
	if status != "" {
		if err := st.SetListEntry(ctx, store.ListEntry{SeriesID: 1, Instance: "anilist", Status: status, Progress: progress}); err != nil {
			t.Fatal(err)
		}
	}
	srv := &fakeServer{}
	sid := int64(1)
	for _, f := range files {
		lf := store.LocalFile{Path: f.path, SeriesID: &sid, EpFrom: f.from, EpTo: f.to, Status: store.FilePresent}
		if f.from == nil {
			lf.SeriesID = nil
			lf.Status = store.FileUnknown
		}
		if err := st.UpsertLocalFile(ctx, lf); err != nil {
			t.Fatal(err)
		}
		srv.items = append(srv.items, mediaserver.Played{Path: root + "/" + f.path, PlayedAt: f.at})
	}
	list := &fakeList{}
	log := &bytes.Buffer{}
	return &env{st: st, list: list, srv: srv, log: log, deps: Deps{Store: st, Servers: []mediaserver.Server{srv},
		Lists: listsync.New(list, []string{"CURRENT", "PLANNING", "PAUSED", "REPEATING", "COMPLETED", "DROPPED"}), LibraryRoot: root,
		Log: slog.New(slog.NewTextHandler(log, nil)), Now: func() time.Time { return now }}}
}

func TestSync(t *testing.T) {
	eps := func(n int) []file {
		var out []file
		for i := 1; i <= n; i++ {
			at := day2
			if i == 1 {
				at = day1
			}
			out = append(out, file{path: "Show/Show - " + string(rune('0'+i)) + ".mkv", from: ep(float64(i)), at: at})
		}
		return out
	}
	for _, tc := range []struct {
		name            string
		status          string
		progress, count int
		files           []file
		want            int // 0: no write
		wantStatus      animelist.Status
		wantStart       time.Time
	}{
		{name: "planning", status: "PLANNING", count: 12, files: eps(3), want: 3, wantStatus: "CURRENT", wantStart: day1},
		{name: "planning, no play date", status: "PLANNING", count: 12, files: []file{{path: "a.mkv", from: ep(2)}}, want: 2, wantStatus: "CURRENT", wantStart: now},
		{name: "paused", status: "PAUSED", progress: 1, count: 12, files: eps(3), want: 3, wantStatus: "CURRENT"},
		{name: "current", status: "CURRENT", progress: 1, count: 12, files: eps(3), want: 3, wantStatus: "CURRENT"},
		{name: "repeating", status: "REPEATING", progress: 1, count: 12, files: eps(3), want: 3, wantStatus: "REPEATING"},
		{name: "completed", status: "COMPLETED", progress: 1, count: 12, files: eps(3)},
		{name: "dropped", status: "DROPPED", progress: 1, count: 12, files: eps(3)},
		{name: "not on the list", count: 12, files: eps(3)},
		{name: "played below progress", status: "CURRENT", progress: 5, count: 12, files: eps(3)},
		{name: "played equals progress", status: "CURRENT", progress: 3, count: 12, files: eps(3)},
		{name: "capped at the episode count", status: "CURRENT", count: 2, files: eps(3), want: 2, wantStatus: "CURRENT"},
		{name: "unknown episode count", status: "CURRENT", files: eps(3), want: 3, wantStatus: "CURRENT"},
		{name: "unmapped file", status: "CURRENT", count: 12, files: []file{{path: "x.mkv"}, {path: "not-in-library.mkv", from: nil}}},
		{name: "two-episode file", status: "CURRENT", count: 12, files: []file{{path: "Show 03-04.mkv", from: ep(3), to: ep(4)}}, want: 4, wantStatus: "CURRENT"},
		{name: "half episode", status: "CURRENT", count: 12, files: []file{{path: "Show 2.5.mkv", from: ep(2.5)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, tc.status, tc.progress, tc.count, tc.files)
			ctx := context.Background()
			res, err := Sync(ctx, e.deps)
			if err != nil {
				t.Fatal(err)
			}
			// The run log's counts: every played item, and the series it matched (none for
			// unmapped files and ".5" episodes).
			if !res.Ran || res.Played != len(tc.files) {
				t.Errorf("result %+v, want Ran and Played %d", res, len(tc.files))
			}
			wantSeries := 1
			if tc.name == "unmapped file" || tc.name == "half episode" {
				wantSeries = 0
			}
			if res.Series != wantSeries {
				t.Errorf("Series = %d, want %d", res.Series, wantSeries)
			}
			audits, err := e.st.ListAudit(ctx, store.AuditFilter{Actor: Actor})
			if err != nil {
				t.Fatal(err)
			}
			s, _ := e.st.GetSeries(ctx, 1)
			if tc.want == 0 {
				if len(e.list.saves) != 0 || len(audits) != 0 || res.Written != 0 {
					t.Fatalf("wrote %+v, audited %+v", e.list.saves, audits)
				}
				if s.Progress != tc.progress {
					t.Errorf("stored progress %d, want %d", s.Progress, tc.progress)
				}
				return
			}
			if len(e.list.saves) != 1 || res.Written != 1 {
				t.Fatalf("saves %+v, result %+v", e.list.saves, res)
			}
			got := e.list.saves[0]
			if got.id.ID != "101" || *got.u.Progress != tc.want || got.u.Status != tc.wantStatus {
				t.Errorf("wrote %s %+v (progress %d), want progress %d status %s", got.id, got.u, *got.u.Progress, tc.want, tc.wantStatus)
			}
			switch {
			case tc.wantStart.IsZero() && got.u.StartedAt != nil:
				t.Errorf("start date %v sent", *got.u.StartedAt)
			case !tc.wantStart.IsZero() && (got.u.StartedAt == nil || !got.u.StartedAt.Equal(tc.wantStart)):
				t.Errorf("start date %v, want %v", got.u.StartedAt, tc.wantStart)
			}
			if len(audits) != 1 || audits[0].Action != Action || audits[0].Via != "sync" || audits[0].Target != "series:1" || audits[0].Result != "ok" {
				t.Errorf("audit %+v", audits)
			}
			if s.Progress != tc.want || s.ListStatus != string(tc.wantStatus) {
				t.Errorf("stored series %s %d, want %s %d", s.ListStatus, s.Progress, tc.wantStatus, tc.want)
			}
			les, _ := e.st.ListEntriesOf(ctx, 1)
			if len(les) != 1 || les[0].Progress != tc.want {
				t.Errorf("stored list entries %+v", les)
			}
			var last string
			if err := e.st.GetSettingJSON(ctx, LastCheckedSetting, &last); err != nil || last != now.UTC().Format(time.RFC3339) {
				t.Errorf("last checked %q, %v", last, err)
			}
		})
	}
}

func TestSyncWritesToTheEntryID(t *testing.T) {
	e := setup(t, "CURRENT", 1, 12, []file{{path: "a.mkv", from: ep(3)}})
	ctx := context.Background()
	// Cross references around the entry ID (101), whatever the order they come back in.
	for _, id := range []string{"50", "900"} {
		if err := e.st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: id, SeriesID: 1, Source: "map"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Sync(ctx, e.deps); err != nil {
		t.Fatal(err)
	}
	if len(e.list.saves) != 1 || e.list.saves[0].id.ID != "101" {
		t.Fatalf("saves %+v, want one to anilist 101", e.list.saves)
	}
}

func TestSyncDryRun(t *testing.T) {
	e := setup(t, "CURRENT", 1, 12, []file{{path: "a.mkv", from: ep(3)}})
	e.deps.DryRun = true
	if _, err := Sync(context.Background(), e.deps); err != nil {
		t.Fatal(err)
	}
	if len(e.list.saves) != 0 {
		t.Fatalf("dry run wrote %+v", e.list.saves)
	}
	if !strings.Contains(e.log.String(), "jellyfin-sync: would set Show progress 1→3 (CURRENT)") {
		t.Errorf("log %q", e.log.String())
	}
	if s, _ := e.st.GetSeries(context.Background(), 1); s.Progress != 1 {
		t.Errorf("dry run stored progress %d", s.Progress)
	}
}

func TestSyncWriteFails(t *testing.T) {
	e := setup(t, "CURRENT", 1, 12, []file{{path: "a.mkv", from: ep(3)}})
	e.list.err = errors.New("AniList: rate limited")
	ctx := context.Background()
	res, err := Sync(ctx, e.deps)
	if err != nil || res.Failed != 1 || res.Written != 0 {
		t.Fatalf("result %+v, %v", res, err)
	}
	audits, _ := e.st.ListAudit(ctx, store.AuditFilter{Actor: Actor})
	if len(audits) != 1 || audits[0].Result != "error" || !strings.Contains(audits[0].Detail, "rate limited") || audits[0].Action != Action {
		t.Errorf("audit %+v", audits)
	}
	if s, _ := e.st.GetSeries(ctx, 1); s.Progress != 1 {
		t.Errorf("stored progress %d after a failed write", s.Progress)
	}
	if les, _ := e.st.ListEntriesOf(ctx, 1); len(les) != 1 || les[0].Progress != 1 {
		t.Errorf("stored list entries %+v", les)
	}
}

func TestSyncReadFails(t *testing.T) {
	e := setup(t, "CURRENT", 1, 12, []file{{path: "a.mkv", from: ep(3)}})
	e.srv.err = errors.New("jellyfin: connection refused")
	if _, err := Sync(context.Background(), e.deps); err == nil {
		t.Fatal("no error")
	}
	if len(e.list.saves) != 0 {
		t.Fatalf("wrote %+v after a read failure", e.list.saves)
	}
	var last string
	if err := e.st.GetSettingJSON(context.Background(), LastCheckedSetting, &last); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("last checked %q after a read failure (%v)", last, err)
	}
}

func TestSyncNoUser(t *testing.T) {
	e := setup(t, "CURRENT", 1, 12, []file{{path: "a.mkv", from: ep(3)}})
	e.srv.err = mediaserver.ErrNoUser
	if res, err := Sync(context.Background(), e.deps); err != nil || res.Written != 0 || len(e.list.saves) != 0 {
		t.Fatalf("result %+v, %v, saves %+v", res, err, e.list.saves)
	}
}
