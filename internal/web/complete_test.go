// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// scoredList is a fake AniList account with score format POINT_10 that records every
// update and accepts the AniList-only fields.
type scoredList struct {
	*animelisttest.Fake
	mu    sync.Mutex
	saves []animelist.EntryUpdate
}

func (l *scoredList) Name() string { return "anilist" }

func (l *scoredList) SaveEntry(ctx context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	l.mu.Lock()
	l.saves = append(l.saves, u)
	l.mu.Unlock()
	u.Score, u.StartedAt, u.CompletedAt = nil, nil, nil
	return l.Fake.SaveEntry(ctx, id, u)
}

func (l *scoredList) updates() []animelist.EntryUpdate {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.saves)
}

// completeEnv is an auth env with an AniList Syncer and two series on the list: 1 watched
// to the end (12 of 12, FINISHED), 2 at 5 of 12.
func completeEnv(t *testing.T, mode string) (*authEnv, *scoredList) {
	t.Helper()
	a := newAuthEnv(t, func(c *config.Config) { c.Mode = mode })
	ctx := context.Background()
	twelve := 12
	var entries []animelist.Entry
	for _, s := range []struct {
		id       int64
		title    string
		progress int
	}{{1, "Done Show", 12}, {2, "Half Show", 5}} {
		if err := a.st.UpsertSeries(ctx, store.Series{ID: s.id, TitleRomaji: s.title, AiringStatus: "FINISHED",
			Episodes: &twelve, ListStatus: "CURRENT", Progress: s.progress, Monitored: true}); err != nil {
			t.Fatal(err)
		}
		aid := provider.ExternalID{Namespace: provider.NSAniList, ID: itoa(1000 + s.id)}
		if err := a.st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: aid.ID, SeriesID: s.id, Source: "list", Entry: true}); err != nil {
			t.Fatal(err)
		}
		if err := a.st.SetListEntry(ctx, store.ListEntry{SeriesID: s.id, Instance: "anilist", Status: "CURRENT", Progress: s.progress}); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, animelist.Entry{ID: aid, Status: animelist.StatusCurrent, Progress: s.progress})
	}
	list := &scoredList{Fake: animelisttest.NewFake(animelist.Account{ID: "1", Name: "me", ScoreFormat: "POINT_10"}, entries...)}
	a.srv.o.Syncer = listsync.New(list, []string{"CURRENT", "REPEATING", "COMPLETED"})
	return a, list
}

func TestCompleteAPI(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeAuto)
	act := header("Authorization", "Bearer "+a.mcpToken("act", store.ScopeAct))
	read := header("Authorization", "Bearer "+a.mcpToken("read", store.ScopeRead))

	a.want(a.do("POST", "/api/series/1/complete", `{"score": 8}`, read), 403)

	rec := a.do("POST", "/api/series/1/complete", `{"score": 11}`, act)
	a.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "0 to 10") {
		t.Errorf("score 11: %s", rec.Body.String())
	}
	rec = a.do("POST", "/api/series/2/complete", `{"score": 8}`, act)
	a.want(rec, 409)
	if !strings.Contains(rec.Body.String(), "is not finished") {
		t.Errorf("unfinished: %s", rec.Body.String())
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("refused requests wrote %d updates", n)
	}

	a.want(a.do("POST", "/api/series/1/complete", `{"score": 8}`, act), 200)
	us := list.updates()
	if len(us) != 1 {
		t.Fatalf("updates %+v", us)
	}
	if u := us[0]; u.Status != animelist.StatusCompleted || u.Score == nil || *u.Score != 8 || u.CompletedAt == nil || *u.Progress != 12 {
		t.Errorf("update %+v", u)
	}
	audit, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "anilist.complete"})
	if err != nil || len(audit) != 1 || audit[0].Actor != "token:act" {
		t.Errorf("audit %+v, %v", audit, err)
	}

	a.want(a.do("POST", "/api/series/2/complete/dismiss", "", read), 403)
	a.want(a.do("POST", "/api/series/2/complete/dismiss", "", act), 200)
	if p, ok, _ := a.st.WatchPromptDismissedAt(context.Background(), 2); !ok || p != 5 {
		t.Errorf("dismissed at %d, %v", p, ok)
	}
}

func TestCompleteAPIDryRun(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeDryRun)
	act := header("Authorization", "Bearer "+a.mcpToken("act", store.ScopeAct))
	rec := a.do("POST", "/api/series/1/complete", `{"score": 8}`, act)
	a.want(rec, 409)
	if !strings.Contains(rec.Body.String(), "dry run") {
		t.Errorf("dry run: %s", rec.Body.String())
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("dry run wrote %d updates", n)
	}
}

func TestCompleteAPINoTarget(t *testing.T) {
	t.Parallel()
	a, _ := completeEnv(t, config.ModeAuto)
	a.srv.o.Syncer = nil
	act := header("Authorization", "Bearer "+a.mcpToken("act", store.ScopeAct))
	rec := a.do("POST", "/api/series/1/complete", `{"score": 8}`, act)
	a.want(rec, 409)
	if !strings.Contains(rec.Body.String(), "no AniList account to write to") {
		t.Errorf("no target: %s", rec.Body.String())
	}
}

func TestCompleteSeriesTool(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeAuto)
	ts := httptest.NewServer(a.srv.Handler())
	defer ts.Close()

	reader, err := httpClientSession(t, ts.URL, a.mcpToken("reader", store.ScopeRead))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if slices.Contains(toolNames(t, reader), "complete_series") {
		t.Error("a read token sees complete_series")
	}

	cs, err := httpClientSession(t, ts.URL, a.mcpToken("agent", store.ScopeAct))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if !slices.Contains(toolNames(t, cs), "complete_series") {
		t.Fatal("complete_series is not listed for an act token")
	}
	if res := call(t, cs, "complete_series", map[string]any{"series_id": 1, "score": 11}, nil); !res.IsError {
		t.Errorf("score 11 accepted: %s", text(res))
	}
	res := call(t, cs, "complete_series", map[string]any{"series_id": 1, "score": 7}, nil)
	if res.IsError || !strings.Contains(text(res), "Done Show") {
		t.Fatalf("complete: %s", text(res))
	}
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusCompleted || *us[0].Score != 7 || us[0].CompletedAt == nil {
		t.Fatalf("updates %+v", us)
	}
	audit, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "anilist.complete"})
	if err != nil || len(audit) != 1 || audit[0].Actor != "token:agent" || audit[0].Via != "mcp" {
		t.Errorf("audit %+v, %v", audit, err)
	}
}
