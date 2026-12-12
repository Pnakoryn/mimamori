// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"
)

// The engine has a global seed switch and nothing else: no queue, no ratio or seeding time
// (ADR 0003, "Seeding and ratio limits"). The adapter does them on a ticker.

const (
	// saveEvery is how often changed transfer totals are written.
	saveEvery = 30 * time.Second
	// finishedEvery is how often (in ticks) a torrent that reached its seeding limit asks
	// whether the dispatcher is done with it.
	finishedEvery = 30
)

func (e *Engine) loop() {
	defer close(e.done)
	tk := time.NewTicker(e.opts.Tick)
	defer tk.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-tk.C:
			e.tick()
		}
	}
}

// tick runs the rules once: completion, rates, the stall re-announce, the queue and the
// seeding limits.
func (e *Engine) tick() {
	now := e.opts.Now()
	var due []*entry
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	for _, en := range e.torrents {
		if err := en.refusal(); err != nil {
			// The engine would fetch the metadata again and again, to be refused each time.
			select {
			case <-en.t.Closed():
			default:
				e.opts.Log.Warn("embedded client: torrent refused", "hash", en.row.InfoHash, "err", err)
				en.drop()
			}
			continue
		}
		up, down := en.row.Uploaded, en.row.Downloaded
		e.countLocked(en)
		e.rateLocked(en, now)
		info := en.t.Info()
		changed := false
		// complete: all data verified. A finished torrent that lost data (a file deleted, bad
		// pieces found after a crash) downloads it again; CompletedAt stays, so the seeding
		// time is not reset (and a restart, before the pieces are checked, does not reset it).
		complete := info != nil && !en.checking && verified(en.t)
		if complete && en.row.CompletedAt == nil {
			at := now
			en.row.CompletedAt, en.queued, changed = &at, false, true
		}
		// checking without metadata: a magnet added over kept files still has to find peers.
		if !en.row.Stopped && !en.queued && en.row.CompletedAt == nil && (info == nil || !en.checking) {
			e.stallLocked(en, now)
		}
		if complete && en.row.CompletedAt != nil && !en.row.Seeded && !en.row.Stopped && e.seedingDoneLocked(en, now) &&
			now.Sub(en.finishedAskedAt) >= finishedEvery*e.opts.Tick {
			en.finishedAskedAt = now
			due = append(due, en)
		}
		moved := en.row.Uploaded != up || en.row.Downloaded != down
		if changed || (moved && now.Sub(en.savedAt) >= saveEvery) {
			e.saveLocked(en)
		}
	}
	e.queueLocked()
	e.mu.Unlock()
	for _, en := range due {
		e.finishSeeding(en)
	}
}

// rateLocked updates the moving transfer rates (bytes per second, smoothed over a few ticks).
func (e *Engine) rateLocked(en *entry, now time.Time) {
	if !en.lastAt.IsZero() {
		if dt := now.Sub(en.lastAt).Seconds(); dt > 0 {
			const keep = 0.6
			en.upRate = keep*en.upRate + (1-keep)*float64(en.row.Uploaded-en.lastUp)/dt
			en.downRate = keep*en.downRate + (1-keep)*float64(en.row.Downloaded-en.lastDown)/dt
		}
	}
	en.lastUp, en.lastDown, en.lastAt = en.row.Uploaded, en.row.Downloaded, now
}

// connectedStallFactor is how much longer a torrent with connected peers may go without data
// than one without any peers: peers that keep choking an unpopular torrent for minutes are
// normal, and dropping them loses its place in their unchoke rotation. The library exports no
// choke state, so "unchoked but silent" cannot be told from "choked".
const connectedStallFactor = 5

// stallDue decides whether a stalled torrent is given a fresh start. quiet is how long it has
// gone without peers (none connected) or without received data (peers connected), sinceAction
// is the time since the last fresh start. Without peers it acts after stallAfter; with peers,
// after connectedStallFactor times as long, and then also closes the connections.
func stallDue(peers int, quiet, sinceAction, stallAfter time.Duration) (act, closeConns bool) {
	limit := stallAfter
	if peers > 0 {
		limit *= connectedStallFactor
	}
	if min(quiet, sinceAction) < limit {
		return false, false
	}
	return true, peers > 0
}

// stallLocked gives a torrent a fresh start when stallDue says so. A peer address is used up
// once dialled, so a torrent whose only peer dropped would wait for the tracker's interval (ADR
// 0003, "Other risks"); and a connection can stay open without ever answering a request (the
// library has no timer for that). The known peers are offered again and the trackers asked at
// once; the engine announces to the DHT on its own.
func (e *Engine) stallLocked(en *entry, now time.Time) {
	peers := en.t.Stats().ActivePeers
	if en.idleSince.IsZero() || en.row.Downloaded != en.idleDown {
		en.idleSince, en.idleDown = now, en.row.Downloaded
	}
	if peers > 0 || en.noPeersSince.IsZero() {
		en.noPeersSince = now
	}
	quiet := now.Sub(en.idleSince)
	if peers == 0 {
		quiet = now.Sub(en.noPeersSince)
	}
	sinceAction := time.Duration(math.MaxInt64)
	if !en.announcedAt.IsZero() {
		sinceAction = now.Sub(en.announcedAt)
	}
	act, closeConns := stallDue(peers, quiet, sinceAction, e.opts.StallAfter)
	if !act {
		return
	}
	en.announcedAt = now
	if closeConns {
		for _, c := range en.t.PeerConns() {
			_ = c.Close()
		}
	}
	en.t.AddPeers(en.t.KnownSwarm())
	en.t.AddPeers(en.addedPeers)
	if len(en.trackers) > 0 {
		en.t.ModifyTrackers(en.trackers) // restarts the announcers, which announce at once
	}
}

// seedingDoneLocked reports whether a finished torrent reached its ratio or seeding time.
func (e *Engine) seedingDoneLocked(en *entry, now time.Time) bool {
	if e.opts.Ratio > 0 {
		if l := en.t.Length(); l > 0 && float64(en.row.Uploaded)/float64(l) >= e.opts.Ratio {
			return true
		}
	}
	return e.opts.SeedTime > 0 && now.Sub(*en.row.CompletedAt) >= e.opts.SeedTime
}

// finishSeeding applies the seeding action to a torrent that is done seeding, once the
// dispatcher is done with it.
func (e *Engine) finishSeeding(en *entry) {
	ctx := context.Background()
	done, copied := true, false
	if e.opts.Finished != nil {
		done, copied = e.opts.Finished(ctx, en.row.InfoHash, en.row.SavePath)
	}
	if !done {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.torrents[en.row.InfoHash] != en || en.row.Stopped {
		return
	}
	if e.opts.SeedAction == SeedRemove {
		if err := e.removeLocked(ctx, en.row.InfoHash, copied); err != nil {
			e.opts.Log.Warn("embedded client: remove after seeding", "hash", en.row.InfoHash, "err", err)
			return
		}
		e.opts.Log.Info("embedded client: done seeding, removed", "torrent", en.row.Name, "files_removed", copied)
		return
	}
	en.row.Seeded = true
	en.t.DisallowDataUpload()
	e.saveLocked(en)
	e.opts.Log.Info("embedded client: done seeding, stopped", "torrent", en.row.Name)
}

// queueLocked lets the oldest max_active unfinished torrents download and holds the others.
func (e *Engine) queueLocked() {
	var waiting []*entry
	for _, en := range e.torrents {
		if !en.row.Stopped && en.row.CompletedAt == nil && en.refusal() == nil {
			waiting = append(waiting, en)
		} else {
			en.queued = false
		}
	}
	slices.SortFunc(waiting, func(a, b *entry) int {
		return cmp.Or(a.row.AddedAt.Compare(b.row.AddedAt), strings.Compare(a.row.InfoHash, b.row.InfoHash))
	})
	for i, en := range waiting {
		hold := e.opts.MaxActive > 0 && i >= e.opts.MaxActive
		if hold == en.queued {
			continue
		}
		en.queued = hold
		if hold {
			en.t.DisallowDataDownload()
		} else if !en.row.Verify { // verifyAll allows the download once the data is hashed
			en.t.AllowDataDownload()
		}
	}
}
