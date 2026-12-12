// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestInferGroupLocks(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, true)
	type file struct {
		group  string
		status store.FileStatus
		age    time.Duration // how long before testNow it was scanned
	}
	n := 0
	add := func(id int64, fs ...file) {
		t.Helper()
		if err := e.st.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: fmt.Sprintf("S%d", id), Monitored: true}); err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			n++
			sid := id
			if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: fmt.Sprintf("f%d.mkv", n), SeriesID: &sid,
				Group: f.group, Status: f.status, ScannedAt: testNow.Add(-f.age)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := store.FilePresent
	var six []file
	for range 6 {
		six = append(six, file{"SubsPlease", p, time.Hour})
	}
	add(9001, append(six, file{"Erai-raws", p, 0})...)                                                                    // majority wins
	add(9002, file{"A", p, 3 * time.Hour}, file{"A", p, 3 * time.Hour}, file{"B", p, time.Hour}, file{"b", p, time.Hour}) // tie: latest
	add(9003, file{"", p, 0}, file{"X", store.FileUnknown, 0})                                                            // nothing to infer
	add(9004, file{"Mine", p, 0})                                                                                         // unlocked row
	add(9005, file{"Other", p, 0})                                                                                        // manual lock
	if err := e.st.UnlockGroup(ctx, 9004, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetGroupLock(ctx, 9005, "Manual", testNow); err != nil {
		t.Fatal(err)
	}

	(&runner{o: e.orc, cfg: e.cfg}).inferGroupLocks(ctx)
	(&runner{o: e.orc, cfg: e.cfg}).inferGroupLocks(ctx) // idempotent

	for _, c := range []struct {
		id            int64
		group, origin string
	}{
		{9001, "SubsPlease", store.LockOriginInferred},
		{9002, "b", store.LockOriginInferred},
		{9003, "", ""},
		{9004, "", store.LockOriginUnlocked},
		{9005, "Manual", store.LockOriginManual},
	} {
		l, err := e.st.GroupLock(ctx, c.id)
		if c.origin == "" {
			if err == nil {
				t.Errorf("series %d: locked to %+v, want no row", c.id, l)
			}
			continue
		}
		if err != nil || l.Group != c.group || l.Origin != c.origin {
			t.Errorf("series %d: lock %+v (err %v), want %s/%s", c.id, l, err, c.group, c.origin)
		}
	}
}
