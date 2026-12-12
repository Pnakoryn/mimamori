// SPDX-License-Identifier: GPL-3.0-or-later

// Package approval decides the picks that wait in the approval queue of mode "approve"
// (docs/DESIGN.md §4.2.9).
//
// The dispatcher fills the queue and never calls the download client in that mode. The
// Service here is what the UI, the API and the signed notification links use to approve a
// pick, which hands it to the client, or to reject it, which marks its episodes skipped in
// the episode ledger so the planner does not propose them again. A pick is decided once:
// the decision is a compare-and-set on the queue row, so two clicks (or a click and a
// replayed link) never add a release twice. Picks that are not decided in time expire.
package approval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Deciders recorded in the queue and the ledger.
const (
	ByUser = "user"
	ByLink = "link"
)

// RejectReason is the ledger reason of a rejected pick.
const RejectReason = "rejected in the approval queue"

// Errors of the decisions.
var (
	// ErrNotPending: the pick was decided already, or expired.
	ErrNotPending = errors.New("approval: the pick is not pending (decided already, or expired)")
	// ErrMode: the current mode does not allow adding releases.
	ErrMode = errors.New("approval: dry run is on; nothing is added")
	// ErrSelfApproval: a token cannot decide what it queued itself (ADR 0005 §5.1).
	ErrSelfApproval = errors.New("a person or another token has to approve what this token queued")
	// ErrNoClient: there is no download client to hand the release to.
	ErrNoClient = errors.New("approval: no download client configured")
)

// Service decides queue entries. It is safe for concurrent use.
type Service struct {
	// Store holds the queue and the ledger.
	Store *store.Store
	// Client is the download client, or a client.Provider; nil: approving fails with ErrNoClient.
	Client client.DownloadClient
	// Config returns the effective configuration (the config file with the settings changed in
	// the UI); the mode and the client options come from it.
	Config func(ctx context.Context) *config.Config
	// Rescan is passed to the dispatcher (optional).
	Rescan dispatch.Rescanner
	Log    *slog.Logger
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Expire marks the pending picks past their expiry as expired and returns how many.
func (s *Service) Expire(ctx context.Context) (int, error) {
	return s.Store.ExpireApprovals(ctx, s.now())
}

// Outcome is the result of deciding one pick.
type Outcome struct {
	Approval store.Approval
	// Entry is what the dispatcher did with an approved pick (zero for a rejected one).
	Entry dispatch.Entry
}

// Approve hands pick id to the download client. It fails with ErrNotPending when the pick
// was decided or has expired, and leaves the pick pending when the client cannot be reached.
func (s *Service) Approve(ctx context.Context, id int64, by string) (*Outcome, error) {
	if err := s.checkSelf(ctx, id, by); err != nil {
		return nil, err
	}
	cfg := s.cfg(ctx)
	if cfg.DryRun() {
		return nil, ErrMode
	}
	if s.Client == nil {
		return nil, ErrNoClient
	}
	cl := s.Client
	if p, ok := cl.(client.Provider); ok {
		c, err := p.Current(ctx)
		if errors.Is(err, client.ErrNotConfigured) {
			return nil, fmt.Errorf("%w (%w)", ErrNoClient, err)
		}
		if err != nil {
			return nil, fmt.Errorf("download client: %w", err)
		}
		cl = c
	}
	now := s.now()
	ok, err := s.Store.DecideApproval(ctx, id, store.ApprovalApproved, by, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		if _, err := s.Store.GetApproval(ctx, id); err != nil {
			return nil, err
		}
		return nil, ErrNotPending
	}
	a, err := s.Store.GetApproval(ctx, id)
	if err != nil {
		return nil, err
	}
	opts := dispatch.OptionsFrom(cfg)
	opts.Queue, opts.DryRun, opts.Log, opts.Now = false, false, s.log(), s.now
	opts.Space = diskguard.New(cfg, s.Store, nil)
	entry, err := dispatch.New(s.Store, cl, s.Rescan, opts).Approve(ctx, a)
	if err != nil {
		// Nothing was added: the pick waits again, so the user can retry.
		if rerr := s.Store.ReopenApproval(ctx, id, err.Error()); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return nil, fmt.Errorf("add %q: %w", a.Title, err)
	}
	note := string(entry.Action)
	if entry.Action == dispatch.ActionSkipped {
		note = "already tracked"
	}
	if entry.Err != nil {
		note += ": " + entry.Err.Error()
	}
	if err := s.Store.SetApprovalNote(ctx, id, note); err != nil {
		s.log().Warn("approval: cannot record the outcome", "id", id, "err", err)
	}
	a.Note = note
	s.log().Info("approved", "id", id, "by", by, "title", a.Title, "outcome", note)
	return &Outcome{Approval: a, Entry: entry}, nil
}

// RejectMode says what rejecting a pick does to its episodes.
type RejectMode string

// Reject modes. The zero value (a call without a mode) is RejectBlock.
const (
	// RejectBlock blocks the release's info hash for the series and leaves the episodes
	// wanted: the next check proposes the next-ranked release.
	RejectBlock RejectMode = "block"
	// RejectSkip marks the episodes skipped in the ledger so they are not proposed again.
	RejectSkip RejectMode = "skip"
)

// ParseRejectMode reads a mode from a request; empty is the default, RejectBlock.
func ParseRejectMode(s string) (RejectMode, error) {
	switch m := RejectMode(s); m {
	case "":
		return RejectBlock, nil
	case RejectBlock, RejectSkip:
		return m, nil
	}
	return "", fmt.Errorf("reject mode must be %q or %q, not %q", RejectBlock, RejectSkip, s)
}

// Reject drops pick id. With RejectBlock (the default) it blocks the release for the series
// and leaves the episodes wanted; with RejectSkip it marks them skipped in the ledger, so the
// planner does not propose them again (the user can ask for them again in the series page). A
// rejected upgrade leaves the episode on disk and records the release as a rejected upgrade
// instead, in both modes. It fails with ErrNotPending when the pick was decided or has expired.
func (s *Service) Reject(ctx context.Context, id int64, by string, mode RejectMode) (*Outcome, error) {
	mode, err := ParseRejectMode(string(mode))
	if err != nil {
		return nil, err
	}
	if err := s.checkSelf(ctx, id, by); err != nil {
		return nil, err
	}
	var a store.Approval
	now := s.now()
	err = s.Store.WithTx(ctx, func(tx *store.Tx) error {
		ok, err := tx.DecideApproval(ctx, id, store.ApprovalRejected, by, now)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := tx.GetApproval(ctx, id); err != nil {
				return err
			}
			return ErrNotPending
		}
		if a, err = tx.GetApproval(ctx, id); err != nil {
			return err
		}
		if a.Upgrade != nil {
			// The episode is on disk: rejecting a better copy keeps the file, it does not skip
			// the episode. The release is remembered so it is never proposed again. A
			// replacement the user asked for ends here too: the file stays on disk.
			if _, err := tx.InsertUpgrade(ctx, store.Upgrade{SeriesID: a.SeriesID, InfoHash: a.InfoHash, Title: a.Title,
				UpgradeSpec: *a.Upgrade, State: store.UpgradeRejected, Note: RejectReason, CreatedAt: now, FinishedAt: &now}); err != nil {
				return err
			}
			return tx.EndReplacement(ctx, a.SeriesID, a.Upgrade.Episode)
		}
		if mode == RejectBlock {
			return tx.BlockRelease(ctx, store.BlockedRelease{SeriesID: a.SeriesID, InfoHash: a.InfoHash,
				Title: a.Title, BlockedAt: now, BlockedBy: by})
		}
		if len(a.Episodes) == 0 {
			return nil
		}
		_, err = ledger.Set(ctx, tx, a.SeriesID, a.Episodes, ledger.Skipped, "approval", RejectReason, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.log().Info("rejected", "id", id, "by", by, "title", a.Title, "mode", mode)
	return &Outcome{Approval: a}, nil
}

// checkSelf refuses a token that decides an entry it queued itself. Other deciders (the
// user, a signed link, another token) and entries of runs pass.
func (s *Service) checkSelf(ctx context.Context, id int64, by string) error {
	if !strings.HasPrefix(by, "token:") {
		return nil
	}
	a, err := s.Store.GetApproval(ctx, id)
	if err != nil {
		return err
	}
	if a.CreatedBy == by {
		return ErrSelfApproval
	}
	return nil
}

// Batch is the result of deciding several picks.
type Batch struct {
	Done   []*Outcome
	Failed []Failure
}

// Failure is a pick that could not be decided.
type Failure struct {
	ID  int64
	Err error
}

// Err summarises the failures, nil when there are none.
func (b *Batch) Err() error {
	var errs []error
	for _, f := range b.Failed {
		errs = append(errs, fmt.Errorf("#%d: %w", f.ID, f.Err))
	}
	return errors.Join(errs...)
}

// ApproveAll approves the given picks, or every pending one when ids is empty. A pick that
// is not pending any more is skipped quietly; the others are reported in Failed.
func (s *Service) ApproveAll(ctx context.Context, by string, ids ...int64) (*Batch, error) {
	return s.each(ctx, ids, func(id int64) (*Outcome, error) { return s.Approve(ctx, id, by) })
}

// RejectAll rejects the given picks, or every pending one when ids is empty, all in mode.
func (s *Service) RejectAll(ctx context.Context, by string, mode RejectMode, ids ...int64) (*Batch, error) {
	if _, err := ParseRejectMode(string(mode)); err != nil {
		return nil, err
	}
	return s.each(ctx, ids, func(id int64) (*Outcome, error) { return s.Reject(ctx, id, by, mode) })
}

// Decide approves (approve) or rejects one pick in mode (ignored when approving), decided
// by by. The API, the page and the approve/reject tools share it.
func (s *Service) Decide(ctx context.Context, id int64, approve bool, by string, mode RejectMode) (*Outcome, error) {
	if approve {
		return s.Approve(ctx, id, by)
	}
	return s.Reject(ctx, id, by, mode)
}

// DecideAll expires what is overdue, then approves or rejects the given picks, or every
// pending one when ids is empty (ApproveAll, RejectAll).
func (s *Service) DecideAll(ctx context.Context, approve bool, by string, mode RejectMode, ids ...int64) (*Batch, error) {
	if _, err := s.Expire(ctx); err != nil {
		return nil, err
	}
	if approve {
		return s.ApproveAll(ctx, by, ids...)
	}
	return s.RejectAll(ctx, by, mode, ids...)
}

func (s *Service) each(ctx context.Context, ids []int64, do func(int64) (*Outcome, error)) (*Batch, error) {
	if len(ids) == 0 {
		as, err := s.Store.ListApprovals(ctx, 0, store.ApprovalPending)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			ids = append(ids, a.ID)
		}
	}
	b := &Batch{}
	for _, id := range ids {
		o, err := do(id)
		switch {
		case err == nil:
			b.Done = append(b.Done, o)
		case errors.Is(err, ErrNotPending):
		default:
			b.Failed = append(b.Failed, Failure{ID: id, Err: err})
			if errors.Is(err, ErrMode) || errors.Is(err, ErrNoClient) {
				return b, nil // every other pick would fail the same way
			}
		}
	}
	return b, nil
}

func (s *Service) cfg(ctx context.Context) *config.Config {
	return s.Config(ctx)
}
