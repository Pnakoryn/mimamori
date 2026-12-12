// SPDX-License-Identifier: GPL-3.0-or-later

// Package diskguard keeps library_root and download_dir above min_free_space (docs/DESIGN.md
// §4.2.10). Below the threshold new downloads pause (dispatch refuses to add or queue picks),
// the dashboard shows a banner, and the owner is notified once when space falls below and
// once when it recovers. The last state is kept in the settings table, so a restart or the
// next run does not repeat the notification.
//
// Free space that cannot be read (a share that is not mounted, a folder on another host) is
// not treated as low: the guard only acts on measurements it has.
package diskguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/diskspace"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// stateKey is the settings key of the last observed state (true: below the threshold).
const stateKey = "disk_space.low"

// Store is the part of *store.Store the guard uses to remember its state.
type Store interface {
	GetSettingJSON(ctx context.Context, key string, v any) error
	SetSettingJSON(ctx context.Context, key string, v any) error
}

// Emitter receives the crossing notifications (*notify.Manager; nil sends none).
type Emitter interface {
	Emit(ctx context.Context, e notify.Event)
}

// Guard measures the free space of the watched folders against Min. The zero value and a nil
// *Guard are disabled: Status reports nothing low.
type Guard struct {
	// Min is the free space to keep, in bytes; zero disables the guard.
	Min uint64
	// Dirs are the watched folders: library_root and download_dir.
	Dirs []string
	// Free reports the free space of a folder (diskspace.Free; replaced in tests).
	Free   func(dir string) (uint64, error)
	State  Store
	Notify Emitter
	Log    *slog.Logger
}

// New returns the guard of a configuration. st may be nil when only Status is needed;
// n may be nil.
func New(c *config.Config, st Store, n *notify.Manager) *Guard {
	g := &Guard{Min: uint64(c.MinFreeSpace), Free: diskspace.Free, State: st, Log: slog.Default()} //nolint:gosec // G115: ByteSize parsing rejects negative values
	if n != nil {
		g.Notify = n
	}
	g.Dirs = append(g.Dirs, c.LibraryRoot)
	if c.DownloadDir != "" && c.DownloadDir != c.LibraryRoot {
		g.Dirs = append(g.Dirs, c.DownloadDir)
	}
	return g
}

// Dir is the measurement of one watched folder.
type Dir struct {
	Path string
	Free uint64
	Err  error
}

// Status is the state of the guard at one moment.
type Status struct {
	Min  uint64
	Dirs []Dir
	// Low reports that a folder with a known free space has less than Min free.
	Low bool
	// Held marks a Low kept from the stored state because a folder could not be measured.
	Held bool
}

// Measured reports whether at least one folder could be measured.
func (s Status) Measured() bool {
	for _, d := range s.Dirs {
		if d.Err == nil {
			return true
		}
	}
	return false
}

// Unreadable reports whether a folder could not be measured.
func (s Status) Unreadable() bool {
	for _, d := range s.Dirs {
		if d.Err != nil {
			return true
		}
	}
	return false
}

// Reason describes the first low folder, for messages ("" when not low).
func (s Status) Reason() string {
	if s.Held {
		for _, d := range s.Dirs {
			if d.Err != nil {
				return fmt.Sprintf("%s cannot be measured; staying low until every watched folder is readable", d.Path)
			}
		}
	}
	for _, d := range s.Dirs {
		if d.Err == nil && d.Free < s.Min {
			return fmt.Sprintf("%s has %s free, below min_free_space (%s)", d.Path, diskspace.Human(d.Free), diskspace.Human(s.Min))
		}
	}
	return ""
}

// Status measures the watched folders now. It does not notify or store anything.
//
//nolint:contextcheck // the gates have no context; the stored state is one local settings read
func (g *Guard) Status() Status {
	if g == nil || g.Min == 0 {
		return Status{}
	}
	st := g.Measure()
	// A folder that cannot be measured may be the low one: while the guard was low and no
	// measured folder is low now, stay low until every folder was measured.
	if !st.Low && st.Unreadable() && g.State != nil {
		var was bool
		if err := g.State.GetSettingJSON(context.Background(), stateKey, &was); err == nil && was {
			st.Low = true
			st.Held = true
		}
	}
	return st
}

// Measure is Status without the switch: it measures the folders and compares them with Min
// (when set) even if the guard is off, for `doctor`, which reports the free space either way.
func (g *Guard) Measure() Status {
	st := Status{Min: g.Min}
	for _, dir := range g.Dirs {
		free, err := g.Free(dir)
		st.Dirs = append(st.Dirs, Dir{Path: dir, Free: free, Err: err})
		if err == nil && g.Min > 0 && free < g.Min {
			st.Low = true
		}
	}
	return st
}

// Observe measures the watched folders and, when the state changed since the last observation,
// remembers the new state and emits one notification: "low" on the way down, "recovered" on
// the way up. Called once per run, so a condition that lasts is announced once.
func (g *Guard) Observe(ctx context.Context) (Status, error) {
	st := g.Status()
	if g == nil || g.Min == 0 || g.State == nil || !st.Measured() {
		return st, nil
	}
	// Status keeps "low" while a folder cannot be measured, so the state does not change then.
	var was bool
	err := g.State.GetSettingJSON(ctx, stateKey, &was)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return st, err
	}
	if st.Low == was {
		return st, nil
	}
	if err := g.State.SetSettingJSON(ctx, stateKey, st.Low); err != nil {
		return st, err
	}
	ev := notify.Event{Kind: notify.DiskSpace}
	if st.Low {
		ev.Title = "Low disk space: new downloads paused"
		ev.Message = st.Reason() + ". Downloads resume when space recovers."
	} else {
		ev.Title = "Disk space recovered: downloads resume"
		ev.Message = "All watched folders have at least " + diskspace.Human(st.Min) + " free again."
	}
	if g.Log != nil {
		g.Log.Warn("free space guard", "low", st.Low, "reason", st.Reason())
	}
	if g.Notify != nil {
		g.Notify.Emit(ctx, ev)
	}
	return st, nil
}
