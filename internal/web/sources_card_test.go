// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source/example"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	subspleasePath = "/settings/connections/sources/subsplease"
	torznabPath    = "/settings/connections/sources/torznab"
)

func sourceTypes(t *testing.T, e *env) (names []string) {
	for _, t := range e.srv.effective(t.Context()).Sources {
		names = append(names, srcStr(t, "type")+":"+srcName(t))
	}
	return names
}

func TestSourcesTorznabAddEditRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", torznabPath, url.Values{"name": {"prowlarr"}, "url": {"http://10.0.0.5:9696/1/api"},
		"categories": {"5070, 5000"}, "api_key": {"k3y"}}, 200).Body.String()
	if !strings.Contains(body, "Saved. The change applies after a restart.") {
		t.Errorf("no restart notice:\n%s", body)
	}
	src := e.srv.effective(t.Context()).Sources
	// The implicit SubsPlease default stays on next to the new instance.
	if len(src) != 2 || srcStr(src[0], "type") != "subsplease" || srcStr(src[1], "url") != "http://10.0.0.5:9696/1/api" ||
		srcCategories(src[1]) != "5070, 5000" {
		t.Fatalf("sources: %v", src)
	}
	if e.srv.o.Secrets != nil {
		if v, err := e.srv.o.Secrets.Get(t.Context(), "sources.prowlarr.api_key"); err != nil || v != "k3y" {
			t.Errorf("api key: %q %v", v, err)
		}
	}

	e.page("POST", torznabPath, url.Values{"orig": {"prowlarr"}, "url": {"http://10.0.0.6:9696/2/api"}, "categories": {""},
		"position": {"1"}}, 200)
	src = e.srv.effective(t.Context()).Sources
	if len(src) != 2 || srcName(src[0]) != "prowlarr" || srcStr(src[0], "url") != "http://10.0.0.6:9696/2/api" ||
		srcCategories(src[0]) != "" {
		t.Fatalf("after edit: %v", src)
	}

	body = mainOf(t, e.page("POST", torznabPath, url.Values{"orig": {"prowlarr"}, "remove": {"1"}}, 200).Body.String())
	if !strings.Contains(body, "Removed prowlarr. The change applies after a restart.") {
		t.Errorf("no message after the remove:\n%s", body)
	}
	if got := sourceTypes(t, e); len(got) != 1 || got[0] != "subsplease:subsplease" {
		t.Errorf("after remove: %v", got)
	}
}

func TestSourcesSubsPleaseToggle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", e.post(subspleasePath, url.Values{}), nil, 200).Body.String()
	if !strings.Contains(body, "applies after a restart") {
		t.Error("no restart notice")
	}
	if v := sourcesView(e.srv.effective(t.Context()), ""); v.SubsPlease {
		t.Error("SubsPlease still on")
	}
	e.post(subspleasePath, url.Values{"enabled": {"1"}})
	if v := sourcesView(e.srv.effective(t.Context()), ""); !v.SubsPlease {
		t.Error("SubsPlease not on again")
	}
}

func TestSourcesAnimeToshoToggle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.page("POST", animetoshoPath, url.Values{"enabled": {"1"}}, 200)
	if !e.srv.effective(t.Context()).AnimeTosho.Enabled {
		t.Error("AnimeTosho not enabled")
	}
	e.page("POST", animetoshoPath, url.Values{}, 200)
	if e.srv.effective(t.Context()).AnimeTosho.Enabled {
		t.Error("AnimeTosho still enabled")
	}
}

// AnimeTosho's address and pause are saved with its switch; a bad address is refused
// at its field and stores nothing.
func TestSourcesAnimeToshoAddressAndPause(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", animetoshoPath, url.Values{"base_url": {"https://tosho.example"}, "min_interval": {"8s"}}, 200).Body.String()
	if !strings.Contains(body, "Saved. The change applies after a restart.") {
		t.Errorf("no saved message:\n%s", mainOf(t, body))
	}
	eff := e.srv.effective(t.Context())
	if eff.AnimeTosho.BaseURL != "https://tosho.example" || eff.FormatSetting("animetosho.min_interval") != "8s" || eff.AnimeTosho.Enabled {
		t.Errorf("stored %q %q %v", eff.AnimeTosho.BaseURL, eff.FormatSetting("animetosho.min_interval"), eff.AnimeTosho.Enabled)
	}

	body = e.page("POST", animetoshoPath, url.Values{"enabled": {"1"}, "base_url": {"ftp://x"}, "min_interval": {"9s"}}, 200).Body.String()
	wantFieldError(t, body, "base_url")
	wantEchoed(t, body, `value="ftp://x"`, `value="9s"`)
	eff = e.srv.effective(t.Context())
	if eff.AnimeTosho.BaseURL != "https://tosho.example" || eff.FormatSetting("animetosho.min_interval") != "8s" || eff.AnimeTosho.Enabled {
		t.Errorf("a refused save stored %q %q %v", eff.AnimeTosho.BaseURL, eff.FormatSetting("animetosho.min_interval"), eff.AnimeTosho.Enabled)
	}
}

// A refused save that turns AnimeTosho on keeps the badge on the stored state (off) while the
// checkbox shows what was typed.
func TestSourcesAnimeToshoRefusedKeepsBadge(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", animetoshoPath, url.Values{"enabled": {"1"}, "base_url": {"ftp://x"}}, 200).Body.String()
	_, card, ok := strings.Cut(mainOf(t, body), `id="c-sources-animetosho"`)
	if !ok {
		t.Fatalf("no AnimeTosho card:\n%s", mainOf(t, body))
	}
	if !strings.Contains(card, `<span class="badge ">off</span>`) {
		t.Errorf("badge is not off:\n%s", card)
	}
	if !strings.Contains(card, `name="enabled" value="1" checked`) {
		t.Errorf("checkbox is not checked:\n%s", card)
	}
}

const (
	nyaaPath       = "/settings/connections/sources/nyaa"
	animetoshoPath = "/settings/connections/sources/animetosho"
)

// offline answers every request with an error: the nyaa test runs without the network.
type offline struct{}

func (offline) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }

func TestSourcesPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings/sources", nil, 200).Body.String())
	for _, want := range []string{"<h1>Release sources</h1>", `<a href="/settings/sources" aria-current="page">Release sources</a>`,
		`id="c-sources-nyaa"`, `name="base_url" value="https://nyaa.si"`, `name="min_interval" value="3s"`,
		`<option value="0" selected>All releases</option>`, `name="category" value="1_2"`,
		"A mirror's address works too.", "Raise it if nyaa shows a protection page.",
		`id="c-sources-subsplease"`, "Use SubsPlease", `id="c-sources-animetosho"`,
		`name="base_url" value="https://animetosho.org"`, `name="min_interval" value="5s"`, "Add a Torznab instance"} {
		if !strings.Contains(body, want) {
			t.Errorf("Release sources lacks %q", want)
		}
	}
	// nyaa is the first panel of the page.
	if i := strings.Index(body, `class="panel" id="c-sources-nyaa"`); i < 0 || strings.Contains(body[:i], `class="panel"`) {
		t.Error("nyaa is not the first panel")
	}
	if overview := mainOf(t, e.page("GET", "/settings", nil, 200).Body.String()); strings.Contains(overview, "#sources") ||
		strings.Contains(overview, `id="sources"`) || strings.Contains(overview, "Use SubsPlease") {
		t.Error("Overview still has the sources")
	}
}

func TestSourcesNyaaSave(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.HTTP = &http.Client{Transport: offline{}}
	body := e.page("POST", nyaaPath, url.Values{"base_url": {"https://nyaa.example"}, "min_interval": {"10s"}, "filter": {"2"},
		"category": {"1_0"}}, 200).Body.String()
	_, panel, _ := strings.Cut(mainOf(t, body), `id="c-sources-nyaa"`)
	panel, _, _ = strings.Cut(panel, "</section>")
	// The doctor's nyaa check ran with the saved address.
	if !strings.Contains(panel, "Saved. The change applies after a restart.") || !strings.Contains(panel, "nyaa.example") {
		t.Errorf("nyaa panel after the save:\n%s", panel)
	}
	eff := e.srv.effective(t.Context())
	if eff.Nyaa.BaseURL != "https://nyaa.example" || eff.FormatSetting("nyaa.min_interval") != "10s" || eff.Nyaa.Filter != 2 ||
		eff.Planner.Category != "1_0" {
		t.Errorf("stored %q %q %d %q", eff.Nyaa.BaseURL, eff.FormatSetting("nyaa.min_interval"), eff.Nyaa.Filter, eff.Planner.Category)
	}
	if !strings.Contains(panel, `<option value="2" selected>Trusted uploaders only</option>`) {
		t.Error("the panel does not show the saved filter")
	}
}

func TestSourcesNyaaRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", nyaaPath, url.Values{"base_url": {"ftp://x"}, "min_interval": {"-1s"}, "filter": {"3"},
		"category": {"anime"}}, 200).Body.String()
	for _, f := range []string{"base_url", "min_interval", "filter", "category"} {
		wantFieldError(t, body, f)
	}
	wantEchoed(t, body, `value="ftp://x"`, `value="-1s"`, `value="anime"`)
	if n := strings.Count(body, `aria-invalid="true"`); n != 4 {
		t.Errorf("%d fields marked, want 4", n)
	}
	eff := e.srv.effective(t.Context())
	if eff.Nyaa.BaseURL != "https://nyaa.si" || eff.FormatSetting("nyaa.min_interval") != "3s" || eff.Nyaa.Filter != 0 || eff.Planner.Category != "1_2" {
		t.Errorf("a refused save stored %q %q %d %q", eff.Nyaa.BaseURL, eff.FormatSetting("nyaa.min_interval"), eff.Nyaa.Filter, eff.Planner.Category)
	}
}

func TestSourcesNyaaNeedsCSRFAndAdmin(t *testing.T) {
	t.Parallel()
	a := uiDiagnosticsEnv(t) // with a secret store: the page's AniList card reads it
	a.srv.o.HTTP = &http.Client{Transport: offline{}}
	form := url.Values{"base_url": {"https://nyaa.example"}, "min_interval": {"10s"}, "filter": {"2"}, "category": {"1_0"}}
	c, _ := a.login()
	a.want(a.uiPost(nyaaPath, form, cookie(c)), http.StatusForbidden)
	tokens := scopeTokens(t, a)
	for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
		a.want(a.uiPost(nyaaPath, form, tokens[sc]), http.StatusForbidden)
	}
	if got := a.srv.effective(t.Context()).Nyaa.BaseURL; got != "https://nyaa.si" {
		t.Fatalf("a refused request stored %q", got)
	}
	before := len(auditRows(t, a))
	a.want(a.uiPost(nyaaPath, form, uiSession(a)), http.StatusOK)
	rows := auditRows(t, a)
	if len(rows) != before+1 || rows[0].Action != "sources.nyaa" || rows[0].Via != "ui" || !strings.Contains(string(rows[0].Args), `"category":"1_0"`) {
		t.Errorf("audit rows %+v", rows)
	}
	if got := a.srv.effective(t.Context()).Nyaa.BaseURL; got != "https://nyaa.example" {
		t.Errorf("stored %q", got)
	}
}

func TestSourcesRefuseInvalid(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]url.Values{
		"url":        {"name": {"idx"}, "url": {"not a url"}},
		"categories": {"name": {"idx"}, "url": {"http://10.0.0.5/api"}, "categories": {"anime"}},
		"name":       {"name": {"Bad Name"}, "url": {"http://10.0.0.5/api"}},
		"nyaa":       {"name": {"nyaa"}, "url": {"http://10.0.0.5/api"}},
		"animetosho": {"name": {"animetosho"}, "url": {"http://10.0.0.5/api"}},
	} {
		e := newEnv(t)
		body := e.page("POST", torznabPath, f, 200).Body.String()
		if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `aria-invalid="true"`) {
			t.Errorf("%s: no alert or no marked field: %s", name, regexp.MustCompile(`role="alert">.{0,300}`).FindString(body))
		}
		if len(e.srv.effective(t.Context()).Sources) != 0 {
			t.Errorf("%s: stored despite the error", name)
		}
	}
}

func TestSourcesPageHasNoSettingsSetText(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/sources", nil, 200).Body.String()
	for _, want := range []string{"Release sources", "Use SubsPlease", "Add a Torznab instance", "applies after a restart"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "are the nyaa settings") || strings.Contains(body, "are in the sources setting") {
		t.Error("the replaced text for sources is still there")
	}
}

// genericSourceForm is the hidden type field of the generic add form (integrationform) of a
// source type.
func genericSourceForm(typ string) string {
	return `<input type="hidden" name="kind" value="source">
  <input type="hidden" name="type" value="` + typ + `">`
}

// TestEverySourceTypeHasAForm: every registered source type is added on Release sources, by its
// hand-made panel or the generic form.
func TestEverySourceTypeHasAForm(t *testing.T) {
	t.Parallel()
	panels := map[string]string{
		"nyaa":       `id="c-sources-nyaa"`,
		"subsplease": `id="c-sources-subsplease"`,
		"animetosho": `id="c-sources-animetosho"`,
		"torznab":    `id="c-sources-torznab-new"`,
	}
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings/sources", nil, 200).Body.String())
	for _, d := range adapters.Builtin().Descriptors() {
		if d.Kind != provider.KindSource {
			continue
		}
		if p, ok := panels[d.Type]; ok {
			if !strings.Contains(body, p) {
				t.Errorf("source type %s: Release sources lacks its panel %s", d.Type, p)
			}
			continue
		}
		if !strings.Contains(body, genericSourceForm(d.Type)) {
			t.Errorf("source type %s has neither a hand-made panel nor the generic form", d.Type)
		}
	}
}

// TestSourcesPageOffersGenericForm: a source type without a hand-made form (the example adapter)
// gets the generic add form; the built-in ones leave the page without one.
func TestSourcesPageOffersGenericForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings/sources", nil, 200).Body.String())
	if strings.Contains(body, `<input type="hidden" name="kind" value="source">`) {
		t.Error("Release sources has a generic source form with the built-in adapters only")
	}
	reg := adapters.Builtin()
	reg.Sources.MustRegister(example.Adapter())
	e.srv.o.Adapters = &reg
	body = mainOf(t, e.page("GET", "/settings/sources", nil, 200).Body.String())
	for _, want := range []string{genericSourceForm(example.Type), "Add Example Site"} {
		if !strings.Contains(body, want) {
			t.Errorf("Release sources lacks %q", want)
		}
	}
}
