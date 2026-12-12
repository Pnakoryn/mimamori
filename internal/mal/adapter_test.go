// SPDX-License-Identifier: GPL-3.0-or-later

package mal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

const (
	secretToken  = "test-access-token-4711"
	secretClient = "test-client-secret-4711"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeService answers like the API v2 from the recorded fixtures: /users/@me and the list
// in two pages, by offset. It keeps the list in memory (loaded from the two page fixtures
// once), so the writes (PATCH/DELETE /anime/{id}/my_list_status) change what the next list
// call returns. While the list is still the fixtures' (no write yet) it is served verbatim
// at offsets 0 and 3, with the same parameter checks; after a write it is paged by offset
// and limit. It knows the anime of the fixtures (a deleted entry's anime stays known, so it
// can be added again) and rejects any token but secretToken. hook, when set, may take over a
// request (it returns true).
type fakeService struct {
	t    *testing.T
	hook func(w http.ResponseWriter, r *http.Request) bool

	mu       sync.Mutex
	requests []string

	entries  []ListItem     // the list, in order
	known    map[int64]bool // anime the fixtures know; a deleted entry's stays
	modified bool           // a write happened: page the list, not the fixtures
}

// animePath is the anime ID of a /anime/{id}/my_list_status path, or ok is false.
func animePath(path string) (int64, bool) {
	const pre, suf = "/anime/", "/my_list_status"
	if !strings.HasPrefix(path, pre) || !strings.HasSuffix(path, suf) {
		return 0, false
	}
	n, err := strconv.ParseInt(path[len(pre):len(path)-len(suf)], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func atoi(s string) int {
	n, _ := strconv.ParseInt(s, 10, 64)
	return int(n)
}

func (f *fakeService) indexOf(id int64) int {
	for i := range len(f.entries) {
		if f.entries[i].Node.ID == id {
			return i
		}
	}
	return -1
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.RequestURI())
	f.mu.Unlock()
	if f.hook != nil && f.hook(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+secretToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_token","message":"token is invalid"}`))
		return
	}
	if id, ok := animePath(r.URL.Path); ok {
		switch r.Method {
		case http.MethodPatch:
			f.patch(w, r, id)
		case http.MethodDelete:
			f.del(w, r, id)
		default:
			f.t.Errorf("unexpected method %s for %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
		return
	}
	switch r.URL.Path {
	case "/users/@me":
		_, _ = w.Write(fixture(f.t, "users_me.json"))
	case "/users/@me/animelist":
		f.list(w, r)
	default:
		f.t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	}
}

// list serves the list: the fixtures verbatim while it is unmodified, paged by offset and
// limit after a write.
func (f *fakeService) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("fields") != "list_status" || q.Get("limit") != "1000" || q.Get("nsfw") != "true" {
		f.t.Errorf("list parameters = %v, want fields=list_status, limit=1000, nsfw=true", q)
	}
	if !f.modified {
		switch q.Get("offset") {
		case "0":
			_, _ = w.Write(fixture(f.t, "animelist_page1.json"))
		case "3":
			_, _ = w.Write(fixture(f.t, "animelist_page2.json"))
		default:
			f.t.Errorf("offset %q: the adapter must continue at the number of entries it has", q.Get("offset"))
			http.NotFound(w, r)
		}
		return
	}
	offset := atoi(q.Get("offset"))
	limit := pageSize
	if l := atoi(q.Get("limit")); l > 0 {
		limit = l
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(f.entries) {
		offset = len(f.entries)
	}
	hi := offset + limit
	if hi > len(f.entries) {
		hi = len(f.entries)
	}
	pg := listPage{Data: f.entries[offset:hi]}
	if hi < len(f.entries) {
		pg.Paging.Next = "https://api.myanimelist.net/v2/users/@me/animelist?offset=" + strconv.Itoa(hi) + "&fields=list_status&limit=1000&nsfw=true"
	}
	_ = json.NewEncoder(w).Encode(pg)
}

// patch adds the anime to the list or updates its entry from the form body, then answers
// with the entry's list status object. An anime the fixtures do not know is a 404.
func (f *fakeService) patch(w http.ResponseWriter, r *http.Request, id int64) {
	if !f.known[id] {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseForm()
	form := r.PostForm
	idx := f.indexOf(id)
	var ls ListStatus
	if idx >= 0 {
		ls = f.entries[idx].ListStatus
	}
	if vs := form["status"]; len(vs) > 0 {
		ls.Status = vs[0]
	}
	if vs := form["is_rewatching"]; len(vs) > 0 {
		ls.IsRewatching = vs[0] == "true"
	}
	// Like the API: the request field is num_watched_episodes, the answer's num_episodes_watched.
	if vs := form["num_watched_episodes"]; len(vs) > 0 {
		ls.NumEpisodesWatched = atoi(vs[0])
	}
	if ls.UpdatedAt == "" {
		ls.UpdatedAt = "2024-01-05T19:52:16+00:00"
	}
	f.modified = true
	if idx >= 0 {
		f.entries[idx].ListStatus = ls
	} else {
		var it ListItem
		it.Node.ID = id
		it.ListStatus = ls
		f.entries = append(f.entries, it)
	}
	_ = json.NewEncoder(w).Encode(ls)
}

// del removes the anime from the list; one that is not listed is a 404.
func (f *fakeService) del(w http.ResponseWriter, r *http.Request, id int64) {
	idx := f.indexOf(id)
	if idx < 0 {
		http.NotFound(w, r)
		return
	}
	f.entries = append(f.entries[:idx], f.entries[idx+1:]...)
	f.modified = true
}

func (f *fakeService) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func serve(t *testing.T, hook func(http.ResponseWriter, *http.Request) bool) (*fakeService, string) {
	t.Helper()
	f := &fakeService{t: t, hook: hook, known: map[int64]bool{}}
	for _, name := range []string{"animelist_page1.json", "animelist_page2.json"} {
		var pg listPage
		if err := json.Unmarshal(fixture(t, name), &pg); err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Data {
			f.entries = append(f.entries, it)
			f.known[it.Node.ID] = true
		}
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func noSleep(context.Context, time.Duration) error { return nil }

// secrets is a settable store behind Deps.Secrets/SetSecrets, keyed by the full secret name.
type secrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *secrets) deps() provider.Deps {
	return provider.Deps{
		Secrets: func(_ context.Context, name string) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.m[name], nil
		},
		SetSecrets: func(_ context.Context, name, value string) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.m[name] = value
			return nil
		},
	}
}

func (s *secrets) get(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[name]
}

const (
	nameToken  = "lists.myanimelist.token"
	nameClient = "lists.myanimelist.client_id"
	nameSecret = "lists.myanimelist.client_secret"
)

func instance(url string) provider.Instance {
	return provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"url": url}}
}

func testList(t *testing.T, url string, s *secrets, opts ...Option) animelist.Provider {
	t.Helper()
	return providertest.CheckAdapter(t, animelist.APIVersion, Adapter(append([]Option{WithSleep(noSleep)}, opts...)...), instance(url), s.deps())
}

func TestContract(t *testing.T) {
	var log providertest.Log
	animelisttest.Run(t, animelisttest.Harness{
		Secrets:  []string{secretToken, secretClient},
		Writable: true,
		Log:      &log,
		New: func(t *testing.T, sc animelisttest.Scenario) animelist.Provider {
			token := secretToken
			if sc == animelisttest.Unauthorized {
				token = "rejected"
			}
			_, url := serve(t, nil)
			s := &secrets{m: map[string]string{nameToken: token, nameClient: "client-id", nameSecret: secretClient}}
			d := s.deps()
			d.Log = log.Logger()
			return providertest.CheckAdapter(t, animelist.APIVersion, Adapter(WithSleep(noSleep)), instance(url), d)
		},
	})
}

// The fixture entries come back in the shared vocabulary.
func TestListEntries(t *testing.T) {
	_, url := serve(t, nil)
	p := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}})
	es, err := p.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		status   animelist.Status
		progress int
	}
	wants := map[string]want{
		"52991": {animelist.StatusCurrent, 12},
		"47917": {animelist.StatusCompleted, 12},
		"9253":  {animelist.StatusRepeating, 24}, // completed, and being watched again
		"38000": {animelist.StatusPlanning, 0},
		"1535":  {animelist.StatusPaused, 17},
		"5114":  {animelist.StatusDropped, 3},
	}
	if len(es) != len(wants) {
		t.Fatalf("entries = %d, want %d (both pages)", len(es), len(wants))
	}
	for _, e := range es {
		w, ok := wants[e.ID.ID]
		if !ok {
			t.Errorf("unexpected entry %s", e.ID)
			continue
		}
		if e.ID.Namespace != provider.NSMAL || e.Status != w.status || e.Progress != w.progress || e.Media != nil {
			t.Errorf("entry %s = %+v, want %s with progress %d and no media", e.ID, e, w.status, w.progress)
		}
		if len(e.IDs) != 1 || e.IDs[0] != e.ID {
			t.Errorf("entry %s: IDs = %v, want just its own", e.ID, e.IDs)
		}
	}
	for _, e := range es {
		if e.ID.ID == "52991" && !e.UpdatedAt.Equal(time.Date(2024, 1, 5, 19, 52, 16, 0, time.UTC)) {
			t.Errorf("UpdatedAt = %v", e.UpdatedAt)
		}
	}
	got, err := p.List(context.Background(), []animelist.Status{animelist.StatusCurrent, animelist.StatusRepeating})
	if err != nil || len(got) != 2 {
		t.Fatalf("List(CURRENT, REPEATING) = %d entries, %v; want 2", len(got), err)
	}
}

func TestViewer(t *testing.T) {
	_, url := serve(t, nil)
	a, err := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}}).Viewer(context.Background())
	if err != nil || a.ID != "4711" || a.Name != "fixture-user" {
		t.Fatalf("Viewer = %+v, %v", a, err)
	}
}

// A page that fails is an error, never a shorter list.
func TestFailedPageIsAnError(t *testing.T) {
	for name, hook := range map[string]func(http.ResponseWriter, *http.Request) bool{
		"down": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("offset") == "3" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			return false
		},
		"html": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("offset") == "3" {
				_, _ = w.Write([]byte("<html>maintenance</html>"))
				return true
			}
			return false
		},
		"blocked": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("offset") == "3" {
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			return false
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, url := serve(t, hook)
			es, err := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}}).List(context.Background(), nil)
			if err == nil || len(es) != 0 {
				t.Fatalf("List = %d entries, %v; want an error", len(es), err)
			}
			if errors.Is(err, provider.ErrUnauthorized) {
				t.Errorf("a failing service is not a credentials problem: %v", err)
			}
		})
	}
}

// 429 and 5xx are retried, honouring Retry-After; 403 is not retried.
func TestRetries(t *testing.T) {
	var n int
	f, url := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/users/@me" {
			return false
		}
		n++
		if n == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		if n == 2 {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	var waits []time.Duration
	sleep := func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	p := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}}, WithSleep(sleep))
	if _, err := p.Viewer(context.Background()); err != nil {
		t.Fatalf("Viewer: %v", err)
	}
	if got := f.count("/users/@me"); got != 3 {
		t.Errorf("requests = %d, want 3 (429, 502, 200)", got)
	}
	var backoffs int
	for _, d := range waits {
		if d >= 2*time.Second {
			backoffs++
		}
	}
	if backoffs < 2 {
		t.Errorf("waits = %v, want a back-off before each retry", waits)
	}

	_, url403 := serve(t, func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true })
	p = testList(t, url403, &secrets{m: map[string]string{nameToken: secretToken}})
	if _, err := p.Viewer(context.Background()); !errors.Is(err, ErrForbidden) {
		t.Errorf("403 gave %v, want ErrForbidden", err)
	}
}

// Requests are spaced by the interval, one after another.
func TestPacing(t *testing.T) {
	_, url := serve(t, nil)
	var waits []time.Duration
	sleep := func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	base := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	d := (&secrets{m: map[string]string{nameToken: secretToken}}).deps()
	d.Now = func() time.Time { return base } // a frozen clock: every slot is one interval after the last
	c := newClient(Options{URL: url, Sleep: sleep, Now: d.Now, Token: func(context.Context) (string, error) { return secretToken, nil }})
	for range 3 {
		_ = c.get(context.Background(), "/users/@me", nil, &User{})
	}
	var gaps []time.Duration
	for _, w := range waits {
		if w > 0 {
			gaps = append(gaps, w)
		}
	}
	if len(gaps) < 2 || gaps[0] != time.Second || gaps[1] != 2*time.Second {
		t.Errorf("waits = %v, want the second request one second after the first, the third two", waits)
	}
}

func TestUnknownStatusIsAnError(t *testing.T) {
	_, url := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/users/@me/animelist" {
			return false
		}
		_, _ = w.Write([]byte(`{"data":[{"node":{"id":1,"title":"x"},"list_status":{"status":"binge","num_episodes_watched":1}}],"paging":{}}`))
		return true
	})
	_, err := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}}).List(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "binge") {
		t.Fatalf("an unknown status gave %v, want an error naming it", err)
	}
}

func TestPagingGuards(t *testing.T) {
	_, url := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/users/@me/animelist" {
			return false
		}
		_, _ = w.Write([]byte(`{"data":[],"paging":{"next":"https://example.invalid/more"}}`))
		return true
	})
	_, err := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}}).List(context.Background(), nil)
	if err == nil {
		t.Fatal("an empty page that announces another one must be an error, not an endless loop")
	}
}

// No token stored, or one that cannot be renewed, is a credentials problem.
func TestNotConnected(t *testing.T) {
	_, url := serve(t, nil)
	_, err := testList(t, url, &secrets{m: map[string]string{}}).Viewer(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) || !errors.Is(err, oauth.ErrNotConnected) {
		t.Fatalf("no token gave %v, want ErrUnauthorized wrapping ErrNotConnected", err)
	}
	expired := oauth.Token{AccessToken: secretToken, Expiry: time.Now().Add(-time.Hour)}.Encode()
	_, err = testList(t, url, &secrets{m: map[string]string{nameToken: expired}}).Viewer(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) || !errors.Is(err, oauth.ErrExpired) {
		t.Fatalf("an expired token without a refresh token gave %v, want ErrUnauthorized wrapping ErrExpired", err)
	}
}

// An expired access token is renewed with the refresh token, the new set is stored, and the
// request carries the new access token. The client secret goes to the token endpoint only.
func TestRefresh(t *testing.T) {
	var form map[string][]string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		form = r.PostForm
		_, _ = w.Write(fixture(t, "token.json"))
	}))
	defer tokenSrv.Close()
	var sawAuth string
	_, url := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		sawAuth = r.Header.Get("Authorization")
		_, _ = w.Write(fixture(t, "users_me.json"))
		return true
	})
	old := oauth.Token{AccessToken: "old-access", RefreshToken: "old-refresh", Expiry: time.Now().Add(-time.Minute)}
	s := &secrets{m: map[string]string{nameToken: old.Encode(), nameClient: "the-client", nameSecret: secretClient}}
	p := testList(t, url, s, WithTokenURL(tokenSrv.URL))
	if _, err := p.Viewer(context.Background()); err != nil {
		t.Fatalf("Viewer: %v", err)
	}
	if sawAuth != "Bearer fixture-new-access-token" {
		t.Errorf("request carried %q, want the refreshed token", sawAuth)
	}
	if form["grant_type"][0] != "refresh_token" || form["refresh_token"][0] != "old-refresh" ||
		form["client_id"][0] != "the-client" || form["client_secret"][0] != secretClient {
		t.Errorf("token request = %v", form)
	}
	stored, err := oauth.Parse(s.get(nameToken))
	if err != nil || stored.AccessToken != "fixture-new-access-token" || stored.RefreshToken != "fixture-new-refresh-token" || stored.Expiry.IsZero() {
		t.Errorf("stored token = %v (%v), want the refreshed set with its expiry", stored, err)
	}
	if _, err := p.Viewer(context.Background()); err != nil {
		t.Fatalf("second Viewer: %v", err)
	}
}

// A refresh token the service refuses means the user must connect again.
func TestRefreshRejected(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"The refresh token is invalid."}`))
	}))
	defer tokenSrv.Close()
	_, url := serve(t, nil)
	old := oauth.Token{AccessToken: "old", RefreshToken: "dead", Expiry: time.Now().Add(-time.Minute)}
	s := &secrets{m: map[string]string{nameToken: old.Encode(), nameClient: "c"}}
	_, err := testList(t, url, s, WithTokenURL(tokenSrv.URL)).Viewer(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("a rejected refresh gave %v, want ErrUnauthorized", err)
	}
}

func TestAdapterRejectsBadSettings(t *testing.T) {
	_, err := Adapter().New(provider.Instance{Kind: provider.KindList, Name: Type, Type: Type,
		Settings: map[string]any{"statuses": []string{"WATCHING"}}}, provider.Deps{})
	if err == nil || !strings.Contains(err.Error(), "WATCHING") {
		t.Fatalf("unknown status: %v", err)
	}
}

// The declaration is what the settings page draws its form from.
func TestDeclaration(t *testing.T) {
	d := Adapter().Descriptor
	if err := d.Check(); err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	var tok *provider.Credential
	for i := range d.Credentials {
		if d.Credentials[i].Key == CredentialToken {
			tok = &d.Credentials[i]
		}
	}
	if tok == nil || tok.Kind != provider.CredentialOAuth || !tok.HasFlow(provider.FlowPKCE) || tok.OAuthSpec == nil || !tok.OAuthSpec.PKCEPlain {
		t.Fatalf("token credential = %+v, want an oauth credential with the pkce flow and the plain challenge", tok)
	}
	if tok.OAuthSpec.AuthURL != "https://myanimelist.net/v1/oauth2/authorize" || tok.OAuthSpec.TokenURL != "https://myanimelist.net/v1/oauth2/token" {
		t.Errorf("endpoints = %+v", tok.OAuthSpec)
	}
	b, _ := json.Marshal(d.Type)
	if string(b) != `"myanimelist"` {
		t.Errorf("type = %s", b)
	}
}

// TestWriteRequests checks the shape of the write requests: a REPEATING save sends
// status=watching and is_rewatching=true; a save without a progress sends no num_watched_episodes
// and one with a progress sends it under that name (not the answer's num_episodes_watched);
// a 503 on the PATCH is retried and succeeds; an AniList-namespace ID makes no request at all.
func TestWriteRequests(t *testing.T) {
	var forms []map[string][]string
	var patches int
	f, url := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPatch {
			return false
		}
		_ = r.ParseForm()
		forms = append(forms, r.PostForm)
		patches++
		if patches == 1 {
			w.WriteHeader(http.StatusServiceUnavailable) // the first attempt is down: retried
			return true
		}
		_, _ = w.Write([]byte(`{"status":"watching","num_episodes_watched":3,"is_rewatching":true,"updated_at":"2024-01-05T19:52:16+00:00"}`))
		return true
	})
	p := testList(t, url, &secrets{m: map[string]string{nameToken: secretToken}})
	w, ok := animelist.Writer(p)
	if !ok {
		t.Fatal("the provider has no WriteList capability")
	}
	ctx := context.Background()
	if _, err := w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSMAL, ID: "52991"},
		animelist.EntryUpdate{Status: animelist.StatusRepeating}); err != nil {
		t.Fatalf("SaveEntry(REPEATING): %v", err)
	}
	if patches != 2 {
		t.Errorf("PATCH attempts = %d, want 2 (a 503, then success)", patches)
	}
	form := forms[0]
	if !slices.Contains(form["status"], "watching") {
		t.Errorf("REPEATING sent status %v, want watching", form["status"])
	}
	if !slices.Contains(form["is_rewatching"], "true") {
		t.Errorf("REPEATING sent is_rewatching %v, want true", form["is_rewatching"])
	}
	if len(form["num_watched_episodes"]) != 0 || len(form["num_episodes_watched"]) != 0 {
		t.Errorf("a save without a progress sent a progress: %v", form)
	}
	five := 5
	if _, err := w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSMAL, ID: "52991"},
		animelist.EntryUpdate{Status: animelist.StatusCurrent, Progress: &five}); err != nil {
		t.Fatalf("SaveEntry(CURRENT, 5): %v", err)
	}
	if form := forms[len(forms)-1]; !slices.Equal(form["num_watched_episodes"], []string{"5"}) || len(form["num_episodes_watched"]) != 0 {
		t.Errorf("a save with progress 5 sent %v, want num_watched_episodes=5 (the request field's name)", form)
	}
	before := f.count("/anime/")
	_, _ = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSAniList, ID: "52991"},
		animelist.EntryUpdate{Status: animelist.StatusCurrent})
	if got := f.count("/anime/"); got != before {
		t.Errorf("an AniList-namespace ID sent %d-%d requests, want none", got-before, before)
	}
}
