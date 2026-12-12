// SPDX-License-Identifier: GPL-3.0-or-later

package watchdone

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Every refusal writes nothing to AniList.
func TestEditRefused(t *testing.T) {
	ctx := context.Background()
	five, minus, thirteen, eleven := 5, -1, 12+1, 11.0
	var conf *ConflictError
	var inv *InvalidError
	cases := []struct {
		name   string
		dry    bool
		noList bool
		series int64
		edit   Edit
		as     any
		msg    string
	}{
		{"dry run", true, false, 1, Edit{Status: "CURRENT"}, &conf, "dry run"},
		{"no target", false, true, 1, Edit{Status: "CURRENT"}, &conf, "no AniList account"},
		{"not on the list", false, false, 3, Edit{Status: "CURRENT"}, &conf, "Show C is not on anilist's list; follow it first"},
		{"unknown status", false, false, 1, Edit{Status: "WATCHING"}, &inv, `unknown list status "WATCHING" (one of CURRENT, PLANNING, COMPLETED, DROPPED, PAUSED, REPEATING)`},
		{"progress below 0", false, false, 1, Edit{Status: "CURRENT", Progress: &minus}, &inv, "progress -1 is outside 0 to 12"},
		{"progress below 0, unknown count", false, false, 2, Edit{Status: "CURRENT", Progress: &minus}, &inv, "progress -1 is below 0"},
		{"progress above the count", false, false, 1, Edit{Status: "CURRENT", Progress: &thirteen}, &inv, "progress 13 is outside 0 to 12"},
		{"score 11 on POINT_10", false, false, 1, Edit{Status: "CURRENT", Progress: &five, Score: &eleven}, &inv, "0 to 10"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, list := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 4, nil}, {"CURRENT", 0, "RELEASING", 4, nil}})
			// Show C: a series with an AniList ID but no entry on the list.
			if err := d.Store.UpsertSeries(ctx, store.Series{ID: 3, TitleRomaji: "Show C", Monitored: true}); err != nil {
				t.Fatal(err)
			}
			if err := d.Store.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: "3", SeriesID: 3, Source: "manual"}); err != nil {
				t.Fatal(err)
			}
			d.DryRun = c.dry
			if c.noList {
				d.Lists = nil
			}
			err := Save(ctx, d, c.series, c.edit)
			switch as := c.as.(type) {
			case **ConflictError:
				if !errors.As(err, as) {
					t.Fatalf("err %v, want a *ConflictError", err)
				}
			case **InvalidError:
				if !errors.As(err, as) {
					t.Fatalf("err %v, want an *InvalidError", err)
				}
			}
			if !strings.Contains(err.Error(), c.msg) {
				t.Errorf("err %q, want %q", err, c.msg)
			}
			if len(list.saves) != 0 {
				t.Errorf("refused edit wrote %+v", list.saves)
			}
		})
	}
}

// A page render reads the score format from the cache; a write reads it live.
func TestScoreFormatCached(t *testing.T) {
	ctx := context.Background()
	d, list := newDeps(t, []show{{"CURRENT", 12, "FINISHED", 4, nil}})
	for range 2 {
		_, ok, sf, err := EntryFor(ctx, d, 1)
		if err != nil || !ok || sf != "POINT_10" {
			t.Fatalf("EntryFor: ok %v, format %q, err %v", ok, sf, err)
		}
	}
	if list.viewers != 1 {
		t.Errorf("two EntryFor calls made %d Viewer calls, want 1", list.viewers)
	}
	seven := 7.0
	for range 2 {
		if err := Save(ctx, d, 1, Edit{Status: animelist.StatusCurrent, Score: &seven}); err != nil {
			t.Fatal(err)
		}
	}
	if list.viewers != 3 {
		t.Errorf("two Saves with a score: %d Viewer calls in all, want 3", list.viewers)
	}
}

func TestEditDates(t *testing.T) {
	ctx := context.Background()
	zero, three, eight := 0.0, 3, 8.0
	d, list := newDeps(t, []show{{"PLANNING", 12, "FINISHED", 0, nil}, {"CURRENT", 12, "FINISHED", 4, nil}, {"PAUSED", 12, "FINISHED", 4, nil}})
	list.score = 7

	// PLANNING → CURRENT sets StartedAt; score 0 sends no score.
	if err := Save(ctx, d, 1, Edit{Status: animelist.StatusCurrent, Progress: &three, Score: &zero}); err != nil {
		t.Fatal(err)
	}
	if list.score != 7 {
		t.Errorf("score 0 changed the list score to %v", list.score)
	}
	// CURRENT → COMPLETED without progress sends the count and CompletedAt.
	if err := Save(ctx, d, 2, Edit{Status: animelist.StatusCompleted, Score: &eight}); err != nil {
		t.Fatal(err)
	}
	// PAUSED → CURRENT sets no date; nil progress is kept.
	if err := Save(ctx, d, 3, Edit{Status: animelist.StatusCurrent}); err != nil {
		t.Fatal(err)
	}
	if len(list.saves) != 3 {
		t.Fatalf("saves %+v", list.saves)
	}
	u := list.saves[0]
	if u.StartedAt == nil || u.CompletedAt != nil || u.Score != nil || *u.Progress != 3 {
		t.Errorf("planning → current: %+v", u)
	}
	u = list.saves[1]
	if u.CompletedAt == nil || u.StartedAt != nil || u.Progress == nil || *u.Progress != 12 || u.Score == nil || *u.Score != 8 {
		t.Errorf("current → completed: %+v", u)
	}
	u = list.saves[2]
	if u.StartedAt != nil || u.CompletedAt != nil || u.Progress != nil {
		t.Errorf("paused → current: %+v", u)
	}

	es, _ := d.Store.ListEntriesOf(ctx, 2)
	if len(es) != 1 || es[0].Status != "COMPLETED" || es[0].Progress != 12 {
		t.Errorf("entries %+v", es)
	}
	audit, err := d.Store.ListAudit(ctx, store.AuditFilter{ActionPrefix: EditAction})
	if err != nil || len(audit) != 3 || audit[0].Actor != "token:bot" || audit[0].Action != EditAction || audit[0].Result != "ok" {
		t.Errorf("audit %+v, %v", audit, err)
	}
	if a := audit[1]; a.Target != "series:2" || !strings.Contains(string(a.Args), `"from_status":"CURRENT"`) || !strings.Contains(string(a.Args), `"progress":12`) {
		t.Errorf("audit of the completion %+v %s", a, a.Args)
	}
}
