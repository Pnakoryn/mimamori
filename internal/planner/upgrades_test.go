// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// upgradeEnv has Bocchi's episode 3 on disk as an Erai-raws 720p file and its episode 4
// missing; the SubsPlease feed carries a 1080p episode 3 and episode 4.
func upgradeEnv(t *testing.T) (e *env, better, ep4 string) {
	t.Helper()
	e = newEnv(t, bocchi)
	ctx := context.Background()
	from, to := 3.0, 3.0
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Bocchi/[Erai-raws] Bocchi the Rock! - 03 [720p].mkv",
		SeriesID: &bocchi.id, EpFrom: &from, EpTo: &to, Status: store.FilePresent}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reconcile(ctx, e.st, e.now); err != nil {
		t.Fatal(err)
	}
	b := single("SubsPlease", bocchi.romaji, 3, 1080)
	same := single("Erai-raws", bocchi.romaji, 3, 720)
	four := single("SubsPlease", bocchi.romaji, 4, 1080)
	e.answer("u=SubsPlease", b, four)
	e.answer("u=Erai-raws", same)
	return e, b.Title, four.Title
}

func upgradesOn() config.Upgrades {
	return config.Upgrades{Enabled: true, CutoffGroupRank: 1, SkipWatched: true}
}

func upgradePicks(p *Plan) []Pick {
	var out []Pick
	for _, pk := range p.Picks {
		if pk.Upgrade != nil {
			out = append(out, pk)
		}
	}
	return out
}

func TestUpgradesOffByDefault(t *testing.T) {
	e, better, ep4 := upgradeEnv(t)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep4}) {
		t.Fatalf("picks = %v", got)
	}
	if d := decision(t, p, better); d.Verdict != store.VerdictSkipped {
		t.Errorf("better release of a present episode: %s %v", d.Verdict, d.Reasons)
	}
}

func TestUpgradePicked(t *testing.T) {
	e, better, ep4 := upgradeEnv(t)
	e.o.Upgrades = upgradesOn()
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{better, ep4}) {
		t.Fatalf("picks = %v", got)
	}
	ups := upgradePicks(p)
	if len(ups) != 1 || ups[0].Upgrade.Episode != 3 || !strings.Contains(ups[0].Upgrade.OldPath, "Erai-raws") ||
		ups[0].Upgrade.OldQuality != "Erai-raws 720p" || ups[0].Upgrade.NewQuality != "SubsPlease 1080p" {
		t.Fatalf("upgrade picks = %+v", ups)
	}
	d := decision(t, p, better)
	if d.Verdict != store.VerdictPicked || !strings.Contains(strings.Join(d.Reasons, "|"), "picked: upgrade of Bocchi/") {
		t.Errorf("decision = %s %v", d.Verdict, d.Reasons)
	}
	if d := decision(t, p, single("Erai-raws", bocchi.romaji, 3, 720).Title); d.Verdict == store.VerdictPicked {
		t.Errorf("a release of the same quality was picked: %v", d.Reasons)
	}
}

// TestUpgradeWithoutWantedEpisodes: a series with nothing missing still takes part through
// the feeds, never through a backfill search.
func TestUpgradeWithoutWantedEpisodes(t *testing.T) {
	e, better, _ := upgradeEnv(t)
	e.o.Upgrades = upgradesOn()
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id)}, ForceFeeds: true})
	if got := pickTitles(p); !slices.Equal(got, []string{better}) {
		t.Fatalf("picks = %v", got)
	}
	for _, c := range e.src.calls {
		if !strings.HasPrefix(c, "u=") && !strings.HasPrefix(c, "c=") {
			t.Errorf("upgrade caused a search: %s", c)
		}
	}
}

func TestUpgradeNotForKeptOrTriedOrUnmonitored(t *testing.T) {
	ctx := context.Background()
	t.Run("kept", func(t *testing.T) {
		e, _, _ := upgradeEnv(t)
		e.o.Upgrades = upgradesOn()
		if err := e.st.SetEpisodeKeep(ctx, bocchi.id, []int{3}, true, "mine", e.now); err != nil {
			t.Fatal(err)
		}
		if ups := upgradePicks(e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})); len(ups) != 0 {
			t.Fatalf("kept file upgraded: %+v", ups)
		}
	})
	t.Run("rejected before", func(t *testing.T) {
		e, better, _ := upgradeEnv(t)
		e.o.Upgrades = upgradesOn()
		if _, err := e.st.InsertUpgrade(ctx, store.Upgrade{SeriesID: bocchi.id, InfoHash: hash(better), Title: better,
			UpgradeSpec: store.UpgradeSpec{Episode: 3}, State: store.UpgradeRejected}); err != nil {
			t.Fatal(err)
		}
		p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})
		if ups := upgradePicks(p); len(ups) != 0 {
			t.Fatalf("rejected upgrade proposed again: %+v", ups)
		}
		if d := decision(t, p, better); !strings.Contains(strings.Join(d.Reasons, "|"), "tried before") {
			t.Errorf("reasons = %v", d.Reasons)
		}
	})
	t.Run("unmonitored", func(t *testing.T) {
		e, _, _ := upgradeEnv(t)
		e.o.Upgrades = upgradesOn()
		if err := e.st.SetSeriesMonitored(ctx, bocchi.id, false); err != nil {
			t.Fatal(err)
		}
		if ups := upgradePicks(e.plan(Request{Wanted: []wanted.Result{want(bocchi.id)}, ForceFeeds: true})); len(ups) != 0 {
			t.Fatalf("unmonitored series upgraded: %+v", ups)
		}
	})
}

// TestRunCapsHoldUpgradesFirst: a missing episode goes before an upgrade under the cap.
func TestRunCapsHoldUpgradesFirst(t *testing.T) {
	e, better, ep4 := upgradeEnv(t)
	e.o.Upgrades = upgradesOn()
	e.o.RunCaps = gates.RunCapsGate{Enabled: true, PerRun: 1}
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 4)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep4}) {
		t.Fatalf("picks = %v", got)
	}
	if len(p.Held) != 1 || p.Held[0].Release != better || p.Held[0].Gate != gates.RunCaps {
		t.Errorf("held = %+v", p.Held)
	}
}

// An episode on disk the user asked to replace: the release of the file is blocked,
// so the next plan proposes another single release of the episode, as an upgrade of the old
// file (the dispatcher replaces the file only once the new one is there). A batch does not
// cover it, and a release downloaded before is not picked again.
func TestReplacementPicksAnotherSingleAsUpgrade(t *testing.T) {
	e := newEnv(t, bocchi)
	ctx := t.Context()
	oldPath := "Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - 03 (1080p).mkv"
	bad := single("SubsPlease", bocchi.romaji, 3, 1080)
	other := single("Erai-raws", bocchi.romaji, 3, 1080)
	before := single("SubsPlease", bocchi.romaji, 3, 720) // ranks above other: same group as the blocked one
	pack := batch("SubsPlease", bocchi.romaji, 1, 12, 1080)
	e.answer("Bocchi the Rock!", bad, other, before, pack)
	if err := e.st.RequestReplacement(ctx, store.Replacement{SeriesID: bocchi.id, Episode: 3, OldFileID: 7, OldPath: oldPath,
		InfoHash: bad.InfoHash, RequestedAt: e.now, RequestedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	blockHash(e, bocchi.id, bad.InfoHash)
	sid, ep := bocchi.id, 3
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: before.InfoHash, SeriesID: &sid, EpFrom: &ep, EpTo: &ep,
		State: store.DownloadCompleted, AddedAt: e.now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}

	p := e.plan(Request{Wanted: []wanted.Result{{SeriesID: bocchi.id, Wanted: []int{3}, Requested: []int{3}, Replace: []int{3}}},
		Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{other.Title}) {
		t.Fatalf("picks = %v, want %q", got, other.Title)
	}
	up := p.Picks[0].Upgrade
	if up == nil || up.Episode != 3 || up.OldFileID != 7 || up.OldPath != oldPath {
		t.Fatalf("upgrade spec = %+v", up)
	}
	if d := decision(t, p, bad.Title); d.Verdict != store.VerdictRejected {
		t.Errorf("the blocked release: %s %v", d.Verdict, d.Reasons)
	}
	if d := decision(t, p, before.Title); d.Verdict == store.VerdictPicked {
		t.Errorf("a release downloaded before was picked again: %v", d.Reasons)
	}
	if d := decision(t, p, pack.Title); d.Verdict == store.VerdictPicked {
		t.Errorf("the batch was picked: %v", d.Reasons)
	}
}
