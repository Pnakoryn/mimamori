// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
)

// fake is a minimal qBittorrent WebUI.
type fake struct {
	mu         sync.Mutex
	sid        string // current valid session id
	logins     int
	categories map[string]bool
	added      []map[string]string
	deleted    []map[string]string
	posted     []string // torrents/setLocation and renameFile requests: "<path> <form>"
	infoTag    string
	info       string
	badPass    bool
	// noContent answers the login as qBittorrent 5.2+ does: 204 and no body on success,
	// 401 on bad credentials (older versions: 200 with "Ok." or "Fails.").
	noContent bool

	// The torrents of stopped adds (see stopped_test.go), by hash, and how this fake
	// qBittorrent treats them.
	api       string            // WebUI API version; 2.11+ has torrents/stop, older torrents/pause
	honour    string            // the add field that adds stopped: "stopped" (5.x), "paused" (4.x) or "" (none)
	transient int               // how many listings show checkingResumeData after an add
	stopNoop  bool              // torrents/stop and torrents/pause change nothing
	lose      bool              // added torrents are never listed
	torrents  map[string]string // hash -> state
	uploads   map[string][]byte // hash -> uploaded .torrent file
	stops     []string          // stop/pause requests: "<path> <hash>"

	// stateful makes torrents/info without hashes list the added torrents (with the
	// fields they were added with, filtered by tag) and torrents/delete remove them, as
	// the contract suite needs; otherwise it answers info.
	stateful bool
	// files answers torrents/files when set; stale is how many listings go on reporting a
	// complete torrent after filePrio, noPrio makes filePrio change nothing.
	files  []map[string]any
	stale  int
	noPrio bool
	meta   map[string]map[string]string // hash -> the add's form fields
}

func newFake() *fake {
	return &fake{categories: map[string]bool{}, info: "[]", api: "2.9.3",
		torrents: map[string]string{}, uploads: map[string][]byte{}, meta: map[string]map[string]string{}}
}

// stoppedState is this fake's name of the stopped state.
func (f *fake) stoppedState() string {
	if f.v5() {
		return "stoppedDL"
	}
	return "pausedDL"
}

// v5 reports a WebUI API of 2.11 or later.
func (f *fake) v5() bool {
	var major, minor int
	_, _ = fmt.Sscanf(f.api, "%d.%d", &major, &minor)
	return major > 2 || major == 2 && minor >= 11
}

func (f *fake) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sid = ""
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/v2/auth/login" {
		_ = r.ParseForm()
		if f.badPass || r.PostForm.Get("username") != "admin" || r.PostForm.Get("password") != "secret" {
			if f.noContent {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("Fails."))
			return
		}
		f.logins++
		f.sid = "sid" + strings.Repeat("x", f.logins)
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: f.sid, Path: "/"})
		if f.noContent {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte("Ok."))
		return
	}
	if c, err := r.Cookie("SID"); err != nil || f.sid == "" || c.Value != f.sid {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/api/v2/app/webapiVersion":
		_, _ = w.Write([]byte(f.api))
	case "/api/v2/torrents/categories":
		out := `{"old":{"name":"old","savePath":""}`
		for c := range f.categories {
			out += `,"` + c + `":{"name":"` + c + `"}`
		}
		_, _ = w.Write([]byte(out + "}"))
	case "/api/v2/torrents/createCategory":
		_ = r.ParseForm()
		f.categories[r.PostForm.Get("category")] = true
	case "/api/v2/torrents/add":
		_ = r.ParseMultipartForm(1 << 20)
		m := map[string]string{}
		for k, v := range r.MultipartForm.Value {
			m[k] = v[0]
		}
		f.added = append(f.added, m)
		var hash string
		if fh := r.MultipartForm.File["torrents"]; len(fh) > 0 {
			file, _ := fh[0].Open()
			data, _ := io.ReadAll(file)
			_ = file.Close()
			h, err := InfoHash(data)
			if err != nil {
				http.Error(w, "bad torrent", http.StatusBadRequest)
				return
			}
			hash, f.uploads[h] = h, data
		} else if h, err := magnetHash(m["urls"]); err == nil {
			hash = h
		}
		if hash != "" && !f.lose {
			state := "queuedDL"
			if f.honour != "" && m[f.honour] == "true" {
				state = f.stoppedState()
			}
			f.torrents[hash] = state
			f.meta[hash] = m
		}
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/torrents/info":
		f.infoTag = r.URL.Query().Get("tag")
		if h := r.URL.Query().Get("hashes"); h != "" {
			out := "[]"
			if state, ok := f.torrents[h]; ok {
				if f.transient > 0 {
					f.transient--
					state = "checkingResumeData"
				}
				progress := 0
				if f.stale > 0 {
					f.stale--
					progress = 1
				}
				out = fmt.Sprintf(`[{"hash":%q,"name":"t","state":%q,"progress":%d}]`, h, state, progress)
			}
			_, _ = w.Write([]byte(out))
			return
		}
		if f.stateful {
			_, _ = w.Write(f.listing(f.infoTag))
			return
		}
		_, _ = w.Write([]byte(f.info))
	case "/api/v2/torrents/files":
		if f.files != nil {
			_ = json.NewEncoder(w).Encode(f.files)
			return
		}
		_, _ = w.Write([]byte(`[{"name":"[G] Batch/a.mkv"},{"name":"b.mkv"}]`))
	case "/api/v2/torrents/stop", "/api/v2/torrents/pause":
		if (r.URL.Path == "/api/v2/torrents/stop") != f.v5() {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		h := r.PostForm.Get("hashes")
		f.stops = append(f.stops, r.URL.Path+" "+h)
		if _, ok := f.torrents[h]; ok && !f.stopNoop {
			f.torrents[h] = f.stoppedState()
		}
	case "/api/v2/torrents/filePrio":
		_ = r.ParseForm()
		f.posted = append(f.posted, r.URL.Path+" "+r.PostForm.Encode())
		for _, id := range strings.Split(r.PostForm.Get("id"), "|") {
			for _, x := range f.files {
				if fmt.Sprint(x["index"]) == id && !f.noPrio {
					x["priority"], _ = strconv.Atoi(r.PostForm.Get("priority"))
				}
			}
		}
	case "/api/v2/torrents/start", "/api/v2/torrents/resume":
		if (r.URL.Path == "/api/v2/torrents/start") != f.v5() {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		f.posted = append(f.posted, r.URL.Path+" "+r.PostForm.Encode())
		if h := r.PostForm.Get("hashes"); f.torrents[h] != "" {
			f.torrents[h] = "downloading"
		}
	case "/api/v2/torrents/addTags", "/api/v2/torrents/removeTags":
		_ = r.ParseForm()
		f.posted = append(f.posted, r.URL.Path+" "+r.PostForm.Encode())
		if m := f.meta[r.PostForm.Get("hashes")]; m != nil {
			change := strings.Split(r.PostForm.Get("tags"), ",")
			tags := slices.DeleteFunc(strings.Split(m["tags"], ","), func(t string) bool { return t == "" || slices.Contains(change, t) })
			if r.URL.Path == "/api/v2/torrents/addTags" {
				tags = append(tags, change...)
			}
			m["tags"] = strings.Join(tags, ",")
		}
	case "/api/v2/torrents/setLocation", "/api/v2/torrents/renameFile":
		_ = r.ParseForm()
		f.posted = append(f.posted, r.URL.Path+" "+r.PostForm.Encode())
	case "/api/v2/torrents/delete":
		_ = r.ParseForm()
		f.deleted = append(f.deleted, map[string]string{"hashes": r.PostForm.Get("hashes"), "deleteFiles": r.PostForm.Get("deleteFiles")})
		if f.stateful {
			delete(f.torrents, r.PostForm.Get("hashes"))
		}
	default:
		http.NotFound(w, r)
	}
}

// listing is the torrents/info answer of a stateful fake: the torrents carrying tag (all
// with "").
func (f *fake) listing(tag string) []byte {
	var out []map[string]any
	for h, state := range f.torrents {
		m := f.meta[h]
		if tag != "" && !slices.Contains(strings.Split(m["tags"], ","), tag) {
			continue
		}
		out = append(out, map[string]any{"hash": h, "name": "t", "state": state, "progress": 0,
			"save_path": m["savepath"], "tags": m["tags"], "category": m["category"]})
	}
	b, _ := json.Marshal(out)
	if out == nil {
		return []byte("[]")
	}
	return b
}

func newClient(t *testing.T, f *fake) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := New(config.QBittorrent{
		URL:      srv.URL + "/",
		Username: "admin",
		Password: "secret",
		Category: "anime",
		PathMap:  config.PathMappings{{Local: "/mnt/anime", Remote: `D:\Anime`}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestVersionLogsIn(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	v, err := c.Version(context.Background())
	if err != nil || v != "2.9.3" {
		t.Fatalf("Version = %q, %v", v, err)
	}
	if f.logins != 1 {
		t.Errorf("logins = %d, want 1", f.logins)
	}
}

func TestBadCredentials(t *testing.T) {
	f := newFake()
	f.badPass = true
	c := newClient(t, f)
	if _, err := c.Version(context.Background()); !errors.Is(err, ErrLogin) {
		t.Fatalf("err = %v, want ErrLogin", err)
	}
}

// qBittorrent 5.2+ answers a successful login with 204 and no body, and bad
// credentials with 401.
func TestLoginNoContent(t *testing.T) {
	f := newFake()
	f.noContent = true
	c := newClient(t, f)
	if v, err := c.Version(context.Background()); err != nil || v != "2.9.3" {
		t.Fatalf("Version = %q, %v", v, err)
	}
	if f.logins != 1 {
		t.Errorf("logins = %d, want 1", f.logins)
	}
}

func TestBadCredentialsUnauthorized(t *testing.T) {
	f := newFake()
	f.noContent = true
	f.badPass = true
	c := newClient(t, f)
	if _, err := c.Version(context.Background()); !errors.Is(err, ErrLogin) {
		t.Fatalf("err = %v, want ErrLogin", err)
	}
}

func TestReloginOnExpiredSession(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.Version(ctx); err != nil {
		t.Fatal(err)
	}
	f.expire() // server now answers 403 to the old SID
	if _, err := c.List(ctx, ""); err != nil {
		t.Fatalf("List after expiry: %v", err)
	}
	if f.logins != 2 {
		t.Errorf("logins = %d, want 2", f.logins)
	}
}

// Concurrent requests share one login, both without a session and after it expired. The
// fake honours only the newest SID, so one login per request would make the others 403.
func TestConcurrentRequestsShareOneLogin(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	listAll := func(n int) {
		t.Helper()
		var wg sync.WaitGroup
		errs := make([]error, n)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = c.List(ctx, "")
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent listings: %v", err)
		}
	}
	logins := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.logins
	}

	listAll(16)
	if n := logins(); n != 1 {
		t.Errorf("logins without a session = %d, want 1", n)
	}
	f.expire() // every request now gets one 403 first
	listAll(16)
	if n := logins(); n != 2 {
		t.Errorf("logins after expiry = %d, want 2", n)
	}
}

func TestAddWithSavePathCategoryTags(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	f.honour = "paused"
	err := c.Add(context.Background(), client.AddRequest{
		Magnet:   testMagnet,
		SavePath: "/mnt/anime/Frieren",
		Tags:     []string{client.Tag, client.SeriesTag(154587)},
		Paused:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !f.categories["anime"] {
		t.Error("category was not created")
	}
	if len(f.added) != 1 {
		t.Fatalf("added = %v", f.added)
	}
	got := f.added[0]
	want := map[string]string{
		"urls":     testMagnet,
		"savepath": `D:\Anime\Frieren`,
		"category": "anime",
		"tags":     "mimamori,mimamori-154587",
		"paused":   "true",
		"stopped":  "true",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestAddExistingCategoryNotRecreated(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	if err := c.Add(context.Background(), client.AddRequest{URL: "https://x/1.torrent", Category: "old"}); err != nil {
		t.Fatal(err)
	}
	if f.categories["old"] {
		t.Error("existing category was re-created")
	}
	if f.added[0]["urls"] != "https://x/1.torrent" {
		t.Errorf("urls = %q", f.added[0]["urls"])
	}
}

func TestAddNeedsLink(t *testing.T) {
	c := newClient(t, newFake())
	if err := c.Add(context.Background(), client.AddRequest{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestAddRefusesControlCharacterInLink(t *testing.T) {
	for name, req := range map[string]client.AddRequest{
		"magnet with newline": {Magnet: "magnet:?xt=urn:btih:abc\nhttp://10.0.0.99/evil.torrent"},
		"url with CR":         {URL: "https://example.org/a.torrent\rhttp://10.0.0.99/evil.torrent"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			c := newClient(t, f)
			err := c.Add(context.Background(), req)
			if err == nil || !strings.Contains(err.Error(), "control character") {
				t.Fatalf("err = %v", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.added) != 0 {
				t.Errorf("torrents/add received %v", f.added)
			}
		})
	}
}

func TestListByTag(t *testing.T) {
	f := newFake()
	f.info = `[
	 {"hash":"h1","name":"A","state":"downloading","progress":0.5,"save_path":"D:\\Anime\\Frieren","num_seeds":12,"eta":600,"tags":"mimamori, mimamori-1"},
	 {"hash":"h2","name":"B","state":"stalledDL","progress":0.1,"save_path":"D:/Anime/B","eta":8640000,"tags":""},
	 {"hash":"h3","name":"C","state":"stalledUP","progress":1,"save_path":"D:\\Anime\\C","tags":"mimamori"},
	 {"hash":"h4","name":"D","state":"missingFiles","progress":0.3,"save_path":"Z:\\lost","tags":"mimamori"},
	 {"hash":"h5","name":"E","state":"queuedDL","progress":0,"save_path":"D:\\Anime\\E","tags":"mimamori"}
	]`
	c := newClient(t, f)
	ts, err := c.List(context.Background(), "mimamori")
	if err != nil {
		t.Fatal(err)
	}
	if f.infoTag != "mimamori" {
		t.Errorf("tag query = %q", f.infoTag)
	}
	if len(ts) != 5 {
		t.Fatalf("len = %d", len(ts))
	}
	first := ts[0]
	if first.Hash != "h1" || first.State != client.StateDownloading || first.Progress != 0.5 ||
		first.SavePath != "/mnt/anime/Frieren" || first.Seeds != 12 || first.ETA != 10*time.Minute ||
		len(first.Tags) != 2 || first.Tags[1] != "mimamori-1" {
		t.Errorf("first = %+v", first)
	}
	if ts[1].State != client.StateStalled || ts[1].ETA != 0 || ts[1].SavePath != "/mnt/anime/B" {
		t.Errorf("second = %+v", ts[1])
	}
	if ts[2].State != client.StateCompleted {
		t.Errorf("third state = %v", ts[2].State)
	}
	if ts[3].State != client.StateFailed || ts[3].SavePath != `Z:\lost` {
		t.Errorf("fourth = %+v", ts[3])
	}
	if ts[4].State != client.StateQueued {
		t.Errorf("fifth state = %v", ts[4].State)
	}
}

func TestRemove(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	if err := c.Remove(context.Background(), "h1", true); err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) != 1 || f.deleted[0]["hashes"] != "h1" || f.deleted[0]["deleteFiles"] != "true" {
		t.Errorf("deleted = %v", f.deleted)
	}
}

func TestAddWithDownloadDir(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	err := c.Add(context.Background(), client.AddRequest{
		Magnet: "magnet:?xt=urn:btih:abc", SavePath: "/mnt/anime/Frieren", DownloadDir: "/mnt/anime/incoming",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := f.added[0]
	if got["savepath"] != `D:\Anime\Frieren` || got["downloadPath"] != `D:\Anime\incoming` || got["useDownloadPath"] != "true" {
		t.Errorf("form = %v", got)
	}
	if !c.SupportsIncompleteDir() {
		t.Error("qBittorrent supports an incomplete dir")
	}
}

func TestAddWithoutDownloadDirSendsNoDownloadPath(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	if err := c.Add(context.Background(), client.AddRequest{Magnet: "magnet:?xt=urn:btih:abc"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.added[0]["downloadPath"]; ok {
		t.Errorf("form = %v", f.added[0])
	}
}

func TestFileMover(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	if err := c.SetLocation(ctx, "h1", "/mnt/anime/Show (2020)/Season 01"); err != nil {
		t.Fatal(err)
	}
	if err := c.RenameFile(ctx, "h1", "[G] Show - 01.mkv", "Show - S01E01 [G].mkv"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/api/v2/torrents/setLocation " + url.Values{"hashes": {"h1"}, "location": {`D:\Anime\Show (2020)\Season 01`}}.Encode(),
		"/api/v2/torrents/renameFile " + url.Values{"hash": {"h1"}, "oldPath": {"[G] Show - 01.mkv"}, "newPath": {"Show - S01E01 [G].mkv"}}.Encode(),
	}
	if !slices.Equal(f.posted, want) {
		t.Errorf("posted %q, want %q", f.posted, want)
	}
	files, err := c.Files(ctx, "h1")
	if err != nil || !slices.Equal(files, []string{"[G] Batch/a.mkv", "b.mkv"}) {
		t.Errorf("Files = %q, %v", files, err)
	}
	f.expire()
	f.badPass = true
	if err := c.SetLocation(ctx, "h1", "/mnt/anime/x"); err == nil {
		t.Error("SetLocation without a session: no error")
	}
}

func TestListContentPath(t *testing.T) {
	f := newFake()
	f.info = `[
	 {"hash":"h1","name":"A","state":"stalledUP","progress":1,"save_path":"D:\\Anime\\Show","content_path":"D:\\Anime\\Show\\A.mkv"},
	 {"hash":"h2","name":"B","state":"stalledUP","progress":1,"save_path":"D:\\Anime\\Show"}
	]`
	ts, err := newClient(t, f).List(context.Background(), "")
	if err != nil || len(ts) != 2 {
		t.Fatalf("List: %v %+v", err, ts)
	}
	if ts[0].ContentPath != "/mnt/anime/Show/A.mkv" || ts[0].Content() != "/mnt/anime/Show/A.mkv" {
		t.Errorf("content path %q", ts[0].ContentPath)
	}
	if ts[1].ContentPath != "" || ts[1].Content() != "/mnt/anime/Show/B" {
		t.Errorf("fallback %q", ts[1].Content())
	}
}

func TestMapStateMoving(t *testing.T) {
	for _, tc := range []struct {
		state    string
		progress float64
		want     client.State
	}{
		{"moving", 1, client.StateDownloading},
		{"moving", 0.5, client.StateDownloading},
		{"uploading", 1, client.StateCompleted},
		{"pausedUP", 1, client.StateCompleted},
	} {
		if got := mapState(tc.state, tc.progress); got != tc.want {
			t.Errorf("mapState(%q, %v) = %v, want %v", tc.state, tc.progress, got, tc.want)
		}
	}
}
