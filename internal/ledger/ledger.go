// SPDX-License-Identifier: GPL-3.0-or-later

// Package ledger keeps the persistent per-episode ledger (docs/DESIGN.md §4.2.7): one state
// per (series, episode) with the history of every transition, who made it and why.
//
// The ledger is what makes "downloaded once, then deleted" stick: such an episode is
// acquired_removed and is not wanted again until the user asks for it (Request). Most
// transitions are derived from facts by Reconcile (the library scan, the downloads table,
// the list progress); the user's own decisions (skip, block, download again) go through Set.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// State is an episode's state.
type State = store.EpisodeState

// States. An episode without a ledger row has no history and behaves like Wanted.
const (
	// Wanted: to be downloaded when it is expected (aired) and no gate says otherwise. Set by
	// the user (re-request) or when a download failed or stalled.
	Wanted = store.EpisodeWanted
	// Downloading: a download that holds it is queued, downloading or stalled.
	Downloading = store.EpisodeDownloading
	// OnDisk: a present library file holds it.
	OnDisk = store.EpisodeOnDisk
	// Upgrading: on disk, and a better release is downloading to replace the file
	// (docs/DESIGN.md §4.2.13). Behaves like OnDisk everywhere else.
	Upgrading = store.EpisodeUpgrading
	// AcquiredRemoved: it was on disk or downloaded, and is gone. Not wanted again.
	AcquiredRemoved = store.EpisodeAcquiredRemoved
	// Watched: gone after the user watched it (list progress), or marked so. Not wanted.
	Watched = store.EpisodeWatched
	// Skipped: the user does not want it. Not wanted.
	Skipped = store.EpisodeSkipped
	// Blocked: a rule or the user keeps it from being downloaded. Not wanted.
	Blocked = store.EpisodeBlocked
	// Unavailable: no source can supply it (set by the user for now). Not wanted.
	Unavailable = store.EpisodeUnavailable
)

// States lists every state.
var States = []State{Wanted, Downloading, OnDisk, Upgrading, AcquiredRemoved, Watched, Skipped, Blocked, Unavailable}

// Actors: who made a transition (episode_state.actor, episode_history.actor).
const (
	ActorLibrary  = "library"  // the library scan: a file appeared or disappeared
	ActorDispatch = "dispatch" // the dispatcher: a download was added, finished, failed, stalled
	ActorList     = "list"     // the list provider's progress (AniList sync)
	ActorUser     = "user"     // a person, through the API, UI or CLI
	// ActorUndo: a person undid a skip or a reject ("download again" of a skipped episode).
	// The episode is plain missing again, not a request: the gates apply to it.
	ActorUndo = "undo"
)

// IsRequest reports whether rec is an explicit request: wanted, set by a person ("download
// again" of a missing, removed, blocked, watched or unavailable episode) or another
// non-automatic actor. An undone skip (ActorUndo) and the states the dispatcher and the
// library scan set are plain missing.
func IsRequest(rec store.EpisodeRecord) bool {
	return rec.State == Wanted && rec.Actor != ActorDispatch && rec.Actor != ActorLibrary && rec.Actor != ActorUndo
}

// ErrNotAllowed is returned (wrapped) by Set for a transition the state machine forbids.
var ErrNotAllowed = errors.New("ledger: transition not allowed")

// Valid reports whether s is a known state.
func Valid(s State) bool { return slices.Contains(States, s) }

// Excludes reports whether an episode in state s is kept out of the wanted episodes. Wanted,
// Downloading and OnDisk mirror facts the wanted calculator reads itself (in-flight
// downloads, the inventory), so they do not exclude anything here.
func Excludes(s State) bool {
	switch s {
	case AcquiredRemoved, Watched, Skipped, Blocked, Unavailable:
		return true
	default:
		// The other states exclude nothing.
	}
	return false
}

// userOwned are the states only a person (or a non-automatic actor) moves an episode out of.
func userOwned(s State) bool { return s == Skipped || s == Blocked || s == Watched }

// Allowed reports whether actor may move an episode from one state to another. from "" is
// an episode without a row.
//
//   - library:  "", wanted, downloading, acquired_removed, unavailable -> on_disk;
//     on_disk, upgrading -> acquired_removed (the file is gone) | wanted (the file is no longer
//     this episode); upgrading -> on_disk (the better file replaced the old one)
//   - dispatch: "", wanted, unavailable -> downloading; downloading -> wanted (failed, stalled,
//     removed) | acquired_removed (finished, not in the library); "" -> acquired_removed;
//     on_disk -> upgrading (a better release is downloading); upgrading -> on_disk (it failed)
//   - list:     acquired_removed -> watched
//   - migration: "" -> anything
//   - undo:     skipped -> wanted (plain missing again, not a request)
//   - user and any other actor (approval, media server, ...): anything -> wanted, watched,
//     skipped, blocked, unavailable
func Allowed(from, to State, actor string) bool {
	if from == to || !Valid(to) || (from != "" && !Valid(from)) {
		return false
	}
	switch actor {
	case ActorLibrary:
		if to == OnDisk {
			return from == "" || from == Wanted || from == Downloading || from == AcquiredRemoved || from == Unavailable ||
				from == Upgrading
		}
		return (from == OnDisk || from == Upgrading) && (to == AcquiredRemoved || to == Wanted)
	case ActorDispatch:
		switch to {
		case Upgrading:
			return from == OnDisk
		case OnDisk:
			return from == Upgrading
		case Downloading:
			return from == "" || from == Wanted || from == Unavailable
		case Wanted:
			return from == Downloading
		case AcquiredRemoved:
			return from == Downloading || from == ""
		default:
			// Dispatch moves to no other state.
		}
		return false
	case ActorList:
		return from == AcquiredRemoved && to == Watched
	case ActorUndo:
		return from == Skipped && to == Wanted
	}
	switch to {
	case Wanted, Watched, Skipped, Blocked, Unavailable:
		return true
	default:
		// Every other target is refused below.
	}
	return false
}

// Backend is the part of *store.Store the ledger uses.
type Backend interface {
	ListSeries(ctx context.Context) ([]store.Series, error)
	ListLocalFiles(ctx context.Context) ([]store.LocalFile, error)
	ListDownloads(ctx context.Context) ([]store.Download, error)
	DownloadTitles(ctx context.Context) (map[int64]string, error)
	ListEpisodeStates(ctx context.Context, seriesIDs ...int64) ([]store.EpisodeRecord, error)
	ApplyEpisodeTransitions(ctx context.Context, ts []store.EpisodeTransition) error
	ListUpgrades(ctx context.Context, seriesIDs ...int64) ([]store.Upgrade, error)
}

// Load returns the ledger rows of the given series (all when none are given) by series and
// episode.
func Load(ctx context.Context, st interface {
	ListEpisodeStates(ctx context.Context, seriesIDs ...int64) ([]store.EpisodeRecord, error)
}, seriesIDs ...int64) (map[int64]map[int]store.EpisodeRecord, error) {
	recs, err := st.ListEpisodeStates(ctx, seriesIDs...)
	if err != nil {
		return nil, err
	}
	out := map[int64]map[int]store.EpisodeRecord{}
	for _, r := range recs {
		m := out[r.SeriesID]
		if m == nil {
			m = map[int]store.EpisodeRecord{}
			out[r.SeriesID] = m
		}
		m[r.Episode] = r
	}
	return out, nil
}

// Set moves the given episodes of a series to state to on behalf of actor (ActorUser for a
// person; reason says why, e.g. "rejected in the approval queue"). Episodes already in that
// state are left alone, except a wanted episode that is not a request and that actor would
// request: it is re-marked as a request. Nothing is changed when any transition is not Allowed. It returns
// the transitions it made.
func Set(ctx context.Context, st Backend, seriesID int64, episodes []int, to State, actor, reason string,
	now time.Time) ([]store.EpisodeTransition, error) {
	if !Valid(to) {
		return nil, fmt.Errorf("%w: unknown state %q", ErrNotAllowed, to)
	}
	cur, err := Load(ctx, st, seriesID)
	if err != nil {
		return nil, err
	}
	var ts []store.EpisodeTransition
	seen := map[int]bool{}
	for _, ep := range episodes {
		if seen[ep] {
			continue
		}
		seen[ep] = true
		rec, ok := cur[seriesID][ep]
		from := State("")
		if ok {
			from = rec.State
		}
		if from == to {
			// A plain missing episode (wanted by the dispatcher, the scan or an undone skip)
			// that a person asks for becomes a request; anything else is left alone.
			next := rec
			next.Actor = actor
			if to != Wanted || IsRequest(rec) || !IsRequest(next) {
				continue
			}
		} else if ep < 0 || !Allowed(from, to, actor) {
			return nil, fmt.Errorf("%w: episode %d %s -> %s by %s", ErrNotAllowed, ep, describe(from), to, actor)
		}
		t := store.EpisodeTransition{SeriesID: seriesID, Episode: ep, From: from, To: to, Actor: actor, Reason: reason, At: now}
		if ok { // keep the links: the history of the episode still points at them
			t.DownloadID, t.LocalFileID, t.LocalPath = rec.DownloadID, rec.LocalFileID, rec.LocalPath
		}
		ts = append(ts, t)
	}
	if err := st.ApplyEpisodeTransitions(ctx, ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// Request asks for episodes again ("download again"): they become wanted, whatever
// happened to them before. A completed download of the same release may then be picked
// again.
func Request(ctx context.Context, st Backend, seriesID int64, episodes []int, reason string, now time.Time) ([]store.EpisodeTransition, error) {
	if reason == "" {
		reason = "requested again"
	}
	return Set(ctx, st, seriesID, episodes, Wanted, ActorUser, reason, now)
}

// Unskip undoes a skip or a reject of skipped episodes: they are plain missing again, so the
// series' download choice and the gates decide about them like about any missing episode.
func Unskip(ctx context.Context, st Backend, seriesID int64, episodes []int, reason string, now time.Time) ([]store.EpisodeTransition, error) {
	if reason == "" {
		reason = "skip undone"
	}
	return Set(ctx, st, seriesID, episodes, Wanted, ActorUndo, reason, now)
}

// Skip marks episodes as not wanted by the user.
func Skip(ctx context.Context, st Backend, seriesID int64, episodes []int, reason string, now time.Time) ([]store.EpisodeTransition, error) {
	if reason == "" {
		reason = "skipped"
	}
	return Set(ctx, st, seriesID, episodes, Skipped, ActorUser, reason, now)
}

// Block keeps episodes from being downloaded.
func Block(ctx context.Context, st Backend, seriesID int64, episodes []int, reason string, now time.Time) ([]store.EpisodeTransition, error) {
	if reason == "" {
		reason = "blocked"
	}
	return Set(ctx, st, seriesID, episodes, Blocked, ActorUser, reason, now)
}

func describe(s State) string {
	if s == "" {
		return "(none)"
	}
	return string(s)
}
