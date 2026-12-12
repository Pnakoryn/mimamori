// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// TestGroupsShowsLanguageReadOnly: the language and format preference lives on Quality;
// Group priority shows it in words with a link and has no form for it.
func TestGroupsShowsLanguageReadOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/settings/quality/language", url.Values{"language": {"dual"}})
	for _, path := range []string{"/groups", "/groups?series=130003"} {
		body := e.page("GET", path, nil, 200).Body.String()
		media := panelHTML(t, body, "media")
		media, _, _ = strings.Cut(media, "</section>")
		if strings.Contains(media, "<select") || strings.Contains(media, "<form") {
			t.Errorf("%s: the language panel still has a form: %s", path, media)
		}
		if !strings.Contains(media, "Language and format: Dual audio.") || !hasLink(media, "/settings/quality#language") {
			t.Errorf("%s: no read-only value with a link: %s", path, media)
		}
		for _, name := range []string{`name="sub"`, `name="dub"`, `name="codecs"`, "/groups/media"} {
			if strings.Contains(body, name) {
				t.Errorf("%s: page still has %s", path, name)
			}
		}
	}
	e.do("PUT", "/api/media", `{"series_id":130003,"prefs":{"dub":"prefer"}}`, 200, nil)
	if body := e.page("GET", "/groups?series=130003", nil, 200).Body.String(); !strings.Contains(body, "preferences of its own") {
		t.Error("a series override is not mentioned")
	}
	e.page("POST", "/groups/media", url.Values{"dub": {"avoid"}}, 404)
	e.page("POST", "/groups/media/clear", url.Values{"series": {"130003"}}, 404)
}

func TestMediaAPIAndSettingsKeepPreferences(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PUT", "/api/media", `{"prefs":{"dub":"avoid","codecs":["av1"]}}`, 200, nil)
	e.do("PUT", "/api/media", `{"series_id":130003,"prefs":{"dual":"prefer"}}`, 200, nil)
	e.errorOf("PUT", "/api/media", `{"prefs":{"dub":"hate"}}`, 400)
	e.errorOf("PUT", "/api/media", `{"series_id":1,"prefs":{"dub":"avoid"}}`, 404)

	// A settings update that sends a ranking without preferences keeps them.
	e.do("PUT", "/api/settings", `{"ranking":{"criteria":["audio","group"],"resolutions":["1080p"]}}`, 200, nil)
	var got struct {
		rules.MediaConfig
		Effective rules.MediaPrefs `json:"effective"`
	}
	e.do("GET", "/api/media", nil, 200, &got)
	if got.Global.Codecs[0] != "av1" || got.Series[130003].Dual != rules.PolicyPrefer || got.Effective.Dub != rules.PolicyAvoid {
		t.Errorf("media = %+v", got)
	}
	var s api.SettingsBody
	e.do("GET", "/api/settings", nil, 200, &s)
	if s.Ranking.Media == nil || len(s.Ranking.Criteria) != 2 {
		t.Errorf("settings ranking = %+v", s.Ranking)
	}
}

func TestSeriesPageOwnMediaLine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const line = "has its own language and format preference"
	main := func(id string) string {
		return mainOf(t, e.page("GET", "/series/"+id+"?tab=settings", nil, 200).Body.String())
	}
	if m := main("130003"); strings.Contains(m, "#media") || strings.Contains(m, line) {
		t.Error("a series without an override shows the link or the line")
	}
	e.do("PUT", "/api/media", `{"series_id":154587,"prefs":{"dub":"prefer"}}`, 200, nil)
	if m := main("130003"); strings.Contains(m, line) {
		t.Error("another series' override shows on Bocchi's page")
	}
	e.do("PUT", "/api/media", `{"series_id":130003,"prefs":{"dub":"prefer"}}`, 200, nil)
	m := main("130003")
	if !strings.Contains(m, line) || !hasLink(m, "/settings/quality#language") || strings.Contains(m, "#media") {
		t.Errorf("no override line or a stale link: %s", m)
	}
}
