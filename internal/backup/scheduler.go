// SPDX-License-Identifier: GPL-3.0-or-later

package backup

import (
	"context"
	"log/slog"
	"time"
)

// Scheduler takes a scheduled backup every Interval and prunes to Keep.
type Scheduler struct {
	Options  Options // Kind is forced to scheduled
	Interval time.Duration
	Keep     int
	Log      *slog.Logger
	// OnResult, when set, gets the error of each scheduled Create (nil on success).
	OnResult func(ctx context.Context, err error)

	afterRound func() // tests: called after each round (backup and prune)
}

// Run blocks until ctx ends. The first backup is due Interval after the newest scheduled
// one, so a restart does not make an extra backup.
func (s *Scheduler) Run(ctx context.Context) {
	s.Options.Kind = KindScheduled
	dir := s.Options.Dir
	if dir == "" {
		dir = DefaultDir(s.Options.DataDir)
	}
	wait := time.Duration(0)
	if all, err := List(dir); err == nil {
		for i := len(all) - 1; i >= 0; i-- {
			if all[i].Meta.Kind == KindScheduled {
				wait = max(0, s.Interval-time.Since(all[i].Meta.Created))
				break
			}
		}
	}
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		s.once(ctx, dir)
		if s.afterRound != nil {
			s.afterRound()
		}
		wait = s.Interval
	}
}

func (s *Scheduler) once(ctx context.Context, dir string) {
	res, err := Create(ctx, s.Options)
	if s.OnResult != nil {
		s.OnResult(ctx, err)
	}
	if err != nil {
		s.Log.Error("scheduled backup failed", "err", err)
		return
	}
	s.Log.Info("backup written", "path", res.Path, "schema", res.Meta.SchemaVersion, "secrets", res.Meta.IncludesSecrets)
	removed, err := Prune(dir, s.Keep)
	if err != nil {
		s.Log.Error("pruning old backups failed", "err", err)
	}
	if len(removed) > 0 {
		s.Log.Info("old backups removed", "removed", removed)
	}
}
