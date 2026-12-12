// SPDX-License-Identifier: GPL-3.0-or-later

package watchdone

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

type fakeList struct {
	saves []animelist.EntryUpdate
	score float64 // the score of the entry on the list
	// viewers counts Viewer calls.
	viewers int
}

func (f *fakeList) Name() string                  { return "anilist" }
func (f *fakeList) Namespace() provider.Namespace { return provider.NSAniList }
func (f *fakeList) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{WriteList: true}
}
func (f *fakeList) Viewer(context.Context) (animelist.Account, error) {
	f.viewers++
	return animelist.Account{ScoreFormat: "POINT_10"}, nil
}
func (f *fakeList) List(context.Context, []animelist.Status) ([]animelist.Entry, error) {
	return nil, nil
}
func (f *fakeList) DeleteEntry(context.Context, provider.ExternalID) error { return nil }
func (f *fakeList) SaveEntry(_ context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	f.saves = append(f.saves, u)
	if u.Score != nil {
		f.score = *u.Score
	}
	got := animelist.Entry{ID: id, Status: u.Status}
	if u.Progress != nil {
		got.Progress = *u.Progress
	}
	return got, nil
}

type show struct {
	status    string
	episodes  int
	airing    string
	progress  int
	dismissed *int
}

func newDeps(t *testing.T, shows []show) (Deps, *fakeList) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for i, sh := range shows {
		id := int64(i + 1)
		s := store.Series{ID: id, TitleRomaji: "Show " + string(rune('A'+i)), AiringStatus: sh.airing, Monitored: true}
		if sh.episodes > 0 {
			s.Episodes = &sh.episodes
		}
		if err := st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: string(rune('1' + i)), SeriesID: id, Source: "list", Entry: true}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetListEntry(ctx, store.ListEntry{SeriesID: id, Instance: "anilist", Status: sh.status, Progress: sh.progress}); err != nil {
			t.Fatal(err)
		}
		if sh.dismissed != nil {
			if err := st.DismissWatchPrompt(ctx, id, *sh.dismissed); err != nil {
				t.Fatal(err)
			}
		}
	}
	list := &fakeList{}
	return Deps{Store: st, Lists: listsync.New(list, []string{"CURRENT", "REPEATING", "PLANNING"}),
		Actor: "token:bot", Via: "api", Now: func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local) }}, list
}

func TestFinished(t *testing.T) {
	twelve, eleven := 12, 11
	cases := []struct {
		name string
		show show
		want bool
	}{
		{"current, finished, watched", show{"CURRENT", 12, "FINISHED", 12, nil}, true},
		{"repeating", show{"REPEATING", 12, "FINISHED", 12, nil}, true},
		{"movie", show{"CURRENT", 1, "FINISHED", 1, nil}, true},
		{"completed", show{"COMPLETED", 12, "FINISHED", 12, nil}, false},
		{"unknown count", show{"CURRENT", 0, "FINISHED", 12, nil}, false},
		{"still releasing", show{"CURRENT", 12, "RELEASING", 12, nil}, false},
		{"progress below count", show{"CURRENT", 12, "FINISHED", 11, nil}, false},
		{"dismissed at the current progress", show{"CURRENT", 12, "FINISHED", 12, &twelve}, false},
		{"dismissed at an older progress", show{"CURRENT", 12, "FINISHED", 12, &eleven}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _ := newDeps(t, []show{c.show})
			got, err := Finished(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) == 1) != c.want {
				t.Fatalf("candidates %+v, want shown %v", got, c.want)
			}
			if c.want && (got[0].SeriesID != 1 || got[0].Episodes != c.show.episodes || got[0].Progress != c.show.progress || got[0].ScoreFormat != "POINT_10") {
				t.Errorf("candidate %+v", got[0])
			}
		})
	}
}

func TestComplete(t *testing.T) {
	ctx := context.Background()
	d, list := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 12, nil}, {"CURRENT", 12, "FINISHED", 5, nil}})

	var inv *InvalidError
	if err := Complete(ctx, d, 1, 11); !errors.As(err, &inv) || !strings.Contains(err.Error(), "0 to 10") {
		t.Fatalf("score 11: %v", err)
	}
	var conf *ConflictError
	if err := Complete(ctx, d, 2, 8); !errors.As(err, &conf) || err.Error() != "Show B is not finished: progress 5 of 12" {
		t.Fatalf("unfinished: %v", err)
	}
	dry := d
	dry.DryRun = true
	if err := Complete(ctx, dry, 1, 8); !errors.Is(err, ErrDryRun) {
		t.Fatalf("dry run: %v", err)
	}
	if len(list.saves) != 0 {
		t.Fatalf("refused requests wrote %+v", list.saves)
	}

	if err := Complete(ctx, d, 1, 8); err != nil {
		t.Fatal(err)
	}
	if len(list.saves) != 1 {
		t.Fatalf("saves %+v", list.saves)
	}
	u := list.saves[0]
	if u.Status != animelist.StatusCompleted || *u.Progress != 12 || *u.Score != 8 || u.CompletedAt == nil {
		t.Errorf("update %+v", u)
	}
	es, _ := d.Store.ListEntriesOf(ctx, 1)
	if len(es) != 1 || es[0].Status != "COMPLETED" || es[0].Progress != 12 {
		t.Errorf("entries %+v", es)
	}
	// The series moves to COMPLETED at once and is unmonitored: COMPLETED is not one
	// of the monitored statuses.
	if s, _ := d.Store.GetSeries(ctx, 1); s.ListStatus != "COMPLETED" || s.Progress != 12 || s.Monitored {
		t.Errorf("series after completing: %s %d monitored=%v", s.ListStatus, s.Progress, s.Monitored)
	}
	audit, err := d.Store.ListAudit(ctx, store.AuditFilter{ActionPrefix: Action})
	if err != nil || len(audit) != 1 || audit[0].Actor != "token:bot" || audit[0].Target != "series:1" {
		t.Errorf("audit %+v, %v", audit, err)
	}
	if got, _ := Finished(ctx, d); len(got) != 0 {
		t.Errorf("completed series still a candidate: %+v", got)
	}
}

// Completing with score 0 sends no score, so the score already on the list survives.
func TestCompleteScoreZeroKeepsScore(t *testing.T) {
	ctx := context.Background()
	d, list := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 12, nil}})
	list.score = 8
	if err := Complete(ctx, d, 1, 0); err != nil {
		t.Fatal(err)
	}
	if len(list.saves) != 1 || list.saves[0].Score != nil || list.score != 8 {
		t.Errorf("saves %+v, list score %v, want no score sent and 8 kept", list.saves, list.score)
	}
}

func TestDismiss(t *testing.T) {
	ctx := context.Background()
	d, _ := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 12, nil}})
	if err := Dismiss(ctx, d, 1); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := d.Store.WatchPromptDismissedAt(ctx, 1); err != nil || !ok || p != 12 {
		t.Fatalf("dismissed at %d, %v, %v", p, ok, err)
	}
	if got, _ := Finished(ctx, d); len(got) != 0 {
		t.Errorf("dismissed series still a candidate: %+v", got)
	}
}

func TestNoTarget(t *testing.T) {
	d, _ := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 12, nil}})
	d.Lists = nil
	if err := Complete(context.Background(), d, 1, 8); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("no target: %v", err)
	}
	if got, err := Finished(context.Background(), d); err != nil || len(got) != 0 {
		t.Fatalf("no target: %+v, %v", got, err)
	}
}
