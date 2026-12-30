// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/web/mcp"
)

const (
	// unidentifiedWindow is how far back releases are listed: as long as decisions are kept.
	unidentifiedWindow = 48 * time.Hour
	// unidentifiedScan caps the releases identified again for one listing.
	unidentifiedScan = 2000
	// unidentifiedPageNames caps the names on the page; the tool is paged.
	unidentifiedPageNames = 50
	// A name lists its newest releases and its closest shows; below minGuess the spelling has
	// little in common and the guess only distracts.
	maxNameReleases = 3
	maxGuesses      = 3
	minGuess        = 0.4
)

type unidentifiedPageData struct {
	Total int
	Names []mcp.UnidentifiedName
}

// unidentifiedReleases groups the recent releases that match no series by the show name they
// use, the best guess first. The page and the list_unidentified tool share it.
//
// It reads the stored releases, not the decisions: the planner decides only about releases of
// a series it looks for, so a release without one has no decision. Each release is identified
// again, because a stored result is older than an alias, pin or show added since.
func (s *Server) unidentifiedReleases(ctx context.Context) ([]mcp.UnidentifiedName, error) {
	rels, err := s.o.Store.ListUnidentifiedReleases(ctx, s.now().Add(-unidentifiedWindow), unidentifiedScan)
	if err != nil || len(rels) == 0 {
		return nil, err
	}
	eng, err := s.recognizer(ctx)
	if err != nil {
		return nil, err
	}
	titles, err := toolBackend{s}.SeriesTitles(ctx)
	if err != nil {
		return nil, err
	}
	type key struct {
		name         string
		season, part int
	}
	index := map[key]int{}
	var out []mcp.UnidentifiedName
	for _, rel := range rels {
		m := eng.IdentifyRelease(rel.Title, rel.InfoHash)
		if m.Identified || m.Ignored {
			continue
		}
		info := release.Parse(rel.Title)
		name := info.Title
		if name == "" {
			name = rel.Title
		}
		k := key{strings.ToLower(name), info.Season, info.Part}
		i, ok := index[k]
		if !ok {
			i = len(out)
			index[k] = i
			out = append(out, mcp.UnidentifiedName{Name: name, Season: info.Season, Part: info.Part})
		}
		n := &out[i]
		n.Count++
		if len(n.Releases) < maxNameReleases {
			n.Releases = append(n.Releases, mcp.UnidentifiedRelease{InfoHash: rel.InfoHash, Title: rel.Title})
		}
		// Releases of one name can differ in their guesses (an episode out of range): keep the best.
		if g := guesses(m, titles); len(g) > 0 && (len(n.Candidates) == 0 || g[0].Confidence > n.Candidates[0].Confidence) {
			n.Candidates, n.Notes = g, m.Notes
		}
	}
	best := func(n mcp.UnidentifiedName) float64 {
		if len(n.Candidates) == 0 {
			return 0
		}
		return n.Candidates[0].Confidence
	}
	slices.SortStableFunc(out, func(a, b mcp.UnidentifiedName) int { return cmp.Compare(best(b), best(a)) })
	return out, nil
}

// guesses are the known shows m considered, best first.
func guesses(m recognition.Match, titles map[int64]string) []mcp.UnidentifiedCandidate {
	all := append([]recognition.Candidate{{SeriesID: m.SeriesID, Confidence: m.Confidence}}, m.Alternatives...)
	var out []mcp.UnidentifiedCandidate
	for _, c := range all {
		title, known := titles[c.SeriesID]
		if !known || c.Confidence < minGuess || len(out) == maxGuesses {
			continue
		}
		out = append(out, mcp.UnidentifiedCandidate{SeriesID: c.SeriesID, Title: title, Confidence: c.Confidence})
	}
	return out
}

// recognizer builds a recognition engine over the catalog as it is now.
func (s *Server) recognizer(ctx context.Context) (*recognition.Engine, error) {
	if s.o.Manual != nil {
		return s.o.Manual.Engine(ctx)
	}
	eng := recognition.NewEngine(recognition.Options{})
	return eng, (&recognition.Editor{Store: s.o.Store, Engine: eng}).Reload(ctx)
}
