// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// pipelineFixture serves AniList, nyaa and qBittorrent fakes and writes a config that
// points at them, with a library holding Bocchi the Rock! 1–5.
type pipelineFixture struct {
	cfgPath, dataDir, root, subsURL string
	qbitRequests                    atomic.Int64
	nyaaRequests                    atomic.Int64
	subrequests                     atomic.Int64
	// subsDrop drops the releases whose title contains it from SubsPlease's feed (a show no
	// longer among its latest releases); empty keeps them all.
	subsDrop string
}

const aniListList = `{"data":{"MediaListCollection":{"hasNextChunk":false,"lists":[{"entries":[
{"status":"CURRENT","progress":5,"media":{"id":130003,"idMal":47917,"title":{"romaji":"Bocchi the Rock!","english":"Bocchi the Rock!","native":null},
 "synonyms":["BTR"],"format":"TV","status":"FINISHED","episodes":12,"nextAiringEpisode":null,"seasonYear":2022,"startDate":{"year":2022},"relations":{"edges":[]}}},
{"status":"CURRENT","progress":0,"media":{"id":154587,"idMal":52991,"title":{"romaji":"Sousou no Frieren","english":"Frieren: Beyond Journey's End","native":null},
 "synonyms":[],"format":"TV","status":"RELEASING","episodes":28,"nextAiringEpisode":{"episode":5,"airingAt":1790000000},"seasonYear":2023,"startDate":{"year":2023},"relations":{"edges":[]}}}
]}]}}}`

type fixtureRelease struct {
	title    string
	episodes int
}

func fixtureReleases() []fixtureRelease {
	var out []fixtureRelease
	for ep := 1; ep <= 12; ep++ {
		out = append(out, fixtureRelease{fmt.Sprintf("[SubsPlease] Bocchi the Rock! - %02d (1080p) [%08X].mkv", ep, ep*1080), 1})
	}
	out = append(out, fixtureRelease{"[Erai-raws] Bocchi the Rock! - 01 ~ 12 [1080p][Multiple Subtitle]", 12})
	for ep := 1; ep <= 4; ep++ {
		out = append(out, fixtureRelease{fmt.Sprintf("[SubsPlease] Sousou no Frieren - %02d (1080p) [%08X].mkv", ep, ep*7), 1})
	}
	return out
}

func rss(rels []fixtureRelease) string {
	var b strings.Builder
	b.WriteString(`<rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa" version="2.0"><channel><title>Nyaa</title>`)
	for i, r := range rels {
		sum := sha1.Sum([]byte(r.title))
		h := hex.EncodeToString(sum[:])
		// Links carry the info hash, so the same release has the same link in every answer.
		fmt.Fprintf(&b, `<item><title>%s</title><link>https://nyaa.test/download/%s.torrent</link>
<guid isPermaLink="true">https://nyaa.test/view/%s</guid><pubDate>Mon, 12 Oct 2026 17:00:00 -0000</pubDate>
<nyaa:seeders>%d</nyaa:seeders><nyaa:leechers>1</nyaa:leechers><nyaa:downloads>100</nyaa:downloads>
<nyaa:infoHash>%s</nyaa:infoHash><nyaa:categoryId>1_2</nyaa:categoryId><nyaa:size>%d MiB</nyaa:size>
<nyaa:trusted>Yes</nyaa:trusted><nyaa:remake>No</nyaa:remake></item>`,
			html.EscapeString(r.title), h, h, 50+i, h, 700*r.episodes)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

// subsRss is SubsPlease's own feed: the SubsPlease releases nyaa carries, keyed by the same
// info hash (the guid is hex), so the airing copy is preferred and nyaa's SubsPlease feed is
// skipped. The links are nyaa's .torrent URLs, as the real feed's torrent variant is.
func subsRss(resolution, drop string) string {
	var b strings.Builder
	b.WriteString(`<rss xmlns:subsplease="https://subsplease.org/rss" version="2.0"><channel><title>SubsPlease</title>`)
	for _, r := range fixtureReleases() {
		if !strings.HasPrefix(r.title, "[SubsPlease]") || !strings.Contains(r.title, "("+resolution+"p)") ||
			(drop != "" && strings.Contains(r.title, drop)) {
			continue
		}
		sha := sha1.Sum([]byte(r.title))
		h := hex.EncodeToString(sha[:])
		fmt.Fprintf(&b, `<item><title>%s</title><link>https://nyaa.test/download/%s.torrent</link>`,
			html.EscapeString(r.title), h)
		fmt.Fprintf(&b, `<guid isPermaLink="true">%s</guid><pubDate>Mon, 12 Oct 2026 17:00:00 -0000</pubDate>`, h)
		fmt.Fprintf(&b, `<subsplease:size>%d MiB</subsplease:size></item>`, 700*r.episodes)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

func modeFor(dryRun bool) string {
	if dryRun {
		return config.ModeDryRun
	}
	return config.ModeAuto
}

func newPipelineFixture(t *testing.T, dryRun bool) *pipelineFixture {
	t.Helper()
	f := &pipelineFixture{dataDir: storetest.Dir(t), root: t.TempDir()}
	for ep := 1; ep <= 5; ep++ {
		p := filepath.Join(f.root, "Bocchi the Rock!", fmt.Sprintf("[SubsPlease] Bocchi the Rock! - %02d (1080p).mkv", ep))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	al := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Viewer") {
			_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":7,"name":"alice"}}}`))
			return
		}
		_, _ = w.Write([]byte(aniListList))
	}))
	t.Cleanup(al.Close)
	nyaaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.nyaaRequests.Add(1)
		q, user := strings.ToLower(r.URL.Query().Get("q")), r.URL.Query().Get("u")
		var out []fixtureRelease
		for _, rel := range fixtureReleases() {
			if (user == "" || strings.HasPrefix(rel.title, "["+user+"]")) && strings.Contains(strings.ToLower(rel.title), q) {
				out = append(out, rel)
			}
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, rss(out))
	}))
	t.Cleanup(nyaaSrv.Close)
	qbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.qbitRequests.Add(1)
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s"})
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/torrents/info":
			_, _ = io.WriteString(w, "[]")
		case "/api/v2/torrents/categories":
			_, _ = io.WriteString(w, `{"anime":{"name":"anime","savePath":""}}`)
		default:
			_, _ = io.WriteString(w, "Ok.")
		}
	}))
	t.Cleanup(qbit.Close)
	// SubsPlease's own feed: the same SubsPlease releases nyaa carries, keyed by the same info
	// hash (the guid is hex), so the airing copy is preferred and nyaa's SubsPlease feed is
	// skipped. SubsPlease has one feed per resolution, so the fake answers the requested one.
	subssrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		f.subrequests.Add(1)
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, subsRss(rq.URL.Query().Get("r"), f.subsDrop))
	}))
	t.Cleanup(subssrv.Close)
	offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable) // anime-relations: the embedded copy is used
	}))
	t.Cleanup(offline.Close)

	oldAL, oldRel, oldSubs, oldSubsInterval, oldClock := anilistURL, relationsURL, subspleaseURL, subspleaseInterval, clock
	anilistURL, relationsURL, subspleaseURL, subspleaseInterval = al.URL, offline.URL, subssrv.URL, time.Millisecond
	f.subsURL = subssrv.URL
	clock = func() time.Time { return time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() {
		anilistURL, relationsURL, subspleaseURL, subspleaseInterval, clock = oldAL, oldRel, oldSubs, oldSubsInterval, oldClock
	})

	f.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	cfg := fmt.Sprintf(`library_root = %q
data_dir = %q
listen = "127.0.0.1:0"
mode = "%s"
[auth]
mode = "none"
[anilist]
token = "fixture-token"
[qbittorrent]
url = %q
password = "pw"
[nyaa]
base_url = %q
min_interval = "1ms"
[preferences]
groups = ["SubsPlease", "Erai-raws"]
`, filepath.ToSlash(f.root), filepath.ToSlash(f.dataDir), modeFor(dryRun), qbit.URL, nyaaSrv.URL)
	if err := os.WriteFile(f.cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// runPipeline runs one cycle of kind against f's config through newPipeline and orc.Run,
// with dry run forced on when dryRun is set. errb gets the steps, out the plan and, when
// something was dispatched, the dispatch.
func runPipeline(t *testing.T, f *pipelineFixture, kind orchestrator.Kind, dryRun bool, out, errb io.Writer) *orchestrator.Result {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	configPath := addConfigFlag(fs)
	if err := fs.Parse([]string{"--config", f.cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	vault, err := openVault(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	orc, dl, _, err := newPipeline(cfg, st, vault, log)
	if err != nil {
		t.Fatal(err)
	}
	defer orc.Close(notifyDrain)
	defer closeClient(dl, log)
	opts := orchestrator.OptionsFor(kind)
	opts.DryRun = opts.DryRun || dryRun
	res, err := orc.Run(ctx, opts)
	if res == nil {
		t.Fatal(err)
	}
	if werr := res.WriteSteps(errb); werr != nil {
		t.Fatal(werr)
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, errb)
	}
	if res.Plan != nil {
		if err := res.Plan.Write(out); err != nil {
			t.Fatal(err)
		}
	}
	if res.Dispatch != nil && len(res.Dispatch.Entries) > 0 {
		if _, err := fmt.Fprintln(out, "\nDispatch"); err != nil {
			t.Fatal(err)
		}
		if err := res.Dispatch.Write(out); err != nil {
			t.Fatal(err)
		}
	}
	return res
}

// The plan of a dry run, from fake AniList, nyaa and library data, is the same every time.
func TestRunDryRunIsDeterministic(t *testing.T) {
	var outs []string
	for i := 0; i < 2; i++ {
		f := newPipelineFixture(t, false)
		var out, errb bytes.Buffer
		runPipeline(t, f, orchestrator.KindRun, true, &out, &errb)
		if n := f.qbitRequests.Load(); n != 0 {
			t.Errorf("dry run sent %d requests to qBittorrent", n)
		}
		if f.nyaaRequests.Load() == 0 {
			t.Error("nyaa was not searched")
		}
		for _, want := range []string{"sync      ok", "added 2, updated 0", "scan      ok", "track     skipped",
			"dispatch  ok", "would add 11"} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("steps lack %q:\n%s", want, errb.String())
			}
		}
		// Paths differ between the two fixtures; the plan itself must not.
		text := strings.ReplaceAll(out.String(), f.root, "<root>")
		outs = append(outs, strings.ReplaceAll(text, `\`, "/"))
	}
	if outs[0] != outs[1] {
		t.Fatalf("dry-run plans differ:\n%s\n----\n%s", outs[0], outs[1])
	}
	golden := filepath.Join("testdata", "run-dry-run.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(outs[0]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if outs[0] != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("plan differs from %s (go test -run TestRunDryRunIsDeterministic -update):\n%s", golden, outs[0])
	}
	if strings.Contains(outs[0], "Bocchi the Rock! - 05") {
		t.Errorf("an episode on disk was planned:\n%s", outs[0])
	}
}

func TestRunAddsWhenDryRunIsOff(t *testing.T) {
	f := newPipelineFixture(t, false)
	var out, errb bytes.Buffer
	runPipeline(t, f, orchestrator.KindRun, false, &out, &errb)
	if !strings.Contains(errb.String(), "11 added") {
		t.Errorf("steps:\n%s", errb.String())
	}
	st, err := store.Open(context.Background(), f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if dls, _ := st.ListDownloads(context.Background()); len(dls) != 11 {
		t.Errorf("%d downloads recorded", len(dls))
	}
}

func TestRunWithoutTokenUsesStoredCatalog(t *testing.T) {
	f := newPipelineFixture(t, true)
	body, _ := os.ReadFile(f.cfgPath)
	if err := os.WriteFile(f.cfgPath, bytes.Replace(body, []byte(`token = "fixture-token"`), nil, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	res := runPipeline(t, f, orchestrator.KindRun, false, &out, &errb)
	if !strings.Contains(errb.String(), "sync      degraded") || !strings.Contains(errb.String(), "Settings, Lists, AniList") {
		t.Errorf("steps:\n%s", errb.String())
	}
	// mode dry_run in the configuration makes the run a dry run without being asked.
	if !res.DryRun {
		t.Error("dry_run in the configuration did not make the run a dry run")
	}
}

// serveUntilBackfill runs serve until the scheduler's startup backfill is done, then ends
// its context and waits for serve to return.
func serveUntilBackfill(t *testing.T, cfg *config.Config, logs *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	old := scheduling
	defer func() { scheduling = old }()
	scheduling = func(s *orchestrator.Scheduler) {
		s.AfterRun = func(k orchestrator.Kind, _ *orchestrator.Result, _ error) {
			if k == orchestrator.KindBackfill {
				cancel()
			}
		}
	}
	if err := serve(ctx, cfg, slog.New(slog.NewTextHandler(logs, nil)), io.Discard); err != nil {
		t.Fatalf("%v\n%s", err, logs.String())
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the startup backfill did not finish within a minute:\n%s", logs.String())
	}
}

// serve with the default dry_run stops cleanly when its context ends.
func TestServeShutsDown(t *testing.T) {
	f := newPipelineFixture(t, true)
	cfg, err := config.Load(f.cfgPath, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	saveTestToken(t, f.dataDir, "stored")
	var logs bytes.Buffer
	serveUntilBackfill(t, cfg, &logs)
	if f.qbitRequests.Load() != 0 {
		t.Errorf("serve in dry run contacted qBittorrent")
	}
	for _, want := range []string{"dry_run is on", "job done", "job=backfill", "shut down"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
}

// A [client] table selects its adapter's client over [qbittorrent]; a bad one fails startup.
func TestNewClientFromClientTable(t *testing.T) {
	f := newLiveFixture(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.cfg.Client = map[string]any{"type": "transmission", "url": "http://127.0.0.1:1"}
	c, err := newClient(f.cfg, f.st, f.vault, log)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(c); !strings.Contains(got, "transmission") {
		t.Errorf("client = %s, want a Transmission client", got)
	}
	f.cfg.Client = map[string]any{"type": "nope"}
	if _, err := newClient(f.cfg, f.st, f.vault, log); err == nil {
		t.Error("an unknown client type was accepted")
	}
}

// serve starts the built-in client with the service and stops it cleanly on shutdown, so the
// next start needs no verification.
func TestServeStartsAndStopsBuiltinClient(t *testing.T) {
	f := newPipelineFixture(t, true)
	appendConfig(t, f.cfgPath, builtinClientTable)
	cfg, err := config.Load(f.cfgPath, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	saveTestToken(t, f.dataDir, "stored")
	var logs bytes.Buffer
	serveUntilBackfill(t, cfg, &logs)
	if !strings.Contains(logs.String(), "embedded client started") {
		t.Errorf("the built-in client did not start with serve:\n%s", logs.String())
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "embedded", "clean-shutdown")); err != nil {
		t.Errorf("no clean shutdown: %v", err)
	}
}
