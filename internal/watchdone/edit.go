// SPDX-License-Identifier: GPL-3.0-or-later

package watchdone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// EditAction is the audit action of a list entry edit.
const EditAction = "anilist.edit"

// Edit is a hand edit of a series' list entry on the AniList follow target.
type Edit struct {
	Status animelist.Status
	// Progress nil keeps it; with COMPLETED and a known episode count it becomes the count.
	Progress *int
	// Score is in the account's score format; nil or 0 keeps the current score.
	Score *float64
}

// EntryFor returns the follow target's stored entry of a series for the list panel; ok is
// false without a target (or without an entry). scoreFormat is the account's AniList score
// format, "" when AniList could not be read.
func EntryFor(ctx context.Context, d Deps, seriesID int64) (e store.ListEntry, ok bool, scoreFormat string, err error) {
	t, err := followTarget(ctx, d)
	if errors.Is(err, ErrNoTarget) {
		return store.ListEntry{}, false, "", nil
	} else if err != nil {
		return store.ListEntry{}, false, "", err
	}
	e, ok, err = entryOf(ctx, d.Store, seriesID, t.name())
	if err != nil || !ok {
		return store.ListEntry{}, false, "", err
	}
	if f, verr := d.Lists.ScoreFormat(ctx, t.list); verr == nil {
		scoreFormat = f
	}
	return e, true, scoreFormat, nil
}

// Save writes edit e of a series' entry to the AniList follow target and stores the new
// entry, with an audit entry. It never adds an entry: a series that is not on the target's
// list is refused. StartedAt becomes today on PLANNING → CURRENT, CompletedAt on any other
// status → COMPLETED. Dry run, no AniList target and no entry are refused (*ConflictError),
// as are an unknown status, a progress outside 0 to the episode count and a score the
// format does not allow (*InvalidError); nothing is written then.
func Save(ctx context.Context, d Deps, seriesID int64, e Edit) error {
	if d.DryRun {
		return ErrDryRun
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	t, err := followTarget(ctx, d)
	if err != nil {
		return err
	}
	s, err := d.Store.GetSeries(ctx, seriesID)
	if err != nil {
		return err
	}
	cur, ok, err := entryOf(ctx, d.Store, seriesID, t.name())
	if err != nil {
		return err
	}
	if !ok {
		return &ConflictError{Msg: fmt.Sprintf("%s is not on %s's list; follow it first", s.Title(), t.name())}
	}
	if !slices.Contains(animelist.Statuses, e.Status) {
		return &InvalidError{Msg: fmt.Sprintf("unknown list status %q (one of CURRENT, PLANNING, COMPLETED, DROPPED, PAUSED, REPEATING)", e.Status)}
	}
	known := s.Episodes != nil && *s.Episodes > 0
	if p := e.Progress; p != nil {
		switch {
		case known && (*p < 0 || *p > *s.Episodes):
			return &InvalidError{Msg: fmt.Sprintf("progress %d is outside 0 to %d", *p, *s.Episodes)}
		case *p < 0:
			return &InvalidError{Msg: fmt.Sprintf("progress %d is below 0", *p)}
		}
	}
	if e.Score != nil {
		acc, err := t.list.Provider.Viewer(ctx)
		if err != nil {
			return fmt.Errorf("list %s: %w", t.name(), err)
		}
		if err := anilist.CheckScore(acc.ScoreFormat, *e.Score); err != nil {
			return &InvalidError{Msg: err.Error()}
		}
	}
	id, err := anilistID(ctx, d.Store, seriesID)
	if err != nil {
		return err
	}
	from := animelist.Status(cur.Status)
	u := animelist.EntryUpdate{Status: e.Status, Progress: e.Progress}
	if e.Status == animelist.StatusCompleted && u.Progress == nil && known {
		episodes := *s.Episodes
		u.Progress = &episodes
	}
	if e.Score != nil && *e.Score > 0 { // 0 is no score: send none, so an existing score survives
		u.Score = e.Score
	}
	today := d.Now().Local()
	if e.Status == animelist.StatusCurrent && from == animelist.StatusPlanning {
		u.StartedAt = &today
	}
	if e.Status == animelist.StatusCompleted && from != animelist.StatusCompleted {
		u.CompletedAt = &today
	}
	got, werr := t.w.SaveEntry(ctx, id, u)
	args, _ := json.Marshal(map[string]any{"instance": t.name(), "id": id.ID, "from_status": cur.Status,
		"from_progress": cur.Progress, "status": e.Status, "progress": u.Progress, "score": u.Score})
	actor := d.Actor
	if actor == "" {
		actor = "anonymous"
	}
	a := store.AuditEntry{At: d.Now(), Actor: actor, Via: d.Via, Action: EditAction,
		Target: "series:" + strconv.FormatInt(seriesID, 10), Args: args, Result: "ok"}
	if werr != nil {
		a.Result, a.Detail = "error", werr.Error()
	}
	if err := d.Store.RecordAudit(ctx, a); err != nil {
		return err
	}
	if werr != nil {
		return fmt.Errorf("list %s: %w", t.name(), werr)
	}
	status, progress := u.Status, cur.Progress
	if u.Progress != nil {
		progress = *u.Progress
	}
	if got.Status != "" {
		status, progress = got.Status, got.Progress
	}
	return d.Lists.RecordEntry(ctx, d.Store, store.ListEntry{SeriesID: seriesID, Instance: t.name(),
		Status: string(status), Progress: progress})
}
