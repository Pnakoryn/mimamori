// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/covers"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/season"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The season page lists one AniList season: the sequels of shows the owner watched
// first, then everything else, each with Follow or an "on your list" badge.

// seasonCard is one entry of the page.
type seasonCard struct {
	season.Entry
	AniListID int64
	Title     string
	Meta      string
}

// seasonCards is a list of cards with what each card's form needs.
type seasonCards struct {
	Cards      []seasonCard
	Back, CSRF string
}

type seasonView struct {
	Title      string
	PrevHref   string
	PrevLabel  string
	NextHref   string
	NextLabel  string
	Back       string // where a follow form returns to
	Notice     string
	Err        string
	NoLister   bool
	Sequels    []seasonCard
	Others     []seasonCard
	FetchedAt  time.Time
	HasResults bool
}

// seasonLister finds the first metadata provider that can list a season.
func (s *Server) seasonLister() metadata.SeasonLister {
	if s.o.Syncer == nil {
		return nil
	}
	for _, mp := range s.o.Syncer.Metadata {
		if l, ok := mp.(metadata.SeasonLister); ok {
			return l
		}
	}
	return nil
}

func (s *Server) seasonPage(w http.ResponseWriter, r *http.Request) error {
	now := s.now().UTC()
	cur := season.Of(now).Next()
	v := seasonView{}
	if raw := r.URL.Query().Get("s"); raw != "" {
		if p, err := season.Parse(raw); err == nil {
			cur = p
		} else {
			v.Notice = fmt.Sprintf("Unknown season %q: use the form 2027-winter", raw)
		}
	}
	v.Title = cur.String()
	v.Back = "/season?s=" + cur.Slug()
	v.PrevHref, v.PrevLabel = "/season?s="+cur.Prev().Slug(), cur.Prev().String()
	v.NextHref, v.NextLabel = "/season?s="+cur.Next().Slug(), cur.Next().String()

	l := s.seasonLister()
	if l == nil {
		v.NoLister = true
		s.render(w, r, http.StatusOK, "season", "Season", "season", v)
		return nil
	}
	res, err := season.Get(r.Context(), s.o.Store, l, cur, now)
	if err != nil {
		v.Err = err.Error()
		s.render(w, r, http.StatusOK, "season", "Season", "season", v)
		return nil //nolint:nilerr // an AniList failure is shown on the page, status 200
	}
	v.FetchedAt = res.FetchedAt
	v.Sequels, v.Others = s.seasonCards(res.Sequels), s.seasonCards(res.Others)
	s.fetchSeasonCovers( //nolint:contextcheck // the cover fetch outlives the request
		append(append([]season.Entry{}, res.Sequels...), res.Others...))
	s.render(w, r, http.StatusOK, "season", "Season", "season", v)
	return nil
}

func (s *Server) seasonCards(es []season.Entry) []seasonCard {
	out := make([]seasonCard, 0, len(es))
	for _, e := range es {
		id, _ := strconv.ParseInt(e.Media.ID.ID, 10, 64)
		var meta []string
		if e.Media.Format != "" {
			meta = append(meta, strings.ReplaceAll(string(e.Media.Format), "_", " "))
		}
		switch {
		case !e.Start.IsZero():
			meta = append(meta, e.Start.Format("2 Jan 2006"))
		case e.Media.Year != 0:
			meta = append(meta, strconv.Itoa(e.Media.Year))
		}
		if e.Media.Episodes > 0 {
			meta = append(meta, fmt.Sprintf("%d episodes", e.Media.Episodes))
		}
		out = append(out, seasonCard{Entry: e, AniListID: id, Title: api.MediaTitle(e.Media), Meta: strings.Join(meta, " · ")})
	}
	return out
}

// fetchSeasonCovers downloads the covers still missing in the background, one fetch at a time;
// the next page load shows them.
func (s *Server) fetchSeasonCovers(es []season.Entry) {
	if s.o.Config.DataDir == "" {
		return
	}
	dir := covers.AniListDir(s.coversDir())
	want := map[int64]string{}
	for _, e := range es {
		id, err := strconv.ParseInt(e.Media.ID.ID, 10, 64)
		if err != nil || e.Media.Cover == "" {
			continue
		}
		if _, ok := covers.FileOf(dir, id); !ok {
			want[id] = e.Media.Cover
		}
	}
	if len(want) == 0 || !s.coverFetching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.coverFetching.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := covers.FetchAniList(ctx, s.o.HTTP, dir, want); err != nil {
			s.log.Warn("season: covers", "err", err)
		}
	}()
}
