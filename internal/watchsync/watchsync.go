// SPDX-License-Identifier: GPL-3.0-or-later

// Package watchsync raises the AniList progress of the follow target from what a media
// server's user played: forward only, never adding or lowering an entry.
package watchsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// LastCheckedSetting is the settings key holding when the played items were last read
// (RFC 3339).
const LastCheckedSetting = "watchsync.last_checked"

// Audit fields of every write.
const (
	Actor  = "jellyfin-sync"
	Action = "anilist.progress"
)

// Deps are what Sync reads and writes.
type Deps struct {
	Store *store.Store
	// Servers are the configured media servers; the ones implementing PlayedReader with a
	// user are read.
	Servers []mediaserver.Server
	// Lists finds the follow target (listsync.Syncer.WriteTarget) and stores the new state.
	Lists *listsync.Syncer
	// LibraryRoot is stripped from the played paths to match store.LocalFile.Path.
	LibraryRoot string
	// DryRun logs the writes instead of making them.
	DryRun bool
	Log    *slog.Logger
	Now    func() time.Time
}

// Result is what Sync did.
type Result struct {
	// Ran is false when no media server has a user (the sync is off).
	Ran bool
	// Played counts the played items the media servers returned; Series the series they
	// matched in the library.
	Played, Series int
	// Written counts the entries raised (would be raised, in a dry run); Failed the writes
	// the list refused.
	Written, Failed int
}

// String is the run log's summary.
func (r Result) String() string {
	return fmt.Sprintf("%d played items, %d series matched, %d raised, %d failed", r.Played, r.Series, r.Written, r.Failed)
}

// Sync reads the played items, maps them to series and episodes through the library and
// raises the follow target's progress where the user played further. It returns an error
// only when nothing could be done (a media server or the store failed); a refused write is
// audited and counted in Failed, and retried at the next sync.
func Sync(ctx context.Context, d Deps) (Result, error) {
	var res Result
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	played, first, n, ok, err := readPlayed(ctx, d)
	if err != nil || !ok {
		return res, err
	}
	res.Ran, res.Played, res.Series = true, n, len(played)
	if d.Lists == nil {
		return res, nil
	}
	l, w, err := d.Lists.WriteTarget(ctx, d.Store, "")
	if errors.Is(err, listsync.ErrRefused) {
		return res, nil // no follow target to write to
	} else if err != nil {
		return res, err
	}
	if l.Provider.Namespace() != provider.NSAniList {
		return res, nil
	}
	instance := l.Provider.Name()
	for sid, ep := range played {
		e, ok, err := plan(ctx, d.Store, sid, instance, ep, first[sid], d.Now())
		if err != nil {
			return res, err
		}
		if !ok {
			continue
		}
		if d.DryRun {
			d.Log.Info(fmt.Sprintf("jellyfin-sync: would set %s progress %d→%d (%s)", e.title, e.old, *e.u.Progress, e.u.Status))
			res.Written++
			continue
		}
		if err := write(ctx, d, w, instance, &e); err != nil {
			return res, err
		}
		if e.failed {
			res.Failed++
		} else {
			res.Written++
		}
	}
	return res, nil
}

// readPlayed returns per series the highest episode played and the earliest time one was;
// ok is false when no media server has a user. Any read failure is an error, so no write
// is based on a partial list.
func readPlayed(ctx context.Context, d Deps) (played map[int64]int, first map[int64]time.Time, n int, ok bool, err error) {
	var items []mediaserver.Played
	for _, s := range d.Servers {
		pr, isReader := s.(mediaserver.PlayedReader)
		if !isReader {
			continue
		}
		got, err := pr.Played(ctx)
		if errors.Is(err, mediaserver.ErrNoUser) {
			continue
		}
		if err != nil {
			return nil, nil, 0, false, fmt.Errorf("media server %s: %w", s.Name(), err)
		}
		ok = true
		items = append(items, got...)
	}
	if !ok {
		return nil, nil, 0, false, nil
	}
	if err := d.Store.SetSettingJSON(ctx, LastCheckedSetting, d.Now().UTC().Format(time.RFC3339)); err != nil {
		return nil, nil, 0, false, err
	}
	files, err := d.Store.ListLocalFiles(ctx)
	if err != nil {
		return nil, nil, 0, false, err
	}
	byPath := make(map[string]store.LocalFile, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}
	played, first = map[int64]int{}, map[int64]time.Time{}
	for _, it := range items {
		rel, err := filepath.Rel(d.LibraryRoot, it.Path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		f, found := byPath[filepath.ToSlash(rel)]
		if !found || f.Status != store.FilePresent || f.SeriesID == nil {
			continue
		}
		last := f.EpTo
		if last == nil {
			last = f.EpFrom
		}
		if last == nil || *last != math.Trunc(*last) || *last < 1 {
			continue // no episode, or a ".5" one
		}
		sid, ep := *f.SeriesID, int(*last)
		played[sid] = max(played[sid], ep)
		if t, seen := first[sid]; !seen || (!it.PlayedAt.IsZero() && (t.IsZero() || it.PlayedAt.Before(t))) {
			first[sid] = it.PlayedAt
		}
	}
	return played, first, len(items), true, nil
}

// entry is one planned write.
type entry struct {
	sid    int64
	id     provider.ExternalID
	title  string
	old    int
	u      animelist.EntryUpdate
	failed bool
}

// plan returns the write for series sid at played episode ep, by the stored entry of the
// instance (docs/DESIGN.md, "Progress sync"); ok is false when nothing is to be written.
func plan(ctx context.Context, st *store.Store, sid int64, instance string, ep int, first, now time.Time) (entry, bool, error) {
	ids, err := st.ExternalIDsOf(ctx, sid)
	if err != nil {
		return entry{}, false, err
	}
	e := entry{sid: sid}
	x, ok := store.PickID(ids, string(provider.NSAniList))
	if !ok || x.ID == "" {
		return entry{}, false, nil
	}
	e.id = provider.ExternalID{Namespace: provider.NSAniList, ID: x.ID}
	entries, err := st.ListEntriesOf(ctx, sid)
	if err != nil {
		return entry{}, false, err
	}
	var cur *store.ListEntry
	for i := range entries {
		if entries[i].Instance == instance {
			cur = &entries[i]
		}
	}
	if cur == nil {
		return entry{}, false, nil // the sync never adds entries
	}
	s, err := st.GetSeries(ctx, sid)
	if err != nil {
		return entry{}, false, err
	}
	if s.Episodes != nil && *s.Episodes > 0 {
		ep = min(ep, *s.Episodes)
	}
	if ep <= cur.Progress {
		return entry{}, false, nil // forward only
	}
	e.title, e.old = store.DisplayTitle(sid, s.TitleRomaji, s.TitleEnglish, s.TitleNative), cur.Progress
	e.u.Progress = &ep
	switch animelist.Status(cur.Status) {
	case animelist.StatusPlanning:
		// The stored entry has no start date, and a PLANNING entry has none on AniList
		// unless set by hand, so the first played day is sent.
		start := first
		if start.IsZero() {
			start = now
		}
		e.u.Status, e.u.StartedAt = animelist.StatusCurrent, &start
	case animelist.StatusPaused, animelist.StatusCurrent:
		e.u.Status = animelist.StatusCurrent
	case animelist.StatusRepeating:
		e.u.Status = animelist.StatusRepeating
	default: // COMPLETED, DROPPED and anything unknown: no write
		return entry{}, false, nil
	}
	return e, true, nil
}

// write sends one entry and audits it; on success it stores the new state, on a refusal it
// sets e.failed and stores nothing. The error is the store's.
func write(ctx context.Context, d Deps, w animelist.ListWriter, instance string, e *entry) error {
	got, werr := w.SaveEntry(ctx, e.id, e.u)
	args, _ := json.Marshal(map[string]any{"instance": instance, "id": e.id.ID, "from": e.old,
		"progress": *e.u.Progress, "status": e.u.Status})
	a := store.AuditEntry{At: d.Now(), Actor: Actor, Via: "sync", Action: Action,
		Target: "series:" + strconv.FormatInt(e.sid, 10), Args: args, Result: "ok"}
	if werr != nil {
		// "error" is the audit log's result for a failed write (its CHECK constraint
		// allows ok, error, denied and limited).
		a.Result, a.Detail, e.failed = "error", werr.Error(), true
		d.Log.Warn("jellyfin-sync: progress write failed", "series", e.title, "err", werr)
	}
	if err := d.Store.RecordAudit(ctx, a); err != nil || e.failed {
		return err // nothing stored on a refusal: the next sync retries
	}
	status, progress := e.u.Status, *e.u.Progress
	if got.Status != "" {
		status, progress = got.Status, got.Progress
	}
	return d.Lists.RecordEntry(ctx, d.Store, store.ListEntry{SeriesID: e.sid, Instance: instance,
		Status: string(status), Progress: progress})
}
