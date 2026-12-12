// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

type reorganiseOut struct {
	PreviewID string `json:"preview_id"`
	Moves     []struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"moves"`
	Skipped []struct {
		From   string `json:"from"`
		Reason string `json:"reason"`
	} `json:"skipped"`
	Applied bool `json:"applied"`
	Done    int  `json:"done"`
}

// layoutFile puts an episode file of Bocchi (130003) on disk and into local_files.
func (a *actEnv) layoutFile(rel string, ep float64) {
	a.t.Helper()
	abs := filepath.Join(a.cfg.LibraryRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("x"), 0o644); err != nil {
		a.t.Fatal(err)
	}
	id := int64(130003)
	if err := a.st.UpsertLocalFile(context.Background(), store.LocalFile{Path: rel, SeriesID: &id, Size: 1, MTime: testNow,
		EpFrom: &ep, Group: "Grp", Resolution: "1080p", Version: 1, ParsedJSON: `{"season":1}`,
		Status: store.FilePresent, ScannedAt: testNow}); err != nil {
		a.t.Fatal(err)
	}
}

func (a *actEnv) setMapping(args map[string]any) {
	a.t.Helper()
	args["series_id"] = 130003
	call(a.t, a.session("agent"), "set_show_mapping", args, nil)
}

func TestMCPLayoutScopes(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	reader := a.readSession()
	names := toolNames(t, reader)
	if !slices.Contains(names, "show_layout") || slices.Contains(names, "set_show_mapping") || slices.Contains(names, "reorganise") {
		t.Errorf("read tools: %v", names)
	}
	for _, tool := range []string{"set_show_mapping", "reorganise"} {
		if res, err := reader.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"series_id": 130003}}); err == nil && !res.IsError {
			t.Errorf("a read token called %s", tool)
		}
	}
	names = toolNames(t, a.session("agent"))
	for _, n := range []string{"show_layout", "set_show_mapping", "reorganise"} {
		if !slices.Contains(names, n) {
			t.Errorf("act token lacks %s", n)
		}
	}
}

func TestMCPSetShowMappingErrors(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	cs := a.session("agent")
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"series_id": 130003, "show_title": "  ", "season": 1}, "show_title is required"},
		{map[string]any{"series_id": 130003, "show_title": "X", "season": -1}, "season must be 0"},
		{map[string]any{"series_id": 130003, "show_title": "X", "season": 100}, "season must be 0"},
		{map[string]any{"series_id": 999, "show_title": "X", "season": 1}, "not found"},
	} {
		res := call(t, cs, "set_show_mapping", c.args, nil)
		if !res.IsError || !strings.Contains(text(res), c.want) {
			t.Errorf("%v: %v %q, want %q", c.args, res.IsError, text(res), c.want)
		}
	}
	var out struct {
		Mapping struct {
			ShowTitle string `json:"show_title"`
			Season    *int   `json:"season"`
			Offset    int    `json:"episode_offset"`
			Source    string `json:"source"`
		} `json:"mapping"`
	}
	call(t, cs, "set_show_mapping", map[string]any{"series_id": 130003, "show_title": "Bocchi: The Rock", "season": 2, "episode_offset": -12}, &out)
	sr, err := a.st.GetSeries(context.Background(), 130003)
	if err != nil {
		t.Fatal(err)
	}
	m := sr.ShowMapping
	if m.Title != "Bocchi The Rock" || m.Season == nil || *m.Season != 2 || m.EpOffset != -12 || m.Source != store.ShowSourceManual {
		t.Errorf("stored %+v", m)
	}
	call(t, cs, "set_show_mapping", map[string]any{"series_id": 130003, "reset": true}, &out)
	if sr, _ = a.st.GetSeries(context.Background(), 130003); sr.ShowMapping.Source == store.ShowSourceManual {
		t.Errorf("still manual after reset: %+v", sr.ShowMapping)
	}
}

func TestMCPReorganise(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	cs, other := a.session("agent"), a.session("other")
	files, _ := a.st.ListLocalFilesBySeries(context.Background(), 130003)
	for _, f := range files { // the seed's files are not on disk
		if err := a.st.DeleteLocalFile(context.Background(), f.Path); err != nil {
			t.Fatal(err)
		}
	}
	a.layoutFile("Bocchi/ep03.mkv", 3)
	a.setMapping(map[string]any{"show_title": "Bocchi", "season": 1})

	// The layout is off.
	res := call(t, cs, "reorganise", map[string]any{"series_ids": []int64{130003}}, nil)
	if !res.IsError || !strings.Contains(text(res), `organise.layout is off; set it to "jellyfin" first`) {
		t.Fatalf("layout off: %q", text(res))
	}
	a.cfg.Organise.Layout = config.LayoutJellyfin

	var lay struct {
		Series []struct {
			SeriesID int64 `json:"series_id"`
			Mapping  struct {
				ShowTitle string `json:"show_title"`
				Source    string `json:"source"`
			} `json:"mapping"`
			Files []struct {
				Path    string `json:"path"`
				Episode string `json:"episode"`
				Target  string `json:"target"`
			} `json:"files"`
		} `json:"series"`
	}
	call(t, a.readSession(), "show_layout", map[string]any{"series_id": 130003}, &lay)
	var got *struct {
		Path    string `json:"path"`
		Episode string `json:"episode"`
		Target  string `json:"target"`
	}
	for i, s := range lay.Series {
		if s.SeriesID == 130003 && len(s.Files) == 1 {
			got = &lay.Series[i].Files[0]
			if s.Mapping.ShowTitle != "Bocchi" || s.Mapping.Source != "manual" {
				t.Errorf("mapping %+v", s.Mapping)
			}
		}
	}
	if got == nil || got.Episode != "3" || !strings.HasSuffix(got.Target, "Bocchi - S01E03 [Grp][1080p].mkv") {
		t.Fatalf("show_layout: %+v", lay)
	}

	var p reorganiseOut
	call(t, cs, "reorganise", map[string]any{"series_ids": []int64{130003}}, &p)
	if p.PreviewID == "" || len(p.Moves) != 1 || p.Applied {
		t.Fatalf("preview: %+v", p)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.LibraryRoot, "Bocchi/ep03.mkv")); err != nil {
		t.Fatal("the preview moved a file")
	}
	// Another token cannot apply it.
	if res := call(t, other, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil); !res.IsError {
		t.Error("another token applied the preview")
	}
	// Dry run refuses to apply, moves nothing and keeps the preview.
	a.cfg.Mode = config.ModeDryRun
	if res := call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil); !res.IsError || !strings.Contains(text(res), "dry run") {
		t.Fatalf("dry run apply: %q", text(res))
	}
	if _, err := os.Stat(filepath.Join(a.cfg.LibraryRoot, "Bocchi/ep03.mkv")); err != nil {
		t.Fatal("dry run moved a file")
	}
	a.cfg.Mode = config.ModeAuto
	var done reorganiseOut
	call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, &done)
	if !done.Applied || done.Done != 1 {
		t.Fatalf("apply: %+v", done)
	}
	to := filepath.Join(a.cfg.LibraryRoot, filepath.FromSlash(p.Moves[0].To))
	if _, err := os.Stat(to); err != nil {
		t.Errorf("target missing: %v", err)
	}
	if res := call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil); !res.IsError {
		t.Error("a preview was used twice")
	}
	rows, err := a.st.ListLocalFilesBySeries(context.Background(), 130003)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != p.Moves[0].To {
		t.Errorf("local_files after apply: %+v", rows)
	}

	// An expired preview.
	a.layoutFile("Bocchi/ep04.mkv", 4)
	call(t, cs, "reorganise", map[string]any{"series_ids": []int64{130003}}, &p)
	a.srv.now = func() time.Time { return testNow.Add(16 * time.Minute) }
	if res := call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil); !res.IsError {
		t.Error("an expired preview was applied")
	}
	a.srv.now = func() time.Time { return testNow }

	// A file that changed on disk after the preview, the plan unchanged.
	call(t, cs, "reorganise", map[string]any{"series_ids": []int64{130003}}, &p)
	if err := os.WriteFile(filepath.Join(a.cfg.LibraryRoot, "Bocchi", "ep04.mkv"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil)
	if !res.IsError || !strings.Contains(text(res), "the library changed since the preview; preview again") {
		t.Errorf("changed file: %q", text(res))
	}
	if _, err := os.Stat(filepath.Join(a.cfg.LibraryRoot, "Bocchi", "ep04.mkv")); err != nil {
		t.Error("a refused apply moved the file")
	}

	// A file that appeared after the preview.
	call(t, cs, "reorganise", map[string]any{"series_ids": []int64{130003}}, &p)
	a.layoutFile("Bocchi/ep05.mkv", 5)
	res = call(t, cs, "reorganise", map[string]any{"preview_id": p.PreviewID}, nil)
	if !res.IsError || !strings.Contains(text(res), "the library changed since the preview; preview again") {
		t.Errorf("changed library: %q", text(res))
	}
}
