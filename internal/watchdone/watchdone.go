// SPDX-License-Identifier: GPL-3.0-or-later

// Package watchdone is the "finished watching" rule and the Complete action: which
// series the owner has watched to the end on the AniList follow target, and marking one
// COMPLETED there with a score. Completing is always an explicit request.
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
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Action is the audit action of a completion.
const Action = "anilist.complete"

// Deps are what the functions read and write.
type Deps struct {
	Store *store.Store
	// Lists finds the follow target (listsync.Syncer.WriteTarget) and stores the new state.
	Lists *listsync.Syncer
	// DryRun refuses Complete: nothing is written to AniList.
	DryRun bool
	// Actor and Via are the audit fields of the request ("token:<name>" or the UI user;
	// "api", "mcp" or "ui").
	Actor, Via string
	Now        func() time.Time
}

// InvalidError is a request the caller can correct (a score the format does not allow).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// ConflictError is a request the state does not allow (no AniList account, dry run, a
// series that is not finished).
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

// ErrNoTarget means there is no AniList follow target to write to. It is a *ConflictError.
var ErrNoTarget error = &ConflictError{Msg: "no AniList account to write to"}

// ErrDryRun refuses Complete in dry run. It is a *ConflictError.
var ErrDryRun error = &ConflictError{Msg: "dry run is on: nothing is written to AniList"}

// Candidate is a series that shows the "finished watching" prompt.
type Candidate struct {
	SeriesID int64
	Title    string
	Progress int
	Episodes int
	// ScoreFormat is the follow-target account's AniList score format.
	ScoreFormat string
}

// target is the AniList follow target.
type target struct {
	list listsync.List
	w    animelist.ListWriter
}

func (t target) name() string { return t.list.Provider.Name() }

// followTarget returns the follow target; ErrNoTarget when there is none or it is not AniList.
func followTarget(ctx context.Context, d Deps) (target, error) {
	if d.Lists == nil {
		return target{}, ErrNoTarget
	}
	l, w, err := d.Lists.WriteTarget(ctx, d.Store, "")
	if errors.Is(err, listsync.ErrRefused) {
		return target{}, ErrNoTarget
	} else if err != nil {
		return target{}, err
	}
	if l.Provider.Namespace() != provider.NSAniList {
		return target{}, ErrNoTarget
	}
	return target{list: l, w: w}, nil
}

// entryOf returns the follow target's stored entry of a series; ok is false without one.
func entryOf(ctx context.Context, st *store.Store, sid int64, instance string) (store.ListEntry, bool, error) {
	entries, err := st.ListEntriesOf(ctx, sid)
	if err != nil {
		return store.ListEntry{}, false, err
	}
	i := slices.IndexFunc(entries, func(e store.ListEntry) bool { return e.Instance == instance })
	if i < 0 {
		return store.ListEntry{}, false, nil
	}
	return entries[i], true, nil
}

// notFinished says why series s with the target's entry e does not count as watched to the
// end ("" when it does), leaving the dismissal aside (docs/DESIGN.md, "Finished watching").
func notFinished(s store.Series, e store.ListEntry, ok bool, instance string) string {
	title := s.Title()
	switch {
	case !ok:
		return fmt.Sprintf("%s is not on %s's list", title, instance)
	case animelist.Status(e.Status) != animelist.StatusCurrent && animelist.Status(e.Status) != animelist.StatusRepeating:
		return fmt.Sprintf("%s is %s on %s's list, not CURRENT or REPEATING", title, e.Status, instance)
	case s.Episodes == nil || *s.Episodes <= 0:
		return fmt.Sprintf("%s is not finished: progress %d of an unknown number of episodes", title, e.Progress)
	case s.AiringStatus != "FINISHED":
		return fmt.Sprintf("%s is not finished: it is still %s", title, s.AiringStatus)
	case e.Progress < *s.Episodes:
		return fmt.Sprintf("%s is not finished: progress %d of %d", title, e.Progress, *s.Episodes)
	}
	return ""
}

// Finished lists the series that show the prompt, in series order: the follow target's
// entry is CURRENT or REPEATING, the episode count is known, the series has finished
// airing, the progress has reached the count, and the prompt was not dismissed at this
// progress. Without an AniList follow target there are none. The account's score format is
// read from AniList once when there is a candidate.
func Finished(ctx context.Context, d Deps) ([]Candidate, error) {
	t, err := followTarget(ctx, d)
	if errors.Is(err, ErrNoTarget) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	series, err := d.Store.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, s := range series {
		if s.AiringStatus != "FINISHED" || s.Episodes == nil || *s.Episodes <= 0 {
			continue // cheap checks first
		}
		e, ok, err := entryOf(ctx, d.Store, s.ID, t.name())
		if err != nil {
			return nil, err
		}
		if notFinished(s, e, ok, t.name()) != "" {
			continue
		}
		at, dismissed, err := d.Store.WatchPromptDismissedAt(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		if dismissed && at == e.Progress {
			continue
		}
		out = append(out, Candidate{SeriesID: s.ID, Title: s.Title(), Progress: e.Progress, Episodes: *s.Episodes})
	}
	if len(out) > 0 {
		f, err := d.Lists.ScoreFormat(ctx, t.list)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", t.name(), err)
		}
		for i := range out {
			out[i].ScoreFormat = f
		}
	}
	return out, nil
}

// Complete marks a finished series COMPLETED on the AniList follow target: progress at the
// episode count, the score (0: none) and today's local date as the completion date. The
// score is checked against the account's format before anything is written. It stores the
// new entry and records an audit entry. Dry run, no AniList target and a series that is not
// finished are refused (*ConflictError), as is a score the format does not allow
// (*InvalidError); nothing is written then.
func Complete(ctx context.Context, d Deps, seriesID int64, score float64) error {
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
	e, ok, err := entryOf(ctx, d.Store, seriesID, t.name())
	if err != nil {
		return err
	}
	if msg := notFinished(s, e, ok, t.name()); msg != "" {
		return &ConflictError{Msg: msg}
	}
	id, err := anilistID(ctx, d.Store, seriesID)
	if err != nil {
		return err
	}
	acc, err := t.list.Provider.Viewer(ctx)
	if err != nil {
		return fmt.Errorf("list %s: %w", t.name(), err)
	}
	if err := anilist.CheckScore(acc.ScoreFormat, score); err != nil {
		return &InvalidError{Msg: err.Error()}
	}
	episodes, today := *s.Episodes, d.Now().Local()
	u := animelist.EntryUpdate{Status: animelist.StatusCompleted, Progress: &episodes, CompletedAt: &today}
	if score > 0 { // 0 is no score: send none, so an existing score survives
		u.Score = &score
	}
	got, werr := t.w.SaveEntry(ctx, id, u)
	args, _ := json.Marshal(map[string]any{"instance": t.name(), "id": id.ID, "from": e.Progress,
		"progress": episodes, "score": score})
	actor := d.Actor
	if actor == "" {
		actor = "anonymous"
	}
	a := store.AuditEntry{At: d.Now(), Actor: actor, Via: d.Via, Action: Action,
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
	status, progress := u.Status, episodes
	if got.Status != "" {
		status, progress = got.Status, got.Progress
	}
	return d.Lists.RecordEntry(ctx, d.Store, store.ListEntry{SeriesID: seriesID, Instance: t.name(),
		Status: string(status), Progress: progress})
}

// Dismiss hides the prompt of a series until its progress on the follow target changes.
func Dismiss(ctx context.Context, d Deps, seriesID int64) error {
	t, err := followTarget(ctx, d)
	if err != nil {
		return err
	}
	if _, err := d.Store.GetSeries(ctx, seriesID); err != nil {
		return err
	}
	e, ok, err := entryOf(ctx, d.Store, seriesID, t.name())
	if err != nil {
		return err
	}
	if !ok {
		return &ConflictError{Msg: fmt.Sprintf("series %d is not on %s's list", seriesID, t.name())}
	}
	return d.Store.DismissWatchPrompt(ctx, seriesID, e.Progress)
}

// anilistID is the series' AniList ID.
func anilistID(ctx context.Context, st *store.Store, sid int64) (provider.ExternalID, error) {
	ids, err := st.ExternalIDsOf(ctx, sid)
	if err != nil {
		return provider.ExternalID{}, err
	}
	for _, x := range ids {
		if provider.Namespace(x.Namespace) == provider.NSAniList {
			return provider.ExternalID{Namespace: provider.NSAniList, ID: x.ID}, nil
		}
	}
	return provider.ExternalID{}, &ConflictError{Msg: fmt.Sprintf("series %d has no AniList ID", sid)}
}
