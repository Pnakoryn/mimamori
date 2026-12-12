// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func TestSeriesPageShowMapping(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String(); !strings.Contains(body, "Jellyfin show") {
		t.Error("no Jellyfin show row")
	}
	e.page("POST", "/series/130003/show-mapping", url.Values{"title": {"Bocchi: the Rock"}, "season": {"2"}, "offset": {"12"}}, 303)
	s, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	m := s.ShowMapping
	if m.Title != "Bocchi the Rock" || m.Season == nil || *m.Season != 2 || m.EpOffset != 12 || m.Source != "manual" {
		t.Fatalf("after form: %+v", m)
	}
	body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	if !strings.Contains(body, "Season 02") || !strings.Contains(body, "set by hand") {
		t.Error("row does not show the mapping")
	}
	var d struct {
		ShowTitle    string `json:"show_title"`
		ShowSeason   *int   `json:"show_season"`
		ShowEpOffset int    `json:"show_ep_offset"`
		ShowSource   string `json:"show_source"`
	}
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.ShowTitle != "Bocchi the Rock" || d.ShowSeason == nil || *d.ShowSeason != 2 || d.ShowEpOffset != 12 || d.ShowSource != "manual" {
		t.Errorf("api: %+v", d)
	}
	e.page("POST", "/series/130003/show-mapping", url.Values{"title": {"X"}, "season": {"abc"}}, 200)
	e.page("POST", "/series/130003/show-mapping/reset", url.Values{}, 303)
	s, _ = e.st.GetSeries(ctx, 130003)
	if s.ShowMapping.Source != "" || s.ShowMapping.Title != "" || s.ShowMapping.Season != nil {
		t.Errorf("after reset: %+v", s.ShowMapping)
	}
}
