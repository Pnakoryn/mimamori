// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// maxDeadReleases is how many releases of an episode may die before the planner stops
// picking one for it.
const maxDeadReleases = 3

// deadReleasesWhy is the why of a candidate for an episode the planner gave up on.
const deadReleasesWhy = "gave up after 3 releases that did not download"

// GaveUp is a series with episodes the planner gave up on: maxDeadReleases releases of each
// died since the newest "Download again" request for it.
type GaveUp struct {
	SeriesID    int64
	SeriesTitle string
	Episodes    []int
}

// Ranges formats the episodes as "1-3, 5".
func (g GaveUp) Ranges() string { return formatEpisodes(g.Episodes) }

// Dead reports whether d ended without completing: failed, or removed (timed out, or gone
// from the client) before it was complete.
func Dead(d store.Download) bool {
	return (d.State == store.DownloadFailed || d.State == store.DownloadRemoved) && d.Progress < 1
}

// MayGiveUp reports whether dls (one series' downloads) hold enough dead ones for GaveUp to
// find any episode: callers skip reading the history otherwise.
func MayGiveUp(dls []store.Download) bool {
	n := 0
	for _, d := range dls {
		if Dead(d) {
			n++
		}
	}
	return n >= maxDeadReleases
}

// GaveUpEpisodes returns the episodes of eps the planner gives up on: maxDeadReleases dead
// downloads of dls (one series' downloads) cover it, counting only those added at or after
// the episode's newest "Download again" request in history (the series' episode history).
// A download without an episode range covers every episode.
func GaveUpEpisodes(dls []store.Download, history []store.EpisodeEvent, eps []int) []int {
	if !MayGiveUp(dls) {
		return nil
	}
	asked := map[int]time.Time{}
	for _, e := range history {
		if e.To == ledger.Wanted && e.Actor == ledger.ActorUser && e.At.After(asked[e.Episode]) {
			asked[e.Episode] = e.At
		}
	}
	var out []int
	for _, ep := range eps {
		n := 0
		for _, d := range dls {
			if Dead(d) && covers(d, ep) && !d.AddedAt.Before(asked[ep]) {
				n++
			}
		}
		if n >= maxDeadReleases {
			out = append(out, ep)
		}
	}
	return out
}

// covers reports whether download d was for episode ep.
func covers(d store.Download, ep int) bool {
	switch {
	case d.Episodes != nil:
		return slices.Contains(d.Episodes, ep)
	case d.EpFrom != nil && d.EpTo != nil:
		return ep >= *d.EpFrom && ep <= *d.EpTo
	}
	return true
}
