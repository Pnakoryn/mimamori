// SPDX-License-Identifier: GPL-3.0-or-later

// Package season lists one AniList season for the Season page: cached for a day, split into
// new seasons of shows the user watched and everything else.
package season

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// CacheTTL is how long a fetched season is reused.
const CacheTTL = 24 * time.Hour

var names = []string{"WINTER", "SPRING", "SUMMER", "FALL"}

// Season is one AniList season: Name is WINTER, SPRING, SUMMER or FALL.
type Season struct {
	Name string
	Year int
}

func (s Season) index() int {
	for i, n := range names {
		if n == s.Name {
			return i
		}
	}
	return -1
}

// Next is the season after s.
func (s Season) Next() Season {
	i := s.index()
	if i == len(names)-1 {
		return Season{names[0], s.Year + 1}
	}
	return Season{names[i+1], s.Year}
}

// Prev is the season before s.
func (s Season) Prev() Season {
	i := s.index()
	if i <= 0 {
		return Season{names[len(names)-1], s.Year - 1}
	}
	return Season{names[i-1], s.Year}
}

// String is the display form, "Winter 2027".
func (s Season) String() string {
	if s.Name == "" {
		return strconv.Itoa(s.Year)
	}
	return s.Name[:1] + strings.ToLower(s.Name[1:]) + " " + strconv.Itoa(s.Year)
}

// Slug is the URL form, "2027-winter".
func (s Season) Slug() string { return fmt.Sprintf("%d-%s", s.Year, strings.ToLower(s.Name)) }

// Of is the season t falls in.
func Of(t time.Time) Season {
	return Season{names[(int(t.Month())-1)/3], t.Year()}
}

// Parse reads the URL form "2027-winter", case-insensitively.
func Parse(s string) (Season, error) {
	bad := fmt.Errorf("season %q: want <year>-<winter|spring|summer|fall>, e.g. 2027-winter", s)
	y, name, ok := strings.Cut(s, "-")
	year, err := strconv.Atoi(y)
	if !ok || err != nil || year <= 0 {
		return Season{}, bad
	}
	name = strings.ToUpper(name)
	for _, n := range names {
		if n == name {
			return Season{n, year}, nil
		}
	}
	return Season{}, bad
}

// Entry is one entry of the season with what the catalog knows about it.
type Entry struct {
	metadata.SeasonEntry
	// SeriesID is the catalog series, 0 when not in the catalog.
	SeriesID int64
	// OnList: the entry is a catalog series with a list status.
	OnList bool
	// SequelOf is the title of the watched prequel, "" when none.
	SequelOf string
}

// Result is a season, split in two. Both lists keep AniList's popularity order.
type Result struct {
	Season    Season
	Sequels   []Entry
	Others    []Entry
	FetchedAt time.Time
}

type cached struct {
	FetchedAt time.Time
	Entries   []metadata.SeasonEntry
}

// Get returns season s: from the cache when fetched within 24 h, else from l. Entries that
// are PREQUELs of a catalog series that is COMPLETED, CURRENT or REPEATING are Sequels.
func Get(ctx context.Context, st *store.Store, l metadata.SeasonLister, s Season, now time.Time) (Result, error) {
	if s.index() < 0 {
		return Result{}, fmt.Errorf("season: unknown season %q", s.Name)
	}
	key := fmt.Sprintf("season:%d-%s", s.Year, strings.ToLower(s.Name))
	var c cached
	raw, err := st.CacheGet(ctx, key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	if err != nil || json.Unmarshal(raw, &c) != nil { // a miss, or an unreadable entry
		entries, err := l.Season(ctx, s.Name, s.Year)
		if err != nil {
			return Result{}, err
		}
		c = cached{FetchedAt: now.UTC(), Entries: entries}
		b, err := json.Marshal(c)
		if err != nil {
			return Result{}, err
		}
		if err := st.CacheSet(ctx, key, b, CacheTTL); err != nil {
			return Result{}, err
		}
	}

	series, err := st.ListSeries(ctx)
	if err != nil {
		return Result{}, err
	}
	ids, err := st.ListExternalIDs(ctx)
	if err != nil {
		return Result{}, err
	}
	byID := map[int64]store.Series{}
	for _, x := range series {
		byID[x.ID] = x
	}
	byAniList := map[string]store.Series{}
	for _, e := range ids {
		if e.Namespace != string(provider.NSAniList) {
			continue
		}
		if x, ok := byID[e.SeriesID]; ok {
			byAniList[e.ID] = x
		}
	}

	res := Result{Season: s, FetchedAt: c.FetchedAt}
	for _, se := range c.Entries {
		e := Entry{SeasonEntry: se}
		if x, ok := byAniList[se.Media.ID.ID]; ok {
			e.SeriesID = x.ID
			e.OnList = x.ListStatus != ""
		}
		for _, r := range se.Media.Relations {
			if r.Type != metadata.RelationPrequel || r.Target.Namespace != provider.NSAniList {
				continue
			}
			p, ok := byAniList[r.Target.ID]
			if ok && watched(p.ListStatus) {
				e.SequelOf = store.DisplayTitle(p.ID, p.TitleRomaji, p.TitleEnglish, p.TitleNative)
				break
			}
		}
		if e.SequelOf != "" {
			res.Sequels = append(res.Sequels, e)
		} else {
			res.Others = append(res.Others, e)
		}
	}
	return res, nil
}

func watched(status string) bool {
	return status == "COMPLETED" || status == "CURRENT" || status == "REPEATING"
}
