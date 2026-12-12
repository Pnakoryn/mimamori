// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// scheduleEnv serves the recorded schedule fixture and follows the given series.
func scheduleEnv(t *testing.T, series []store.Series) (*env, *atomic.Int32) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "source", "subsplease", "testdata", "schedule.json"))
	if err != nil {
		t.Fatal(err)
	}
	reqs := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("f") != "schedule" { // the airing feed poll, not the schedule
			http.NotFound(w, r)
			return
		}
		reqs.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	e := newEnv(t, false)
	e.al.series = series
	sp, err := subsplease.New(subsplease.Options{BaseURL: srv.URL, Store: e.st, MinInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.orc = New(e.cfg, Deps{Store: e.st, List: e.al, Source: e.src, Client: e.dl, Airing: []source.Source{sp},
		Now: func() time.Time { return testNow }})
	return e, reqs
}

func unmatchedTitles(t *testing.T, e *env) []string {
	t.Helper()
	raw, err := e.st.CacheGet(context.Background(), scheduleUnmatchedKey)
	if err != nil {
		t.Fatal(err)
	}
	var un []string
	if err := json.Unmarshal(raw, &un); err != nil {
		t.Fatal(err)
	}
	return un
}

var (
	niaListon = store.Series{ID: 190001, TitleRomaji: "Kyouran Reijou Nia Liston", Format: "TV",
		AiringStatus: "RELEASING", Episodes: ptr(12), SeasonYear: ptr(2026), ListStatus: "CURRENT", Monitored: true}
	psyren = store.Series{ID: 190002, TitleRomaji: "PSYREN", Format: "TV", AiringStatus: "FINISHED",
		Episodes: ptr(12), SeasonYear: ptr(2026), ListStatus: "CURRENT", Monitored: true}
)

func TestScheduleBindsFixture(t *testing.T) {
	e, reqs := scheduleEnv(t, []store.Series{niaListon, psyren})
	ctx := context.Background()
	e.run(KindRun)
	locks, err := e.st.GroupLocks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := locks[niaListon.ID]; l.Group != "SubsPlease" || l.Origin != store.LockOriginSchedule {
		t.Errorf("Nia Liston lock: %+v", l)
	}
	if l, ok := locks[psyren.ID]; ok && l.Origin == store.LockOriginSchedule {
		t.Errorf("PSYREN is not on the schedule but was locked: %+v", l)
	}
	if un := unmatchedTitles(t, e); len(un) != 7 || slices.Contains(un, "Kyouran Reijou Nia Liston") {
		t.Errorf("unmatched %d: %v", len(un), un)
	}
	if reqs.Load() != 1 {
		t.Errorf("first binding made %d schedule requests", reqs.Load())
	}
	e.run(KindRun)
	if reqs.Load() != 1 {
		t.Errorf("a second binding made %d schedule requests", reqs.Load()-1)
	}
}

// A lock row that exists (manual or unlocked) is never replaced by the schedule.
func TestScheduleKeepsExistingLocks(t *testing.T) {
	rilakkuma := store.Series{ID: 190003, TitleRomaji: "Rilakkuma", Format: "TV", AiringStatus: "RELEASING",
		Episodes: ptr(12), SeasonYear: ptr(2026), ListStatus: "CURRENT", Monitored: true}
	e, _ := scheduleEnv(t, []store.Series{niaListon, rilakkuma})
	ctx := context.Background()
	// The series must exist before its lock row (foreign key): sync first, bind later.
	if _, err := e.al.Sync(ctx, e.st); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetGroupLock(ctx, niaListon.ID, "Erai-raws", testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UnlockGroup(ctx, rilakkuma.ID, testNow); err != nil {
		t.Fatal(err)
	}
	e.run(KindRun)
	locks, err := e.st.GroupLocks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := locks[niaListon.ID]; l.Group != "Erai-raws" || l.Origin != store.LockOriginManual {
		t.Errorf("Erai-raws lock was overwritten: %+v", l)
	}
	if l := locks[rilakkuma.ID]; l.Group != "" || l.Origin != store.LockOriginUnlocked {
		t.Errorf("unlocked series was relocked: %+v", l)
	}
	if un := unmatchedTitles(t, e); len(un) != 6 {
		t.Errorf("unmatched %d: %v", len(un), un)
	}
}

// Only a followed series (monitored, active list status) is bound; the schedule never locks
// a COMPLETED or unmonitored catalog series.
func TestScheduleSkipsUnfollowedSeries(t *testing.T) {
	done := niaListon
	done.ListStatus = "COMPLETED"
	rilakkuma := store.Series{ID: 190003, TitleRomaji: "Rilakkuma", Format: "TV", AiringStatus: "RELEASING",
		Episodes: ptr(12), SeasonYear: ptr(2026), ListStatus: "CURRENT", Monitored: false}
	e, _ := scheduleEnv(t, []store.Series{done, rilakkuma})
	e.cfg.Gates.ListStatus = gates.ListStatusGate{Enabled: true, Statuses: []string{"CURRENT"}}
	e.run(KindRun)
	locks, err := e.st.GroupLocks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{done.ID, rilakkuma.ID} {
		if l, ok := locks[id]; ok {
			t.Errorf("series %d is not followed but was locked: %+v", id, l)
		}
	}
}

// With the list-status gate off a monitored PAUSED series is followed; with it on and
// statuses [CURRENT] it is not.
func TestScheduleFollowedFollowsListStatusGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gateOn bool
		locked bool
	}{{"gate off", false, true}, {"gate on", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			paused := niaListon
			paused.ListStatus = "PAUSED"
			e, _ := scheduleEnv(t, []store.Series{paused})
			e.cfg.Gates.ListStatus = gates.ListStatusGate{Enabled: tc.gateOn, Statuses: []string{"CURRENT"}}
			e.run(KindRun)
			locks, err := e.st.GroupLocks(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if l, ok := locks[paused.ID]; ok != tc.locked || (ok && l.Group != "SubsPlease") {
				t.Errorf("locked=%v (%+v), want %v", ok, l, tc.locked)
			}
		})
	}
}
