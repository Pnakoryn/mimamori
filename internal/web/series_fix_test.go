// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// The series page has three tabs: the overview shows the episodes, what happens next and the
// download choice; settings the actions and editors; details the IDs and decisions.
func TestSeriesPageDefaultTier(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	has := func(path string, want, not []string) {
		t.Helper()
		body := e.page("GET", path, nil, 200).Body.String()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q", path, w)
			}
		}
		for _, w := range not {
			if strings.Contains(body, w) {
				t.Errorf("%s: unexpected %q", path, w)
			}
		}
	}
	nav := `<nav class="subnav" aria-label="Series sections">`
	has("/series/130003", []string{nav, `id="episodes"`, "<strong>Next:</strong>", `id="download"`, "downloaded", `aria-current="page">Overview`},
		[]string{`id="gates"`, `id="aliases"`, `id="ids"`, `id="ignore"`})
	has("/series/130003?tab=bogus", []string{`id="episodes"`, `aria-current="page">Overview`}, []string{`id="gates"`})
	has("/series/130003?tab=settings", []string{`aria-current="page">Settings`, "Fix the match", `id="ignore"`, `id="actions"`,
		`id="folder"`, `id="aliases"`, "Add alias"}, []string{`id="episodes"`, `id="ids"`, `id="gates"`, `id="pins"`})
	has("/series/130003?tab=details", []string{`aria-current="page">Details`, `id="ids"`, `id="decisions"`, `<details id="engine">`, `id="gates"`, `id="pins"`},
		[]string{`id="episodes"`})
}

// A tab with something for the user carries a dot: Settings while the folder is unmapped.
func TestSeriesTabDots(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	dot := `<span class="dot" role="img" aria-label="needs attention"></span>`
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); !strings.Contains(body, "Settings "+dot) {
		t.Error("no dot on Settings of an unmapped series")
	}
	folder := "Bocchi the Rock!"
	if err := e.st.SetSeriesFolder(context.Background(), 130003, &folder, true); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(body, dot) {
		t.Error("dot on a mapped series")
	}
}

// The guided "Fix the match" flow: each kind of fix reuses the operation of the editor it replaces.
func TestGuidedFixMatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	ctx := context.Background()
	e.cfg.LibraryRoot = t.TempDir()
	post := func(id string, v url.Values) string {
		t.Helper()
		return e.page("POST", "/series/"+id+"/fix", v, 303).Header().Get("Location")
	}

	page := e.page("GET", "/series/154587/fix", nil, 200).Body.String()
	for _, want := range []string{"Fix the match", "Frieren (2023) (best guess)", `value="folder"`, `value="name"`, `value="release"`} {
		if !strings.Contains(page, want) {
			t.Errorf("fix page: missing %q", want)
		}
	}

	// Folder: locked to the series; a path escape is refused on the fix page.
	if loc := post("154587", url.Values{"problem": {"folder"}, "action": {"map"}, "folder": {"Frieren (2023)"}}); !strings.HasPrefix(loc, "/series/154587?") || !strings.Contains(loc, "msg=") {
		t.Errorf("folder redirect %q", loc)
	}
	sr, _ := e.st.GetSeries(ctx, 154587)
	if sr.FolderPath == nil || *sr.FolderPath != "Frieren (2023)" || !sr.FolderLocked {
		t.Errorf("folder %v locked %v", sr.FolderPath, sr.FolderLocked)
	}
	refuse := func(id string, v url.Values) {
		t.Helper()
		e.page("POST", "/series/"+id+"/fix", v, 200)
	}
	refuse("154587", url.Values{"problem": {"folder"}, "action": {"map"}, "custom": {"../x"}})
	post("154587", url.Values{"problem": {"folder"}, "action": {"clear"}})
	if sr, _ = e.st.GetSeries(ctx, 154587); sr.FolderPath != nil {
		t.Errorf("folder not cleared: %v", *sr.FolderPath)
	}

	// Name: becomes an alias; junk is refused.
	if loc := post("130003", url.Values{"problem": {"name"}, "title": {"Bocchi"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("alias redirect %q", loc)
	}
	if as, _ := e.srv.ed.ListAliases(ctx, 130003); len(as) != 1 || as[0] != "Bocchi" {
		t.Errorf("aliases %v", as)
	}
	refuse("130003", url.Values{"problem": {"name"}, "title": {"!!!"}})

	// Release: the prefix is pinned to the other show, not to this one.
	if loc := post("130003", url.Values{"problem": {"release"}, "key": {"[Grp] Frieren"}, "series": {"154587"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("pin redirect %q", loc)
	}
	pins, _ := e.st.ListPins(ctx)
	if len(pins) != 1 || pins[0].SeriesID != 154587 || pins[0].Kind != store.PinPrefix {
		t.Errorf("pins %+v", pins)
	}
	for _, v := range []url.Values{
		{"problem": {"release"}, "key": {"[Grp] x"}, "series": {"130003"}}, // the same show
		{"problem": {"release"}, "key": {"[Grp] x"}, "series": {"999"}},    // unknown
		{"problem": {"release"}, "key": {"[Grp] x"}},                       // none chosen
		{"problem": {"other"}},
	} {
		refuse("130003", v)
	}
	if pins, _ = e.st.ListPins(ctx); len(pins) != 1 {
		t.Errorf("refused fixes changed pins: %+v", pins)
	}
	e.page("GET", "/series/999/fix", nil, 404)
}

// A form returns to the tab that holds it.
func TestSeriesFormsReturnToTheirTab(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	if loc := e.page("POST", "/series/130003/gates", url.Values{"action": {"clear"}}, 303).Header().Get("Location"); !strings.Contains(loc, "tab=details") {
		t.Errorf("gates form redirects to %q", loc)
	}
	if loc := e.page("POST", "/series/130003/gates", url.Values{"choice": {"nothing"}}, 303).Header().Get("Location"); strings.Contains(loc, "tab=") {
		t.Errorf("download choice redirects to %q", loc)
	}
}

// The download choice sits below the episode list at every width, not beside it.
func TestSeriesDownloadBelowEpisodes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series/154587", nil, 200).Body.String()
	ep, dl := strings.Index(body, `id="episodes"`), strings.Index(body, `id="download"`)
	if ep < 0 || dl < ep {
		t.Errorf("episodes at %d, download at %d: want download after episodes", ep, dl)
	}
	if strings.Contains(body, `class="`+"split"+`"`) {
		t.Error("the split wrapper is back")
	}
}
