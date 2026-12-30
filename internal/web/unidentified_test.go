// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

type unidentifiedPage struct {
	Items []struct {
		Name     string `json:"name"`
		Season   int    `json:"season"`
		Count    int    `json:"count"`
		Releases []struct {
			InfoHash string `json:"infohash"`
			Title    string `json:"title"`
		} `json:"releases"`
		Candidates []struct {
			SeriesID   int64   `json:"series_id"`
			Title      string  `json:"title"`
			Confidence float64 `json:"confidence"`
		} `json:"candidates"`
	} `json:"items"`
	Total      int    `json:"total"`
	NextCursor string `json:"next_cursor"`
}

func (p unidentifiedPage) names() []string {
	var out []string
	for _, i := range p.Items {
		out = append(out, i.Name)
	}
	return out
}

// seedReleases stores releases as a source does, none tied to a series.
func seedReleases(t *testing.T, st *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	for hash, title := range titles {
		if err := st.UpsertRelease(context.Background(), store.Release{InfoHash: hash, Source: "nyaa", Title: title}, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMCPListUnidentifiedAndFix(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	h := func(c string) string { return strings.Repeat(c, 40) }
	seedReleases(t, a.st, testNow.Add(-time.Hour), map[string]string{
		h("a"): "[Foo] Lonely Guitar Girl - 05 (1080p).mkv",
		h("b"): "[Foo] Lonely Guitar Girl - 06 (1080p).mkv",
		h("c"): "[Foo] Lonely Guitar Girl S2 - 01 (1080p).mkv",
		h("d"): "[Bar] Elf Mage Journey - 03 (1080p).mkv",
		h("e"): "[SubsPlease] Bocchi the Rock! - 03 (1080p).mkv", // stored before the show was known
		h("f"): "[Baz] Bocchi the Rok - 04 (1080p).mkv",
	})
	seedReleases(t, a.st, testNow.Add(-72*time.Hour), map[string]string{h("9"): "[Old] Long Gone Show - 01 (1080p).mkv"})
	reader, agent := a.readSession(), a.session("agent")

	list := func() unidentifiedPage {
		t.Helper()
		var p unidentifiedPage
		res := call(t, reader, "list_unidentified", nil, &p)
		if strings.Contains(text(res), "Guitar") {
			t.Errorf("an uploader's name is in the text: %s", text(res))
		}
		return p
	}
	p := list()
	if p.Total != 4 || slices.Contains(p.names(), "Bocchi the Rock!") || slices.Contains(p.names(), "Long Gone Show") {
		t.Fatalf("names %v (total %d)", p.names(), p.Total)
	}
	// The best guess comes first and names the show it resembles.
	if f := p.Items[0]; f.Name != "Bocchi the Rok" || len(f.Candidates) == 0 || f.Candidates[0].SeriesID != 130003 ||
		f.Candidates[0].Title == "" || f.Candidates[0].Confidence < minGuess {
		t.Errorf("first name: %+v", f)
	}
	// Two episodes are one name, another season is another.
	seasons := map[int]int{}
	for _, i := range p.Items {
		if i.Name == "Lonely Guitar Girl" {
			seasons[i.Season] = i.Count
		}
	}
	if seasons[0] != 2 || seasons[2] != 1 {
		t.Errorf("releases by season of the grouped name: %v", seasons)
	}
	var p1 unidentifiedPage
	call(t, reader, "list_unidentified", map[string]any{"limit": 1}, &p1)
	if len(p1.Items) != 1 || p1.NextCursor == "" || p1.Total != 4 {
		t.Errorf("page 1: %+v", p1)
	}

	// The page shows the same names.
	body := mainOf(t, a.page("GET", "/diagnostics/unidentified", nil, http.StatusOK).Body.String())
	for _, w := range []string{"Lonely Guitar Girl", "Elf Mage Journey", "/series/130003", "/releases/pin?infohash=" + h("d")} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q", w)
		}
	}

	// One release: only that one is recognised.
	var fx mcpFixOut
	res := call(t, agent, "fix_match", map[string]any{"series_id": 154587, "problem": "unidentified", "infohash": h("d")}, &fx)
	if !fx.Done || !strings.Contains(text(res), "plan_download") {
		t.Errorf("fix unidentified: %+v %s", fx, text(res))
	}
	// A title: every release that uses it, later ones too.
	call(t, agent, "fix_match", map[string]any{"series_id": 130003, "problem": "name", "title": "Lonely Guitar Girl"}, &fx)
	got := list().names()
	if slices.Contains(got, "Elf Mage Journey") {
		t.Errorf("a pinned release is still listed: %v", got)
	}
	for _, i := range list().Items {
		if i.Name == "Lonely Guitar Girl" && i.Season == 0 {
			t.Errorf("a taught title is still listed: %+v", i)
		}
	}

	for _, bad := range []map[string]any{
		{"series_id": 130003, "problem": "unidentified"},
		{"series_id": 130003, "problem": "unidentified", "infohash": "nonsense"},
		{"series_id": 999999, "problem": "unidentified", "infohash": h("f")},
		{"series_id": 130003, "problem": "unidentified", "infohash": h("f"), "prefix": "Bocchi"},
	} {
		if res := call(t, agent, "fix_match", bad, nil); !res.IsError {
			t.Errorf("fix_match %v was accepted", bad)
		}
	}
	if slices.Contains(toolNames(t, reader), "fix_match") {
		t.Error("a read token sees fix_match")
	}
}
