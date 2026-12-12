// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

func blockHash(e *env, seriesID int64, hash string) {
	e.rl = e.rl.WithBlocked(map[int64]map[string]store.BlockedRelease{seriesID: {strings.ToLower(hash): {
		SeriesID: seriesID, InfoHash: strings.ToLower(hash), BlockedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}}})
}

// A blocked release is rejected with the date, and the next-ranked release is proposed.
func TestBlockedReleaseFallsToTheNextRanked(t *testing.T) {
	e := newEnv(t, bocchi)
	a := single("SubsPlease", bocchi.romaji, 3, 1080)
	b := single("Erai-raws", bocchi.romaji, 3, 720)
	e.answer("Bocchi the Rock!", a, b)
	req := Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill}
	first := pickTitles(e.plan(req))
	if len(first) != 1 {
		t.Fatalf("picks = %v", first)
	}
	best, other := a, b
	if first[0] != a.Title {
		best, other = b, a
	}
	blockHash(e, bocchi.id, best.InfoHash)
	p := e.plan(req)
	if got := pickTitles(p); !slices.Equal(got, []string{other.Title}) {
		t.Fatalf("picks after the block = %v, want %q", got, other.Title)
	}
	if d := decision(t, p, best.Title); d.Verdict != store.VerdictRejected || !slices.Contains(d.Reasons, "blocked by you on 2026-11-29") {
		t.Errorf("blocked decision = %s %v", d.Verdict, d.Reasons)
	}
}

// Blocking a release does not unlock the group lock: other groups stay rejected.
func TestBlockedReleaseKeepsTheGroupLock(t *testing.T) {
	e := newEnv(t, bocchi)
	lockTo(e, bocchi.id, "SubsPlease", store.LockOriginDownload)
	locked := single("SubsPlease", bocchi.romaji, 3, 1080)
	other := single("Erai-raws", bocchi.romaji, 3, 1080)
	e.answer("Bocchi the Rock!", locked, other)
	blockHash(e, bocchi.id, locked.InfoHash)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); len(got) != 0 {
		t.Fatalf("picks = %v, want none", got)
	}
	if d := decision(t, p, other.Title); d.Verdict != store.VerdictRejected || !slices.Contains(d.Reasons, "locked to SubsPlease") {
		t.Errorf("other group decision = %s %v", d.Verdict, d.Reasons)
	}
}
