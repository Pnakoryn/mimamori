// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// memClient is a download client that keeps what it is given.
type memClient struct {
	mu       sync.Mutex
	torrents map[string]client.Torrent
	adds     []client.AddRequest
}

func (m *memClient) Add(_ context.Context, req client.AddRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.adds = append(m.adds, req)
	h := req.Magnet
	if req.URL != "" {
		h = req.URL
	}
	h = strings.TrimPrefix(h, "magnet:?xt=urn:btih:")
	h = strings.TrimPrefix(h, "https://nyaa.test/download/")
	h, _, _ = strings.Cut(h, "&")
	h = strings.TrimSuffix(h, ".torrent")
	if req.InfoHash != "" {
		h = req.InfoHash
	}
	m.torrents[h] = client.Torrent{Hash: h, SavePath: req.SavePath, Tags: req.Tags, Category: req.Category, Stopped: req.Paused}
	return nil
}

func (m *memClient) List(_ context.Context, tag string) ([]client.Torrent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []client.Torrent
	for _, t := range m.torrents {
		if tag == "" || slices.Contains(t.Tags, tag) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (m *memClient) Remove(_ context.Context, hash string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.torrents, hash)
	return nil
}

func canaryEnv(t *testing.T) (*env, *memClient) { return canaryEnvPicks(t, false) }

// canaryEnvPicks is canaryEnv, with dispatch.CanaryOptions.AllowPicks set as given.
func canaryEnvPicks(t *testing.T, allowPicks bool) (*env, *memClient) {
	e := newEnv(t)
	e.cfg.LibraryRoot = t.TempDir()
	mc := &memClient{torrents: map[string]client.Torrent{}}
	e.srv = New(Options{Config: e.cfg, Store: e.st, Runner: e.run, Client: mc, Now: func() time.Time { return testNow },
		Canary: dispatch.CanaryOptions{Wait: 200 * time.Millisecond, Poll: time.Millisecond, AllowPicks: allowPicks}})
	t.Cleanup(e.srv.Wait)
	return e, mc
}

func TestCanaryTestTorrent(t *testing.T) {
	t.Parallel()
	e, mc := canaryEnv(t)
	var res dispatch.CanaryResult
	e.do("POST", "/api/debug/canary", map[string]any{"test_torrent": true}, 200, &res)
	if !res.OK || res.Source != "test" || len(mc.adds) != 1 || !mc.adds[0].Paused || len(mc.adds[0].TorrentFile) == 0 ||
		len(mc.torrents) != 0 {
		t.Errorf("canary %+v, adds %+v, left %v", res, mc.adds, mc.torrents)
	}
	if !e.cfg.DryRun() {
		t.Fatal("the test config should be in dry run")
	}
	var st struct {
		Mode string `json:"mode"`
	}
	e.do("GET", "/api/status", nil, 200, &st)
	if st.Mode != "dry_run" {
		t.Errorf("mode after the canary = %q", st.Mode)
	}
}

func planWithPick(e *env, hash string) {
	e.run.result = &orchestrator.Result{RunID: 3, Kind: orchestrator.KindPlan, DryRun: true,
		Plan: &planner.Plan{Picks: []planner.Pick{{SeriesID: 130003, Episodes: []int{3},
			Release: source.Release{Title: "[SubsPlease] Bocchi the Rock! - 03", InfoHash: hash,
				Link: "https://nyaa.test/download/" + hash + ".torrent"}}}}}
	e.do("POST", "/api/debug/plan", nil, 202, nil)
	e.srv.Wait()
}

// Real picks are refused (409) until they are proven to add stopped: the client
// is never called.
func TestCanaryPicksDisabled(t *testing.T) {
	t.Parallel()
	e, mc := canaryEnv(t)
	hash := strings.Repeat("c1", 20)
	planWithPick(e, hash)
	if msg := e.errorOf("POST", "/api/debug/canary", map[string]any{"infohash": hash}, 409); !strings.Contains(msg, "test torrent") {
		t.Errorf("error %q does not point to the test torrent", msg)
	}
	if len(mc.adds) != 0 {
		t.Errorf("adds %+v", mc.adds)
	}
}

// With picks allowed, only a pick of the latest finished plan preview can go through the canary.
func TestCanaryPickOfThePlan(t *testing.T) {
	t.Parallel()
	e, mc := canaryEnvPicks(t, true)
	hash := strings.Repeat("c1", 20)
	e.errorOf("POST", "/api/debug/canary", map[string]any{"infohash": hash}, 409) // no preview yet
	planWithPick(e, hash)

	e.errorOf("POST", "/api/debug/canary", map[string]any{"infohash": strings.Repeat("d2", 20)}, 409)
	var res dispatch.CanaryResult
	e.do("POST", "/api/debug/canary", map[string]any{"infohash": strings.ToUpper(hash)}, 200, &res)
	if !res.OK || res.Source != "pick" || res.SeriesID != 130003 || !strings.Contains(res.SavePath, dispatch.CanaryFolder) {
		t.Errorf("canary %+v", res)
	}
	if len(mc.adds) != 1 || mc.adds[0].URL == "" {
		t.Errorf("adds %+v: the pick goes through its .torrent link", mc.adds)
	}
	n, err := e.st.ListDownloads(context.Background())
	if err != nil || len(n) != 0 {
		t.Errorf("downloads after the canary: %v %v", n, err)
	}

	// The client holds the release already: refused, and it stays.
	mc.torrents[hash] = client.Torrent{Hash: hash, Tags: []string{"mine"}}
	e.errorOf("POST", "/api/debug/canary", map[string]any{"infohash": hash}, 409)
	if _, ok := mc.torrents[hash]; !ok {
		t.Error("the user's torrent was removed")
	}
}

func TestCanaryBadRequests(t *testing.T) {
	t.Parallel()
	e, _ := canaryEnv(t)
	e.errorOf("POST", "/api/debug/canary", map[string]any{}, 400)
	e.errorOf("POST", "/api/debug/canary", map[string]any{"infohash": "aa", "test_torrent": true}, 400)
	e.errorOf("POST", "/api/debug/canary", map[string]any{"test_torrent": true, "paused": false}, 400)
	e.run.busy = true
	e.errorOf("POST", "/api/debug/canary", map[string]any{"test_torrent": true}, 409)
	e.run.busy = false

	e.srv = New(Options{Config: e.cfg, Store: e.st, Runner: e.run})
	e.errorOf("POST", "/api/debug/canary", map[string]any{"test_torrent": true}, 503)
}

func TestLibrarySummaryAndStatuses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var lib api.LibrarySummary
	e.do("GET", "/api/library", nil, 200, &lib)
	if lib.Files != 2 || lib.Present != 2 || lib.IdentifiedRatio != 1 || lib.Unmapped == nil {
		t.Errorf("library %+v", lib)
	}
	var s api.SettingsBody
	e.do("GET", "/api/settings", nil, 200, &s)
	if !slices.Equal(s.AniListStatuses, e.cfg.AniList.Statuses) || len(s.AniListStatuses) == 0 {
		t.Errorf("anilist_statuses = %v", s.AniListStatuses)
	}
}
