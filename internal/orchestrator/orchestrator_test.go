// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/mediaserver/mediaservertest"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

var testNow = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

// fakeAniList writes a fixed catalog, like listsync.Syncer.
type fakeAniList struct {
	mu     sync.Mutex
	series []store.Series
	err    error
	calls  int
	block  chan struct{} // when set, Sync waits for it to close
	// completed are the series Completed reports; completedCalls counts the calls.
	completed      []int64
	completedErr   error
	completedCalls int
}

func (f *fakeAniList) Completed(context.Context, *store.Store) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completedCalls++
	return f.completed, f.completedErr
}

func (f *fakeAniList) Sync(ctx context.Context, st *store.Store) (listsync.Result, error) {
	f.mu.Lock()
	f.calls++
	block, err := f.block, f.err
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return listsync.Result{}, ctx.Err()
		}
	}
	if err != nil {
		return listsync.Result{}, err
	}
	var res listsync.Result
	for _, s := range f.series {
		if _, err := st.GetSeries(ctx, s.ID); errors.Is(err, store.ErrNotFound) {
			res.Added++
		} else {
			res.Updated++
		}
		if err := st.UpsertSeries(ctx, s); err != nil {
			return res, err
		}
		if err := st.UpsertTitle(ctx, store.SeriesTitle{SeriesID: s.ID, Title: s.TitleRomaji, Kind: store.TitleMain,
			Normalized: recognition.Normalize(s.TitleRomaji, recognition.LevelFull)}); err != nil {
			return res, err
		}
	}
	return res, nil
}

// fakeSource answers like nyaa: an uploader feed returns that group's releases, the
// category feed everything, a search the releases whose title contains the text.
type fakeSource struct {
	mu    sync.Mutex
	st    *store.Store
	rels  []source.Release
	err   error
	calls []source.Query
}

func (f *fakeSource) Name() string { return "fake" }

func (f *fakeSource) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	f.mu.Lock()
	f.calls = append(f.calls, q)
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []source.Release
	for _, r := range f.rels {
		switch {
		case q.User != "" && !strings.HasPrefix(r.Title, "["+q.User+"]"):
		case q.Text != "" && !strings.Contains(strings.ToLower(r.Title), strings.ToLower(q.Text)):
		default:
			out = append(out, r)
		}
	}
	for _, r := range out {
		if err := f.st.UpsertRelease(ctx, store.Release{InfoHash: r.InfoHash, Source: "fake", Title: r.Title,
			Link: r.Link, Size: r.Size, Seeders: r.Seeders}, testNow); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (f *fakeSource) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeClient records every call.
type fakeClient struct {
	mu       sync.Mutex
	torrents map[string]client.Torrent
	adds     []client.AddRequest
	lists    int
	removes  int
	listErr  error
}

func newClient() *fakeClient { return &fakeClient{torrents: map[string]client.Torrent{}} }

func (f *fakeClient) Add(_ context.Context, req client.AddRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, req)
	h := strings.TrimSuffix(filepath.Base(req.URL), ".torrent")
	f.torrents[h] = client.Torrent{Hash: h, Name: h, State: client.StateQueued, SavePath: req.SavePath, Tags: req.Tags}
	return nil
}

func (f *fakeClient) List(_ context.Context, tag string) ([]client.Torrent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []client.Torrent
	for _, t := range f.torrents {
		if tag == "" || slices.Contains(t.Tags, tag) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b client.Torrent) int { return strings.Compare(a.Hash, b.Hash) })
	return out, nil
}

func (f *fakeClient) Remove(_ context.Context, hash string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes++
	delete(f.torrents, hash)
	return nil
}

func (f *fakeClient) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.adds) + f.lists + f.removes
}

const mib = 1 << 20

func release(title string, episodes int) source.Release {
	sum := sha1.Sum([]byte(title))
	h := hex.EncodeToString(sum[:])
	return source.Release{Source: "fake", InfoHash: h, Title: title, Link: "https://nyaa.test/download/" + h + ".torrent",
		Size: int64(episodes) * 700 * mib, Seeders: 50, Category: "1_2"}
}

func ptr[T any](v T) *T { return &v }

// Bocchi (finished, 1–5 on disk) and Frieren (airing, 4 episodes out, none on disk).
var testSeries = []store.Series{
	{ID: 130003, TitleRomaji: "Bocchi the Rock!", Format: "TV", AiringStatus: "FINISHED", Episodes: ptr(12),
		SeasonYear: ptr(2022), ListStatus: "CURRENT", Monitored: true},
	{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV", AiringStatus: "RELEASING", Episodes: ptr(28),
		NextAiringEp: ptr(5), SeasonYear: ptr(2023), ListStatus: "CURRENT", Monitored: true},
}

func testReleases() []source.Release {
	var rels []source.Release
	for ep := 1; ep <= 12; ep++ {
		rels = append(rels, release(fmt.Sprintf("[SubsPlease] Bocchi the Rock! - %02d (1080p) [%08X].mkv", ep, ep*1080), 1))
	}
	rels = append(rels, release("[Erai-raws] Bocchi the Rock! - 01 ~ 12 [1080p][Multiple Subtitle]", 12))
	for ep := 1; ep <= 4; ep++ {
		rels = append(rels, release(fmt.Sprintf("[SubsPlease] Sousou no Frieren - %02d (1080p) [%08X].mkv", ep, ep*7), 1))
	}
	return rels
}

type env struct {
	t    *testing.T
	cfg  *config.Config
	st   *store.Store
	al   *fakeAniList
	src  *fakeSource
	dl   *fakeClient
	orc  *Orchestrator
	root string
}

func newEnv(t *testing.T, dryRun bool) *env {
	t.Helper()
	root, data := t.TempDir(), storetest.Dir(t)
	for ep := 1; ep <= 5; ep++ {
		writeFile(t, filepath.Join(root, "Bocchi the Rock!", fmt.Sprintf("[SubsPlease] Bocchi the Rock! - %02d (1080p).mkv", ep)))
	}
	cfg := config.Defaults()
	cfg.DataDir, cfg.LibraryRoot = data, root
	if !dryRun {
		cfg.Mode = config.ModeAuto
	}
	cfg.QBittorrent.URL = "http://qbittorrent.test:8080"
	cfg.Preferences.Groups = []string{"SubsPlease", "Erai-raws"}
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &env{t: t, cfg: &cfg, st: st, root: root, al: &fakeAniList{series: testSeries},
		src: &fakeSource{st: st, rels: testReleases()}, dl: newClient()}
	e.orc = New(e.cfg, Deps{Store: st, List: e.al, Source: e.src, Client: e.dl, Now: func() time.Time { return testNow }})
	return e
}

func writeFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) run(kind Kind, mod ...func(*Options)) *Result {
	e.t.Helper()
	opts := OptionsFor(kind)
	for _, m := range mod {
		m(&opts)
	}
	res, err := e.orc.Run(context.Background(), opts)
	if err != nil {
		e.t.Fatalf("run %s: %v", kind, err)
	}
	return res
}

func (e *env) runRow(id int64) store.Run {
	e.t.Helper()
	runs, err := e.st.ListRuns(context.Background(), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range runs {
		if r.ID == id {
			return r
		}
	}
	e.t.Fatalf("run %d not recorded", id)
	return store.Run{}
}

func planText(t *testing.T, res *Result) string {
	t.Helper()
	if res.Plan == nil {
		t.Fatal("no plan")
	}
	var b bytes.Buffer
	if err := res.Plan.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func stepStatus(res *Result) map[string]string {
	out := map[string]string{}
	for _, s := range res.Stats.Steps {
		out[s.Name] = s.Status
	}
	return out
}

func TestDryRunPlanIsDeterministic(t *testing.T) {
	var texts []string
	for i := 0; i < 2; i++ {
		e := newEnv(t, true)
		res := e.run(KindRun)
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		texts = append(texts, planText(t, res))

		// Bocchi 1–5 on disk: singles 6–12 beat the 1–12 batch; Frieren 1–4 as singles.
		var got []string
		for _, p := range res.Plan.Picks {
			got = append(got, fmt.Sprintf("%d:%v", p.SeriesID, p.Episodes))
		}
		want := []string{"130003:[6]", "130003:[7]", "130003:[8]", "130003:[9]", "130003:[10]", "130003:[11]",
			"130003:[12]", "154587:[1]", "154587:[2]", "154587:[3]", "154587:[4]"}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("picks %v, want %v\n%s", got, want, texts[i])
		}
		if n := e.dl.calls(); n != 0 {
			t.Errorf("dry run made %d download client calls", n)
		}
		if res.Stats.WouldAdd != 11 || res.Stats.Added != 0 {
			t.Errorf("dispatch stats %+v", res.Stats)
		}
		if _, err := os.Stat(filepath.Join(e.root, "Sousou no Frieren")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dry run created a series folder: %v", err)
		}
		if dls, _ := e.st.ListDownloads(context.Background()); len(dls) != 0 {
			t.Errorf("dry run recorded downloads: %v", dls)
		}
		row := e.runRow(res.RunID)
		if row.Kind != "run" || !row.DryRun || row.FinishedAt == nil || row.Error != "" {
			t.Errorf("run row %+v", row)
		}
		var stats map[string]any
		if err := json.Unmarshal([]byte(row.StatsJSON), &stats); err != nil {
			t.Fatal(err)
		}
		if stats["picks"] != 11.0 || stats["queries"].(float64) < 1 || stats["releases_seen"].(float64) < 11 {
			t.Errorf("stats %s", row.StatsJSON)
		}
		decisions, err := e.st.ListDecisions(context.Background(), res.RunID)
		if err != nil || len(decisions) == 0 {
			t.Errorf("decisions %v %v", decisions, err)
		}
		if st := stepStatus(res); st["track"] != StatusSkipped || st["sync"] != StatusOK || st["dispatch"] != StatusOK {
			t.Errorf("steps %v", st)
		}
	}
	if texts[0] != texts[1] {
		t.Fatalf("plans differ:\n%s\n---\n%s", texts[0], texts[1])
	}
	for _, want := range []string{"Plan at 2026-10-19T12:00:00Z: 11 picks",
		"[SubsPlease] Bocchi the Rock! - 06 (1080p)", "[SubsPlease] Sousou no Frieren - 04 (1080p)"} {
		if !strings.Contains(texts[0], want) {
			t.Errorf("plan lacks %q:\n%s", want, texts[0])
		}
	}
}

func TestLiveRunAddsAndIsIdempotent(t *testing.T) {
	e := newEnv(t, false)
	res := e.run(KindRun)
	if res.Err != nil || res.Stats.Added != 11 || len(e.dl.adds) != 11 {
		t.Fatalf("err %v, stats %+v, adds %d", res.Err, res.Stats, len(e.dl.adds))
	}
	if _, err := os.Stat(filepath.Join(e.root, "Sousou no Frieren")); err != nil {
		t.Errorf("series folder not created: %v", err)
	}
	if st := stepStatus(res); st["track"] != StatusOK {
		t.Errorf("steps %v", st)
	}
	// Everything is in flight now: nothing is wanted, nothing added twice.
	res = e.run(KindRun)
	if res.Err != nil || res.Stats.EpisodesWanted != 0 || len(e.dl.adds) != 11 {
		t.Fatalf("second run: err %v, stats %+v, adds %d", res.Err, res.Stats, len(e.dl.adds))
	}
}

func TestDegradedSteps(t *testing.T) {
	e := newEnv(t, true)
	e.run(KindRun) // fills the catalog and the inventory

	e.al.err = errors.New("anilist: HTTP 502")
	res := e.run(KindRun)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	st := stepStatus(res)
	if st["sync"] != StatusDegraded || st["plan"] != StatusOK || res.Stats.Picks != 11 {
		t.Errorf("AniList down: steps %v, picks %d", st, res.Stats.Picks)
	}

	// An empty library root while files are on record looks like a missing mount: the
	// stored inventory is kept, so Bocchi 1–5 stay present.
	if err := os.RemoveAll(e.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.root, 0o755); err != nil {
		t.Fatal(err)
	}
	res = e.run(KindRun)
	st = stepStatus(res)
	if st["scan"] != StatusDegraded || res.Stats.Picks != 11 {
		t.Errorf("empty root: steps %v, picks %d", st, res.Stats.Picks)
	}
	if !strings.Contains(res.Stats.Steps[2].Error, "mount") {
		t.Errorf("scan error %q", res.Stats.Steps[2].Error)
	}
	var b bytes.Buffer
	if err := res.WriteSteps(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "scan      degraded") || !strings.Contains(b.String(), "sync      degraded") {
		t.Errorf("steps output:\n%s", b.String())
	}

	// A failing source ends the searching; the run still finishes.
	e.src.err = &source.StatusError{Code: 503}
	res = e.run(KindRun, func(o *Options) { o.Sync = false })
	if res.Err != nil || len(res.Stats.Errors) == 0 {
		t.Errorf("source down: err %v, errors %v", res.Err, res.Stats.Errors)
	}
}

func TestClientDownStopsLiveRun(t *testing.T) {
	e := newEnv(t, false)
	e.dl.listErr = errors.New("connection refused")
	res, err := e.orc.Run(context.Background(), OptionsFor(KindRun))
	if err == nil || !strings.Contains(err.Error(), "wanted") {
		t.Fatalf("err %v", err)
	}
	st := stepStatus(res)
	if st["track"] != StatusDegraded || st["wanted"] != StatusFailed || st["plan"] != "" {
		t.Errorf("steps %v", st)
	}
	if e.src.requests() != 0 {
		t.Errorf("searched although nothing could be dispatched: %d requests", e.src.requests())
	}
	if row := e.runRow(res.RunID); !strings.Contains(row.Error, "connection refused") || row.FinishedAt == nil {
		t.Errorf("run row %+v", row)
	}
}

func TestPlanKeepsNoSearchState(t *testing.T) {
	e := newEnv(t, false)
	res := e.run(KindPlan)
	if !res.DryRun || res.Stats.WouldAdd != 11 || e.dl.calls() != 0 {
		t.Fatalf("plan: dry %v, stats %+v, client calls %d", res.DryRun, res.Stats, e.dl.calls())
	}
	states, err := e.st.ListSearchStates(context.Background())
	if err != nil || len(states) != 0 {
		t.Errorf("plan stored search states: %v %v", states, err)
	}
	if b, _ := e.st.CacheGet(context.Background(), "planner:feeds_polled_at"); b != nil {
		t.Errorf("plan stamped the feed poll")
	}
	if row := e.runRow(res.RunID); row.Kind != "plan" || !row.DryRun {
		t.Errorf("row %+v", row)
	}
}

func TestSingleFlight(t *testing.T) {
	e := newEnv(t, true)
	e.al.block = make(chan struct{})
	done := make(chan error)
	go func() {
		_, err := e.orc.Run(context.Background(), OptionsFor(KindSync))
		done <- err
	}()
	for {
		e.al.mu.Lock()
		started := e.al.calls > 0
		e.al.mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := e.orc.Run(context.Background(), OptionsFor(KindRun)); !errors.Is(err, ErrBusy) {
		t.Errorf("concurrent run: %v, want ErrBusy", err)
	}
	close(e.al.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestQuietTrackingLeavesNoRow(t *testing.T) {
	e := newEnv(t, false)
	res := e.run(KindTrack)
	if res.RunID != 0 || e.dl.lists != 1 {
		t.Fatalf("run id %d, lists %d", res.RunID, e.dl.lists)
	}
	if runs, _ := e.st.ListRuns(context.Background(), 0); len(runs) != 0 {
		t.Errorf("quiet tracking recorded %d runs", len(runs))
	}
	e.dl.listErr = errors.New("down")
	res = e.run(KindTrack)
	if res.RunID == 0 || stepStatus(res)["track"] != StatusDegraded {
		t.Errorf("failed tracking: id %d, steps %v", res.RunID, stepStatus(res))
	}
}

func TestCancelledRunIsRecorded(t *testing.T) {
	e := newEnv(t, true)
	e.al.block = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *Result)
	go func() {
		res, _ := e.orc.Run(ctx, OptionsFor(KindRun))
		done <- res
	}()
	for {
		e.al.mu.Lock()
		started := e.al.calls > 0
		e.al.mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	res := <-done
	if !errors.Is(res.Err, context.Canceled) {
		t.Fatalf("err %v", res.Err)
	}
	if row := e.runRow(res.RunID); row.FinishedAt == nil || !strings.Contains(row.Error, "canceled") {
		t.Errorf("row %+v", row)
	}
}

// An alias added while the service runs is matched after Reload, without a new run.
func TestReloadPicksUpAliases(t *testing.T) {
	e := newEnv(t, true)
	if err := e.orc.Reload(context.Background()); err != nil {
		t.Fatalf("reload before the first run: %v", err)
	}
	e.run(KindPlan)
	const name = "[SubsPlease] Totally Different Name - 01 (1080p).mkv"
	if m := e.orc.eng.IdentifyName(name); m.Identified {
		t.Fatalf("matched before the alias: %+v", m)
	}
	ed := recognition.Editor{Store: e.st}
	if err := ed.AddAlias(context.Background(), 130003, "Totally Different Name"); err != nil {
		t.Fatal(err)
	}
	if err := e.orc.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m := e.orc.eng.IdentifyName(name); !m.Identified || m.SeriesID != 130003 {
		t.Errorf("after Reload: %+v", m)
	}
	if e.orc.Busy() {
		t.Error("Busy while idle")
	}
}

func TestSettingsChangedInTheUIApplyToTheNextRun(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, true)
	// The config file says dry run; the user turns it off in the web UI, no restart.
	if _, err := settings.SetMany(ctx, e.st, e.cfg, map[string]string{"mode": config.ModeAuto}); err != nil {
		t.Fatal(err)
	}
	res := e.run(KindRun)
	if res.DryRun || res.Err != nil || len(e.dl.adds) != 11 {
		t.Fatalf("dry %v, err %v, adds %d", res.DryRun, res.Err, len(e.dl.adds))
	}
	if !e.cfg.DryRun() {
		t.Error("the loaded config was changed")
	}
	// Back on: the next run adds nothing.
	if err := settings.Reset(ctx, e.st, "mode"); err != nil {
		t.Fatal(err)
	}
	if res := e.run(KindRun); !res.DryRun {
		t.Error("removing the stored mode did not bring dry run back")
	}
	// A stored value that does not decode never stops a run; it is skipped.
	if err := e.st.SetSettingJSON(ctx, "schedule.backfill", "sometime"); err != nil {
		t.Fatal(err)
	}
	if res := e.run(KindRun); res.Err != nil || !res.DryRun {
		t.Errorf("broken override: err %v, dry %v", res.Err, res.DryRun)
	}
}

// Completed downloads make the media servers rescan; a server that fails does not fail the
// run, and nothing completing asks nobody.
func TestCompletedDownloadsRefreshMediaServers(t *testing.T) {
	e := newEnv(t, false)
	ms := mediaservertest.NewFake()
	e.orc.d.MediaServers = []mediaserver.Server{ms}
	e.run(KindRun)
	if got := ms.Refreshed(); len(got) != 0 {
		t.Fatalf("refreshed %v before anything completed", got)
	}
	e.dl.mu.Lock()
	for h, tr := range e.dl.torrents {
		tr.State, tr.Progress = client.StateCompleted, 1
		e.dl.torrents[h] = tr
	}
	e.dl.mu.Unlock()
	res := e.run(KindTrack)
	if got := ms.Refreshed(); len(got) != 1 || len(got[0]) != 0 {
		t.Fatalf("refreshed %v, want one whole-library rescan", got)
	}
	if res.Stats.Completed == 0 {
		t.Fatalf("stats %+v", res.Stats)
	}
	ms.SetUnauthorized(true)
	e.dl.mu.Lock()
	e.dl.torrents["again"] = client.Torrent{Hash: "again", Name: "again", State: client.StateCompleted, Progress: 1,
		Tags: []string{"mimamori"}}
	e.dl.mu.Unlock()
	e.run(KindTrack) // must not fail
}

type panicSource struct{}

func (panicSource) Name() string { return "panic" }
func (panicSource) Search(context.Context, source.Query) ([]source.Release, error) {
	panic("planner exploded")
}

func TestRunRecoversPanic(t *testing.T) {
	e := newEnv(t, true)
	var logs bytes.Buffer
	orc := New(e.cfg, Deps{Store: e.st, List: e.al, Source: panicSource{}, Client: e.dl,
		Now: func() time.Time { return testNow }, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	res, err := orc.Run(context.Background(), OptionsFor(KindRun))
	if err == nil || !strings.Contains(err.Error(), "planner exploded") {
		t.Fatalf("Run error = %v, want the panic value", err)
	}
	if res == nil || res.RunID == 0 {
		t.Fatalf("result %+v", res)
	}
	if row := e.runRow(res.RunID); row.FinishedAt == nil || !strings.Contains(row.Error, "planner exploded") {
		t.Errorf("run row %+v, want failed with the panic", row)
	}
	if orc.Busy() {
		t.Error("Busy after a panic")
	}
	if !strings.Contains(logs.String(), "planner exploded") || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("log lacks the panic and stack: %s", logs.String())
	}
}

func TestSeriesRunSearchesOnlyChosenSeries(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	e.run(KindSync)
	// Bocchi is backed off for a day with the episodes it wants now: a backfill skips it.
	if err := e.st.SaveSearchState(ctx, store.SearchState{SeriesID: 130003, Attempts: 3, LastSearchAt: testNow,
		NextSearchAt: testNow.Add(24 * time.Hour), Wanted: []int{6, 7, 8, 9, 10, 11, 12}}); err != nil {
		t.Fatal(err)
	}
	res := e.run(KindSeries, func(o *Options) { o.SeriesIDs = []int64{130003} })
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if res.Kind != KindSeries || e.runRow(res.RunID).Kind != "series" {
		t.Errorf("kind %q, row %+v", res.Kind, e.runRow(res.RunID))
	}
	if len(res.Plan.Queries) == 0 {
		t.Fatalf("Bocchi was not searched although asked for:\n%s", planText(t, res))
	}
	for _, q := range res.Plan.Queries {
		if q.SeriesID != 130003 {
			t.Errorf("query %+v is not for Bocchi", q)
		}
	}
	if res.Stats.SeriesWanted != 1 || len(res.Plan.Picks) == 0 {
		t.Errorf("stats %+v, picks %v", res.Stats, res.Plan.Picks)
	}
	for _, p := range res.Plan.Picks {
		if p.SeriesID != 130003 {
			t.Errorf("pick %+v is not for Bocchi", p)
		}
	}
}

func TestSeriesRunNeedsSeries(t *testing.T) {
	e := newEnv(t, true)
	if _, err := e.orc.Run(context.Background(), OptionsFor(KindSeries)); !errors.Is(err, ErrNoSeries) {
		t.Fatalf("err %v, want ErrNoSeries", err)
	}
}

type failingPlayed struct{ *mediaservertest.Fake }

func (failingPlayed) Played(context.Context) ([]mediaserver.Played, error) {
	return nil, errors.New("jellyfin: connection refused")
}

// A media server that cannot list what was played skips the progress sync with a warning;
// the sync run itself succeeds.
func TestWatchSyncReadErrorOnlyWarns(t *testing.T) {
	e := newEnv(t, true)
	var log bytes.Buffer
	e.orc.d.Log = slog.New(slog.NewTextHandler(&log, nil))
	acc, entries := animelisttest.Sample()
	e.orc.d.List = listsync.New(animelisttest.NewFake(acc, entries...), []string{"CURRENT", "COMPLETED"})
	e.orc.d.MediaServers = []mediaserver.Server{failingPlayed{mediaservertest.NewFake()}}
	res := e.run(KindSync)
	if res.Err != nil || res.Sync == nil {
		t.Fatalf("run err %v, sync %+v", res.Err, res.Sync)
	}
	if !strings.Contains(log.String(), "jellyfin-sync: skipped") || !strings.Contains(log.String(), "level=WARN") {
		t.Errorf("log %q", log.String())
	}
}
