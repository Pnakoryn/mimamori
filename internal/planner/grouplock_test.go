// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

func lockTo(e *env, seriesID int64, group, origin string) {
	e.rl = e.rl.WithGroupLocks(map[int64]store.GroupLock{seriesID: {SeriesID: seriesID, Group: group, Origin: origin}})
}

func TestGroupLockRejectsOtherGroups(t *testing.T) {
	e := newEnv(t, bocchi)
	lockTo(e, bocchi.id, "Erai-raws", store.LockOriginDownload)
	sp := single("SubsPlease", bocchi.romaji, 3, 1080)
	e.answer("Bocchi the Rock!", sp)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); len(got) != 0 {
		t.Fatalf("picks = %v", got)
	}
	if d := decision(t, p, sp.Title); d.Verdict != store.VerdictRejected || !slices.Contains(d.Reasons, "locked to Erai-raws") {
		t.Errorf("decision = %s %v", d.Verdict, d.Reasons)
	}
}

func TestLockedFailedReleaseIsNotReplacedByOtherGroup(t *testing.T) {
	e := newEnv(t, frieren)
	lockTo(e, frieren.id, "SubsPlease", store.LockOriginDownload)
	failed := single("SubsPlease", frieren.romaji, 7, 1080)
	other := single("Erai-raws", frieren.romaji, 7, 1080)
	e.answer("u=SubsPlease", failed)
	e.answer("u=Erai-raws", other)
	sid := frieren.id
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: failed.InfoHash, SeriesID: &sid,
		State: store.DownloadFailed}); err != nil {
		t.Fatal(err)
	}
	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}})
	if got := pickTitles(p); len(got) != 0 {
		t.Fatalf("picks = %v, want none", got)
	}
	if d := decision(t, p, other.Title); d.Verdict != store.VerdictRejected || !slices.Contains(d.Reasons, "locked to SubsPlease") {
		t.Errorf("other group decision = %s %v", d.Verdict, d.Reasons)
	}
}

func TestGroupLockAllowsLockedGroupFromAnySource(t *testing.T) {
	e := newEnv(t, bocchi)
	lockTo(e, bocchi.id, "erai-raws", store.LockOriginSchedule)
	erai := single("Erai-raws", bocchi.romaji, 3, 1080)
	e.answer("Bocchi the Rock!", erai)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{erai.Title}) {
		t.Fatalf("nyaa picks = %v", got)
	}

	e = newEnv(t, bocchi)
	lockTo(e, bocchi.id, "Erai-raws", store.LockOriginDownload)
	fb := e.withFallback()
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	fb.answers["Bocchi the Rock!"] = []source.Release{toshoRel(erai)}
	p = e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{erai.Title}) {
		t.Fatalf("tosho picks = %v, %v", got, p.Errors)
	}
}

func TestUnlockedRowDoesNotRestrict(t *testing.T) {
	e := newEnv(t, bocchi)
	lockTo(e, bocchi.id, "", store.LockOriginUnlocked)
	sp := single("SubsPlease", bocchi.romaji, 3, 1080)
	e.answer("Bocchi the Rock!", sp)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{sp.Title}) {
		t.Fatalf("picks = %v", got)
	}
}

func TestGroupLockBlocksUpgradeFromOtherGroup(t *testing.T) {
	e, better, ep4 := upgradeEnv(t)
	e.o.Upgrades = upgradesOn()
	lockTo(e, bocchi.id, "Erai-raws", store.LockOriginDownload)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})
	if ups := upgradePicks(p); len(ups) != 0 {
		t.Fatalf("upgrades = %+v", ups)
	}
	if d := decision(t, p, better); d.Verdict != store.VerdictRejected || !strings.Contains(strings.Join(d.Reasons, "|"), "locked to Erai-raws") {
		t.Errorf("decision = %s %v", d.Verdict, d.Reasons)
	}
	_ = ep4
}

func TestManualSearchFlagsOtherGroups(t *testing.T) {
	e := newEnv(t, bocchi)
	lockTo(e, bocchi.id, "Erai-raws", store.LockOriginDownload)
	e.answer("Bocchi the Rock!", single("SubsPlease", bocchi.romaji, 3, 1080), single("Erai-raws", bocchi.romaji, 3, 1080))
	pl := New(e.st, e.src, e.eng, e.rl, e.o)
	ss, err := pl.Search(t.Context(), bocchi.id, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := pl.Judge(t.Context(), ss)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("hits = %d", len(res.Hits))
	}
	for _, h := range res.Hits {
		if want := h.Info.Group == "SubsPlease"; h.NotLockedGroup != want {
			t.Errorf("%s: NotLockedGroup = %v", h.Info.Group, h.NotLockedGroup)
		}
	}
}
