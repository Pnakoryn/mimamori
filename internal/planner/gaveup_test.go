// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// After three dead releases of an episode the planner picks no fourth; completed rows do not
// count, and "Download again" starts the count over.
func TestGiveUpAfterThreeDeadReleases(t *testing.T) {
	e := newEnv(t, frieren)
	ctx := t.Context()
	sid, ep := frieren.id, 5
	added := e.now.Add(-3 * time.Hour)
	add := func(hash string, st store.DownloadState, progress float64, errText string) {
		t.Helper()
		if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: hash, SeriesID: &sid, EpFrom: &ep, EpTo: &ep,
			State: st, Progress: progress, Error: errText, AddedAt: added}); err != nil {
			t.Fatal(err)
		}
		added = added.Add(time.Minute)
	}
	add("dead1", store.DownloadFailed, 0, "tracker error")
	add("dead2", store.DownloadRemoved, 0.3, "stalled: no progress for 6h0m0s")
	// Completed rows, also one an upgrade removed after completing, are not dead.
	add("done1", store.DownloadCompleted, 1, "")
	add("done2", store.DownloadRemoved, 1, "replaced by an upgrade")
	fourth := single("SubsPlease", frieren.romaji, ep, 1080)
	e.answer("u=SubsPlease", fourth)

	p := e.plan(Request{Wanted: []wanted.Result{want(sid, ep)}})
	if got := pickTitles(p); !slices.Equal(got, []string{fourth.Title}) {
		t.Fatalf("two dead releases: picks = %v, want the fourth", got)
	}
	if len(p.GaveUp) != 0 {
		t.Fatalf("gave up = %+v", p.GaveUp)
	}

	add("dead3", store.DownloadRemoved, 0, "no longer in the client")
	p = e.plan(Request{Wanted: []wanted.Result{want(sid, ep)}})
	if got := pickTitles(p); len(got) != 0 {
		t.Fatalf("three dead releases: picks = %v, want none", got)
	}
	if d := decision(t, p, fourth.Title); d.Verdict != store.VerdictSkipped ||
		!strings.Contains(strings.Join(d.Reasons, "|"), "gave up after 3 releases that did not download") {
		t.Errorf("decision = %s %v", d.Verdict, d.Reasons)
	}
	if len(p.GaveUp) != 1 || p.GaveUp[0].SeriesID != sid || !slices.Equal(p.GaveUp[0].Episodes, []int{ep}) {
		t.Errorf("gave up = %+v", p.GaveUp)
	}
	if len(p.Unresolved) != 0 {
		t.Errorf("unresolved = %+v", p.Unresolved)
	}

	// "Download again" after the three starts the count over.
	if _, err := ledger.Request(ctx, e.st, sid, []int{ep}, "download again, requested in the web UI", added); err != nil {
		t.Fatal(err)
	}
	w := want(sid, ep)
	w.Requested = []int{ep}
	p = e.plan(Request{Wanted: []wanted.Result{w}})
	if got := pickTitles(p); !slices.Equal(got, []string{fourth.Title}) {
		t.Fatalf("after download again: picks = %v, want the fourth", got)
	}
	if len(p.GaveUp) != 0 {
		t.Errorf("after download again: gave up = %+v", p.GaveUp)
	}
}
