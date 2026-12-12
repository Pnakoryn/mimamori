// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/smoke"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web"
)

// qbitState is a qBittorrent WebUI that keeps its torrents, enough for the doctor, the
// dispatcher and the canary.
type qbitState struct {
	mu         sync.Mutex
	torrents   map[string]map[string]any
	categories map[string]bool
	adds       []map[string]string
	deletes    []string
}

var btih = regexp.MustCompile(`(?i)(?:btih:|/download/)([0-9a-f]{40})`)

func newQbitState(t *testing.T) (*qbitState, string) {
	q := &qbitState{torrents: map[string]map[string]any{}, categories: map[string]bool{"anime": true}}
	srv := httptest.NewServer(http.HandlerFunc(q.serve))
	t.Cleanup(srv.Close)
	return q, srv.URL
}

func (q *qbitState) serve(w http.ResponseWriter, r *http.Request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s"})
		_, _ = io.WriteString(w, "Ok.")
	case "/api/v2/app/version":
		_, _ = io.WriteString(w, "v5.1.4")
	case "/api/v2/app/webapiVersion":
		_, _ = io.WriteString(w, "2.11.4")
	case "/api/v2/torrents/categories":
		out := map[string]any{}
		for c := range q.categories {
			out[c] = map[string]string{"name": c, "savePath": ""}
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v2/torrents/createCategory":
		_ = r.ParseForm()
		q.categories[r.Form.Get("category")] = true
	case "/api/v2/torrents/add":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f := map[string]string{}
		for k, v := range r.MultipartForm.Value {
			f[k] = v[0]
		}
		q.adds = append(q.adds, f)
		var h string
		if fh := r.MultipartForm.File["torrents"]; len(fh) > 0 {
			file, _ := fh[0].Open()
			data, _ := io.ReadAll(file)
			_ = file.Close()
			h, _ = qbittorrent.InfoHash(data)
			f["file"] = "uploaded"
		} else if m := btih.FindStringSubmatch(f["urls"]); m != nil {
			h = strings.ToLower(m[1])
		}
		if h == "" {
			_, _ = io.WriteString(w, "Fails.")
			return
		}
		// Like a fresh add on qBittorrent 5.1: not stopped until a listing or two later, so
		// that the client's explicit stop and wait are what the canary relies on.
		state := "checkingResumeData"
		if f["stopped"] != "true" {
			state = "queuedDL"
		}
		q.torrents[h] = map[string]any{"hash": h, "name": "t-" + h[:6], "state": state, "progress": 0,
			"save_path": f["savepath"], "tags": f["tags"], "category": f["category"], "downloaded": 0}
		_, _ = io.WriteString(w, "Ok.")
	case "/api/v2/torrents/stop":
		_ = r.ParseForm()
		if t, ok := q.torrents[strings.ToLower(r.Form.Get("hashes"))]; ok {
			t["state"] = "stoppedDL"
		}
	case "/api/v2/torrents/info":
		tag, hashes := r.URL.Query().Get("tag"), r.URL.Query().Get("hashes")
		out := []map[string]any{}
		for h, t := range q.torrents {
			if hashes != "" && h != strings.ToLower(hashes) {
				continue
			}
			if tag == "" || slices.Contains(strings.Split(t["tags"].(string), ","), tag) {
				out = append(out, t)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v2/torrents/delete":
		_ = r.ParseForm()
		h := strings.ToLower(r.Form.Get("hashes"))
		q.deletes = append(q.deletes, h+" files="+r.Form.Get("deleteFiles"))
		delete(q.torrents, h)
	default:
		_, _ = io.WriteString(w, "Ok.")
	}
}

func (q *qbitState) snapshot() (torrents int, adds []map[string]string, deletes []string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.torrents), slices.Clone(q.adds), slices.Clone(q.deletes)
}

// smokeFixture is the pipeline fixture with a stateful qBittorrent and an API token.
func smokeFixture(t *testing.T) (*pipelineFixture, *qbitState, string) {
	f := newPipelineFixture(t, true)
	q, qurl := newQbitState(t)
	b, err := os.ReadFile(f.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := regexp.MustCompile(`(?m)^url = ".*"$`).ReplaceAllString(string(b), fmt.Sprintf("url = %q", qurl))
	// No scheduled job comes due while a test runs: only the startup jobs, which startServe
	// waits for.
	cfg += `[schedule]
anilist_sync = "24h"
backfill = "24h"
track = "24h"
[planner]
feed_interval = "24h"
`
	if err := os.WriteFile(f.cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	token, hash, err := web.GenerateToken()
	if err == nil {
		_, err = st.CreateAPIToken(context.Background(), "smoke", hash, store.ScopeAdmin, time.Now())
	}
	if cerr := st.Close(); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	return f, q, token
}

// startServe runs serve until the test ends and returns its URL.
func startServe(t *testing.T, f *pipelineFixture, wrap func(web.Runner) web.Runner) string {
	t.Helper()
	cfg, err := config.Load(f.cfgPath, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	addr := make(chan net.Addr, 1)
	oldRunner, oldListening, oldScheduling := apiRunner, listening, scheduling
	if wrap != nil {
		apiRunner = wrap
	}
	listening = func(a net.Addr) { addr <- a }
	// The scheduler runs its startup jobs at once; the suite starts once they are done and
	// nothing is due for an hour, so no scheduled run overlaps the suite's plan or canary.
	idle := make(chan struct{})
	scheduling = func(s *orchestrator.Scheduler) {
		var once sync.Once
		s.AfterRun = func(orchestrator.Kind, *orchestrator.Result, error) {
			soon := time.Now().Add(time.Hour)
			for _, due := range s.Next() {
				if due.Before(soon) {
					return
				}
			}
			once.Do(func() { close(idle) })
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var logs bytes.Buffer
	go func() { done <- serve(ctx, cfg, slog.New(slog.NewTextHandler(&logs, nil)), io.Discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v\n%s", err, logs.String())
		}
		apiRunner, listening, scheduling = oldRunner, oldListening, oldScheduling
	})
	var url string
	select {
	case a := <-addr:
		url = "http://" + a.String()
	case err := <-done:
		t.Fatalf("serve ended: %v\n%s", err, logs.String())
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not listen")
	}
	select {
	case <-idle:
	case err := <-done:
		t.Fatalf("serve ended: %v\n%s", err, logs.String())
	case <-time.After(time.Minute):
		t.Fatal("the scheduler's startup jobs did not finish")
	}
	return url
}

func runSmoke(t *testing.T, args ...string) (*smoke.Report, string, int) {
	t.Helper()
	js := filepath.Join(t.TempDir(), "report.json")
	var out, errOut bytes.Buffer
	code := run(append([]string{"smoke", "--json", js, "--poll", "20ms", "--allow", "*"}, args...), &out, &errOut)
	b, err := os.ReadFile(js)
	if err != nil {
		t.Fatalf("no JSON report (exit %d): %v\n%s\n%s", code, err, out.String(), errOut.String())
	}
	var rep smoke.Report
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	return &rep, out.String() + errOut.String(), code
}

func wantChecks(t *testing.T, rep *smoke.Report, out string, want map[string]smoke.Status) {
	t.Helper()
	for name, st := range want {
		c := rep.Check(name)
		if c == nil || c.Status != st {
			t.Errorf("check %s = %+v, want %s\n%s", name, c, st, out)
		}
	}
}

// The suite against a real serve (dry run) with fake AniList, nyaa and qBittorrent: it
// passes, the canary reaches qBittorrent stopped and leaves nothing behind, a second run
// with the baseline passes too, and an injected regression (the plan no longer scans the
// library) fails the plan check with a clear message.
func TestSmokeSuiteAgainstServe(t *testing.T) {
	f, q, token := smokeFixture(t)
	t.Setenv("SMOKE_TOKEN", token)
	t.Setenv("SMOKE_ANILIST_TOKEN", "runner-token")
	base := filepath.Join(t.TempDir(), "baseline.json")
	url := startServe(t, f, nil)

	rep, out, code := runSmoke(t, "--baseline", base, "--update-baseline", url)
	if code != 0 {
		t.Fatalf("first run exit %d:\n%s", code, out)
	}
	all := map[string]smoke.Status{smoke.CheckConnections: smoke.Pass, smoke.CheckList: smoke.Pass, smoke.CheckLibrary: smoke.Pass,
		smoke.CheckPlan: smoke.Pass, smoke.CheckCanary: smoke.Pass, smoke.CheckIdempotency: smoke.Pass}
	wantChecks(t, rep, out, all)
	for _, s := range []string{"CHECK", "STATUS", "canary", "PASS", "no baseline: nothing to compare with", "smoke suite PASS"} {
		if !strings.Contains(out, s) {
			t.Errorf("table lacks %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, token) {
		t.Error("the API token shows up in the output")
	}
	if c := rep.Check(smoke.CheckCanary); c == nil || !strings.Contains(c.Summary, "test torrent") {
		t.Errorf("canary did not use the test torrent: %+v", c)
	}
	n, adds, deletes := q.snapshot()
	if n != 0 {
		t.Errorf("%d torrents left in qBittorrent", n)
	}
	if len(adds) != 2 || len(deletes) != 2 {
		t.Errorf("adds %v, deletes %v: want two canaries, each removed", adds, deletes)
	}
	for _, a := range adds {
		if a["stopped"] != "true" || a["file"] != "uploaded" || a["urls"] != "" || a["tags"] != dispatch.CanaryTag || a["category"] != dispatch.CanaryTag ||
			!strings.Contains(a["savepath"], dispatch.CanaryFolder) {
			t.Errorf("canary add %v", a)
		}
	}
	for _, d := range deletes {
		if !strings.HasSuffix(d, "files=true") {
			t.Errorf("canary removed without its data: %s", d)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, dispatch.CanaryFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("canary folder left in the library: %v", err)
	}
	bl, err := smoke.LoadBaseline(base)
	if err != nil || bl == nil || bl.PresentTotal != 5 || len(bl.Series) != 2 || bl.AniListCount != 2 {
		t.Fatalf("baseline %+v: %v", bl, err)
	}
	if _, ok := bl.Pages["/series/{id}"]; !ok {
		t.Errorf("baseline pages %v lack the series page as /series/{id}", bl.Pages)
	}
	if c := rep.Check(smoke.CheckPages); c == nil || c.Status == smoke.Fail {
		t.Errorf("pages check %+v", c)
	}

	// A second run compares with the baseline and changes nothing either.
	rep, out, code = runSmoke(t, "--baseline", base, url)
	if code != 0 {
		t.Fatalf("second run exit %d:\n%s", code, out)
	}
	wantChecks(t, rep, out, all)
	if c := rep.ComparedWith; c == nil || c.AppVersion != bl.AppVersion || !c.At.Equal(bl.At) ||
		!strings.Contains(out, "compared with the baseline of "+bl.AppVersion+" measured "+bl.At.UTC().Format(time.RFC3339)) {
		t.Errorf("the report does not name the baseline %s %s: %+v\n%s", bl.AppVersion, bl.At, c, out)
	}
	st, err := store.Open(context.Background(), f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	dls, err := st.ListDownloads(context.Background())
	_ = st.Close()
	if err != nil || len(dls) != 0 {
		t.Errorf("download rows after the suite: %v %v", dls, err)
	}
}

// noScan is the injected regression: plan previews no longer scan the library.
type noScan struct{ web.Runner }

func (n noScan) Run(ctx context.Context, o orchestrator.Options) (*orchestrator.Result, error) {
	if o.Kind == orchestrator.KindPlan {
		o.Scan = false
	}
	return n.Runner.Run(ctx, o)
}

func TestSmokeSuiteCatchesInjectedRegression(t *testing.T) {
	f, _, token := smokeFixture(t)
	t.Setenv("SMOKE_TOKEN", token)
	url := startServe(t, f, func(r web.Runner) web.Runner { return noScan{r} })
	rep, out, code := runSmoke(t, "--no-sync", url)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	t.Logf("injected regression:\n%s", out)
	c := rep.Check(smoke.CheckPlan)
	if c == nil || c.Status != smoke.Fail || !strings.Contains(strings.Join(c.Details, "\n"), "the plan did not scan the library") {
		t.Errorf("plan check %+v\n%s", c, out)
	}
	if !strings.Contains(out, "smoke suite FAIL") || !strings.Contains(out, "did not scan the library") {
		t.Errorf("the table does not explain the failure:\n%s", out)
	}
}

func TestSmokeCommandUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"smoke"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "instance URL") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
	errOut.Reset()
	if code := run([]string{"smoke", "--update-baseline", "http://x"}, &out, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "needs --baseline") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
	// An unreachable instance fails the connections check and skips the rest.
	t.Setenv("SMOKE_TOKEN", "")
	rep, outS, code := runSmoke(t, "http://127.0.0.1:1")
	if code != 1 || rep.Check(smoke.CheckConnections).Status != smoke.Fail || rep.Check(smoke.CheckCanary).Status != smoke.Skip {
		t.Errorf("exit %d\n%s", code, outS)
	}
	if c := rep.Check(smoke.CheckPages); c == nil || c.Status != smoke.Skip {
		t.Errorf("pages check %+v, want SKIP\n%s", c, outS)
	}
}

// builtinClientTable selects the built-in client on loopback, without DHT.
const builtinClientTable = `
[client]
type = "embedded"
bind_address = "127.0.0.1"
listen_port = 0
dht = false
`

// The smoke suite's canary passes with the built-in client too, and leaves nothing in it.
func TestSmokeSuiteWithBuiltinClient(t *testing.T) {
	f, q, token := smokeFixture(t)
	appendConfig(t, f.cfgPath, builtinClientTable)
	t.Setenv("SMOKE_TOKEN", token)
	t.Setenv("SMOKE_ANILIST_TOKEN", "runner-token")
	url := startServe(t, f, nil)
	rep, out, code := runSmoke(t, url)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	wantChecks(t, rep, out, map[string]smoke.Status{smoke.CheckCanary: smoke.Pass, smoke.CheckIdempotency: smoke.Pass})
	if n, adds, _ := q.snapshot(); n != 0 || len(adds) != 0 {
		t.Errorf("qBittorrent was used: %d torrents, adds %v", n, adds)
	}
}

func appendConfig(t *testing.T, path, text string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, text...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSmokeQuick(t *testing.T) {
	t.Setenv("SMOKE_TOKEN", "tok")
	serve := func(doctor string, bad string) (*httptest.Server, *[]string) {
		var seen []string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == bad {
				http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
				return
			}
			switch r.URL.Path {
			case "/healthz":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			case "/api/status":
				if r.Header.Get("Authorization") != "Bearer tok" {
					http.Error(w, "no", http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"version":"x"}`))
			case "/api/doctor":
				_, _ = w.Write([]byte(doctor))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		return srv, &seen
	}
	okDoc := `{"failed":false,"results":[{"name":"a","status":"pass"},{"name":"b","status":"warn"}]}`
	srv, seen := serve(okDoc, "")
	var out, errOut bytes.Buffer
	if code := run([]string{"smoke", "--quick", srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := strings.Join(*seen, " "); got != "/healthz /api/status /api/doctor" {
		t.Errorf("requests: %s", got)
	}
	for _, tc := range []struct{ doctor, bad, want string }{
		{okDoc, "/healthz", "healthz"},
		{okDoc, "/api/status", "status"},
		{okDoc, "/api/doctor", "doctor"},
		{`{"failed":true,"results":[{"name":"qbit","status":"fail","detail":"down"}]}`, "", "doctor: qbit failed"},
		// The failed check is named, not the first one ("config failed: valid ...").
		{`{"failed":true,"results":[{"name":"config","status":"pass"},{"name":"anilist","status":"fail","detail":"no token"}]}`, "", "doctor: anilist failed: no token"},
		{`{"failed":true,"results":[{"name":"config","status":"pass"}]}`, "", "doctor: reported a failure"},
	} {
		srv, _ := serve(tc.doctor, tc.bad)
		errOut.Reset()
		if code := run([]string{"smoke", "--quick", srv.URL}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("%s: exit %d: %s", tc.want, code, errOut.String())
		}
	}
}
