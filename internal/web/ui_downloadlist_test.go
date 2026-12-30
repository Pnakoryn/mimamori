// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// seedDownloads adds one download in each state the Downloads page shows and returns
// their ids by info hash: queued, downloading (with progress from the fake client), failed,
// completed (Bocchi) and vanished (Frieren). The ledger is reconciled, so the episodes of the
// active downloads are downloading.
func seedDownloads(t *testing.T, e *env) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	bocchi, frieren := ptr(int64(130003)), ptr(int64(154587))
	done := testNow.Add(-time.Hour)
	for i, d := range []store.Download{
		{InfoHash: "c1", SeriesID: bocchi, EpFrom: ptr(1), EpTo: ptr(1), State: store.DownloadCompleted, FinishedAt: &done},
		{InfoHash: "v1", SeriesID: frieren, EpFrom: ptr(1), EpTo: ptr(1), State: store.DownloadRemoved, FinishedAt: &done, Error: store.VanishedError},
		{InfoHash: "f1", SeriesID: bocchi, EpFrom: ptr(6), EpTo: ptr(6), State: store.DownloadFailed, FinishedAt: &done, Error: "tracker said no"},
		{InfoHash: "q1", SeriesID: bocchi, EpFrom: ptr(3), EpTo: ptr(3), State: store.DownloadQueued},
		{InfoHash: "d1", SeriesID: bocchi, EpFrom: ptr(4), EpTo: ptr(5), State: store.DownloadDownloading},
	} {
		d.AddedAt = testNow.Add(time.Duration(i-10) * time.Hour)
		if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: d.InfoHash, Source: "nyaa", Title: "[Grp] Release " + d.InfoHash}, testNow); err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpsertDownload(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ledger.Reconcile(ctx, e.st, testNow); err != nil {
		t.Fatal(err)
	}
	e.dl.list = []client.Torrent{{Hash: "d1", Progress: 0.42, State: client.StateDownloading}}
	e.srv.refreshProgress(ctx) // the pages read the progress the background fetch keeps
	ds, err := e.st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, d := range ds {
		ids[d.InfoHash] = d.ID
	}
	return ids
}

// rowOf is the table row of the download id in a page body.
func rowOf(t *testing.T, body string, id int64) string {
	t.Helper()
	start := strings.Index(body, `<tr id="download-`+itoa(id)+`"`)
	if start < 0 {
		t.Fatalf("no row for download %d", id)
	}
	end := strings.Index(body[start:], "</tr>")
	return body[start : start+end]
}

// The Downloads page lists every download of a non-built-in client from the downloads table,
// with state, error, times and progress; "Remove" only for unfinished rows.
func TestDownloadsPageListsEveryState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := seedDownloads(t, e)
	body := mainOf(t, e.page("GET", "/downloads", nil, 200).Body.String())
	for hash, want := range map[string][]string{
		"q1": {"[Grp] Release q1", "Bocchi the Rock!", "ep 3", ">queued<", "Remove download (ep 3)"},
		"d1": {"[Grp] Release d1", "eps 4–5", ">downloading<", "42%", "Remove download (eps 4–5)"},
		"f1": {">failed<", "tracker said no", "1h 0m ago", "Remove download"},
		"c1": {">completed<", "1h 0m ago"},
		"v1": {"Sousou no Frieren", ">vanished<", store.VanishedError},
	} {
		row := rowOf(t, body, ids[hash])
		for _, w := range want {
			if !strings.Contains(row, w) {
				t.Errorf("row %s lacks %q: %s", hash, w, row)
			}
		}
	}
	for _, hash := range []string{"c1", "v1"} {
		if row := rowOf(t, body, ids[hash]); strings.Contains(row, "Remove") {
			t.Errorf("Remove offered for %s: %s", hash, row)
		}
	}
	if strings.Contains(body, `href="/torrents"`) {
		t.Error("the fake client is not the built-in one, yet /torrents is linked")
	}

	// The state filter, and the empty state of a state with no download.
	body = mainOf(t, e.page("GET", "/downloads?state=failed", nil, 200).Body.String())
	if !strings.Contains(body, "tracker said no") || strings.Contains(body, "[Grp] Release q1") {
		t.Errorf("state filter: %s", body)
	}
	body = mainOf(t, e.page("GET", "/downloads?state=stalled", nil, 200).Body.String())
	if !strings.Contains(body, "No downloads in this state.") {
		t.Errorf("empty state: %s", body)
	}
	e.page("GET", "/downloads?state=bogus", nil, 400)
}

func TestDownloadsPageEmptyAndPaged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/downloads", nil, 200).Body.String())
	if !strings.Contains(body, "No downloads yet.") || !strings.Contains(body, `class="empty"`) {
		t.Errorf("empty page: %s", body)
	}
	if nav := e.page("GET", "/", nil, 200).Body.String(); !strings.Contains(nav, `href="/downloads"`) {
		t.Error("the navigation does not link the Downloads page")
	}
	ctx := context.Background()
	for i := range downloadPageSize + 3 {
		if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "h" + itoa(int64(i)), State: store.DownloadCompleted,
			AddedAt: testNow}); err != nil {
			t.Fatal(err)
		}
	}
	body = mainOf(t, e.page("GET", "/downloads", nil, 200).Body.String())
	if n := strings.Count(body, `<tr id="download-`); n != downloadPageSize {
		t.Errorf("first page has %d rows", n)
	}
	i := strings.Index(body, `href="/downloads?before=`)
	if i < 0 {
		t.Fatalf("no link to older downloads: %s", body)
	}
	older, _, _ := strings.Cut(body[i+len(`href="`):], `"`)
	older = strings.ReplaceAll(older, "&amp;", "&")
	body = mainOf(t, e.page("GET", older, nil, 200).Body.String())
	if n := strings.Count(body, `<tr id="download-`); n != 3 || strings.Contains(body, "before=") {
		t.Errorf("second page has %d rows: %s", n, body)
	}
}

// "Remove" on a downloading row is a danger confirmation; confirmed, the client removes the
// torrent with its data, the row is removed and its episodes are wanted again.
func TestDownloadsPageRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Mode = config.ModeAuto
	ids := seedDownloads(t, e)
	if st := stateOf(t, e, 130003, 4).State; st != ledger.Downloading {
		t.Fatalf("episode 4 before: %s", st)
	}
	body := mainOf(t, e.page("GET", "/downloads", nil, 200).Body.String())
	wantConfirmed(t, "/downloads", body, "Remove download (eps 4–5)")
	if row := rowOf(t, body, ids["d1"]); !strings.Contains(row, "deletes the data it downloaded so far") ||
		!strings.Contains(row, "Files already in the library are not touched") {
		t.Errorf("the confirmation does not say what is deleted: %s", row)
	}

	// The form comes back to the page it was on, without the message of an earlier redirect.
	body = mainOf(t, e.page("GET", "/downloads?state=downloading&err=Stale+error&msg=Stale", nil, 200).Body.String())
	_, back, _ := strings.Cut(rowOf(t, body, ids["d1"]), `name="back" value="`)
	back, _, _ = strings.Cut(back, `"`)
	if back = html.UnescapeString(back); back != "/downloads?state=downloading" {
		t.Errorf("back %q, want the page without msg and err", back)
	}
	rec := e.page("POST", "/downloads/"+itoa(ids["d1"])+"/remove", url.Values{"back": {back}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/downloads?") || !strings.Contains(loc, "state=downloading") ||
		!strings.Contains(loc, "msg=") || strings.Contains(loc, "err=") || strings.Contains(loc, "Stale") {
		t.Errorf("redirect %q", loc)
	}
	if !slices.Equal(e.dl.removed, []string{"d1"}) || !slices.Equal(e.dl.deleted, []bool{true}) {
		t.Errorf("client removals %v, delete files %v", e.dl.removed, e.dl.deleted)
	}
	for _, ep := range []int{4, 5} {
		if st := stateOf(t, e, 130003, ep).State; st != ledger.Wanted {
			t.Errorf("episode %d after the removal: %s", ep, st)
		}
	}
	body = mainOf(t, e.page("GET", "/downloads", nil, 200).Body.String())
	if row := rowOf(t, body, ids["d1"]); !strings.Contains(row, ">removed<") || strings.Contains(row, "Remove") {
		t.Errorf("removed row: %s", row)
	}

	// A completed download is never removed here: refused, the client untouched.
	rec = e.page("POST", "/downloads/"+itoa(ids["c1"])+"/remove", url.Values{}, 303)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
		t.Errorf("completed: redirect %q", loc)
	}
	if len(e.dl.removed) != 1 {
		t.Errorf("a completed download reached the client: %v", e.dl.removed)
	}

	// Nor one the client has finished while the row still says queued (tracking lags, or a
	// rescan failed): without download_dir its files are already in the library.
	for _, tor := range []client.Torrent{
		{Hash: "Q1", Progress: 1, State: client.StateDownloading},
		{Hash: "q1", Progress: 0.5, State: client.StateCompleted},
	} {
		e.dl.list = []client.Torrent{tor}
		rec = e.page("POST", "/downloads/"+itoa(ids["q1"])+"/remove", url.Values{}, 303)
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
			t.Errorf("finished in the client %+v: redirect %q", tor, loc)
		}
	}
	if len(e.dl.removed) != 1 {
		t.Errorf("a download finished in the client reached Remove: %v", e.dl.removed)
	}
}

// The series page's Details tab lists that series' downloads, newest first, with Remove.
func TestSeriesDetailsListsDownloads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := seedDownloads(t, e)
	body := mainOf(t, e.page("GET", "/series/130003?tab=details", nil, 200).Body.String())
	_, sec, found := strings.Cut(body, `id="downloads"`)
	sec, _, _ = strings.Cut(sec, "</section>")
	if !found {
		t.Fatalf("no downloads section: %s", body)
	}
	for _, hash := range []string{"d1", "q1", "f1", "c1"} {
		rowOf(t, sec, ids[hash])
	}
	if strings.Contains(sec, "download-"+itoa(ids["v1"])) {
		t.Error("Frieren's download is listed on Bocchi's page")
	}
	if strings.Index(sec, "download-"+itoa(ids["d1"])) > strings.Index(sec, "download-"+itoa(ids["c1"])) {
		t.Error("not newest first")
	}
	if !strings.Contains(sec, `name="back" value="/series/130003?tab=details#downloads"`) {
		t.Errorf("Remove does not come back to the tab: %s", sec)
	}
	if body := mainOf(t, e.page("GET", "/series/154587?tab=details", nil, 200).Body.String()); !strings.Contains(body, ">vanished<") {
		t.Error("Frieren's vanished download is not listed")
	}
}

// GET /api/downloads and list_downloads carry the release title and the info hash.
func TestDownloadsTitleAndHash(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := seedDownloads(t, e)
	var ds []api.DownloadView
	e.do("GET", "/api/downloads?state=queued", nil, 200, &ds)
	if len(ds) != 1 || ds[0].Title != "[Grp] Release q1" || ds[0].InfoHash != "q1" {
		t.Errorf("REST %+v", ds)
	}
	m := mcpEnvOf(e)
	out, _ := m.call(m.session("r", store.ScopeRead), "list_downloads", map[string]any{"state": "downloading"})
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list_downloads %v", out)
	}
	it, _ := items[0].(map[string]any)
	if it["title"] != "[Grp] Release d1" || it["infohash"] != "d1" || it["id"] != float64(ids["d1"]) {
		t.Errorf("list_downloads row %v", it)
	}
}

// The remove route is act: a read token is refused; an act token removes and is audited. The
// remove_download tool does the same.
func TestRemoveDownloadRouteAndTool(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	ctx := context.Background()
	for _, h := range []string{"aa", "bb", "cc"} {
		if err := a.st.UpsertDownload(ctx, store.Download{InfoHash: h, State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.st.UpsertDownload(ctx, store.Download{InfoHash: "dd", State: store.DownloadCompleted, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	tokens := scopeTokens(t, a)
	if rec := a.do("POST", "/api/downloads/1/remove", "", tokens[store.ScopeRead]); rec.Code != 403 {
		t.Errorf("read token: %d %s", rec.Code, rec.Body.String())
	}
	rec := a.do("POST", "/api/downloads/1/remove", "", tokens[store.ScopeAct])
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state": "removed"`) {
		t.Fatalf("act token: %d %s", rec.Code, rec.Body.String())
	}
	if rec := a.do("POST", "/api/downloads/4/remove", "", tokens[store.ScopeAct]); rec.Code != 409 {
		t.Errorf("completed: %d %s", rec.Code, rec.Body.String())
	}
	var ok, refused bool
	for _, r := range auditRows(t, a) {
		if r.Action != "download.remove" || r.Target != "download:1" {
			continue
		}
		switch r.Result {
		case "ok":
			ok = true
		default:
			refused = true
		}
	}
	if !ok || !refused {
		t.Errorf("audit rows: ok %v refused %v: %+v", ok, refused, auditRows(t, a))
	}

	e := newEnv(t)
	e.cfg.Mode = config.ModeAuto
	ids := seedDownloads(t, e)
	m := mcpEnvOf(e)
	if msg := m.callErr(m.session("r", store.ScopeRead), "remove_download", map[string]any{"download_id": ids["q1"]}); msg == "" {
		t.Error("a read token called remove_download")
	}
	act := m.session("a", store.ScopeAct)
	out, _ := m.call(act, "remove_download", map[string]any{"download_id": ids["q1"]})
	if out["state"] != "removed" || !slices.Equal(e.dl.removed, []string{"q1"}) || !slices.Equal(e.dl.deleted, []bool{true}) {
		t.Errorf("remove_download %v, client %v %v", out, e.dl.removed, e.dl.deleted)
	}
	if msg := m.callErr(act, "remove_download", map[string]any{"download_id": ids["c1"]}); !strings.Contains(msg, "completed") {
		t.Errorf("completed: %q", msg)
	}
	if st := stateOf(t, e, 130003, 3).State; st != ledger.Wanted {
		t.Errorf("episode 3 after remove_download: %s", st)
	}
}

// selectingClient holds one torrent with a finished file and one being downloaded.
type selectingClient struct{ *fakeClient }

func (selectingClient) Capabilities() client.Capabilities {
	return client.Capabilities{FileSelection: true}
}

func (selectingClient) FileList(context.Context, string) ([]client.File, error) {
	return []client.File{{Index: 0, Path: "B/01.mkv", Selected: true, Progress: 0.2}, {Index: 1, Path: "B/02.mkv", Selected: true, Progress: 1}}, nil
}
func (selectingClient) SelectFiles(context.Context, string, []int, []int) error { return nil }
func (selectingClient) Start(context.Context, string) error                     { return nil }
func (selectingClient) Retag(context.Context, string, []string, []string) error { return nil }

// Removing a download that fetches another episode of a batch keeps the batch's episodes that
// are in the library: the client would delete every file of the torrent.
func TestRemovePartialDownloadKeepsLibraryFiles(t *testing.T) {
	for _, how := range []string{"POST remove", "DELETE with files"} {
		e := newEnv(t)
		root := t.TempDir()
		e.cfg.LibraryRoot = root
		e.cfg.Mode = config.ModeAuto
		dir := filepath.Join(root, "Bocchi", "B")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"01.mkv", "02.mkv"} {
			if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		id, one, two := int64(130003), 1, 2.0
		if err := e.st.UpsertLocalFile(t.Context(), store.LocalFile{Path: "Bocchi/B/02.mkv", SeriesID: &id, EpFrom: &two, EpTo: &two, Status: store.FilePresent}); err != nil {
			t.Fatal(err)
		}
		last := 2
		if err := e.st.UpsertDownload(t.Context(), store.Download{InfoHash: "p1", SeriesID: &id, EpFrom: &one, EpTo: &last, Episodes: []int{1}, Partial: true, State: store.DownloadDownloading}); err != nil {
			t.Fatal(err)
		}
		e.dl.list = []client.Torrent{{Hash: "p1", Name: "B", SavePath: filepath.Join(root, "Bocchi"), State: client.StateDownloading, Progress: 0.6}}
		e.srv = New(Options{Config: e.cfg, Store: e.st, Secrets: e.vault, Runner: e.run, Client: selectingClient{e.dl}, Version: "test",
			Now: func() time.Time { return testNow }})
		t.Cleanup(e.srv.Wait)
		var row store.Download
		ds, err := e.st.ListDownloads(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if d.InfoHash == "p1" {
				row = d
			}
		}
		if how == "POST remove" {
			e.do("POST", "/api/downloads/"+itoa(row.ID)+"/remove", nil, 200, nil)
		} else {
			e.do("DELETE", "/api/downloads/"+itoa(row.ID)+"?delete_files=true", nil, 204, nil)
		}
		if !slices.Equal(e.dl.deleted, []bool{false}) {
			t.Errorf("%s: deleteFiles %v", how, e.dl.deleted)
		}
		if _, err := os.Stat(filepath.Join(dir, "02.mkv")); err != nil {
			t.Errorf("%s: the library file is gone: %v", how, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "01.mkv")); err == nil {
			t.Errorf("%s: the unfinished file is left", how)
		}
	}
}
