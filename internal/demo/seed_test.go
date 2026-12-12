// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

package demo

import (
	"bytes"
	"context"
	"image/png"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// A Wednesday noon: Monday's and Tuesday's slots have passed, the others are to come.
var seedNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

// counts is what the seed leaves in the database.
type counts struct {
	Series, Files, Downloads, Approvals, Runs, Decisions, Audit, Ledger int
}

func count(t *testing.T, st *store.Store) counts {
	t.Helper()
	ctx := t.Context()
	var c counts
	series, err := st.ListSeries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Series = len(series)
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Files = len(files)
	dls, err := st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Downloads = len(dls)
	as, err := st.ListApprovals(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Approvals = len(as)
	rs, err := st.ListRuns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Runs = len(rs)
	for _, r := range rs {
		ds, err := st.ListDecisions(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		c.Decisions += len(ds)
	}
	audit, err := st.ListAudit(ctx, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	c.Audit = len(audit)
	eps, err := st.ListEpisodeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Ledger = len(eps)
	return c
}

func TestSeed(t *testing.T) {
	ctx := t.Context()
	dir := storetest.Dir(t)
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	vault, err := secrets.New(st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.DataDir, cfg.LibraryRoot = dir, t.TempDir()

	if seeded, err := Seed(ctx, st, vault, &cfg, seedNow); err != nil || !seeded {
		t.Fatalf("Seed = %v, %v; want true", seeded, err)
	}
	first := count(t, st)
	if seeded, err := Seed(ctx, st, vault, &cfg, seedNow.Add(time.Hour)); err != nil || seeded {
		t.Fatalf("second Seed = %v, %v; want false: the database has series", seeded, err)
	}
	if again := count(t, st); again != first {
		t.Errorf("seeding twice changed the rows: %+v, then %+v", first, again)
	}
	// 205 files: the Disk columns of the catalogue (204) and the one in the unmapped folder.
	if want := (counts{Series: 14, Files: 205, Downloads: 10, Approvals: 5, Runs: 8, Decisions: 11, Audit: first.Audit, Ledger: first.Ledger}); first != want {
		t.Errorf("seeded %+v, want %+v", first, want)
	}
	if first.Audit < len(events) {
		t.Errorf("%d activity rows, want at least the %d of the catalogue", first.Audit, len(events))
	}

	prio, err := st.ListGroupPriority(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantPrio := []store.GroupPriority{{Group: "SubsPlease", Rank: 1}, {Group: "Judas", Rank: 2}, {Group: "Erai-raws", Rank: 3}, {Group: "MTBB", Rank: 4}}
	if !slices.Equal(prio, wantPrio) {
		t.Errorf("group priority = %+v, want %+v", prio, wantPrio)
	}

	series, err := st.ListSeries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byList, airing := map[string]int{}, map[time.Weekday]bool{}
	for _, s := range series {
		byList[s.ListStatus]++
		if s.AiringStatus == "RELEASING" {
			// The episode of this week: the last aired one when its slot passed, else the next.
			if s.LastAiredAt == nil || s.NextAiringAt == nil {
				t.Errorf("%s airs without a last and a next episode", s.TitleRomaji)
				continue
			}
			at := *s.NextAiringAt
			if !s.LastAiredAt.Before(WeekStart(seedNow)) {
				at = *s.LastAiredAt
			}
			if !WeekStart(at).Equal(WeekStart(seedNow)) {
				t.Errorf("%s: %s is not in the week of the seed", s.TitleRomaji, at)
			}
			airing[at.Weekday()] = true
		}
		b, err := os.ReadFile(filepath.Join(dir, "covers", s.CoverFile))
		if err != nil {
			t.Errorf("%s: cover: %v", s.TitleRomaji, err)
			continue
		}
		if _, err := png.Decode(bytes.NewReader(b)); err != nil {
			t.Errorf("%s: the cover is not a PNG: %v", s.TitleRomaji, err)
		}
		if !bytes.Equal(b, Cover(s.TitleRomaji)) {
			t.Errorf("%s: the cover is not the deterministic one of its title", s.TitleRomaji)
		}
	}
	if want := map[string]int{"CURRENT": 5, "PLANNING": 3, "PAUSED": 2, "COMPLETED": 3, "DROPPED": 1}; !maps.Equal(byList, want) {
		t.Errorf("series per list status = %v, want %v", byList, want)
	}
	if len(airing) != 7 {
		t.Errorf("episodes air on %d days of the week, want all 7", len(airing))
	}
	if frieren, _ := st.GetSeries(ctx, 154587); frieren.LastAiredAt == nil || !frieren.LastAiredAt.Equal(time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)) ||
		*frieren.NextAiringEp != 14 || !frieren.NextAiringAt.Equal(time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("Frieren (Monday's slot has passed): last aired %v, next %v at %v", frieren.LastAiredAt, frieren.NextAiringEp, frieren.NextAiringAt)
	}

	// The episode grid of one series (Frieren) has an episode in each of these ledger states;
	// with the missing and the not yet aired ones, which have no row, that is seven grid states.
	recs, err := ledger.Load(ctx, st, 154587)
	if err != nil {
		t.Fatal(err)
	}
	states := map[ledger.State]int{}
	for _, r := range recs[154587] {
		states[r.State]++
	}
	if want := map[ledger.State]int{ledger.OnDisk: 7, ledger.AcquiredRemoved: 1, ledger.Skipped: 1, ledger.Blocked: 1, ledger.Downloading: 1}; !maps.Equal(states, want) {
		t.Errorf("Frieren's ledger states = %v, want %v", states, want)
	}

	dls, err := st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byState := map[store.DownloadState]int{}
	for _, d := range dls {
		byState[d.State]++
	}
	if want := map[store.DownloadState]int{store.DownloadQueued: 1, store.DownloadDownloading: 2, store.DownloadStalled: 1,
		store.DownloadCompleted: 5, store.DownloadFailed: 1}; !maps.Equal(byState, want) {
		t.Errorf("downloads per state = %v, want %v", byState, want)
	}
	if ts, _ := (Client{}).List(ctx, ""); len(ts) != 4 {
		t.Errorf("the demo client lists %d torrents, want the 4 active downloads", len(ts))
	}
	if n, err := st.CountPendingApprovals(ctx); err != nil || n != 3 {
		t.Errorf("pending approvals = %d, %v; want 3", n, err)
	}

	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unmapped := 0
	for _, f := range folders {
		if f.SeriesID == nil {
			unmapped++
			if f.Path != unmappedFolder || f.Suggestion == nil || *f.Suggestion != 457 {
				t.Errorf("unmapped folder %+v, want %q with Mushishi (457) suggested", f, unmappedFolder)
			}
		}
	}
	if unmapped != 1 {
		t.Errorf("%d unmapped folders, want 1", unmapped)
	}

	if ok := (&setup.Checker{Config: &cfg, Store: st, Secrets: vault}).Ready(ctx); !ok {
		t.Error("the seeded instance does not count as set up")
	}
	if at, ok, err := SeededAt(ctx, st); err != nil || !ok || !at.Equal(seedNow) {
		t.Errorf("SeededAt = %v, %v, %v; want %v", at, ok, err, seedNow)
	}
}

func TestOfflineRefusesEveryRequest(t *testing.T) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://graphql.anilist.co/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := (Offline{}).RoundTrip(req); err == nil { //nolint:bodyclose // there is no response
		t.Errorf("RoundTrip = %v, want an error", resp.Status)
	}
}

func TestDoctorHasOneFailure(t *testing.T) {
	if rep := Doctor(context.Background()); !rep.Failed() {
		t.Error("the demo doctor report has no failed check for the health line")
	}
}
