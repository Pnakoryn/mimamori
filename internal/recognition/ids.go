// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
)

// anime-relations names entries by AniList ID; the catalog by internal series ID. The
// engine translates between them with the series' external IDs (Series.IDs). A series
// without any external IDs is taken to be keyed by its AniList ID (hand-built catalogs in
// tests are).

// untrackedBase is where the IDs of untracked related entries outside AniList start: below
// every -AniList ID.
const untrackedBase = -(int64(1) << 50)

// Untracked returns the catalog ID that stands for an AniList entry the catalog does not
// have, for relations (Series.Sequels, ...) and anime-relations redirects that point
// outside it: -id, never a series ID (those are positive).
func Untracked(anilistID int) int64 { return -int64(anilistID) }

// relID returns the AniList ID anime-relations knows series id by, 0 when it has none.
func (e *Engine) relID(id int64) int {
	en := e.series[id]
	switch {
	case en == nil && id < 0 && id > untrackedBase:
		return int(-id) // an untracked AniList entry
	case en == nil:
		return 0
	case len(en.IDs) == 0:
		return int(id)
	}
	if v, ok := en.IDs.Get(provider.NSAniList); ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return 0
}

// seriesOf returns the catalog ID of an AniList entry: the series mapped to it, else (for
// catalogs keyed by AniList ID) the series with that ID, else Untracked.
func (e *Engine) seriesOf(anilistID int) int64 {
	if sid, ok := e.ext[provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.Itoa(anilistID)}]; ok {
		return sid
	}
	if en := e.series[int64(anilistID)]; en != nil && len(en.IDs) == 0 {
		return int64(anilistID)
	}
	return Untracked(anilistID)
}

// relRedirect is Relations.Redirect in catalog IDs.
func (e *Engine) relRedirect(id int64, episode int) (int64, int, bool) {
	if e.opts.Relations == nil {
		return id, episode, false
	}
	al := e.relID(id)
	if al == 0 {
		return id, episode, false
	}
	d, ep, ok := e.opts.Relations.Redirect(al, episode)
	if !ok {
		return id, episode, false
	}
	return e.seriesOf(d), ep, true
}

// relInto is ReverseRedirector.Into in catalog IDs.
func (e *Engine) relInto(rr ReverseRedirector, id int64, episode int) []relations.Hop {
	al := e.relID(id)
	if al == 0 {
		return nil
	}
	hops := rr.Into(al, episode)
	for i := range hops {
		hops[i].SrcID = int(e.seriesOf(hops[i].SrcID))
	}
	return hops
}
