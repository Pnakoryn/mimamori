// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// enqueue puts a pick in the approval queue (mode "approve"). A pick that is queued
// already, or whose episodes another pending pick of the series covers, is not queued
// twice: the planner proposes the same episodes every run until they are decided.
func (d *Dispatcher) enqueue(ctx context.Context, runID int64, p planner.Pick, by string, e *Entry) {
	now := d.opts.Now()
	exp := d.opts.ApprovalExpiry
	if exp <= 0 {
		exp = DefaultApprovalExpiry
	}
	from, to := episodeRange(p)
	a := store.Approval{
		SeriesID: p.SeriesID, InfoHash: strings.ToLower(p.Release.InfoHash), Title: p.Release.Title,
		Link: p.Release.Link, ViewURL: p.Release.ViewURL, Source: p.Release.Source, Group: p.Info.Group,
		Size: p.Release.Size, Seeders: p.Release.Seeders, Batch: p.Batch, Episodes: slices.Clone(p.Episodes),
		EpFrom: from, EpTo: to, Reasons: slices.Clone(p.Reasons), RunID: runID, CreatedAt: now, ExpiresAt: now.Add(exp),
		Upgrade: p.Upgrade, CreatedBy: by, Files: p.Files,
	}
	if p.Files != nil {
		a.Size = p.Files.Size
	}
	err := d.st.WithTx(ctx, func(tx *store.Tx) error {
		pending, err := tx.ListApprovals(ctx, 0, store.ApprovalPending)
		if err != nil {
			return err
		}
		for _, q := range pending {
			if q.ExpiresAt.After(now) && (q.InfoHash == a.InfoHash ||
				(q.SeriesID == a.SeriesID && overlaps(q.Episodes, a.Episodes))) {
				e.Action, e.ApprovalID = ActionSkipped, q.ID
				return nil
			}
		}
		id, err := tx.InsertApproval(ctx, a)
		if err != nil {
			return err
		}
		e.Action, e.ApprovalID = ActionQueued, id
		return nil
	})
	if err != nil {
		d.fail(ctx, runID, e, addTarget{SeriesID: p.SeriesID, Title: p.Release.Title}, fmt.Errorf("queue for approval: %w", err))
		return
	}
	if e.Action == ActionQueued {
		d.opts.Log.Info("queued for approval", "title", p.Release.Title, "series", p.SeriesID, "approval", e.ApprovalID)
	}
}

func overlaps(a, b []int) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// Approve carries out a queue entry the user approved: it adds the release to the client
// like Dispatch does in mode "auto" (a release that is tracked already is not added again,
// a torrent the client holds is adopted). Unlike Dispatch it calls the client, whatever
// Options.Queue says; the caller checks that the mode allows it. An error means nothing
// was recorded and the entry can be tried again.
func (d *Dispatcher) Approve(ctx context.Context, a store.Approval) (Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	if d.opts.DryRun {
		return Entry{}, errors.New("dry run: nothing is added")
	}
	if d.dl == nil {
		return Entry{}, errors.New("no download client configured")
	}
	if st := d.opts.Space.Status(); st.Low {
		return Entry{}, errors.New("paused until space recovers: " + st.Reason())
	}
	hash := strings.ToLower(a.InfoHash)
	e := Entry{ApprovalID: a.ID, Pick: planner.Pick{SeriesID: a.SeriesID, Episodes: a.Episodes, Batch: a.Batch,
		Reasons: a.Reasons, Release: source.Release{InfoHash: hash, Title: a.Title, Link: a.Link}, Upgrade: a.Upgrade, Files: a.Files}}
	err := d.addNow(ctx, 0, &e, addTarget{SeriesID: a.SeriesID, Title: a.Title, Link: a.Link, Source: a.Source,
		From: a.EpFrom, To: a.EpTo, Episodes: a.Episodes, Upgrade: a.Upgrade, Files: a.Files}, hash)
	return e, err
}

// GrabQueued is Grab for a pick that must be approved first (a token's grab in mode
// "approve", ADR 0005 §5.1): it queues the pick for approval, created by `by`, and never
// calls the client. A pick that waits in the queue already is not queued twice
// (ActionSkipped with the entry's ID).
func (d *Dispatcher) GrabQueued(ctx context.Context, runID int64, p planner.Pick, by string) (Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	e := Entry{Pick: p}
	if p.Release.InfoHash == "" {
		return e, errors.New("release has no info hash")
	}
	if st := d.opts.Space.Status(); st.Low {
		return e, errors.New("paused until space recovers: " + st.Reason())
	}
	d.enqueue(ctx, runID, p, by, &e)
	return e, e.Err
}

// Grab adds a release the user chose by hand (docs/DESIGN.md §4.2.11), the same way an
// approved pick is added: whatever the mode, the user's choice is the approval. A release
// that is tracked already is not added again (a completed or failed one is, when the user asks
// for it again; see addNow), a torrent the client holds is adopted. In a dry run nothing is contacted or
// stored; the entry says what would happen. An error means nothing was recorded.
func (d *Dispatcher) Grab(ctx context.Context, runID int64, p planner.Pick) (Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	hash := strings.ToLower(p.Release.InfoHash)
	e := Entry{Pick: p}
	if hash == "" {
		return e, errors.New("release has no info hash")
	}
	if d.opts.DryRun {
		e.Action, e.SavePath = ActionWouldAdd, d.plannedFolder(ctx, p.SeriesID)
		return e, nil
	}
	if st := d.opts.Space.Status(); st.Low {
		return e, errors.New("paused until space recovers: " + st.Reason())
	}
	from, to := episodeRange(p)
	err := d.addNow(ctx, runID, &e, addTarget{SeriesID: p.SeriesID, Title: p.Release.Title, Link: p.Release.Link,
		Source: p.Release.Source, From: from, To: to, Episodes: p.Episodes, Files: p.Files}, hash)
	return e, err
}

// addNow adds one release to the client, whatever the queue option says (mu is held).
// A completed download of the hash is added again; one in progress is left alone
// (ActionSkipped). A failed one is the user's retry (an unattended run never retries a failed
// hash): added anew when the client no longer holds the torrent or lists only the built-in
// client's refusal, adopted when the client holds it and it is not failed now (it recovered:
// its progress and save path stay), and left alone while the client still reports it failed.
func (d *Dispatcher) addNow(ctx context.Context, runID int64, e *Entry, t addTarget, hash string) error {
	if d.dl == nil {
		return errors.New("no download client configured")
	}
	if hash == "" {
		return errors.New("release has no info hash")
	}
	rows, err := d.st.ListDownloads(ctx)
	if err != nil {
		return err
	}
	var prev *store.Download
	for i := range rows {
		if strings.EqualFold(rows[i].InfoHash, hash) {
			prev = &rows[i]
		}
	}
	if prev != nil && prev.State != store.DownloadCompleted && prev.State != store.DownloadFailed {
		e.Action = ActionSkipped // tracked already
		return nil
	}
	d.recoverPending(ctx)
	ts, err := d.dl.List(ctx, client.Tag)
	if err != nil {
		return fmt.Errorf("list client: %w", err)
	}
	live := indexTorrents(ts)
	if lt, ok := live[hash]; ok && prev != nil && prev.State == store.DownloadFailed &&
		lt.State == client.StateFailed && !lt.Refused() {
		e.Action = ActionSkipped // tracked already, and still failed in the client
		return nil
	}
	d.add(ctx, runID, t, hash, live, prev, e)
	if e.Action == ActionFailed {
		return e.Err
	}
	if _, err := ledger.Reconcile(ctx, d.st, d.opts.Now()); err != nil {
		return fmt.Errorf("episode ledger: %w", err)
	}
	return nil
}
