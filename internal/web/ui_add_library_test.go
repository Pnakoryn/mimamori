// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
)

func TestAddLibraryFolderUI(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	e.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	e.cfg.LibraryRoot = t.TempDir()
	if err := os.Mkdir(filepath.Join(e.cfg.LibraryRoot, "Frieren"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// newEnv seeds a monitored Frieren without an external ID; drop it so the add creates the series.
	if err := e.st.DeleteSeries(ctx, 154587); err != nil {
		t.Fatal(err)
	}

	body := e.page("GET", "/folders?path=Frieren", nil, 200).Body.String()
	if !strings.Contains(body, `value="Frieren"`) || strings.Contains(body, `action="/folders/add-library"`) {
		t.Errorf("prefill page: %s", body)
	}
	body = e.page("GET", "/folders?path=Frieren&q=frieren", nil, 200).Body.String()
	if !strings.Contains(body, `action="/folders/add-library"`) || !strings.Contains(body, `value="154587"`) {
		t.Errorf("search page: %s", body)
	}

	for _, bad := range []url.Values{
		{"folder": {"  "}, "anilist_id": {"154587"}},
		{"folder": {"Frieren"}, "anilist_id": {"0"}},
		{"folder": {"Frieren"}, "anilist_id": {"-1"}},
		{"folder": {"Frieren"}, "anilist_id": {"x"}},
		{"folder": {"Frieren"}, "anilist_id": {""}},
	} {
		e.page("POST", "/folders/add-library", bad, 400)
	}
	if _, err := e.st.SeriesOfExternalID(ctx, "anilist", "154587"); err == nil {
		t.Fatal("a refused request created a series")
	}

	form := url.Values{"folder": {"Frieren"}, "anilist_id": {"154587"}}
	rec := e.page("POST", "/folders/add-library", form, 303)
	id, err := e.st.SeriesOfExternalID(ctx, "anilist", "154587")
	if err != nil {
		t.Fatal(err)
	}
	sr, err := e.st.GetSeries(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/series/"+itoa(id)+"?") && !strings.HasPrefix(loc, "/series/"+itoa(id)+"#folder") {
		t.Errorf("location %q", loc)
	}
	if !strings.Contains(loc, "#folder") {
		t.Errorf("location %q has no #folder", loc)
	}
	if sr.Monitored {
		t.Errorf("library-only series is monitored: %+v", sr)
	}
	if sr.FolderPath == nil || *sr.FolderPath != "Frieren" || !sr.FolderLocked {
		t.Errorf("folder %v locked %v", sr.FolderPath, sr.FolderLocked)
	}
	for _, l := range e.srv.o.Syncer.Lists {
		ents, err := l.Provider.List(ctx, []animelist.Status{})
		if err != nil || len(ents) != 0 {
			t.Errorf("list has %d entries (err %v)", len(ents), err)
		}
	}

	rec = e.page("POST", "/folders/add-library", form, 303)
	if !strings.HasPrefix(rec.Header().Get("Location"), "/series/"+itoa(id)) {
		t.Errorf("repeat location %q", rec.Header().Get("Location"))
	}

	e.srv.o.Syncer = nil
	body = e.page("GET", "/folders?path=Frieren", nil, 200).Body.String()
	if !strings.Contains(body, `href="/settings"`) || strings.Contains(body, `action="/folders"`) {
		t.Errorf("no-syncer page: %s", body)
	}
}
