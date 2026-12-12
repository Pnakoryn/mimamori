// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
)

// wantStatus fails the test unless c has status s and, for every needle, a detail containing it.
func wantStatus(t *testing.T, c Check, s Status, needles ...string) {
	t.Helper()
	if c.Status != s {
		t.Errorf("%s: status %s, want %s; details:\n  %s", c.Name, c.Status, s, strings.Join(c.Details, "\n  "))
	}
	all := strings.Join(c.Details, "\n")
	for _, n := range needles {
		if !strings.Contains(all, n) {
			t.Errorf("%s: no detail contains %q; details:\n  %s", c.Name, n, strings.Join(c.Details, "\n  "))
		}
	}
}

func TestCheckConnections(t *testing.T) {
	d := &doctorBody{Results: []doctorResult{{Name: "config", Status: "pass"}, {Name: "notifications", Status: "skip", Detail: "none"}}}
	wantStatus(t, checkConnections(d, nil, nil), Warn, "notifications is skip")
	wantStatus(t, checkConnections(d, nil, []string{"notif*"}), Pass)
	d.Results = append(d.Results, doctorResult{Name: "qbittorrent login", Status: "fail", Detail: "403", Hint: "password"})
	wantStatus(t, checkConnections(d, nil, []string{"notif*"}), Fail, "qbittorrent login: 403 (fix: password)")
	wantStatus(t, checkConnections(nil, errors.New("HTTP 401"), nil), Fail, "HTTP 401")
	wantStatus(t, checkConnections(&doctorBody{}, nil, nil), Fail, "no results")
}

func series(id int64, title string, monitored bool, status string) Series {
	return Series{ID: id, TitleRomaji: title, Monitored: monitored, ListStatus: status, Format: "TV"}
}

func TestCheckList(t *testing.T) {
	sync := &Step{Name: "sync", Status: "ok"}
	app := []Series{series(1, "A", true, "CURRENT"), series(2, "B", false, "PLANNING"), series(3, "C", true, "CURRENT")}
	ani := map[int64]string{1: "CURRENT", 2: "PLANNING", 3: "CURRENT"}
	c := checkList(listInput{AniList: ani, User: "alice", Statuses: []string{"CURRENT", "PLANNING"}, Series: app, SyncStep: sync})
	wantStatus(t, c, Pass)
	if !strings.Contains(c.Summary, "3 entries") || !strings.Contains(c.Summary, "2 series monitored") {
		t.Errorf("summary %q", c.Summary)
	}

	// An entry AniList has and the app lost fails; a status mismatch warns.
	ani[4] = "CURRENT"
	ani[3] = "PAUSED"
	c = checkList(listInput{AniList: ani, Series: app, SyncStep: sync})
	wantStatus(t, c, Fail, "1 AniList entries are not in the app (AniList ids 4)", "C (3): app CURRENT, AniList PAUSED")

	// The comparison is by AniList ID, which a series that came from another list first
	// does not have as its series ID.
	al := int64(4)
	moved := series(1_000_000_000, "D", true, "CURRENT")
	moved.AniListID = &al
	ani[3] = "CURRENT"
	c = checkList(listInput{AniList: ani, Series: append(slices.Clone(app), moved), SyncStep: sync})
	wantStatus(t, c, Pass)

	// A series of the last successful run that is gone fails, also without AniList.
	base := &Baseline{Series: []int64{1, 3, 9}}
	c = checkList(listInput{Series: app, SyncStep: sync, Baseline: base})
	wantStatus(t, c, Fail, "gone from the app (series ids 9)", "not asked directly")
	c = checkList(listInput{Series: app, SyncStep: sync, Baseline: &Baseline{Series: []int64{1, 3}}})
	wantStatus(t, c, Warn, "not asked directly")

	wantStatus(t, checkList(listInput{AniListErr: errors.New("401"), Series: app, SyncStep: sync}), Fail, "AniList: 401")
	wantStatus(t, checkList(listInput{AniList: map[int64]string{1: "CURRENT", 2: "PLANNING", 3: "CURRENT"}, Series: app,
		SyncStep: &Step{Name: "sync", Status: "degraded", Error: "rate limited"}}), Warn, "rate limited")
}

func TestCheckLibrary(t *testing.T) {
	scan := &Step{Name: "scan", Status: "ok"}
	base := &Baseline{Library: Library{Present: 135, Unknown: 19, IdentifiedRatio: 135.0 / 154, UnmappedFolders: 1,
		Unmapped: []string{"Old"}}, Attention: []int64{1}, PresentTotal: 120}
	lib := Library{Files: 154, Present: 135, Unknown: 19, IdentifiedRatio: 135.0 / 154, UnmappedFolders: 1, Unmapped: []string{"Old"}}
	att := []Series{series(1, "A", true, "CURRENT")}
	in := libraryInput{Library: lib, Scan: scan, Attention: att, PresentTotal: 120, Baseline: base, Tolerance: 0.02, MaxGrowth: 3}
	c := checkLibrary(in)
	wantStatus(t, c, Pass)
	if !strings.Contains(c.Summary, "135 of 154 files identified") {
		t.Errorf("summary %q", c.Summary)
	}

	in.Library.Present, in.Library.Unknown, in.Library.IdentifiedRatio = 120, 34, 120.0/154
	wantStatus(t, checkLibrary(in), Fail, "identified ratio fell from 87.7% to 77.9%")
	in.Library = lib

	in.PresentTotal = 60
	wantStatus(t, checkLibrary(in), Fail, "episodes on disk fell from 120 to 60")
	in.PresentTotal = 120

	in.Attention = append(slices.Clone(att), series(2, "B", true, "CURRENT"))
	in.Library.Unmapped, in.Library.UnmappedFolders = []string{"Old", "New folder"}, 2
	wantStatus(t, checkLibrary(in), Warn, "new: B (2)", "new: New folder")
	for i := 3; i < 8; i++ {
		in.Attention = append(in.Attention, series(int64(i), "X", true, "CURRENT"))
	}
	wantStatus(t, checkLibrary(in), Fail, "series needing attention: 7, 1 at the last successful run")

	wantStatus(t, checkLibrary(libraryInput{Library: lib}), Warn, "did not scan")
	wantStatus(t, checkLibrary(libraryInput{Library: lib, Scan: scan}), Pass, "no baseline yet")
	wantStatus(t, checkLibrary(libraryInput{LibraryErr: errors.New("HTTP 404")}), Fail, "HTTP 404")
}

// goodPlan is a sane plan: Bocchi has 1-5 on disk, 6 and 7 are wanted and picked.
func goodPlan() planInput {
	bocchi := &SeriesDetail{Series: Series{ID: 130003, TitleRomaji: "Bocchi the Rock!", Monitored: true, ListStatus: "CURRENT",
		Format: "TV", AiringStatus: "FINISHED", Progress: 2, WantedCount: 2}, Gates: gates.Default()}
	for e := 1; e <= 12; e++ {
		st := "skipped"
		switch {
		case e <= 5:
			st = "present"
		case e <= 7:
			st = "wanted"
		}
		bocchi.Grid = append(bocchi.Grid, Episode{Episode: e, State: st})
	}
	sid := int64(130003)
	return planInput{
		Job: &PlanJob{ID: 1, State: "done", Plan: &Plan{RunID: 5, DryRun: true, Budget: 20,
			Steps: []Step{{Name: "sync", Status: "ok"}, {Name: "scan", Status: "ok"}, {Name: "plan", Status: "ok"}},
			Picks: []Pick{
				{SeriesID: 130003, Episodes: []int{6}, Title: "[SubsPlease] Bocchi the Rock! - 06 (1080p)", InfoHash: "a6", Group: "SubsPlease"},
				{SeriesID: 130003, Episodes: []int{7}, Title: "[SubsPlease] Bocchi the Rock! - 07 (1080p)", InfoHash: "a7", Group: "SubsPlease"},
			},
			Queries: []Query{{Purpose: "backfill"}}}},
		Elapsed: time.Minute, Budget: 20 * time.Minute, Sync: true,
		Details: map[int64]*SeriesDetail{130003: bocchi}, Series: []Series{bocchi.Series},
		Decisions: []Decision{
			{RunID: 5, InfoHash: "a6", Title: "[SubsPlease] Bocchi the Rock! - 06 (1080p)", SeriesID: &sid, Verdict: "picked"},
			{RunID: 5, InfoHash: "b6", Title: "[Erai-raws] Bocchi the Rock! - 06 [1080p]", SeriesID: &sid, Verdict: "skipped"},
		},
		Groups:    groupsBody{Global: []string{"SubsPlease", "Erai-raws"}},
		Criteria:  []string{"prefer", "group", "resolution"},
		Gates:     gates.Default(),
		MaxWanted: 500,
	}
}

func TestCheckPlanPasses(t *testing.T) {
	c := checkPlan(goodPlan())
	wantStatus(t, c, Pass)
	if !strings.Contains(c.Summary, "2 picks") || !strings.Contains(c.Summary, "2 episodes wanted in 1 series") {
		t.Errorf("summary %q", c.Summary)
	}
}

// The injected regression: the plan does not scan the library (as in an early version), so
// its picks cover episodes that are on disk. The check fails and says why.
func TestCheckPlanInjectedRegressionScanDisabled(t *testing.T) {
	in := goodPlan()
	p := in.Job.Plan
	p.Steps = []Step{{Name: "sync", Status: "ok"}, {Name: "plan", Status: "ok"}}
	p.Picks = append(p.Picks, Pick{SeriesID: 130003, Episodes: []int{4, 5}, Title: "[SubsPlease] Bocchi the Rock! - 04-05", InfoHash: "a45"})
	c := checkPlan(in)
	wantStatus(t, c, Fail,
		"the plan did not scan the library (no scan step)",
		`pick "[SubsPlease] Bocchi the Rock! - 04-05" for Bocchi the Rock! (130003) covers episodes that are not wanted: 4 is on disk, 5 is on disk`)
}

func TestCheckPlanFailures(t *testing.T) {
	cases := map[string]struct {
		mod  func(*planInput)
		want []string
	}{
		"still running": {func(in *planInput) { in.Job.State, in.Job.Plan = "running", nil }, []string{"did not finish within 20m0s"}},
		"failed":        {func(in *planInput) { in.Job.State, in.Job.Error = "failed", "busy" }, []string{"failed: busy"}},
		"too slow":      {func(in *planInput) { in.Elapsed = time.Hour }, []string{"more than the budget"}},
		"ended early":   {func(in *planInput) { in.Job.Error = "scan: boom" }, []string{"ended early: scan: boom"}},
		"scan degraded": {func(in *planInput) {
			in.Job.Plan.Steps[1] = Step{Name: "scan", Status: "degraded", Error: "library root: no such file"}
		},
			[]string{"scan is degraded: library root"}},
		"skipped and removed and in flight": {func(in *planInput) {
			g := in.Details[130003].Grid
			g[5].State, g[6].State = "removed", "in_flight"
			in.Job.Plan.Picks = append(in.Job.Plan.Picks, Pick{SeriesID: 130003, Episodes: []int{9, 13}, Title: "x"})
		}, []string{"6 is removed", "7 is downloading already", "9 is skipped", "13 is beyond"}},
		"blocked": {func(in *planInput) { in.Details[130003].Grid[5].State = "blocked" }, []string{"6 is blocked"}},
		"held by a gate": {func(in *planInput) {
			in.Job.Plan.Held = []PlanHeld{{SeriesID: 130003, Episodes: []int{7}, Gate: "look_ahead", Reason: "buffer full"}}
		}, []string{"7 is held by gate look_ahead (buffer full)"}},
		"wanted cap": {func(in *planInput) { in.Series[0].WantedCount = 1024 }, []string{"1024 episodes are wanted, more than the cap of 500"}},
		"query budget": {func(in *planInput) {
			in.Job.Plan.Budget = 1
			in.Job.Plan.Queries = append(in.Job.Plan.Queries, Query{Purpose: "backfill"})
		}, []string{"2 queries, more than the query budget of 1"}},
		"run cap": {func(in *planInput) { in.Gates.RunCaps = gates.RunCapsGate{Enabled: true, PerRun: 1} }, []string{"more than the run cap of 1"}},
		"list progress": {func(in *planInput) {
			d := in.Details[130003]
			d.Gates.ListProgress = gates.ListProgressGate{Enabled: true}
			d.Progress = 6
		}, []string{"episodes 6 are at or before list progress 6"}},
		"look ahead": {func(in *planInput) {
			d := in.Details[130003]
			d.Gates.LookAhead = gates.LookAheadGate{Enabled: true, Max: 3}
		}, []string{"3 unwatched episodes on disk or on the way and 2 picked, more than look-ahead 3"}},
		"format": {func(in *planInput) {
			d := in.Details[130003]
			d.Format = "OVA"
			d.Gates.Format = gates.FormatGate{Enabled: true, Specials: true, Movies: true}
		}, []string{"is a OVA, which the format gate turns off"}},
		"list status": {func(in *planInput) {
			d := in.Details[130003]
			d.ListStatus = "PAUSED"
			d.Gates.ListStatus.Enabled = true
		}, []string{"list status PAUSED is not one of"}},
		"group priority": {func(in *planInput) { in.Groups.Global = []string{"Erai-raws", "SubsPlease"} },
			[]string{`was chosen over "[Erai-raws] Bocchi the Rock! - 06 [1080p]" of the better-ranked group Erai-raws`}},
		"not a dry run": {func(in *planInput) { in.Job.Plan.DryRun = false }, []string{"not a dry run"}},
		"error":         {func(in *planInput) { in.JobErr = errors.New("HTTP 503") }, []string{"HTTP 503"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := goodPlan()
			tc.mod(&in)
			wantStatus(t, checkPlan(in), Fail, tc.want...)
		})
	}
}

// Group priority is not judged where the decisions cannot show why another release won.
func TestGroupPriorityNotJudgedWhenUnsure(t *testing.T) {
	for name, mod := range map[string]func(*planInput){
		"prefer rules":          func(in *planInput) { in.Prefer = true },
		"seeders before group":  func(in *planInput) { in.Criteria = []string{"seeders", "group"} },
		"group not a criterion": func(in *planInput) { in.Criteria = []string{"prefer", "resolution"} },
		"different resolution": func(in *planInput) {
			in.Criteria = []string{"resolution", "group"}
			in.Decisions[1].Title = "[Erai-raws] Bocchi the Rock! - 06 [720p]"
		},
		"different episodes":      func(in *planInput) { in.Decisions[1].Title = "[Erai-raws] Bocchi the Rock! - 05 [1080p]" },
		"rejected, not skipped":   func(in *planInput) { in.Decisions[1].Verdict = "rejected" },
		"series override is kept": func(in *planInput) { in.Groups.Series = map[string][]string{"130003": {"SubsPlease"}} },
	} {
		t.Run(name, func(t *testing.T) {
			in := goodPlan()
			in.Groups.Global = []string{"Erai-raws", "SubsPlease"}
			mod(&in)
			wantStatus(t, checkPlan(in), Pass)
		})
	}
}

func TestCheckPlanBaselineWarns(t *testing.T) {
	in := goodPlan()
	in.Baseline = &Baseline{Present: map[int64][]int{130003: {1, 2, 3, 4, 5, 6}}, WantedTotal: 0}
	wantStatus(t, checkPlan(in), Warn, "episode 6, which was on disk at the last successful run")
	in = goodPlan()
	in.Series[0].WantedCount = 300
	in.Baseline = &Baseline{WantedTotal: 100}
	wantStatus(t, checkPlan(in), Warn, "300 episodes are wanted, 100 at the last successful run")
}

func TestCheckCanary(t *testing.T) {
	ok := &CanaryResult{Source: "pick", Title: "[G] Show - 01", RemoteSavePath: `Z:\Anime\.mimamori-canary\Show`, OK: true,
		Checks: []CanaryCheck{{Name: "listed", OK: true}, {Name: "removed", OK: true}}, Leftovers: []string{}}
	wantStatus(t, checkCanary(ok, nil, `Z:\Anime`), Pass)
	wantStatus(t, checkCanary(ok, nil, `z:/anime/`), Pass)
	wantStatus(t, checkCanary(ok, nil, `Y:\Anime`), Fail, `is not below "Y:\\Anime"`)

	bad := *ok
	bad.OK = false
	bad.Checks = []CanaryCheck{{Name: "stopped", OK: false, Detail: "stopped=false"}}
	wantStatus(t, checkCanary(&bad, nil, ""), Fail, "stopped: stopped=false")
	left := *ok
	left.Leftovers = []string{"aa"}
	wantStatus(t, checkCanary(&left, nil, ""), Warn, "left 1 torrent")
	wantStatus(t, checkCanary(nil, errors.New("HTTP 502: qbittorrent: login"), ""), Fail, "HTTP 502")
}

func TestCheckIdempotency(t *testing.T) {
	s := snapshot{Mode: "dry_run", DryRun: true, Downloads: []string{"1 aa completed"}, Library: "x", LastRun: 4}
	start := statusBody{Mode: "dry_run", DryRun: true}
	second := &CanaryResult{OK: true, InfoHash: "cc"}
	in := idempotencyInput{Start: start, Before: s, After: s, Again: s, Canary: true, Second: second, Hashes: []string{"bb", "cc"}}
	wantStatus(t, checkIdempotency(in), Pass)

	changed := s
	changed.Downloads = []string{"1 aa completed", "2 bb queued"}
	in.After, in.Again = changed, changed
	wantStatus(t, checkIdempotency(in), Fail, "downloads: new 2 bb queued", "canary release bb was recorded")

	in.After, in.Again = s, s
	in.Again.Mode, in.Again.DryRun = "auto", false
	wantStatus(t, checkIdempotency(in), Fail, "the mode changed during the suite")

	// A scheduled run in between makes a change a warning (it may not be ours).
	in.Again = s
	other := s
	other.Downloads = []string{"1 aa completed", "3 dd queued"}
	other.LastRun = 5
	in.After, in.Again = other, other
	in.Hashes = nil
	wantStatus(t, checkIdempotency(in), Warn, "downloads: new 3 dd queued")

	in = idempotencyInput{Start: start, Before: s, After: s, Again: s, Canary: true, Second: &CanaryResult{OK: true, Leftovers: []string{"x"}}}
	wantStatus(t, checkIdempotency(in), Fail, "left 1 torrent(s) behind")
	wantStatus(t, checkIdempotency(idempotencyInput{Start: start, Before: s}), Skip)
}

func TestLibraryFromScan(t *testing.T) {
	l, ok := libraryFromScan("154 files, 135 present, 19 unknown, 2 unmapped folders, 3 series need attention", 3)
	if !ok || l.Files != 154 || l.Present != 135 || l.Unknown != 19 || l.UnmappedFolders != 2 || l.AttentionSeries != 3 ||
		l.IdentifiedRatio != 135.0/154 {
		t.Errorf("library %+v %v", l, ok)
	}
	if _, ok := libraryFromScan("using the stored inventory", 0); ok {
		t.Error("parsed a summary without counts")
	}
}
