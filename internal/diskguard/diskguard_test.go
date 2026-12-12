// SPDX-License-Identifier: GPL-3.0-or-later

package diskguard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	gib       = 1 << 30
	threshold = 20 * gib
)

// memSettings is an in-memory settings table with the store's semantics.
type memSettings map[string]string

func (m memSettings) GetSettingJSON(_ context.Context, key string, v any) error {
	raw, ok := m[key]
	if !ok {
		return store.ErrNotFound
	}
	return json.Unmarshal([]byte(raw), v)
}

func (m memSettings) SetSettingJSON(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	m[key] = string(b)
	return err
}

// recorder collects the notifications the guard emits.
type recorder struct{ events []notify.Event }

func (r *recorder) Emit(_ context.Context, e notify.Event) { r.events = append(r.events, e) }

// fakeDisk answers free-space queries from a map; a missing path is an error.
type fakeDisk map[string]uint64

func (f fakeDisk) free(dir string) (uint64, error) {
	if v, ok := f[dir]; ok {
		return v, nil
	}
	return 0, errors.New("not mounted")
}

func newGuard(disk fakeDisk, st memSettings, rec *recorder) *Guard {
	return &Guard{Min: threshold, Dirs: []string{"/library", "/downloads"}, Free: disk.free, State: st, Notify: rec}
}

func observe(t *testing.T, g *Guard) Status {
	t.Helper()
	st, err := g.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestCrossingDownRecoveryNotifiesOncePerCrossing(t *testing.T) {
	disk := fakeDisk{"/library": 100 * gib, "/downloads": 100 * gib}
	st, rec := memSettings{}, &recorder{}
	g := newGuard(disk, st, rec)

	if s := observe(t, g); s.Low || len(rec.events) != 0 {
		t.Fatalf("plenty of space: low=%v events=%d", s.Low, len(rec.events))
	}

	// Crossing down: one notification, and the pause is reported.
	disk["/downloads"] = 5 * gib
	if s := observe(t, g); !s.Low || s.Reason() == "" {
		t.Fatalf("below the threshold: low=%v reason=%q", s.Low, s.Reason())
	}
	if len(rec.events) != 1 || rec.events[0].Kind != notify.DiskSpace || !strings.Contains(rec.events[0].Title, "Low disk space") {
		t.Fatalf("crossing down: events = %+v", rec.events)
	}

	// Staying low over later runs is not announced again.
	for range 3 {
		if s := observe(t, g); !s.Low {
			t.Fatal("stopped being low without more space")
		}
	}
	if len(rec.events) != 1 {
		t.Fatalf("staying low repeated the notification: %d events", len(rec.events))
	}

	// Recovery: one notification, then silence.
	disk["/downloads"] = 80 * gib
	if s := observe(t, g); s.Low {
		t.Fatal("still low after recovery")
	}
	if len(rec.events) != 2 || !strings.Contains(rec.events[1].Title, "recovered") {
		t.Fatalf("recovery: events = %+v", rec.events)
	}
	observe(t, g)
	if len(rec.events) != 2 {
		t.Fatalf("staying ok repeated the notification: %d events", len(rec.events))
	}
}

func TestStateSurvivesRestart(t *testing.T) {
	disk := fakeDisk{"/library": 5 * gib, "/downloads": 100 * gib}
	st, rec := memSettings{}, &recorder{}
	observe(t, newGuard(disk, st, rec)) // crossed down before the restart
	if len(rec.events) != 1 {
		t.Fatalf("events before restart = %d", len(rec.events))
	}
	// A new process, still low: the remembered state keeps it quiet.
	rec2 := &recorder{}
	if s := observe(t, newGuard(disk, st, rec2)); !s.Low || len(rec2.events) != 0 {
		t.Fatalf("after restart: low=%v events=%d", s.Low, len(rec2.events))
	}
}

func TestUnmeasuredFolderIsNotLow(t *testing.T) {
	// The share is not mounted: nothing can be measured, so the guard neither pauses nor notifies.
	disk := fakeDisk{}
	st, rec := memSettings{}, &recorder{}
	g := newGuard(disk, st, rec)
	if s := observe(t, g); s.Low || s.Measured() || len(rec.events) != 0 {
		t.Fatalf("unmeasured: low=%v measured=%v events=%d", s.Low, s.Measured(), len(rec.events))
	}
	if _, ok := st[stateKey]; ok {
		t.Error("an unmeasured observation changed the stored state")
	}
}

func TestOneUnmeasuredFolderStillCounts(t *testing.T) {
	// download_dir is on another host (not visible here); library_root is low.
	disk := fakeDisk{"/library": 5 * gib}
	rec := &recorder{}
	if s := observe(t, newGuard(disk, memSettings{}, rec)); !s.Low || len(rec.events) != 1 {
		t.Fatalf("low=%v events=%d", s.Low, len(rec.events))
	}
}

func TestLowStaysLowWhileTheLowFolderIsUnreadable(t *testing.T) {
	disk := fakeDisk{"/library": 5 * gib, "/downloads": 100 * gib}
	st, rec := memSettings{}, &recorder{}
	g := newGuard(disk, st, rec)
	observe(t, g)
	if len(rec.events) != 1 {
		t.Fatalf("events after going low = %d", len(rec.events))
	}

	delete(disk, "/library") // the share went stale; /downloads still answers
	if s := observe(t, g); !s.Unreadable() {
		t.Fatal("unreadable folder not reported")
	}
	// The gates (dispatch, approve, manual grabs, banner) read Status, which must stay low.
	if s := g.Status(); !s.Low || s.Reason() == "" {
		t.Fatalf("Status while unreadable: low=%v reason=%q", s.Low, s.Reason())
	}
	if len(rec.events) != 1 || st[stateKey] != "true" {
		t.Fatalf("unreadable: events=%+v state=%q", rec.events, st[stateKey])
	}

	disk["/library"] = 80 * gib
	observe(t, g)
	if len(rec.events) != 2 || !strings.Contains(rec.events[1].Title, "recovered") || st[stateKey] != "false" {
		t.Fatalf("recovery: events=%+v state=%q", rec.events, st[stateKey])
	}
}

func TestDisabledGuardDoesNothing(t *testing.T) {
	disk := fakeDisk{"/library": 0, "/downloads": 0}
	rec := &recorder{}
	g := newGuard(disk, memSettings{}, rec)
	g.Min = 0
	if s := observe(t, g); s.Low || len(s.Dirs) != 0 || len(rec.events) != 0 {
		t.Fatalf("disabled: %+v events=%d", s, len(rec.events))
	}
	var nilGuard *Guard
	if s := nilGuard.Status(); s.Low {
		t.Error("nil guard reports low")
	}
}

func TestMeasureReportsEvenWhenOff(t *testing.T) {
	disk := fakeDisk{"/library": 3 * gib}
	g := newGuard(disk, nil, nil)
	g.Min = 0
	if s := g.Measure(); s.Low || len(s.Dirs) != 2 || s.Dirs[0].Free != 3*gib {
		t.Fatalf("measure with the guard off: %+v", s)
	}
}
