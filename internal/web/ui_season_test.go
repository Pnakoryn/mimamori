// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func seasonEntry(id, title, prequel string) metadata.SeasonEntry {
	m := metadata.Media{ID: provider.ExternalID{Namespace: provider.NSAniList, ID: id},
		Titles: []metadata.Title{{Text: title, Kind: metadata.TitleRomaji}}, Format: metadata.FormatTV, Episodes: 12}
	if prequel != "" {
		m.Relations = []metadata.Relation{{Type: metadata.RelationPrequel,
			Target: provider.ExternalID{Namespace: provider.NSAniList, ID: prequel}}}
	}
	return metadata.SeasonEntry{Media: m, Start: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)}
}

// seasonEnv has a lister with a sequel of Bocchi, an entry that is Frieren (on the list) and a plain one.
func seasonEnv(t *testing.T, l *metadatatest.FakeSeason) *env {
	t.Helper()
	e := followEnv(t, "anilist")
	ctx := context.Background()
	if err := e.st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: "9001", SeriesID: 130003, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: "7001", SeriesID: 154587, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 130003, TitleRomaji: "Bocchi", ListStatus: "COMPLETED"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 154587, TitleRomaji: "Frieren", ListStatus: "PLANNING"}); err != nil {
		t.Fatal(err)
	}
	if l != nil {
		e.srv.o.Syncer.Metadata = []metadata.Provider{l}
	}
	return e
}

func TestSeasonPage(t *testing.T) {
	t.Parallel()
	l := &metadatatest.FakeSeason{Entries: []metadata.SeasonEntry{
		seasonEntry("5001", "Bocchi 2", "9001"), seasonEntry("7001", "Frieren Again", ""), seasonEntry("6001", "Plain Show", "")}}
	e := seasonEnv(t, l)

	// The default is the season after the current one (testNow is in fall 2026).
	body := e.page("GET", "/season", nil, 200).Body.String()
	for _, want := range []string{"<h1>Winter 2027</h1>", "Fall 2026", "Spring 2027"} {
		if !strings.Contains(body, want) {
			t.Errorf("default page lacks %q", want)
		}
	}

	body = e.page("GET", "/season?s=2027-winter", nil, 200).Body.String()
	for _, want := range []string{"<h1>Winter 2027</h1>", `href="/season?s=2026-fall"`, `href="/season?s=2027-spring"`,
		"New seasons of shows you watched", "Sequel to Bocchi", "Everything else", "2 Jan 2027", "12 episodes",
		`href="/series/154587"`, "on your list", `href="https://anilist.co/anime/6001" rel="noreferrer noopener"`,
		`name="id" value="6001"`, `name="back" value="/season?s=2027-winter"`, "From AniList, updated"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	sequels, others, _ := strings.Cut(body, "Everything else")
	if !strings.Contains(sequels, "Bocchi 2") || strings.Contains(sequels, "Plain Show") {
		t.Error("the sequel is not alone in the first section")
	}
	if !strings.Contains(others, "Plain Show") || strings.Contains(others, "Bocchi 2") {
		t.Error("the other entries are in the wrong section")
	}
	if strings.Contains(others, `name="id" value="7001"`) || !strings.Contains(others, `name="id" value="6001"`) {
		t.Error("on-list entry has a Follow form, or the other one lacks it")
	}
	_, nav, _ := strings.Cut(body, `aria-label="Main"`)
	nav, _, _ = strings.Cut(nav, "</nav>")
	if !strings.Contains(nav, `<a href="/season" aria-current="page">Season</a>`) {
		t.Errorf("nav: %s", nav)
	}
}

func TestSeasonBadParam(t *testing.T) {
	t.Parallel()
	e := seasonEnv(t, &metadatatest.FakeSeason{})
	body := e.page("GET", "/season?s=x", nil, 200).Body.String()
	if !strings.Contains(body, "Unknown season &#34;x&#34;: use the form 2027-winter") || !strings.Contains(body, "<h1>Winter 2027</h1>") {
		t.Errorf("no notice or default season: %s", mainOf(t, body))
	}
}

func TestSeasonListerFails(t *testing.T) {
	t.Parallel()
	e := seasonEnv(t, &metadatatest.FakeSeason{Err: errors.New("boom")})
	body := e.page("GET", "/season", nil, 200).Body.String()
	if !strings.Contains(body, "AniList could not be reached: boom. Try again later.") || strings.Contains(body, "Everything else") {
		t.Errorf("body: %s", mainOf(t, body))
	}
}

func TestSeasonNoLister(t *testing.T) {
	t.Parallel()
	e := seasonEnv(t, nil)
	body := e.page("GET", "/season", nil, 200).Body.String()
	if !strings.Contains(body, "Connect AniList in Settings, Lists to see the season.") || !strings.Contains(body, `href="/settings/lists"`) {
		t.Errorf("body: %s", mainOf(t, body))
	}
}

func TestSeasonFollowReturns(t *testing.T) {
	t.Parallel()
	e := seasonEnv(t, &metadatatest.FakeSeason{})
	e.srv.o.Syncer.Metadata = append(e.srv.o.Syncer.Metadata, metadatatest.NewFake(metadatatest.Sample()...))
	rec := e.page("POST", "/follow", url.Values{"namespace": {"anilist"}, "id": {"154587"}, "back": {"/season?s=2027-winter"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/season?") || !strings.Contains(loc, "s=2027-winter") {
		t.Errorf("redirect %q", loc)
	}
	rec = e.page("POST", "/follow", url.Values{"namespace": {"anilist"}, "id": {"154587"}, "back": {"//evil.example"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/series/") {
		t.Errorf("redirect %q", loc)
	}
}
