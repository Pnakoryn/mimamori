// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/store"
)

type (
	unmatchedItem struct {
		Kind       string `json:"kind"`
		Path       string `json:"path"`
		Hint       string `json:"hint"`
		Files      []string
		Suggestion *struct {
			SeriesID int64 `json:"series_id"`
		} `json:"suggestion"`
		Candidates []struct {
			SeriesID int64 `json:"series_id"`
		} `json:"candidates"`
		Notes        string  `json:"notes"`
		Confidence   float64 `json:"confidence"`
		FolderSeries *struct {
			SeriesID int64 `json:"series_id"`
		} `json:"folder_series"`
	}
	unmatchedPage struct {
		Items      []unmatchedItem `json:"items"`
		Total      int             `json:"total"`
		NextCursor string          `json:"next_cursor"`
	}
	addLibraryOut struct {
		SeriesID int64 `json:"series_id"`
		Added    bool  `json:"added"`
	}
)

func (a *actEnv) readSession() *mcp.ClientSession {
	a.t.Helper()
	tok, hash, err := GenerateToken()
	if err != nil {
		a.t.Fatal(err)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), "reader", hash, store.ScopeRead, testNow); err != nil {
		a.t.Fatal(err)
	}
	cs, err := httpClientSession(a.t, a.ts.URL, tok)
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestMCPListUnmatched(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	ctx := context.Background()
	for _, f := range []store.LibraryFolder{
		{Path: "Mystery", Method: store.FolderNone, ScannedAt: testNow},
		{Path: "Zeta", Method: store.FolderNone, Confidence: 0.6, Candidates: []int64{130003}, Notes: "two shows fit", ScannedAt: testNow},
	} {
		if err := a.st.UpsertLibraryFolder(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	sugg := int64(130003)
	for _, f := range []store.LocalFile{
		{Path: "Mystery/b.mkv", Status: store.FileUnknown},
		{Path: "Mystery/a.mkv", Status: store.FileUnknown},
		{Path: "Loose/x.mkv", Status: store.FileUnknown, Reason: "no folder", Suggestion: &sugg, FolderSeriesID: &sugg},
	} {
		f.Version, f.ScannedAt, f.MTime, f.ParsedJSON = 1, testNow, testNow, "{}"
		if err := a.st.UpsertLocalFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	reader := a.readSession()
	auditBefore, _ := a.st.ListAudit(ctx, store.AuditFilter{})
	runsBefore, _ := a.st.ListRuns(ctx, 0)

	var p unmatchedPage
	res := call(t, reader, "list_unmatched", nil, &p)
	if p.Total != 3 || len(p.Items) != 3 {
		t.Fatalf("all: %+v", p)
	}
	// Folders first, then files; a file inside an unmapped folder is not an entry of its own.
	want := []struct{ kind, path string }{{"folder", "Mystery"}, {"folder", "Zeta"}, {"file", "Loose/x.mkv"}}
	for i, w := range want {
		if p.Items[i].Kind != w.kind || p.Items[i].Path != w.path {
			t.Errorf("item %d: %+v, want %v", i, p.Items[i], w)
		}
	}
	if got := strings.Join(p.Items[0].Files, ","); got != "a.mkv,b.mkv" || p.Items[0].Hint == "" {
		t.Errorf("folder Mystery: files %q hint %q", got, p.Items[0].Hint)
	}
	if p.Items[2].Suggestion == nil || p.Items[2].Suggestion.SeriesID != 130003 {
		t.Errorf("file suggestion: %+v", p.Items[2])
	}
	if z := p.Items[1]; len(z.Candidates) != 1 || z.Candidates[0].SeriesID != 130003 || z.Notes != "two shows fit" || z.Confidence != 0.6 {
		t.Errorf("folder Zeta: candidates, notes or confidence missing: %+v", z)
	}
	if p.Items[2].FolderSeries == nil || p.Items[2].FolderSeries.SeriesID != 130003 {
		t.Errorf("file folder_series: %+v", p.Items[2])
	}
	if !strings.Contains(text(res), "2 unmatched folders and 1 unmatched files") {
		t.Errorf("text: %s", text(res))
	}

	var folders, files unmatchedPage
	call(t, reader, "list_unmatched", map[string]any{"kind": "folder"}, &folders)
	call(t, reader, "list_unmatched", map[string]any{"kind": "file"}, &files)
	if len(folders.Items) != 2 || len(files.Items) != 1 || files.Items[0].Kind != "file" {
		t.Errorf("kind filter: folders %+v files %+v", folders, files)
	}
	if res := call(t, reader, "list_unmatched", map[string]any{"kind": "x"}, nil); !res.IsError ||
		!strings.Contains(text(res), `"x"`) || !strings.Contains(text(res), "folder, file") {
		t.Errorf("kind x: IsError %v, text %q", res.IsError, text(res))
	}

	var p1, p2 unmatchedPage
	call(t, reader, "list_unmatched", map[string]any{"limit": 1}, &p1)
	if len(p1.Items) != 1 || p1.NextCursor == "" || p1.Total != 3 {
		t.Fatalf("page 1: %+v", p1)
	}
	call(t, reader, "list_unmatched", map[string]any{"limit": 1, "cursor": p1.NextCursor}, &p2)
	if len(p2.Items) != 1 || p2.Items[0].Path != "Zeta" {
		t.Errorf("page 2: %+v", p2)
	}

	auditAfter, _ := a.st.ListAudit(ctx, store.AuditFilter{})
	runsAfter, _ := a.st.ListRuns(ctx, 0)
	if len(auditAfter) != len(auditBefore) || len(runsAfter) != len(runsBefore) {
		t.Errorf("a read changed audit %d→%d or runs %d→%d", len(auditBefore), len(auditAfter), len(runsBefore), len(runsAfter))
	}
}

func TestMCPAddLibrarySeries(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	a.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	agent, reader := a.session("agent"), a.readSession()

	var first, second addLibraryOut
	call(t, agent, "add_library_series", map[string]any{"anilist_id": 182255}, &first)
	if !first.Added || first.SeriesID != 182255 {
		t.Fatalf("first add: %+v", first)
	}
	res := call(t, agent, "add_library_series", map[string]any{"anilist_id": 182255}, &second)
	if second.Added || second.SeriesID != first.SeriesID || !strings.Contains(text(res), "already in the catalog") {
		t.Errorf("second add: %+v %s", second, text(res))
	}
	s, err := a.st.GetSeries(context.Background(), first.SeriesID)
	if err != nil || s.Monitored {
		t.Errorf("series %+v %v: a library-only series must not be monitored", s, err)
	}
	if res := call(t, agent, "add_library_series", map[string]any{"anilist_id": 0}, nil); !res.IsError {
		t.Error("anilist_id 0 was accepted")
	}
	var got struct {
		Monitored bool `json:"monitored"`
	}
	call(t, reader, "get_series", map[string]any{"series_id": first.SeriesID}, &got)
	if got.Monitored {
		t.Error("get_series shows the library-only series as monitored")
	}
	res, err = reader.CallTool(context.Background(), &mcp.CallToolParams{Name: "add_library_series",
		Arguments: map[string]any{"anilist_id": 154587}})
	if err == nil && !res.IsError {
		t.Error("a read token added a series")
	} else if msg := fmt.Sprint(err) + text0(res); !strings.Contains(msg, "unknown tool") && !strings.Contains(msg, "not found") {
		t.Errorf("read token error does not say the tool does not exist: %q", msg)
	}
}

func TestMCPRunNowScanOnly(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent, reader := a.session("agent"), a.readSession()

	var run struct {
		Accepted bool   `json:"accepted"`
		Kind     string `json:"kind"`
	}
	res := call(t, agent, "run_now", map[string]any{"scan_only": true, "dry_run": true}, &run)
	if !run.Accepted || run.Kind != "scan" || !strings.Contains(text(res), "library scan") {
		t.Fatalf("scan_only: %+v %s", run, text(res))
	}
	a.srv.Wait()
	res = call(t, agent, "run_now", map[string]any{"dry_run": true}, &run)
	if !run.Accepted || run.Kind != "run" || strings.Contains(text(res), "library scan") {
		t.Errorf("plain run: %+v %s", run, text(res))
	}
	a.srv.Wait()
	if res, err := reader.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_now",
		Arguments: map[string]any{"scan_only": true}}); err == nil && !res.IsError {
		t.Error("a read token started a scan")
	}
}

func text0(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	return text(res)
}

func TestUnmappedFoldersJellyfinShowRoot(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	ctx := context.Background()
	sid := int64(130003)
	put := func(f store.LibraryFolder) {
		t.Helper()
		f.ScannedAt = testNow
		if err := a.st.UpsertLibraryFolder(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string) {
		t.Helper()
		f := store.LocalFile{Path: p, Status: store.FileUnknown, Version: 1, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}
		if err := a.st.UpsertLocalFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	paths := func() []string {
		t.Helper()
		all, _, err := a.srv.seriesList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := a.srv.unmappedFolders(ctx, all)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Path)
		}
		return out
	}

	put(store.LibraryFolder{Path: "Show (2023)", Method: store.FolderNone})
	put(store.LibraryFolder{Path: "Show (2023)/Season 03", SeriesID: &sid, Method: store.FolderAuto, Confidence: 1})
	file("Show (2023)/Season 03/e01.mkv")
	if got := paths(); len(got) != 0 {
		t.Fatalf("show root with only mapped seasons reported: %v", got)
	}

	// An unmapped season folder is reported.
	put(store.LibraryFolder{Path: "Show (2023)/Season 01", Method: store.FolderNone})
	file("Show (2023)/Season 01/e01.mkv")
	if got := strings.Join(paths(), ","); !strings.Contains(got, "Show (2023)/Season 01") {
		t.Fatalf("unmapped season not reported: %q", got)
	}

	// An unknown file in a sub-folder without a row keeps the root reported.
	put(store.LibraryFolder{Path: "Batch (2021)", Method: store.FolderNone})
	put(store.LibraryFolder{Path: "Batch (2021)/Season 03", SeriesID: &sid, Method: store.FolderAuto, Confidence: 1})
	file("Batch (2021)/Season 03/e01.mkv")
	file("Batch (2021)/[Grp] Batch (01-12) [1080p]/e01.mkv")
	if got := strings.Join(paths(), ","); !strings.Contains(got, "Batch (2021)") {
		t.Fatalf("root with an unknown file in a row-less sub-folder not reported: %q", got)
	}

	// A root holding a video file directly is reported even when its seasons are mapped.
	put(store.LibraryFolder{Path: "Other (2020)", Method: store.FolderNone})
	put(store.LibraryFolder{Path: "Other (2020)/Season 02", SeriesID: &sid, Method: store.FolderAuto, Confidence: 1})
	file("Other (2020)/loose.mkv")
	if got := strings.Join(paths(), ","); !strings.Contains(got, "Other (2020)") {
		t.Fatalf("root with a loose file not reported: %q", got)
	}
}
