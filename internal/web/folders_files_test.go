// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// filesEnv stores unknown files outside any folder row: a.mkv guesses Bocchi (130003) with
// episode 3, b.mkv has the same guess and no episode, c.mkv has no guess.
func filesEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	guess := int64(130003)
	for _, f := range []store.LocalFile{
		{Path: "a.mkv", ParsedJSON: `{"episodes":["3","3"]}`, Suggestion: &guess},
		{Path: "b.mkv", ParsedJSON: "{}", Suggestion: &guess},
		{Path: "c.mkv", ParsedJSON: `{"episodes":["3","4"]}`},
	} {
		f.Version, f.Status, f.ScannedAt, f.MTime = 1, store.FileUnknown, testNow, testNow
		if err := e.st.UpsertLocalFile(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestUnrecognisedFilesInlineActions(t *testing.T) {
	t.Parallel()
	e := filesEnv(t)
	main := mainOf(t, e.page("GET", "/folders", nil, http.StatusOK).Body.String())
	for _, w := range []string{`action="/folders/files"`, `value="guess:0"`, `name="ep:0" value="3"`, `name="ep:2" value="3-4"`,
		`value="extra:1"`, `value="ignore:2"`, `value="guess-selected"`, `value="extra-selected"`} {
		if !strings.Contains(main, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Contains(main, `value="guess:2"`) {
		t.Error("a row without a guess offers Use the guess")
	}

	loc := e.post("/folders/files", url.Values{"action": {"guess:0"}, "file:0": {"a.mkv"}, "ep:0": {"3"}})
	if !strings.Contains(loc, "Saved+1+file") {
		t.Errorf("flash: %s", loc)
	}
	ov, err := e.st.ListFileOverrides(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o := ov["a.mkv"]; o.Kind != store.OverrideEpisode || o.SeriesID != 130003 || o.EpFrom != 3 || o.EpTo != 3 {
		t.Errorf("override %+v", o)
	}
}

func TestUnrecognisedFilesBulk(t *testing.T) {
	t.Parallel()
	e := filesEnv(t)
	e.post("/folders/files", url.Values{"action": {"extra-selected"}, "path": {"a.mkv", "c.mkv"}})
	ov, _ := e.st.ListFileOverrides(context.Background())
	if len(ov) != 2 || ov["a.mkv"].Kind != store.OverrideExtra || ov["c.mkv"].Kind != store.OverrideExtra {
		t.Errorf("overrides %+v", ov)
	}

	// An empty episode, a missing guess and an unknown path are skipped, the valid row is saved.
	loc := e.post("/folders/files", url.Values{"action": {"guess-selected"}, "path": {"a.mkv", "b.mkv", "c.mkv", "gone.mkv"},
		"file:0": {"a.mkv"}, "ep:0": {"4-5"}, "file:1": {"b.mkv"}, "ep:1": {""}, "file:2": {"c.mkv"}, "ep:2": {"3"}})
	u, _ := url.Parse(loc)
	msg := u.Query().Get("msg")
	for _, w := range []string{"Saved 1 file(s)", "3 skipped", "no valid episode (1: b.mkv)", "no guess in the library (1: c.mkv)", "not in the list any more (1: gone.mkv)"} {
		if !strings.Contains(msg, w) {
			t.Errorf("flash lacks %q: %s", w, msg)
		}
	}
	ov, _ = e.st.ListFileOverrides(context.Background())
	if o := ov["a.mkv"]; o.Kind != store.OverrideEpisode || o.EpFrom != 4 || o.EpTo != 5 {
		t.Errorf("a.mkv %+v", o)
	}
	if ov["b.mkv"].Path != "" {
		t.Error("b.mkv saved")
	}
}

func TestParseEpisodeInputRejectsNonFinite(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"NaN", "Inf", "+Inf", "3-NaN", "3-Inf", "0", "-", "4-3"} {
		if from, to, err := parseEpisodeInput(s); err == nil {
			t.Errorf("%q accepted: %g-%g", s, from, to)
		}
	}
	if from, to, err := parseEpisodeInput("3-4"); err != nil || from != 3 || to != 4 {
		t.Errorf("3-4: %g %g %v", from, to, err)
	}
}

func TestUnrecognisedFilesNothingSaved(t *testing.T) {
	t.Parallel()
	e := filesEnv(t)
	loc := e.post("/folders/files", url.Values{"action": {"guess:1"}, "file:1": {"b.mkv"}, "ep:1": {""}})
	if !strings.Contains(loc, "err=") || !strings.Contains(loc, "no+valid+episode") {
		t.Errorf("location %s", loc)
	}
	e.page("POST", "/folders/files", url.Values{"action": {"bogus"}}, http.StatusBadRequest)
}
