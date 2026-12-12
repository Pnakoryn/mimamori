// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// LearnedCase is a golden-corpus case (testdata/releases, same JSON schema) derived from a
// user correction. Only what the corpus needs is exported: the name that was corrected and
// the AniList series the user chose. Info hashes, paths, dates and the user's list are
// never included.
type LearnedCase struct {
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Group     string    `json:"group"`
	Season    int       `json:"season,omitempty"`
	Episodes  []float64 `json:"episodes,omitempty"`
	IsBatch   bool      `json:"is_batch"`
	Note      string    `json:"note"`
	AniListID int64     `json:"anilist_id"`
}

// ExportLearnedCases turns the user's corrections into corpus candidates: user aliases
// (the alias text), pins (the pinned release title, or the title prefix) and locked folder
// mappings (the folder's base name). The parse fields are a draft from release.Parse that
// the maintainer must check by hand before adding the case to testdata/releases; the
// series must also be in testdata/catalog. The result is sorted and free of duplicates.
func ExportLearnedCases(ctx context.Context, st *store.Store) ([]LearnedCase, error) {
	seen := map[string]bool{}
	var out []LearnedCase
	add := func(name, kind string, seriesID int64) {
		name = strings.TrimSpace(name)
		if name == "" || seriesID <= 0 {
			return
		}
		key := fmt.Sprintf("%s|%s|%d", kind, name, seriesID)
		if seen[key] {
			return
		}
		seen[key] = true
		info := release.Parse(name)
		c := LearnedCase{Name: name, Title: info.Title, Group: info.Group, Season: info.Season,
			IsBatch: info.IsBatch, Note: "learned from a user " + kind, AniListID: seriesID}
		if e := info.Episodes; e != nil {
			c.Episodes = []float64{e.First}
			if e.Last != e.First {
				c.Episodes = append(c.Episodes, e.Last)
			}
		}
		out = append(out, c)
	}

	titles, err := st.ListAllTitles(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range titles {
		if t.Kind == store.TitleUser {
			add(t.Title, "alias", t.SeriesID)
		}
	}
	pins, err := st.ListPins(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range pins {
		name := p.Key
		if p.Kind == store.PinInfoHash {
			rel, err := st.GetRelease(ctx, p.Key)
			if errors.Is(err, store.ErrNotFound) {
				continue // the release title is gone; a bare hash is no test case
			}
			if err != nil {
				return nil, err
			}
			name = rel.Title
		}
		add(name, "pin", p.SeriesID)
	}
	series, err := st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range series {
		if s.FolderLocked && s.FolderPath != nil {
			add(baseName(*s.FolderPath), "folder mapping", s.ID)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AniListID != out[j].AniListID {
			return out[i].AniListID < out[j].AniListID
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// baseName is the last element of a path with either separator, so a mapped folder
// contributes its name but not where the library lives.
func baseName(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	return p
}
