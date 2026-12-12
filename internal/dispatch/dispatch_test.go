// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// fakeClient is an in-memory download client that records every call.
type fakeClient struct {
	torrents  map[string]client.Torrent
	adds      []client.AddRequest
	removed   []string
	deleted   []bool
	listCalls int
	addErr    error
	listErr   error
	removeErr error
	// onAdd changes a torrent as the client lists it after the add.
	onAdd func(*client.Torrent)
}

func newFake() *fakeClient { return &fakeClient{torrents: map[string]client.Torrent{}} }

func (f *fakeClient) calls() int { return f.listCalls + len(f.adds) + len(f.removed) }

func (f *fakeClient) Add(_ context.Context, req client.AddRequest) error {
	if f.addErr != nil {
		return f.addErr
	}
	f.adds = append(f.adds, req)
	h := strings.TrimPrefix(req.Magnet, "magnet:?xt=urn:btih:")
	if i := strings.Index(h, "&"); i >= 0 {
		h = h[:i]
	}
	if req.URL != "" {
		h = strings.TrimSuffix(filepath.Base(req.URL), ".torrent")
	}
	if req.InfoHash != "" {
		h = req.InfoHash
	}
	t := client.Torrent{Hash: h, Name: h, State: client.StateQueued, SavePath: req.SavePath, Tags: req.Tags,
		Category: req.Category, Stopped: req.Paused}
	if f.onAdd != nil {
		f.onAdd(&t)
	}
	f.torrents[h] = t
	return nil
}

func (f *fakeClient) List(_ context.Context, tag string) ([]client.Torrent, error) {
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []client.Torrent
	for _, t := range f.torrents {
		for _, g := range t.Tags {
			if tag == "" || g == tag {
				out = append(out, t)
				break
			}
		}
	}
	return out, nil
}

func (f *fakeClient) Remove(_ context.Context, hash string, deleteFiles bool) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, hash)
	f.deleted = append(f.deleted, deleteFiles)
	delete(f.torrents, hash)
	return nil
}

type fakeScanner struct {
	scanned []int64
	err     error
	// onScan stands in for what the scan finds.
	onScan func(id int64)
}

func (f *fakeScanner) ScanSeries(_ context.Context, id int64, _ bool) (*library.Report, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.onScan != nil {
		f.onScan(id)
	}
	f.scanned = append(f.scanned, id)
	return &library.Report{}, nil
}

type env struct {
	t    *testing.T
	st   *store.Store
	fc   *fakeClient
	sc   *fakeScanner
	root string
	now  time.Time
	d    *Dispatcher
}

func setup(t *testing.T, mod func(*Options)) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for id, title := range map[int64]string{1: "Show One", 2: "Show Two"} {
		if err := st.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: title, Monitored: true}); err != nil {
			t.Fatal(err)
		}
	}
	e := &env{t: t, st: st, fc: newFake(), sc: &fakeScanner{}, root: t.TempDir(),
		now: time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)}
	opts := Options{Root: e.root, FolderTemplate: "{title}", Category: "anime", StallTimeout: 6 * time.Hour,
		Now: func() time.Time { return e.now }}
	if mod != nil {
		mod(&opts)
	}
	e.d = New(st, e.fc, e.sc, opts)
	return e
}

func pick(series int64, hash string, eps ...int) planner.Pick {
	return planner.Pick{SeriesID: series, SeriesTitle: "Show", Episodes: eps,
		Release: source.Release{InfoHash: hash, Title: "[Grp] Show - " + hash, Link: "https://nyaa.si/download/" + hash + ".torrent"}}
}

func plan(picks ...planner.Pick) *planner.Plan { return &planner.Plan{Picks: picks} }

func (e *env) downloads() map[string]store.Download {
	e.t.Helper()
	rows, err := e.st.ListDownloads(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	m := map[string]store.Download{}
	for _, r := range rows {
		m[r.InfoHash] = r
	}
	return m
}

func (e *env) dispatch(p *planner.Plan) *Report {
	e.t.Helper()
	rep, err := e.d.Dispatch(context.Background(), 0, p)
	if err != nil {
		e.t.Fatal(err)
	}
	return rep
}

func (e *env) track() *TrackReport {
	e.t.Helper()
	rep, err := e.d.Track(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return rep
}

func (e *env) set(hash string, f func(*client.Torrent)) {
	t := e.fc.torrents[hash]
	f(&t)
	e.fc.torrents[hash] = t
}

func TestAddCreatesFolderAndRecords(t *testing.T) {
	e := setup(t, nil)
	rep := e.dispatch(plan(pick(1, "aaa", 3, 4)))
	if rep.Count(ActionAdded) != 1 || len(e.fc.adds) != 1 {
		t.Fatalf("report %+v, adds %d", rep.Entries, len(e.fc.adds))
	}
	req := e.fc.adds[0]
	dir := filepath.Join(e.root, "Show One")
	if req.SavePath != dir || req.Category != "anime" || req.URL == "" ||
		strings.Join(req.Tags, ",") != "mimamori,mimamori-1" {
		t.Errorf("request = %+v", req)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("series folder not created: %v", err)
	}
	d := e.downloads()["aaa"]
	if d.State != store.DownloadQueued || d.SeriesID == nil || *d.SeriesID != 1 ||
		d.EpFrom == nil || *d.EpFrom != 3 || *d.EpTo != 4 || d.SavePath != dir {
		t.Errorf("row = %+v", d)
	}
	s, _ := e.st.GetSeries(context.Background(), 1)
	if s.FolderPath == nil || *s.FolderPath != "Show One" {
		t.Errorf("folder_path = %v", s.FolderPath)
	}
}

func TestMagnetEscapesTitle(t *testing.T) {
	e := setup(t, nil)
	p := pick(1, "bbb", 1)
	p.Release.Link = ""
	p.Release.Title = "[Grp] Show\nhttp://10.0.0.99/evil.torrent"
	e.dispatch(plan(p))
	if len(e.fc.adds) != 1 {
		t.Fatalf("adds = %d", len(e.fc.adds))
	}
	m := e.fc.adds[0].Magnet
	if !strings.Contains(m, "%0A") || strings.Contains(m, "\n") {
		t.Errorf("magnet = %q", m)
	}
}

func TestBatchRowCoversWholeRange(t *testing.T) {
	e := setup(t, nil)
	p := pick(1, "bbb", 5, 6)
	p.Batch = true
	p.Match.Episodes = &release.Episodes{First: 1, Last: 12}
	e.dispatch(plan(p))
	if d := e.downloads()["bbb"]; *d.EpFrom != 1 || *d.EpTo != 12 {
		t.Errorf("batch range = %d..%d", *d.EpFrom, *d.EpTo)
	}
}

func TestDispatchIsIdempotent(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	rep := e.dispatch(plan(pick(1, "aaa", 1)))
	if len(e.fc.adds) != 1 || rep.Count(ActionSkipped) != 1 {
		t.Errorf("adds %d, report %+v", len(e.fc.adds), rep.Entries)
	}
	// Also when the first row ended in another state: the hash is archived for good.
	e.fc.torrents = map[string]client.Torrent{}
	e.dispatch(plan(pick(1, "aaa", 1)))
	if len(e.fc.adds) != 1 {
		t.Error("re-added an archived info hash")
	}
}

func TestAdoptTorrentAlreadyInClient(t *testing.T) {
	e := setup(t, nil)
	e.fc.torrents["ccc"] = client.Torrent{Hash: "ccc", State: client.StateDownloading, SavePath: "/dl/Show One",
		Tags: []string{"mimamori", "mimamori-1"}}
	rep := e.dispatch(plan(pick(1, "CCC", 2)))
	if rep.Count(ActionAdopted) != 1 || len(e.fc.adds) != 0 {
		t.Fatalf("report %+v, adds %d", rep.Entries, len(e.fc.adds))
	}
	if d := e.downloads()["ccc"]; d.State != store.DownloadDownloading || *d.EpFrom != 2 || d.SavePath != "/dl/Show One" {
		t.Errorf("row = %+v", d)
	}
}

func TestAdoptFinishedTorrentIsQueuedThenPostProcessed(t *testing.T) {
	e := setup(t, nil)
	e.fc.torrents["ccc"] = client.Torrent{Hash: "ccc", State: client.StateCompleted, SavePath: "/dl/Show One",
		Tags: []string{"mimamori", "mimamori-1"}}
	e.dispatch(plan(pick(1, "ccc", 2)))
	if d := e.downloads()["ccc"]; d.State != store.DownloadQueued {
		t.Fatalf("row = %+v", d)
	}
	rep := e.track()
	if d := e.downloads()["ccc"]; d.State != store.DownloadCompleted || len(rep.Completed) != 1 || len(e.sc.scanned) != 1 {
		t.Errorf("row %+v, report %+v, scanned %v", d, rep, e.sc.scanned)
	}
}

// A crash between Add and the database write leaves a tagged torrent without a row.
// Dispatch adopts it when the plan picks it again; Track finds it by its tag otherwise.
func TestCrashAfterAddRecoversViaTags(t *testing.T) {
	e := setup(t, nil)
	e.fc.torrents["ddd"] = client.Torrent{Hash: "ddd", Name: "[Grp] Show Two - 07 [1080p].mkv", State: client.StateDownloading,
		SavePath: "/dl/Show Two", Tags: []string{"mimamori", "mimamori-2"}, Seeds: 3}
	// A torrent of another tool, and one of a series we do not know, stay untouched.
	e.fc.torrents["eee"] = client.Torrent{Hash: "eee", State: client.StateDownloading, Tags: []string{"mimamori"}}
	e.fc.torrents["fff"] = client.Torrent{Hash: "fff", State: client.StateDownloading, Tags: []string{"mimamori-999"}}

	rep := e.track()
	if len(rep.Adopted) != 1 || rep.Adopted[0] != "ddd" {
		t.Fatalf("adopted = %v", rep.Adopted)
	}
	d := e.downloads()["ddd"]
	if d.SeriesID == nil || *d.SeriesID != 2 || d.EpFrom == nil || *d.EpFrom != 7 || d.State != store.DownloadDownloading {
		t.Errorf("row = %+v", d)
	}
	if len(e.downloads()) != 1 {
		t.Errorf("unrelated torrents recorded: %v", e.downloads())
	}
	// The planner picking the same release afterwards must not add it again.
	e.dispatch(plan(pick(2, "ddd", 7)))
	if len(e.fc.adds) != 0 {
		t.Error("added a torrent that was recovered")
	}
}

// TestTrackStoresProgress: every poll stores the progress the client reports, and a completed
// download 1, so a download that vanishes later is judged by it.
func TestTrackStoresProgress(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.set("aaa", func(t *client.Torrent) { t.State, t.Progress = client.StateDownloading, 0.37; t.Seeds = 5 })
	e.track()
	if p := e.downloads()["aaa"].Progress; p != 0.37 {
		t.Errorf("progress while downloading = %v, want 0.37", p)
	}
	// The client's progress stays 0.37: completion alone stores 1.
	e.set("aaa", func(t *client.Torrent) { t.State = client.StateCompleted })
	e.track()
	if d := e.downloads()["aaa"]; d.State != store.DownloadCompleted || d.Progress != 1 {
		t.Errorf("completed row = %+v, want progress 1", d)
	}
}

func TestCompletionRescansSeries(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.set("aaa", func(t *client.Torrent) { t.State, t.Progress = client.StateDownloading, 0.4; t.Seeds = 5 })
	if rep := e.track(); len(rep.Completed) != 0 || len(e.sc.scanned) != 0 {
		t.Fatalf("early completion: %+v", rep)
	}
	if e.downloads()["aaa"].State != store.DownloadDownloading {
		t.Error("state not updated while downloading")
	}

	e.set("aaa", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.sc.err = errors.New("disk busy")
	rep := e.track()
	if len(rep.Errors) != 1 || e.downloads()["aaa"].State == store.DownloadCompleted {
		t.Fatalf("a failed rescan must keep the row active: %+v", rep)
	}
	// It still stores progress 1: should the torrent vanish before a rescan succeeds, its
	// file counts.
	if p := e.downloads()["aaa"].Progress; p != 1 {
		t.Errorf("progress after a failed rescan = %v, want 1", p)
	}
	e.sc.err = nil
	rep = e.track()
	d := e.downloads()["aaa"]
	if len(rep.Completed) != 1 || len(e.sc.scanned) != 1 || e.sc.scanned[0] != 1 ||
		d.State != store.DownloadCompleted || d.FinishedAt == nil || !d.FinishedAt.Equal(e.now) {
		t.Errorf("rep %+v scanned %v row %+v", rep, e.sc.scanned, d)
	}
	e.track() // done rows are not scanned again
	if len(e.sc.scanned) != 1 {
		t.Error("rescanned a completed download")
	}
}

func TestStalledDownloadIsRemoved(t *testing.T) {
	{
		e := setup(t, nil)
		e.dispatch(plan(pick(1, "aaa", 1)))
		e.set("aaa", func(t *client.Torrent) { t.State, t.Seeds = client.StateDownloading, 0 })

		e.track() // starts the clock
		e.now = e.now.Add(5 * time.Hour)
		e.track()
		if len(e.fc.removed) != 0 {
			t.Fatal("removed before the timeout")
		}
		// Seeds alone do not reset the clock.
		e.set("aaa", func(t *client.Torrent) { t.Seeds = 2 })
		e.track()
		if d := e.downloads()["aaa"]; d.StalledSince == nil {
			t.Fatalf("seeds cleared stalled_since: %+v", d)
		}
		// Progress does.
		e.set("aaa", func(t *client.Torrent) { t.Progress = 0.1 })
		e.track()
		if d := e.downloads()["aaa"]; d.StalledSince != nil {
			t.Fatalf("stalled_since not cleared: %+v", d)
		}
		e.set("aaa", func(t *client.Torrent) { t.State, t.Seeds = client.StateStalled, 0 })
		e.track()
		e.now = e.now.Add(5*time.Hour + 59*time.Minute)
		e.track()
		if len(e.fc.removed) != 0 {
			t.Fatal("removed before the timeout, second window")
		}
		e.now = e.now.Add(time.Minute)
		rep := e.track()

		d := e.downloads()["aaa"]
		if len(rep.Stalled) != 1 || len(e.fc.removed) != 1 || !e.fc.deleted[0] ||
			d.State != store.DownloadRemoved || !strings.HasPrefix(d.Error, "stalled:") {
			t.Fatalf("rep %+v removed %v deleteFiles %v row %+v", rep, e.fc.removed, e.fc.deleted, d)
		}
		// The hash stays archived, so it is never picked or added again.
		e.dispatch(plan(pick(1, "aaa", 1)))
		if len(e.fc.adds) != 1 {
			t.Error("re-added a stalled release")
		}
	}
}

func TestSeededDownloadWithoutProgressIsRemoved(t *testing.T) {
	for _, c := range []struct {
		paused bool
		seeds  int
	}{{false, 3}, {true, 3}, {true, 0}} {
		paused := c.paused
		e := setup(t, nil)
		e.dispatch(plan(pick(1, "aaa", 1)))
		e.set("aaa", func(t *client.Torrent) {
			t.State, t.Seeds, t.Progress, t.Stopped = client.StateDownloading, c.seeds, 0.2, paused
		})
		e.track() // sees the progress
		e.track() // no further progress: starts the clock (unless paused)
		e.now = e.now.Add(DefaultStallTimeout)
		rep := e.track()
		d := e.downloads()["aaa"]
		if paused {
			if len(e.fc.removed) != 0 || d.StalledSince != nil {
				t.Errorf("paused download timed out: %+v", d)
			}
			continue
		}
		if len(rep.Stalled) != 1 || len(e.fc.removed) != 1 || !strings.HasPrefix(d.Error, "stalled: no progress for") {
			t.Errorf("rep %+v removed %v row %+v", rep, e.fc.removed, d)
		}
	}
}

func TestQueuedWithoutSeedsIsNotStalled(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.track()
	e.now = e.now.Add(24 * time.Hour)
	e.track()
	if len(e.fc.removed) != 0 {
		t.Error("removed a queued torrent")
	}
}

func TestFailedAndVanished(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1), pick(1, "bbb", 2)))
	e.set("aaa", func(t *client.Torrent) { t.State, t.Error = client.StateFailed, "ep.mkv already exists" })
	delete(e.fc.torrents, "bbb")

	rep := e.track()
	if len(rep.Vanished) != 0 || len(rep.Failed) != 1 {
		t.Fatalf("a new torrent counts as vanished inside the grace period: %+v", rep)
	}
	e.now = e.now.Add(time.Hour)
	if rep = e.track(); len(rep.Vanished) != 1 {
		t.Fatalf("rep %+v", rep)
	}
	dl := e.downloads()
	if dl["aaa"].State != store.DownloadFailed || dl["aaa"].Error != "ep.mkv already exists" || dl["bbb"].State != store.DownloadRemoved {
		t.Errorf("rows %+v", dl)
	}
}

func TestAddFailureIsReportedAndRetried(t *testing.T) {
	e := setup(t, nil)
	run, err := e.st.StartRun(context.Background(), "run", false, e.now)
	if err != nil {
		t.Fatal(err)
	}
	e.fc.addErr = errors.New("qbittorrent down")
	rep, err := e.d.Dispatch(context.Background(), run, plan(pick(1, "aaa", 1), pick(2, "bbb", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Count(ActionFailed) != 2 || len(e.downloads()) != 0 {
		t.Fatalf("report %+v rows %v", rep.Entries, e.downloads())
	}
	ds, _ := e.st.ListDecisions(context.Background(), run)
	if len(ds) != 2 || ds[0].Verdict != store.VerdictSkipped || !strings.Contains(ds[0].Reasons[len(ds[0].Reasons)-1], "qbittorrent down") {
		t.Errorf("decisions = %+v", ds)
	}
	e.fc.addErr = nil
	if rep := e.dispatch(plan(pick(1, "aaa", 1))); rep.Count(ActionAdded) != 1 {
		t.Errorf("not retried: %+v", rep.Entries)
	}
}

func TestListFailureChangesNothing(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.fc.listErr = errors.New("boom")
	if _, err := e.d.Track(context.Background()); err == nil {
		t.Error("Track must fail when the client cannot be listed")
	}
	if _, err := e.d.Dispatch(context.Background(), 0, plan(pick(1, "zzz", 1))); err == nil || len(e.fc.adds) != 1 {
		t.Error("Dispatch must not add blindly when the client cannot be listed")
	}
}

func TestDryRunMakesNoClientCalls(t *testing.T) {
	e := setup(t, func(o *Options) { o.DryRun = true })
	run, _ := e.st.StartRun(context.Background(), "plan", true, e.now)
	rep, err := e.d.Dispatch(context.Background(), run, plan(pick(1, "aaa", 1), pick(2, "bbb", 4)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Track(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.fc.calls() != 0 {
		t.Errorf("dry run called the client %d times", e.fc.calls())
	}
	if rep.Count(ActionWouldAdd) != 2 || len(e.downloads()) != 0 {
		t.Errorf("report %+v rows %v", rep.Entries, e.downloads())
	}
	if _, err := os.Stat(filepath.Join(e.root, "Show One")); err == nil {
		t.Error("dry run created a folder")
	}
	var buf bytes.Buffer
	if err := rep.Write(&buf); err != nil || !strings.Contains(buf.String(), "would add: [Grp] Show - aaa") ||
		!strings.Contains(buf.String(), filepath.Join(e.root, "Show One")) {
		t.Errorf("output %q (%v)", buf.String(), err)
	}
}

func TestOptionsFromConfig(t *testing.T) {
	// The zero stall timeout falls back to six hours.
	d := New(nil, nil, nil, Options{})
	if d.opts.StallTimeout != DefaultStallTimeout {
		t.Errorf("stall timeout = %v", d.opts.StallTimeout)
	}
}

func TestLostDecisionsAreLogged(t *testing.T) {
	var logs bytes.Buffer
	e := setup(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	_ = e.st.Close() // every SaveDecisions fails now
	ent := &Entry{Pick: pick(1, "aaaa", 1)}
	e.d.pause(context.Background(), 7, ent, "low space")
	e.d.fail(context.Background(), 7, ent, addTarget{SeriesID: 1}, errors.New("boom"))
	if n := strings.Count(logs.String(), "could not save the decision"); n != 2 {
		t.Errorf("%d warnings, want 2: %s", n, logs.String())
	}
}

// addTitled adds one release of the series with a release title of group g.
func (e *env) addTitled(series int64, hash, g string, ep int) {
	e.t.Helper()
	p := pick(series, hash, ep)
	p.Release.Title = "[" + g + "] Show - " + hash + ".mkv"
	e.dispatch(plan(p))
	e.set(hash, func(t *client.Torrent) { t.Name = p.Release.Title })
}

func (e *env) lock(series int64) (store.GroupLock, error) {
	return e.st.GroupLock(context.Background(), series)
}

func TestAddDoesNotLockGroupCompletionDoes(t *testing.T) {
	e := setup(t, nil)
	e.addTitled(1, "a1", "GroupA", 1)
	for i := 2; i <= 9; i++ {
		e.addTitled(1, fmt.Sprintf("b%d", i), "GroupB", i)
	}
	if _, err := e.lock(1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("lock after the adds: %v", err)
	}
	e.set("a1", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.set("b2", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	l, err := e.lock(1)
	if err != nil || l.Group != "GroupB" || l.Origin != store.LockOriginDownload {
		t.Fatalf("lock = %+v, %v", l, err)
	}
	// A later completion of another group does not change it.
	e.addTitled(1, "c10", "GroupC", 10)
	e.set("c10", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	if l, _ := e.lock(1); l.Group != "GroupB" {
		t.Errorf("lock changed to %+v", l)
	}
}

func TestCompletionLockTieTakesFirstCompleted(t *testing.T) {
	e := setup(t, nil)
	e.addTitled(1, "a1", "GroupA", 1)
	e.addTitled(1, "b2", "GroupB", 2)
	e.set("b2", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	if l, _ := e.lock(1); l.Group != "GroupB" {
		t.Errorf("lock = %+v, want GroupB", l)
	}
}

func TestFailedOrRemovedFirstDownloadLeavesNoLock(t *testing.T) {
	e := setup(t, nil)
	e.addTitled(1, "a1", "GroupA", 1)
	e.addTitled(1, "a2", "GroupA", 2)
	e.set("a1", func(t *client.Torrent) { t.State, t.Error = client.StateFailed, "boom" })
	delete(e.fc.torrents, "a2")
	e.now = e.now.Add(time.Hour)
	e.track()
	if _, err := e.lock(1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a failed or removed download locked: %v", err)
	}
}

func TestFailedDownloadKeepsManualAndInferredLock(t *testing.T) {
	ctx := context.Background()
	e := setup(t, nil)
	if err := e.st.SetGroupLock(ctx, 1, "Manual", e.now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.LockGroupIfUnset(ctx, 2, "Inferred", store.LockOriginInferred, e.now); err != nil {
		t.Fatal(err)
	}
	e.addTitled(1, "a1", "GroupA", 1)
	e.addTitled(2, "a2", "GroupA", 1)
	e.set("a1", func(t *client.Torrent) { t.State, t.Error = client.StateFailed, "boom" })
	e.set("a2", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	if l, _ := e.lock(1); l.Group != "Manual" || l.Origin != store.LockOriginManual {
		t.Errorf("manual lock = %+v", l)
	}
	if l, _ := e.lock(2); l.Group != "Inferred" || l.Origin != store.LockOriginInferred {
		t.Errorf("inferred lock = %+v", l)
	}
}

func TestCompletionKeepsUnlockedSeriesUnlocked(t *testing.T) {
	e := setup(t, nil)
	if err := e.st.UnlockGroup(context.Background(), 2, e.now); err != nil {
		t.Fatal(err)
	}
	e.addTitled(2, "c1", "SubsPlease", 1)
	e.set("c1", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	if l, _ := e.lock(2); l.Origin != store.LockOriginUnlocked || l.Group != "" {
		t.Errorf("unlocked series got %+v", l)
	}
}

func TestDryRunAndNoGroupDoNotLock(t *testing.T) {
	ctx := context.Background()
	e := setup(t, func(o *Options) { o.DryRun = true })
	p := pick(1, "aaa", 1)
	p.Release.Title = "[SubsPlease] Show One - 01 (1080p).mkv"
	e.dispatch(plan(p))
	if _, err := e.st.GroupLock(ctx, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("dry run locked: %v", err)
	}
	e = setup(t, nil)
	p.Release.Title = "Show One - 01 (1080p).mkv"
	e.dispatch(plan(p))
	if _, err := e.st.GroupLock(ctx, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no group locked: %v", err)
	}
}
