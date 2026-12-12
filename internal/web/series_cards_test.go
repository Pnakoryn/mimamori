// SPDX-License-Identifier: GPL-3.0-or-later
package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// listEnv sets Bocchi to CURRENT and Frieren to PLANNING.
func listEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	for id, st := range map[int64]string{130003: "CURRENT", 154587: "PLANNING"} {
		if err := e.st.SetSeriesListState(t.Context(), id, st, 0); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestSeriesListStatusChips(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	body := e.page("GET", "/series", nil, 200).Body.String()
	if !strings.Contains(body, "Bocchi the Rock!") || strings.Contains(body, "Sousou no Frieren</a>") {
		t.Errorf("default list should hold only the CURRENT series")
	}
	if !strings.Contains(body, `aria-current="page"`) || strings.Contains(body, `class="cards"`) || !strings.Contains(body, `id="bulk"`) {
		t.Errorf("default view is not the table")
	}
	all := e.page("GET", "/series?status=all", nil, 200).Body.String()
	if !strings.Contains(all, "Bocchi the Rock!") || !strings.Contains(all, "Sousou no Frieren") {
		t.Error("status=all should list both")
	}
	if q := e.page("GET", "/series?q=frieren", nil, 200).Body.String(); !strings.Contains(q, "Sousou no Frieren</a>") {
		t.Error("a title search without status should find the PLANNING series")
	}
	if q := e.page("GET", "/series?q=frieren&status=watching", nil, 200).Body.String(); strings.Contains(q, "Sousou no Frieren</a>") {
		t.Error("an explicit status narrows the search")
	}
}

func TestSeriesListViewCookie(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	rec := e.page("GET", "/series?view=cards", nil, 200)
	if !strings.Contains(rec.Body.String(), `class="cards"`) {
		t.Error("cards view lacks the card list")
	}
	var got string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "series_view" && c.Value == "cards" && c.Path == "/" && c.SameSite == http.SameSiteLaxMode && c.MaxAge == 365*24*3600 {
			got = c.Value
		}
	}
	if got == "" {
		t.Errorf("series_view cookie not set: %v", rec.Header()["Set-Cookie"])
	}
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/series", nil)
	req.AddCookie(&http.Cookie{Name: "series_view", Value: "cards"})
	rec = httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `class="cards"`) {
		t.Error("the series_view cookie alone should render the cards")
	}
}

func TestSeriesListViews(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	for _, path := range []string{"/series?status=all", "/series?status=all&view=nonsense"} {
		body := e.page("GET", path, nil, 200).Body.String()
		if !strings.Contains(body, "<table") || strings.Contains(body, `class="cards"`) ||
			!strings.Contains(body, "Bocchi the Rock!") || !strings.Contains(body, "Sousou no Frieren") {
			t.Errorf("%s: want the table with both series", path)
		}
		// One line per row: the title link is cut with an ellipsis, so the full title is in its title attribute.
		if !strings.Contains(body, `<table class="stack-sm dense">`) ||
			!strings.Contains(body, `<a class="cut" href="/series/130003" title="Bocchi the Rock!">Bocchi the Rock!</a>`) {
			t.Errorf("%s: want the dense table with the full title on the cut link", path)
		}
		if strings.Contains(body, "Select several") || !strings.Contains(body, `>Table</a>`) || !strings.Contains(body, `>Cards</a>`) {
			t.Errorf("%s: switch missing or old text present", path)
		}
		if !strings.Contains(body, `aria-current="true">Table</a>`) || strings.Contains(body, `aria-current="true">Cards</a>`) {
			t.Errorf("%s: Table should be current", path)
		}
	}
	body := e.page("GET", "/series?status=all&view=cards", nil, 200).Body.String()
	if !strings.Contains(body, `class="cards"`) || !strings.Contains(body, `aria-current="true">Cards</a>`) {
		t.Error("view=cards should render the cards, Cards current")
	}
	if !strings.Contains(body, `class="chip" href="/series?status=watching&amp;view=cards"`) {
		t.Errorf("chip lost view=cards: %s", body)
	}
}

func TestSeriesCardCoverAndBadge(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	seedUI(t, e)
	ctx := t.Context()
	sr, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.CoverURL = "https://example.test/x.jpg"
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetSeriesCoverFile(ctx, 130003, sr.CoverURL, "130003.jpg"); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/series?status=all&view=cards", nil, 200).Body.String()
	if !strings.Contains(body, `<img src="/covers/130003"`) {
		t.Error("cover image missing")
	}
	if !strings.Contains(body, `width="230" height="345"`) {
		t.Error("cover image should carry the 2:3 intrinsic size")
	}
	card := cardOf(t, body, "Bocchi")
	meta, bar := strings.Index(card, `class="card-meta"`), strings.Index(card, `class="epbar`)
	if meta < 0 || bar < 0 || meta > bar {
		t.Errorf("card-meta must come before epbar (meta=%d bar=%d)", meta, bar)
	}
	if !strings.Contains(card, `class="card-title" href="/series/130003" title=`) {
		t.Error("title link needs a title attribute")
	}
	css := readUI(t, "static/app.css")
	for _, want := range []string{"clamp(9rem, 12vw, 13rem)", "aspect-ratio: 2 / 3", "line-clamp: 2"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
	for _, gone := range []string{"minmax(10rem, 1fr)", "aspect-ratio: 160 / 226"} {
		if strings.Contains(css, gone) {
			t.Errorf("app.css still has %q", gone)
		}
	}
	if !strings.Contains(body, `<div class="cover ph">S</div>`) || strings.Count(body, "<img") != 1 {
		t.Error("series without cover should show the placeholder only")
	}
}

// cardOf returns the <li class="card panel"> element that holds title.
func cardOf(t *testing.T, body, title string) string {
	t.Helper()
	for _, card := range strings.Split(body, `<li class="card panel">`)[1:] {
		card, _, _ = strings.Cut(card, "</li>")
		if strings.Contains(card, title) {
			return card
		}
	}
	t.Fatalf("no card for %q", title)
	return ""
}

func TestSeriesCardBadges(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	ctx := t.Context()
	// Frieren has a file in an ambiguous folder: attention, nothing planned.
	if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Frieren", Method: store.FolderNone,
		Confidence: 0.7, Candidates: []int64{154587, 999}, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Frieren/01.mkv", Version: 1, Status: store.FileUnknown,
		ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	wantedN := 0
	for _, v := range list {
		if v.ID == 130003 {
			wantedN = v.WantedCount
		}
	}
	if wantedN == 0 {
		t.Fatal("fixture: Bocchi should have wanted episodes")
	}
	body := e.page("GET", "/series?status=all&view=cards", nil, 200).Body.String()
	bocchi := cardOf(t, body, "Bocchi the Rock!")
	if want := fmt.Sprintf("missing %d", wantedN); !strings.Contains(bocchi, want) || strings.Count(bocchi, `class="badge`) != 1 {
		t.Errorf("wanted card: want one badge %q in %s", want, bocchi)
	}
	frieren := cardOf(t, body, "Sousou no Frieren")
	if !strings.Contains(frieren, "needs attention") || strings.Contains(frieren, "missing ") || strings.Count(frieren, `class="badge`) != 1 {
		t.Errorf("attention card: want only the attention badge in %s", frieren)
	}
}

var chipRe = regexp.MustCompile(`<a class="chip" href="([^"]*)"( aria-current="[^"]*")?>(?:<svg[^>]*><use[^>]*/></svg>)?([^<]*) <span class="muted">(\d+)</span></a>`)

type chipView struct {
	Href, Current string
	Count         int
}

// chipsOf returns the chips of a series list page by label.
func chipsOf(t *testing.T, body string) map[string]chipView {
	t.Helper()
	out := map[string]chipView{}
	for _, m := range chipRe.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(m[4])
		if err != nil {
			t.Fatal(err)
		}
		out[m[3]] = chipView{Href: html.UnescapeString(m[1]), Current: m[2], Count: n}
	}
	return out
}

// listRows is the number of series a table view of the list shows.
func listRows(body string) int { return strings.Count(body, `aria-label="Select `) }

func TestSeriesListFilterBar(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	body := e.page("GET", "/series", nil, 200).Body.String()
	for _, want := range []string{`<form method="get" action="/series" role="search"`, `<nav class="chips" aria-label="List status">`,
		`<div class="chips" role="group" aria-label="Narrow the list">`, "To follow a new show, search for its title."} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /series: no %q", want)
		}
	}
	if n := strings.Count(body, `class="filterbar"`); n != 1 {
		t.Errorf("%d filter bars", n)
	}
	for _, gone := range []string{`<select name="monitored"`, `type="checkbox" name="wanted"`, ">Filter</button>", "Find shows to follow", "Clear filters"} {
		if strings.Contains(body, gone) {
			t.Errorf("GET /series still has %q", gone)
		}
	}
	if strings.Contains(e.page("GET", "/series?status=watching", nil, 200).Body.String(), "Clear filters") {
		t.Error("status=watching is the default: no Clear filters")
	}

	// Wanted on: its chip removes it, the other chip keeps it.
	body = e.page("GET", "/series?status=all&wanted=1", nil, 200).Body.String()
	chips := chipsOf(t, body)
	w, nm := chips["Has wanted episodes"], chips["Not monitored"]
	if w.Current != ` aria-current="true"` || strings.Contains(w.Href, "wanted") || w.Count != listRows(body) {
		t.Errorf("wanted chip %+v, %d rows", w, listRows(body))
	}
	if nm.Current != "" || !strings.Contains(nm.Href, "monitored=no") || !strings.Contains(nm.Href, "wanted=1") {
		t.Errorf("not monitored chip %+v", nm)
	}
	if !strings.Contains(body, `<a href="/series?view=table">Clear filters</a>`) || !strings.Contains(body, `<input type="hidden" name="wanted" value="1">`) {
		t.Error("wanted=1: no Clear filters link or no hidden wanted input")
	}

	// The count on "Not monitored" is the list with monitored=no.
	if err := e.st.SetSeriesMonitored(t.Context(), 154587, false); err != nil {
		t.Fatal(err)
	}
	nm = chipsOf(t, e.page("GET", "/series?status=all", nil, 200).Body.String())["Not monitored"]
	if rows := listRows(e.page("GET", "/series?status=all&monitored=no", nil, 200).Body.String()); rows != 1 || nm.Count != rows {
		t.Errorf("Not monitored counts %d, monitored=no lists %d", nm.Count, rows)
	}

	// monitored=yes in the URL: an on chip that removes it.
	chips = chipsOf(t, e.page("GET", "/series?status=all&monitored=yes", nil, 200).Body.String())
	if m, ok := chips["Monitored"]; !ok || m.Current != ` aria-current="true"` || strings.Contains(m.Href, "monitored") {
		t.Errorf("Monitored chip %+v", m)
	}
	if _, ok := chipsOf(t, e.page("GET", "/series?status=all", nil, 200).Body.String())["Monitored"]; ok {
		t.Error("a Monitored chip without monitored=yes")
	}
}

// countingMeta counts the catalog searches.
type countingMeta struct {
	*metadatatest.Fake
	searches int
}

func (c *countingMeta) Search(ctx context.Context, q string) ([]metadata.Media, error) {
	c.searches++
	return c.Fake.Search(ctx, q)
}

func TestSeriesListNoMatch(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	meta := &countingMeta{Fake: metadatatest.NewFake(metadatatest.Sample()...)}
	e.srv.o.Syncer.Metadata = []metadata.Provider{meta}
	body := e.page("GET", "/series?q=zzzz", nil, 200).Body.String()
	if !strings.Contains(body, `<div class="empty"><strong>No series match.`) || !strings.Contains(body, ">Clear filters</a>") {
		t.Errorf("no empty state with Clear filters: %s", body)
	}
	find := regexp.MustCompile(`<a href="([^"]*)">Look for "zzzz" among shows to follow</a>`).FindStringSubmatch(body)
	if find == nil || !strings.Contains(find[1], "q=zzzz") || !strings.Contains(find[1], "find=1") {
		t.Errorf("no link to look for the show: %v", find)
	}
	if meta.searches != 0 {
		t.Errorf("%d catalog searches without find=1", meta.searches)
	}
}

// The list status is shown in the chips' words: a completed series reads Completed,
// one on no list "not on the list".
func TestSeriesListStatusWords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if err := e.st.SetSeriesListState(ctx, 154587, "COMPLETED", 28); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetSeriesListState(ctx, 130003, "", 0); err != nil {
		t.Fatal(err)
	}
	body := mainOf(t, e.page("GET", "/series?status=all", nil, 200).Body.String())
	if !strings.Contains(body, `<td class="short" data-label="List">Completed</td>`) || strings.Contains(body, ">COMPLETED<") {
		t.Errorf("series list does not say Completed:\n%s", body)
	}
	detail := mainOf(t, e.page("GET", "/series/154587?tab=details", nil, 200).Body.String())
	if !strings.Contains(detail, "list: Completed, progress 28") {
		t.Errorf("details do not say Completed:\n%s", detail)
	}
	detail = mainOf(t, e.page("GET", "/series/130003?tab=details", nil, 200).Body.String())
	if !strings.Contains(detail, "list: not on the list") {
		t.Errorf("details of a series on no list:\n%s", detail)
	}
}

// A long list comes in pages of seriesPageSize rows; the chips count every series and the
// specials action every special, though only the chosen chip's series are read.
func TestSeriesListPages(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	for i := range 60 {
		format := "TV"
		if i < 3 {
			format = "SPECIAL"
		}
		if err := e.st.UpsertSeries(t.Context(), store.Series{ID: int64(1000 + i), TitleRomaji: fmt.Sprintf("Done %02d", i),
			Format: format, ListStatus: "COMPLETED", UpdatedAt: testNow}); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(body string) int { return strings.Count(body, `name="series" value=`) }

	watching := e.page("GET", "/series", nil, 200).Body.String()
	for _, want := range []string{`Completed <span class="muted">60</span>`, `All <span class="muted">62</span>`,
		`Watching <span class="muted">1</span>`, "Skip specials of 3 series"} {
		if !strings.Contains(watching, want) {
			t.Errorf("watching list lacks %q", want)
		}
	}
	if n := rows(watching); n != 1 || strings.Contains(watching, `aria-label="Pages"`) {
		t.Errorf("watching list: %d rows (want 1) or a pager", n)
	}

	first := e.page("GET", "/series?status=completed", nil, 200).Body.String()
	if n := rows(first); n != seriesPageSize || !strings.Contains(first, "Page 1 of 2") ||
		!strings.Contains(first, `href="/series?page=2&amp;status=completed" rel="next"`) || strings.Contains(first, `rel="prev"`) {
		t.Errorf("first page: %d rows, or its pager is wrong:\n%s", n, mainOf(t, first))
	}
	if !strings.Contains(first, `60 of 62 series`) {
		t.Error("the count above the list is not of every page")
	}
	second := e.page("GET", "/series?status=completed&page=2", nil, 200).Body.String()
	if n := rows(second); n != 10 || !strings.Contains(second, "Page 2 of 2") ||
		!strings.Contains(second, `href="/series?status=completed" rel="prev"`) || strings.Contains(second, `rel="next"`) {
		t.Errorf("second page: %d rows, or its pager is wrong", n)
	}
	if strings.Contains(second, "page=2&amp;status=planning") || !strings.Contains(second, `href="/series?status=planning"`) {
		t.Error("a chip keeps the page")
	}
	if past := e.page("GET", "/series?status=completed&page=9", nil, 200).Body.String(); !strings.Contains(past, "Page 2 of 2") {
		t.Error("a page past the end does not show the last")
	}
	e.page("GET", "/series?status=completed&page=x", nil, 400)
	// The search applies before the pages: a title of the second page is found on the first.
	if q := e.page("GET", "/series?q=done+59", nil, 200).Body.String(); rows(q) != 1 || !strings.Contains(q, "Done 59") {
		t.Error("the search does not cover every page")
	}
}

// The list computes only the series of the chosen chip. A COMPLETED series whose
// stored gate overrides name an unknown gate fails the wanted calculation of any request that
// computes it, so the Watching list answers only when it leaves that series alone.
func TestSeriesListComputesOnlyTheChosenStatus(t *testing.T) {
	t.Parallel()
	e := listEnv(t)
	ctx := t.Context()
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 999, TitleRomaji: "Broken", ListStatus: "COMPLETED", UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetSeriesGates(ctx, 999, []byte(`{"no_such_gate": true}`)); err != nil {
		t.Fatal(err)
	}
	// The probe: a list that computes the broken series fails (page fails the test otherwise).
	e.page("GET", "/series?status=completed", nil, 500)
	for _, path := range []string{"/series", "/series?status=planning"} {
		body := e.page("GET", path, nil, 200).Body.String()
		if !strings.Contains(body, `Completed <span class="muted">1</span>`) {
			t.Errorf("%s: the Completed chip does not count the series it did not read", path)
		}
	}
}
