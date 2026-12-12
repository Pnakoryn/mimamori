// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/mcp"
)

const onDiskEp1 = "Episode 1 is on disk. Nothing is downloaded while the file exists."

// bocchiEp1FromRelease records the completed download that brought Bocchi's episode 1
// (newEnv puts its file on disk) and brings the ledger up to date. It returns the hash.
func (e *env) bocchiEp1FromRelease() string {
	e.t.Helper()
	ctx := context.Background()
	hash := strings.Repeat("ab", 20)
	sid, ep := int64(130003), 1
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: hash, SeriesID: &sid, EpFrom: &ep, EpTo: &ep,
		State: store.DownloadCompleted, AddedAt: testNow}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := ledger.Reconcile(ctx, e.st, testNow); err != nil {
		e.t.Fatal(err)
	}
	return hash
}

func mcpSelector(ep int, replace bool) mcp.Selector {
	return mcp.Selector{Episodes: []int{ep}, Reason: "test", Replace: replace}
}

func (e *env) wantedEps(id int64) []int {
	e.t.Helper()
	res, err := e.srv.calculator(context.Background()).Series(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Wanted
}

func (e *env) gridEp(id int64, ep int) api.EpisodeView {
	e.t.Helper()
	var d api.SeriesDetail
	e.do("GET", "/api/series/"+itoa(id), nil, 200, &d)
	for _, v := range d.Grid {
		if v.Episode == ep {
			return v
		}
	}
	e.t.Fatalf("episode %d not in the grid", ep)
	return api.EpisodeView{}
}

// "Download again" of an episode on disk claims no download: the API refuses with the
// sentence, the form offers the replacement, and the episode stays out of the wanted ones (so
// no plan picks anything for it); nothing is blocked or requested.
func TestDownloadAgainOnDiskDoesNotClaimADownload(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.bocchiEp1FromRelease()
	if msg := e.errorOf("POST", "/api/series/130003/redownload", map[string]any{"episodes": []int{1}}, 409); !strings.HasPrefix(msg, onDiskEp1) ||
		!strings.Contains(msg, `"replace": true`) {
		t.Errorf("API answer = %q", msg)
	}
	body := e.page("POST", "/series/130003/ignore", url.Values{"action": {"redownload"}, "episodes": {"1"}}, 200).Body.String()
	for _, s := range []string{onDiskEp1, "<summary>Replace with another release</summary>", `name="replace" value="yes"`,
		"deleted once the new one is downloaded", "Replace episode 1</button>"} {
		if !strings.Contains(body, s) {
			t.Errorf("the offer lacks %q:\n%s", s, body)
		}
	}
	if strings.Contains(body, "will be downloaded again") {
		t.Error("the page claims a download")
	}
	// The MCP tool refuses alike.
	if _, err := (toolBackend{e.srv}).Ignore(context.Background(), api.ActRedownload, 130003, mcpSelector(1, false)); err == nil ||
		!strings.Contains(err.Error(), onDiskEp1) {
		t.Errorf("tool: %v", err)
	}
	if slices.Contains(e.wantedEps(130003), 1) {
		t.Error("episode 1 is wanted")
	}
	if v := e.blocked(130003); len(v) != 0 {
		t.Errorf("blocked = %+v", v)
	}
	if xs, _ := e.st.ListReplacements(context.Background()); len(xs) != 0 {
		t.Errorf("replacements = %+v", xs)
	}
	recs, _ := ledger.Load(context.Background(), e.st, 130003)
	if r := recs[130003][1]; r.State != ledger.OnDisk {
		t.Errorf("ledger = %+v", r)
	}
}

// "Replace with another release" blocks the release that produced the file, makes the
// episode wanted while its file stays on disk, and the grid shows the pending replacement.
func TestReplaceBlocksTheReleaseAndWantsTheEpisode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	hash := e.bocchiEp1FromRelease()
	loc, err := url.Parse(e.post("/series/130003/ignore", url.Values{"action": {"redownload"}, "episodes": {"1, 5"}, "replace": {"yes"}}))
	if msg := loc.Query().Get("msg"); err != nil || !strings.HasPrefix(msg, "Episode 1 will be replaced") || !strings.Contains(msg, "downloaded again on the next run") {
		t.Errorf("flash = %q %v", msg, err)
	}
	if v := e.blocked(130003); len(v) != 1 || v[0].InfoHash != hash {
		t.Fatalf("blocked = %+v", v)
	}
	var xs []store.Replacement
	xs, err = e.st.ListReplacements(context.Background())
	if err != nil || len(xs) != 1 || xs[0].Episode != 1 || xs[0].OldPath != "Bocchi/1.mkv" || xs[0].InfoHash != hash {
		t.Fatalf("replacements = %+v %v", xs, err)
	}
	if got := e.wantedEps(130003); !slices.Contains(got, 1) || !slices.Contains(got, 5) {
		t.Errorf("wanted = %v", got)
	}
	if v := e.gridEp(130003, 1); v.State != epInFlight || v.Why != string(whyReplacing) || !slices.Equal(v.Files, []string{"Bocchi/1.mkv"}) {
		t.Errorf("grid episode 1 = %+v", v)
	}
	recs, _ := ledger.Load(context.Background(), e.st, 130003)
	if r := recs[130003][1]; r.State != ledger.OnDisk {
		t.Errorf("ledger = %+v", r)
	}
	// The tool asks for it the same way; a whole season cannot be replaced.
	if ig, err := (toolBackend{e.srv}).Ignore(context.Background(), api.ActRedownload, 130003, mcpSelector(2, true)); err != nil || ig.Replaced != "2" {
		t.Errorf("tool: %+v %v", ig, err)
	}
	if msg := e.errorOf("POST", "/api/series/130003/redownload", map[string]any{"all": true, "confirm": true, "replace": true}, 400); !strings.Contains(msg, "not all") {
		t.Errorf("all = %q", msg)
	}
}

// Skipping or blocking an episode ends its pending replacement: nothing is looked for and
// the old file is kept. Asking to replace it again lifts the block.
func TestBlockEndsAPendingReplacement(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.bocchiEp1FromRelease()
	for _, action := range []string{"block", "skip"} {
		e.do("POST", "/api/series/130003/redownload", `{"episodes":[1],"replace":true}`, 200, nil)
		e.do("POST", "/api/series/130003/"+action, `{"episodes":[1]}`, 200, nil)
		if xs, err := e.st.ListReplacements(ctx); err != nil || len(xs) != 0 {
			t.Errorf("%s: replacements = %+v %v", action, xs, err)
		}
		if slices.Contains(e.wantedEps(130003), 1) {
			t.Errorf("%s: episode 1 is wanted", action)
		}
	}
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[1],"replace":true}`, 200, nil)
	recs, _ := ledger.Load(ctx, e.st, 130003)
	if r := recs[130003][1]; r.State != ledger.Wanted {
		t.Errorf("ledger = %+v", r)
	}
	if xs, err := e.st.ListReplacements(ctx); err != nil || len(xs) != 1 || !slices.Contains(e.wantedEps(130003), 1) {
		t.Errorf("replace again: replacements = %+v %v, wanted %v", xs, err, e.wantedEps(130003))
	}
}

// Skipping an episode whose replacement is downloading cancels it: the download
// leaves the client, the upgrade ends as cancelled and the page says so.
func TestSkipCancelsTheRunningReplacement(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Mode = config.ModeAuto
	ctx := context.Background()
	e.bocchiEp1FromRelease()
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[1],"replace":true}`, 200, nil)
	sid, ep, hash := int64(130003), 1, strings.Repeat("cd", 20)
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: hash, SeriesID: &sid, EpFrom: &ep, EpTo: &ep,
		State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	dlID, err := e.st.DownloadID(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	files, err := e.st.ListLocalFilesBySeries(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(files, func(f store.LocalFile) bool { return f.Path == "Bocchi/1.mkv" })
	if _, err := e.st.InsertUpgrade(ctx, store.Upgrade{SeriesID: sid, InfoHash: hash, Title: "[Grp] Bocchi - 01 (1080p)",
		DownloadID: &dlID, UpgradeSpec: store.UpgradeSpec{Episode: 1, OldFileID: files[i].ID, OldPath: files[i].Path},
		State: store.UpgradeDownloading, CreatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reconcile(ctx, e.st, testNow); err != nil {
		t.Fatal(err)
	}
	e.dl.list = []client.Torrent{{Hash: hash, Name: "[Grp] Bocchi - 01 (1080p).mkv", State: client.StateDownloading, Tags: []string{client.Tag}}}

	rec := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"1"}}, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	body := e.page("GET", loc, nil, http.StatusOK).Body.String()
	if want := "The replacement of episode 1 was cancelled: its download was removed and the file on disk is kept."; !strings.Contains(body, want) {
		t.Errorf("page after the skip lacks %q (redirect %q)", want, loc)
	}
	if !slices.Equal(e.dl.removed, []string{hash}) {
		t.Errorf("removed from the client: %v", e.dl.removed)
	}
	ups, err := e.st.ListUpgrades(ctx, sid)
	if err != nil || len(ups) != 1 || ups[0].State != store.UpgradeCancelled {
		t.Errorf("upgrades %+v %v", ups, err)
	}
	if fs, _ := e.st.ListLocalFilesBySeries(ctx, sid); len(fs) != len(files) {
		t.Errorf("files %+v, want %+v", fs, files)
	}
}
