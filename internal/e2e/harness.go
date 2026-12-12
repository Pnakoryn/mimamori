// SPDX-License-Identifier: GPL-3.0-or-later

// Package e2e runs the whole pipeline (AniList sync, library scan, nyaa search, planning,
// dispatch to qBittorrent) against fake services and compares the outcome with the
// expectations of a YAML scenario file.
//
// The fakes are real HTTP servers on the loopback interface, fed from the scenario: the
// AniList list refers to entries of testdata/catalog/anilist.json, the library is a tree of
// empty files (or a copy of a fixture tree), nyaa serves the scenario's feeds and
// qBittorrent keeps the torrents it is given. The production clients and the orchestrator
// are used unchanged, so a scenario exercises the components across their boundaries.
// Nothing leaves the machine.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mal"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/source/torznab"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// clock is the shared fake time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// Sleep returns at once: fake time does not pass by waiting.
func (c *clock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// repoRoot finds the directory with go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func loadCatalog(t *testing.T, root string) map[int]map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "testdata", "catalog", "anilist.json")) //nolint:gosec // G304: fixture path in the repository
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(b, &entries); err != nil {
		t.Fatal(err)
	}
	out := make(map[int]map[string]any, len(entries))
	for _, e := range entries {
		delete(e, "corpus")
		out[int(e["id"].(float64))] = e
	}
	return out
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o750)
		}
		return os.WriteFile(dst, []byte("x"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func parseDur(t *testing.T, s string) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(s)
	if err != nil {
		t.Fatalf("duration %q: %v", s, err)
	}
	return d
}

// buildConfig maps the scenario's settings to a configuration pointing at the fakes.
func buildConfig(t *testing.T, s *Scenario, libRoot, dataDir, qbitURL, nyaaURL, toshoURL string) *config.Config {
	t.Helper()
	cfg := config.Defaults()
	cfg.LibraryRoot, cfg.DataDir = libRoot, dataDir
	cfg.Mode = config.ModeAuto // each step decides
	cfg.AniList.Token = "e2e-token"
	cfg.QBittorrent.URL, cfg.QBittorrent.Password = qbitURL, "pw"
	cfg.Nyaa.BaseURL, cfg.Nyaa.MinInterval = nyaaURL, config.Duration(time.Millisecond)
	cfg.AnimeTosho.Enabled, cfg.AnimeTosho.BaseURL = s.Config.AnimeTosho, toshoURL
	cfg.AnimeTosho.MinInterval = config.Duration(time.Millisecond)
	c := s.Config
	cfg.Preferences.Groups = c.Groups
	if c.Resolution != nil {
		cfg.Preferences.Resolution = c.Resolution
	}
	if c.Statuses != nil {
		cfg.AniList.Statuses = c.Statuses
	}
	if c.StallTimeout != "" {
		cfg.Dispatch.StallTimeout = config.Duration(parseDur(t, c.StallTimeout))
	}
	cfg.Gates = applyGates(t, cfg.Gates, c.Gates)
	cfg.Mode = c.Mode
	if c.ApprovalExpire != "" {
		cfg.Approval.Expire = config.Duration(parseDur(t, c.ApprovalExpire))
	}
	return &cfg
}

// Run sets up the fakes of a scenario, runs every step and checks its expectations; once
// per variant when the scenario has variants.
func Run(t *testing.T, s *Scenario) {
	t.Helper()
	if s.Skip != "" {
		t.Skip(s.Skip)
	}
	if len(s.Variants) == 0 {
		run(t, s, nil)
		return
	}
	for i := range s.Variants {
		v := &s.Variants[i]
		t.Run(v.Name, func(t *testing.T) { run(t, s, v) })
	}
}

// applyGates lays a scenario's merge patch over a gate configuration.
func applyGates(t *testing.T, base gates.Config, p map[string]any) gates.Config {
	t.Helper()
	if p == nil {
		return base
	}
	c, err := base.Apply(gates.Patch(p))
	if err != nil {
		t.Fatalf("gates %v: %v", p, err)
	}
	return c
}

// storeMedia stores the scenario's language and format preferences as the settings page
// does: in the stored ranking, after the defaults were seeded.
func storeMedia(ctx context.Context, t *testing.T, st *store.Store, cfg *config.Config, mc *rules.MediaConfig) {
	t.Helper()
	if mc == nil {
		return
	}
	if _, err := rules.Seed(ctx, st, cfg.Preferences); err != nil {
		t.Fatal(err)
	}
	var rk rules.Ranking
	if err := st.GetSettingJSON(ctx, rules.SettingRanking, &rk); err != nil {
		t.Fatal(err)
	}
	rk.Media = mc
	if err := rk.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(ctx, rules.SettingRanking, rk); err != nil {
		t.Fatal(err)
	}
}

// storeVariant stores the variant's gate overrides once the store is open.
func storeVariant(ctx context.Context, t *testing.T, st *store.Store, v *Variant) {
	t.Helper()
	if v == nil {
		return
	}
	if v.StoredGates != nil {
		if err := st.SetSettingJSON(ctx, wanted.SettingGates, v.StoredGates); err != nil {
			t.Fatal(err)
		}
	}
	for id, p := range v.SeriesGates {
		if err := st.UpsertSeries(ctx, store.Series{ID: int64(id), Monitored: true}); err != nil {
			t.Fatal(err)
		}
		storetest.AniListID(ctx, t, st, int64(id))
		if err := st.SetSeriesGates(ctx, int64(id), gates.Patch(p).JSON()); err != nil {
			t.Fatal(err)
		}
	}
}

func run(t *testing.T, s *Scenario, v *Variant) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	root := repoRoot(t)

	w := &world{catalog: loadCatalog(t, root), list: s.AniList, mal: s.MAL, kitsu: s.Kitsu, feeds: expandFeeds(s.Feeds), tosho: expandFeeds(s.Tosho),
		subsplease: expandFeeds(s.Subsplease), torznab: expandFeeds(s.Torznab)}
	for _, e := range s.AniList {
		if w.catalog[e.ID] == nil {
			t.Fatalf("anilist id %d is not in testdata/catalog/anilist.json", e.ID)
		}
	}
	alURL, nyURL, qbURL := w.startServers(t)
	for _, tr := range s.Qbit {
		w.upsertTorrent(t, tr)
	}

	libRoot := t.TempDir()
	w.stash = t.TempDir()
	if s.LibraryFrom != "" {
		copyTree(t, filepath.Join(root, filepath.FromSlash(s.LibraryFrom)), libRoot)
	}
	writeLibrary(t, libRoot, s.Library)
	cfg := buildConfig(t, s, libRoot, t.TempDir(), qbURL, nyURL, w.toshoURL)
	if v != nil {
		cfg.Gates = applyGates(t, cfg.Gates, v.Gates)
	}
	storetest.Seed(t, cfg.DataDir)

	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	storeVariant(ctx, t, st, v)
	storeMedia(ctx, t, st, cfg, s.Config.Media)
	t.Cleanup(func() { _ = st.Close() })
	clk := &clock{t: s.Now}
	src, err := nyaa.New(nyaa.Options{BaseURL: nyURL, MinInterval: time.Millisecond, CacheTTL: -1, MaxRetries: -1,
		Store: st, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	var airing []source.Source
	if s.Config.Subsplease {
		sp, err := subsplease.New(subsplease.Options{BaseURL: w.subspleaseURL, MinInterval: time.Millisecond,
			CacheTTL: -1, MaxRetries: -1, Store: st, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		airing = append(airing, sp)
	}
	var indexers []source.Source
	if s.Config.Torznab {
		tz, err := torznab.New(torznab.Options{Name: "prowlarr", URL: w.torznabURL + "/1/", MinInterval: time.Millisecond,
			MaxRetries: -1, Store: st, Clock: clk,
			APIKey: func(context.Context) (string, error) { return torznabKey, nil }})
		if err != nil {
			t.Fatal(err)
		}
		source.RegisterLinkResolver(tz)
		indexers = append(indexers, tz)
	}
	var fallback source.Source
	if cfg.AnimeTosho.Enabled {
		at, err := animetosho.New(animetosho.Options{BaseURL: w.toshoURL, MinInterval: time.Millisecond,
			CacheTTL: -1, MaxRetries: -1, Store: st, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		fallback = at
	}
	qb, err := qbittorrent.New(cfg.QBittorrent, nil)
	if err != nil {
		t.Fatal(err)
	}
	// anime-relations: the fetch fails (the fake nyaa has no such file), so the embedded
	// snapshot is used.
	rel := relations.NewManager(st)
	rel.URL = nyURL + "/anime-relations.txt"
	lists := animelist.NewRegistry()
	lists.MustRegister(anilist.Adapter(anilist.WithSleep(clk.Sleep)))
	inst := adapters.DefaultLists(cfg)[0]
	inst.Settings["url"] = alURL
	alp, err := lists.Build(inst, provider.Deps{Now: clk.Now,
		Secrets: func(context.Context, string) (string, error) { return "e2e-token", nil }})
	if err != nil {
		t.Fatal(err)
	}
	al := listsync.New(alp, listsync.StatusesOf(inst))
	if len(s.MAL) > 0 || slices.ContainsFunc(s.Steps, func(st Step) bool { return st.SetMAL != nil }) {
		if s.MALAPI {
			// The real adapter against a fake of the API v2 (token as the web UI stores it).
			lists.MustRegister(mal.Adapter(mal.WithSleep(clk.Sleep)))
			minst := provider.Instance{Kind: provider.KindList, Name: mal.Type, Type: mal.Type,
				Settings: map[string]any{"url": w.malURL, "statuses": inst.Settings["statuses"]}}
			mp, err := lists.Build(minst, provider.Deps{Now: clk.Now,
				Secrets: func(context.Context, string) (string, error) { return malToken, nil }})
			if err != nil {
				t.Fatal(err)
			}
			al.Add(mp, listsync.StatusesOf(minst))
		} else {
			al.Add(malList{w}, listsync.StatusesOf(inst))
		}
	}
	if len(s.Kitsu) > 0 || slices.ContainsFunc(s.Steps, func(st Step) bool { return st.SetKitsu != nil }) {
		al.Add(w.startKitsu(t, clk.Now, clk.Sleep), listsync.StatusesOf(inst))
	}
	// The production mapping: provider data, anime-relations and the embedded offline
	// database (never downloaded here), with AniList as the metadata provider for entries
	// a list gives without media.
	metas := metadata.NewRegistry()
	metas.MustRegister(anilist.MetadataAdapter(anilist.WithSleep(clk.Sleep)))
	meta, err := metas.Build(provider.Instance{Kind: provider.KindMetadata, Name: anilist.Type, Type: anilist.Type,
		Settings: map[string]any{"url": alURL}}, provider.Deps{Now: clk.Now,
		Secrets: func(context.Context, string) (string, error) { return "e2e-token", nil }})
	if err != nil {
		t.Fatal(err)
	}
	off := idmap.NewOffline(st)
	off.URL = ""
	al.Metadata = []metadata.Provider{meta}
	if len(s.Offline) > 0 {
		// The offline database as a second metadata provider: it adds its titles.
		op, err := offlineProvider(t.TempDir(), s.Offline, provider.Deps{Now: clk.Now})
		if err != nil {
			t.Fatal(err)
		}
		al.Metadata = append(al.Metadata, op)
	}
	al.Mapping = listsync.Mapping{Offline: off, Relations: func() *idmap.DB { return idmap.RelationsDB(rel.Table()) }}
	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelError}))
	orc := orchestrator.New(cfg, orchestrator.Deps{Store: st, List: al, Source: src, Fallback: fallback, Airing: airing, Indexers: indexers, Client: qb, Relations: rel,
		Log: log, Now: clk.Now})

	svc := &approval.Service{Store: st, Client: qb, Now: clk.Now,
		Config: func(context.Context) *config.Config { return cfg }}
	// The manual search shares the sources (and so their rate limits) with the planner. A
	// dry-run step makes the manual grab a dry run too.
	stepDry := false
	mn := &manual.Service{Store: st, Source: src, Fallback: fallback, Indexers: indexers, Client: qb, Now: clk.Now,
		Config: func(context.Context) *config.Config {
			c := *cfg
			if stepDry {
				c.Mode = config.ModeDryRun
			}
			return &c
		}}
	for i := range s.Steps {
		step := &s.Steps[i]
		name := step.Name
		if name == "" {
			name = "step" + strconv.Itoa(i+1)
		}
		stepDry = step.DryRun
		t.Run(name, func(t *testing.T) { runStep(ctx, t, w, orc, svc, mn, st, clk, step, libRoot) })
		if t.Failed() {
			return
		}
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// upsertTorrent adds a torrent to the fake qBittorrent or updates the one with its hash.
func (w *world) upsertTorrent(t *testing.T, tr Torrent) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if tr.Release != "" {
		it, ok := w.findFeedLocked(tr.Release)
		if !ok {
			t.Fatalf("torrent %q matches no feed", tr.Release)
		}
		if tr.Hash == "" {
			tr.Hash = it.hash
		}
		if tr.Name == "" {
			tr.Name = it.Title
		}
	}
	tr.Hash = strings.ToLower(tr.Hash)
	for i, old := range w.torrents {
		if old.Hash == tr.Hash {
			if tr.State != "" {
				old.State = tr.State
			}
			if tr.Progress != 0 {
				old.Progress = tr.Progress
			}
			old.Seeds = tr.Seeds
			w.torrents[i] = old
			return
		}
	}
	w.torrents = append(w.torrents, tr)
}

func (w *world) findFeedLocked(sub string) (feedItem, bool) {
	for _, it := range slices.Concat(w.feeds, w.tosho, w.subsplease, w.torznab) {
		if strings.Contains(it.Title, sub) {
			return it, true
		}
	}
	return feedItem{}, false
}

func runStep(ctx context.Context, t *testing.T, w *world, orc *orchestrator.Orchestrator, svc *approval.Service,
	mn *manual.Service, st *store.Store, clk *clock, step *Step, libRoot string) {
	t.Helper()
	if step.Advance != "" {
		clk.advance(parseDur(t, step.Advance))
	}
	w.mu.Lock()
	if step.SetFeeds != nil {
		w.feeds = expandFeeds(step.SetFeeds)
	}
	w.feeds = append(expandFeeds(step.AddFeeds), w.feeds...)
	w.subsplease = append(expandFeeds(step.AddSubsplease), w.subsplease...)
	w.torznab = append(expandFeeds(step.AddTorznab), w.torznab...)
	if step.SetAniList != nil {
		w.list = step.SetAniList
	}
	if step.SetMAL != nil {
		w.mal = step.SetMAL
	}
	w.malDown = step.MALDown
	if step.SetKitsu != nil {
		w.kitsu = step.SetKitsu
	}
	w.kitsuDown = step.KitsuDown
	w.qbitDown, w.nyaaDown, w.aniListDown = step.QbitDown, step.NyaaDown, step.AniListDown
	w.nyaaBlocked, w.toshoDown, w.subspleaseDown = step.NyaaBlocked, step.ToshoDown, step.SubspleaseDown
	w.torznabDown = step.TorznabDown
	for _, sub := range step.DelQbit {
		it, ok := w.findFeedLocked(sub)
		if !ok {
			w.mu.Unlock()
			t.Fatalf("del_qbit %q matches no feed", sub)
		}
		w.torrents = slices.DeleteFunc(w.torrents, func(tr Torrent) bool { return tr.Hash == it.hash })
	}
	w.mu.Unlock()
	for _, tr := range step.SetQbit {
		w.upsertTorrent(t, tr)
	}
	writeLibrary(t, libRoot, step.AddLibrary)
	for _, f := range step.DelLibrary {
		if err := os.Remove(filepath.Join(libRoot, filepath.FromSlash(f))); err != nil {
			t.Fatal(err)
		}
	}
	if step.Unmount {
		entries, err := os.ReadDir(libRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if err := os.Rename(filepath.Join(libRoot, e.Name()), filepath.Join(w.stash, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if step.Remount {
		entries, err := os.ReadDir(w.stash)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if err := os.Rename(filepath.Join(w.stash, e.Name()), filepath.Join(libRoot, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, id := range step.ConfirmRemoval {
		if err := library.ConfirmRemoval(ctx, st, int64(id)); err != nil {
			t.Fatal(err)
		}
	}
	w.resetStep()
	for _, ls := range step.SetLedger {
		if _, err := ledger.Set(ctx, st, int64(ls.Series), episodeSet(t, ls.Episodes), store.EpisodeState(ls.State),
			ledger.ActorUser, ls.Reason, clk.Now()); err != nil {
			t.Fatalf("set_ledger %+v: %v", ls, err)
		}
	}

	for id, p := range step.SetSeriesGates {
		var err error
		if len(p) == 0 {
			err = st.ClearSeriesGates(ctx, int64(id))
		} else {
			err = st.SetSeriesGates(ctx, int64(id), gates.Patch(p).JSON())
		}
		if err != nil {
			t.Fatalf("set_series_gates %d: %v", id, err)
		}
	}

	if step.ResolveConflicts != "" {
		resolveConflicts(ctx, t, st, step.ResolveConflicts)
		if err := orc.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	decideApprovals(ctx, t, st, svc, step.Approve, true)
	decideApprovals(ctx, t, st, svc, step.Reject, false)

	got := runManual(ctx, t, mn, st, step)
	manualFail := func(format string, args ...any) { t.Helper(); t.Errorf(format, args...) }
	if step.Kind == "manual" {
		check(ctx, t, w, st, &orchestrator.Result{Kind: "manual"}, nil, step)
		checkManual(t, w, got, step, manualFail)
		return
	}

	kind := orchestrator.Kind(step.Kind)
	if kind == "" {
		kind = orchestrator.KindRun
	}
	if !slices.Contains([]orchestrator.Kind{orchestrator.KindRun, orchestrator.KindPlan, orchestrator.KindSync,
		orchestrator.KindFeeds, orchestrator.KindBackfill, orchestrator.KindTrack, orchestrator.KindScan}, kind) {
		t.Fatalf("unknown step kind %q", step.Kind)
	}
	opts := orchestrator.OptionsFor(kind)
	opts.DryRun = opts.DryRun || step.DryRun
	opts.Sync = opts.Sync && !step.NoSync
	opts.Scan = opts.Scan && !step.NoScan
	opts.IgnoreBackoff = step.IgnoreBackoff
	res, runErr := orc.Run(ctx, opts)
	if res == nil {
		t.Fatalf("run: %v", runErr)
	}
	check(ctx, t, w, st, res, runErr, step)
	checkManual(t, w, got, step, manualFail)
}

// decideApprovals approves or rejects the pending entries whose release title contains
// each of the texts.
func decideApprovals(ctx context.Context, t *testing.T, st *store.Store, svc *approval.Service, subs []string, approve bool) {
	t.Helper()
	for _, sub := range subs {
		pending, err := st.ListApprovals(ctx, 0, store.ApprovalPending)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(pending, func(a store.Approval) bool { return strings.Contains(a.Title, sub) })
		if i < 0 {
			t.Fatalf("no pending approval for %q", sub)
		}
		if approve {
			_, err = svc.Approve(ctx, pending[i].ID, approval.ByUser)
		} else {
			_, err = svc.Reject(ctx, pending[i].ID, approval.ByUser, approval.RejectSkip)
		}
		if err != nil {
			t.Fatalf("deciding %q: %v", sub, err)
		}
	}
}

// episodeSet parses "6-12,14" (whole numbers only).
func episodeSet(t *testing.T, spec string) []int {
	t.Helper()
	var out []int
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			t.Fatalf("episodes %q: %v", spec, err)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				t.Fatalf("episodes %q: %v", spec, err)
			}
		}
		for n := a; n <= b; n++ {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func check(ctx context.Context, t *testing.T, w *world, st *store.Store, res *orchestrator.Result, runErr error,
	step *Step) {
	t.Helper()
	ex := step.Expect
	describe := func() string {
		var b strings.Builder
		_ = res.WriteSteps(&b)
		if res.Plan != nil {
			_ = res.Plan.Write(&b)
			b.WriteString("\nDecisions\n")
			for _, d := range res.Plan.Decisions(0) {
				fmt.Fprintf(&b, "  %s %s %q\n", d.InfoHash[:8], d.Verdict, d.Reasons)
			}
		}
		if res.Dispatch != nil {
			_ = res.Dispatch.Write(&b)
		}
		return b.String()
	}
	fail := func(format string, args ...any) {
		t.Helper()
		t.Errorf(format+"\n--- run output ---\n%s", append(args, describe())...)
	}

	if ex.RunError != "" {
		if runErr == nil || !strings.Contains(runErr.Error(), ex.RunError) {
			fail("run error %v, want it to contain %q", runErr, ex.RunError)
		}
	} else if runErr != nil {
		fail("run failed: %v", runErr)
		return
	}
	for name, want := range ex.Steps {
		got := "absent"
		for _, stp := range res.Stats.Steps {
			if stp.Name == name {
				got = stp.Status
			}
		}
		if got != want {
			fail("step %s is %s, want %s", name, got, want)
		}
	}
	if len(ex.Errors) > 0 {
		all := slices.Clone(res.Stats.Errors)
		for _, stp := range res.Stats.Steps {
			all = append(all, stp.Error)
		}
		for _, sub := range ex.Errors {
			if !slices.ContainsFunc(all, func(e string) bool { return strings.Contains(e, sub) }) {
				fail("no problem contains %q: %q", sub, all)
			}
		}
	}
	if ex.EpisodesWanted != nil && res.Stats.EpisodesWanted != *ex.EpisodesWanted {
		fail("%d episodes wanted, want %d", res.Stats.EpisodesWanted, *ex.EpisodesWanted)
	}
	if ex.Queries != nil && res.Stats.Queries != *ex.Queries {
		fail("%d queries, want %d", res.Stats.Queries, *ex.Queries)
	}
	if ex.ToshoQueries != nil {
		w.mu.Lock()
		got := w.toshoReqs
		w.mu.Unlock()
		if got != *ex.ToshoQueries {
			fail("%d requests to AnimeTosho, want %d", got, *ex.ToshoQueries)
		}
	}
	if ex.SubspleaseQueries != nil {
		w.mu.Lock()
		got := w.subspleaseReqs
		w.mu.Unlock()
		if got != *ex.SubspleaseQueries {
			fail("%d requests to SubsPlease, want %d", got, *ex.SubspleaseQueries)
		}
	}
	if ex.TorznabQueries != nil {
		w.mu.Lock()
		got := w.torznabReqs
		w.mu.Unlock()
		if got != *ex.TorznabQueries {
			fail("%d requests to the Torznab indexer, want %d", got, *ex.TorznabQueries)
		}
	}
	if ex.TorznabKeyNotStored {
		checkTorznabKeyNotStored(ctx, w, st, fail)
	}
	if ex.Picks != nil {
		checkPicks(t, res, *ex.Picks, fail)
	}
	if len(ex.Decisions) > 0 {
		checkDecisions(w, res, ex.Decisions, fail)
	}
	if ex.Held != nil {
		checkHeld(t, res, *ex.Held, fail)
	}
	if ex.EpisodesHeld != nil && res.Stats.EpisodesHeld != *ex.EpisodesHeld {
		fail("%d episodes held back by gates, want %d", res.Stats.EpisodesHeld, *ex.EpisodesHeld)
	}
	if ex.Unresolved != nil {
		checkUnresolved(t, res, *ex.Unresolved, fail)
	}
	if ex.Dispatch != nil {
		got := map[string]int{}
		if res.Dispatch != nil {
			for _, e := range res.Dispatch.Entries {
				got[string(e.Action)]++
			}
		}
		compareCounts(got, ex.Dispatch, "dispatch", fail)
	}
	if ex.Track != nil {
		got := map[string]int{}
		if tr := res.Track; tr != nil {
			got = map[string]int{"adopted": len(tr.Adopted), "completed": len(tr.Completed),
				"stalled": len(tr.Stalled), "failed": len(tr.Failed), "vanished": len(tr.Vanished)}
		}
		compareCounts(got, ex.Track, "track", fail)
	}

	w.mu.Lock()
	adds, removes, reqs := slices.Clone(w.adds), w.removes, w.qbitReqs
	w.mu.Unlock()
	if ex.QbitAdds != nil {
		want := *ex.QbitAdds
		if len(adds) != len(want) {
			fail("qBittorrent got %d adds %q, want %d %q", len(adds), adds, len(want), want)
		} else {
			for _, sub := range want {
				i := slices.IndexFunc(adds, func(a string) bool { return strings.Contains(a, sub) })
				if i < 0 {
					fail("qBittorrent was not given %q (got %q)", sub, adds)
					continue
				}
				adds = slices.Delete(adds, i, i+1)
			}
		}
	}
	if ex.QbitRemoves != nil && removes != *ex.QbitRemoves {
		fail("%d torrents removed, want %d", removes, *ex.QbitRemoves)
	}
	if ex.QbitRequests != nil && reqs != *ex.QbitRequests {
		fail("%d qBittorrent requests, want %d", reqs, *ex.QbitRequests)
	}

	if ex.Queued != nil && res.Stats.Queued != *ex.Queued {
		fail("%d picks queued for approval, want %d", res.Stats.Queued, *ex.Queued)
	}
	if ex.Approvals != nil {
		all, err := st.ListApprovals(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, a := range all {
			got[string(a.Status)]++
		}
		for _, status := range []string{"pending", "approved", "rejected", "expired"} {
			if got[status] != ex.Approvals[status] {
				fail("%d %s approvals, want %d", got[status], status, ex.Approvals[status])
			}
		}
	}

	if ex.Inventory != nil {
		inv, err := library.LoadInventory(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		for id, want := range ex.Inventory {
			if got, w := library.FormatRanges(inv[int64(id)]), library.FormatRanges(episodeSet(t, want)); got != w {
				fail("library holds %q of series %d, want %q", got, id, w)
			}
		}
		for id, eps := range inv {
			if _, ok := ex.Inventory[int(id)]; !ok && len(eps) > 0 {
				fail("library holds %s of series %d, which the scenario does not list", library.FormatRanges(eps), id)
			}
		}
	}
	if ex.Unknown != nil {
		files, err := st.ListLocalFiles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range files {
			if f.Status == store.FileUnknown {
				got = append(got, f.Path)
			}
		}
		want := slices.Clone(*ex.Unknown)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			fail("unknown files %q, want %q", got, want)
		}
	}
	if ex.Attention != nil {
		checkAttention(ctx, t, st, res, ex.Attention, fail)
	}
	checkIdentity(ctx, t, st, ex, fail)
	if ex.Lookups != nil {
		w.mu.Lock()
		n := w.lookups
		w.mu.Unlock()
		if n != *ex.Lookups {
			fail("%d IDs looked up at AniList, want %d", n, *ex.Lookups)
		}
	}
	if len(ex.Downloads) > 0 {
		checkDownloads(ctx, t, w, st, ex.Downloads, fail)
	}
	if ex.Ledger != nil {
		checkLedger(ctx, t, st, ex.Ledger, fail)
	}
	if len(ex.History) > 0 {
		checkHistory(ctx, t, st, ex.History, fail)
	}
}

func checkLedger(ctx context.Context, t *testing.T, st *store.Store, want map[int]map[string]string,
	fail func(string, ...any)) {
	t.Helper()
	for id, states := range want {
		recs, err := st.ListEpisodeStates(ctx, int64(id))
		if err != nil {
			t.Fatal(err)
		}
		byState := map[string][]int{}
		for _, r := range recs {
			byState[string(r.State)] = append(byState[string(r.State)], r.Episode)
		}
		got, exp := map[string]string{}, map[string]string{}
		for s, eps := range byState {
			got[s] = library.FormatRanges(eps)
		}
		for s, eps := range states {
			exp[s] = library.FormatRanges(episodeSet(t, eps))
		}
		if fmt.Sprint(got) != fmt.Sprint(exp) {
			fail("ledger of series %d is %v, want %v", id, got, exp)
		}
	}
}

func checkHistory(ctx context.Context, t *testing.T, st *store.Store, want []HistoryEvent, fail func(string, ...any)) {
	t.Helper()
	for _, h := range want {
		events, err := st.ListEpisodeHistory(ctx, int64(h.Series), h.Episode, 0)
		if err != nil {
			t.Fatal(err)
		}
		from := h.From
		if from == "none" {
			from = ""
		}
		ok := slices.ContainsFunc(events, func(e store.EpisodeEvent) bool {
			return (h.From == "" || string(e.From) == from) && string(e.To) == h.To &&
				(h.Actor == "" || e.Actor == h.Actor) && strings.Contains(e.Reason, h.Reason)
		})
		if !ok {
			var have []string
			for _, e := range events {
				have = append(have, fmt.Sprintf("%s>%s (%s: %s)", e.From, e.To, e.Actor, e.Reason))
			}
			fail("series %d episode %d has no transition %+v; history: %q", h.Series, h.Episode, h, have)
		}
	}
}

func checkAttention(ctx context.Context, t *testing.T, st *store.Store, res *orchestrator.Result, want map[int]string,
	fail func(string, ...any)) {
	t.Helper()
	att, err := library.LoadAttention(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	held, err := st.HeldSeries(ctx) // ID conflicts, which the wanted calculator adds
	if err != nil {
		t.Fatal(err)
	}
	for id, reasons := range held {
		att[id] = append(att[id], reasons...)
	}
	listed := make(map[int64]bool, len(want))
	for id, sub := range want {
		listed[int64(id)] = true
		reasons, ok := att[int64(id)]
		if !ok {
			fail("series %d does not need attention, want it to (%q)", id, sub)
			continue
		}
		if !slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, sub) }) {
			fail("series %d needs attention for %q, want a reason containing %q", id, reasons, sub)
		}
	}
	for id, reasons := range att {
		if !listed[id] {
			fail("series %d needs attention (%q), which the scenario does not list", id, reasons)
		}
	}
	if res.Plan == nil {
		return
	}
	planned := map[int]bool{}
	for _, a := range res.Plan.Attention {
		planned[int(a.SeriesID)] = true
		if _, ok := want[int(a.SeriesID)]; !ok {
			fail("the plan leaves out series %d for attention, which the scenario does not list", a.SeriesID)
		}
	}
	for id := range want {
		if !planned[id] {
			fail("the plan does not report series %d as needing attention", id)
		}
	}
	for _, pk := range res.Plan.Picks {
		if _, ok := want[int(pk.SeriesID)]; ok {
			fail("series %d needs attention but has a pick: %s", pk.SeriesID, pk.Release.Title)
		}
	}
}

func checkDownloads(ctx context.Context, t *testing.T, w *world, st *store.Store, want []DownloadRow,
	fail func(string, ...any)) {
	t.Helper()
	rows, err := st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range want {
		w.mu.Lock()
		it, ok := w.findFeedLocked(d.Release)
		w.mu.Unlock()
		if !ok {
			t.Fatalf("download %q matches no feed", d.Release)
		}
		var row *store.Download
		for i := range rows {
			if strings.EqualFold(rows[i].InfoHash, it.hash) {
				row = &rows[i]
			}
		}
		switch {
		case d.State == "none" && row == nil:
		case d.State == "none":
			fail("download %q has a row (%s), want none", d.Release, row.State)
		case row == nil:
			fail("download %q has no row, want state %s", d.Release, d.State)
		default:
			if string(row.State) != d.State {
				fail("download %q is %s, want %s", d.Release, row.State, d.State)
			}
			if d.Series != 0 && (row.SeriesID == nil || *row.SeriesID != int64(d.Series)) {
				fail("download %q belongs to series %v, want %d", d.Release, row.SeriesID, d.Series)
			}
			if d.Error != "" && !strings.Contains(row.Error, d.Error) {
				fail("download %q error %q lacks %q", d.Release, row.Error, d.Error)
			}
		}
	}
}

func compareCounts(got, want map[string]int, what string, fail func(string, ...any)) {
	for k, n := range want {
		if got[k] != n {
			fail("%s %s: %d, want %d (all: %v)", what, k, got[k], n, got)
		}
	}
	for k, n := range got {
		if _, ok := want[k]; !ok && n != 0 {
			fail("%s %s: %d, which the scenario does not list (listed: %v)", what, k, n, want)
		}
	}
}

type pickRow struct {
	series  int
	eps     string
	batch   bool
	release string
	source  string
	reasons string
}

func (p pickRow) String() string {
	return fmt.Sprintf("series %d episodes %s batch=%v %s", p.series, p.eps, p.batch, p.release)
}

func checkPicks(t *testing.T, res *orchestrator.Result, want []Pick, fail func(string, ...any)) {
	t.Helper()
	var got []pickRow
	if res.Plan != nil {
		for _, p := range res.Plan.Picks {
			got = append(got, pickRow{int(p.SeriesID), library.FormatRanges(p.Episodes), p.Batch, p.Release.Title,
				p.Release.Source, strings.Join(p.Reasons, " | ")})
		}
	}
	if len(got) != len(want) {
		fail("%d picks, want %d:\n%v", len(got), len(want), got)
		return
	}
	for _, p := range want {
		wantEps := library.FormatRanges(episodeSet(t, p.Episodes))
		i := slices.IndexFunc(got, func(g pickRow) bool {
			return g.series == p.Series && g.eps == wantEps && g.batch == p.Batch && strings.Contains(g.release, p.Release) &&
				(p.Source == "" || g.source == p.Source) && strings.Contains(g.reasons, p.Reason)
		})
		if i < 0 {
			fail("no pick {series %d, episodes %s, batch %v, release %q} among:\n%v", p.Series, p.Episodes, p.Batch,
				p.Release, got)
			continue
		}
		got = slices.Delete(got, i, i+1)
	}
}

func checkUnresolved(t *testing.T, res *orchestrator.Result, want []Unresolved, fail func(string, ...any)) {
	t.Helper()
	var have []string
	if res.Plan != nil {
		for _, u := range res.Plan.Unresolved {
			have = append(have, fmt.Sprintf("series %d episodes %s (%s)", u.SeriesID, library.FormatRanges(u.Episodes), u.Reason))
		}
	}
	if len(have) != len(want) {
		fail("%d unresolved series %q, want %d", len(have), have, len(want))
		return
	}
	used := map[int]bool{}
	for _, u := range want {
		found := false
		for i, g := range res.Plan.Unresolved {
			if used[i] || int(g.SeriesID) != u.Series ||
				library.FormatRanges(g.Episodes) != library.FormatRanges(episodeSet(t, u.Episodes)) ||
				!strings.Contains(g.Reason, u.Reason) {
				continue
			}
			used[i], found = true, true
			break
		}
		if !found {
			fail("no unresolved {series %d, episodes %s, reason %q} among %q", u.Series, u.Episodes, u.Reason, have)
		}
	}
}

func checkDecisions(w *world, res *orchestrator.Result, want []DecisionExpect, fail func(string, ...any)) {
	if res.Plan == nil {
		fail("no plan, so no decisions")
		return
	}
	ds := res.Plan.Decisions(0)
	for _, d := range want {
		var hashes []string
		for _, it := range w.feeds {
			if strings.Contains(it.Title, d.Release) {
				hashes = append(hashes, it.hash)
			}
		}
		ok := slices.ContainsFunc(ds, func(g store.Decision) bool {
			return slices.Contains(hashes, g.InfoHash) && (d.Verdict == "" || g.Verdict == d.Verdict) &&
				strings.Contains(strings.Join(g.Reasons, " | "), d.Reason)
		})
		if !ok {
			fail("no decision {release %q, verdict %q, reason %q}", d.Release, d.Verdict, d.Reason)
		}
	}
}

func checkHeld(t *testing.T, res *orchestrator.Result, want []Held, fail func(string, ...any)) {
	t.Helper()
	type row struct {
		series       int
		eps, gate, r string
	}
	var got []row
	if res.Plan != nil {
		for _, h := range res.Plan.Held {
			r := h.Reason
			if h.Release != "" {
				r += ": " + h.Release
			}
			got = append(got, row{int(h.SeriesID), library.FormatRanges(h.Episodes), string(h.Gate), r})
		}
	}
	if len(got) != len(want) {
		fail("%d held groups, want %d:\n%v", len(got), len(want), got)
		return
	}
	for _, h := range want {
		eps := library.FormatRanges(episodeSet(t, h.Episodes))
		i := slices.IndexFunc(got, func(g row) bool {
			return g.series == h.Series && g.eps == eps && g.gate == h.Gate && strings.Contains(g.r, h.Reason)
		})
		if i < 0 {
			fail("no held group {series %d, episodes %s, gate %s, reason %q} among:\n%v", h.Series, h.Episodes, h.Gate,
				h.Reason, got)
			continue
		}
		got = slices.Delete(got, i, i+1)
	}
}

// checkTorznabKeyNotStored requires that no stored release of the Torznab indexer holds its
// API key in a link or page.
func checkTorznabKeyNotStored(ctx context.Context, w *world, st *store.Store, fail func(string, ...any)) {
	w.mu.Lock()
	items := slices.Clone(w.torznab)
	w.mu.Unlock()
	stored := 0
	for _, it := range items {
		rel, err := st.GetRelease(ctx, it.hash)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			fail("read release %s: %v", it.hash, err)
			continue
		}
		stored++
		if strings.Contains(rel.Link+rel.ViewURL, torznabKey) || strings.Contains(strings.ToLower(rel.Link+rel.ViewURL), "apikey") {
			fail("the stored release %q holds the API key: link %q, page %q", rel.Title, rel.Link, rel.ViewURL)
		}
	}
	if stored == 0 {
		fail("no Torznab release is stored, so nothing was checked")
	}
}
