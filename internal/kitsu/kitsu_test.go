// SPDX-License-Identifier: GPL-3.0-or-later

package kitsu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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

const secretToken = "test-access-token-4711"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// service answers like Kitsu from the recorded fixtures: the account of the token, and the
// library filtered by status and paged by offset, with the real API's quirks (an empty
// account list for a bad token, a page size above 500 refused). It also handles writes:
// POST/PATCH/DELETE of /library-entries, requiring the bearer token.
type service struct {
	t   *testing.T
	lib struct {
		Data     []map[string]any `json:"data"`
		Included []any            `json:"included"`
	}
	// knownAnime tracks anime IDs the fake knows (from the fixture plus deleted entries).
	knownAnime map[string]bool

	mu        sync.Mutex
	token     string
	reqs      []string
	posts     int
	bodies    []map[string]any
	failFrom  int
	throttle  int
	failPost  int
	failPatch int
	nextID    int
}

func newService(t *testing.T) (*service, string) {
	t.Helper()
	s := &service{t: t, token: secretToken, knownAnime: map[string]bool{}}
	if err := json.Unmarshal(fixture(t, "library.json"), &s.lib); err != nil {
		t.Fatal(err)
	}
	// Collect known anime IDs from the fixture.
	for _, e := range s.lib.Data {
		if rel, ok := e["relationships"].(map[string]any); ok {
			if anime, ok := rel["anime"].(map[string]any); ok {
				if data, ok := anime["data"].(map[string]any); ok {
					if id, ok := data["id"].(string); ok {
						s.knownAnime[id] = true
					}
				}
			}
		}
	}
	s.nextID = 900010
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, srv.URL
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, r.URL.Path+"?"+r.URL.RawQuery)
	if r.Method == http.MethodPost {
		s.posts++
	}
	w.Header().Set("Content-Type", "application/vnd.api+json")
	if r.Header.Get("Accept") != "application/vnd.api+json" {
		s.t.Errorf("Accept = %q", r.Header.Get("Accept"))
	}
	authed := r.Header.Get("Authorization") == "Bearer "+s.token
	q := r.URL.Query()
	switch r.URL.Path {
	case "/users":
		if !authed {
			_, _ = w.Write([]byte(`{"data":[],"meta":{"count":0}}`))
			return
		}
		_, _ = w.Write(fixture(s.t, "users_self.json"))
	case "/library-entries":
		if !authed {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if s.throttle > 0 {
				s.throttle--
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			limit, _ := strconv.Atoi(q.Get("page[limit]"))
			offset, _ := strconv.Atoi(q.Get("page[offset]"))
			if limit <= 0 || limit > 500 || q.Get("filter[user_id]") != "424242" || q.Get("filter[kind]") != "anime" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":[{"title":"Invalid page value","detail":"Limit exceeds maximum page size of 500."}]}`))
				return
			}
			if s.failFrom > 0 && offset >= s.failFrom {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			animeID := q.Get("filter[anime_id]")
			var rows []map[string]any
			for _, e := range s.lib.Data {
				st := e["attributes"].(map[string]any)["status"].(string)
				if want := q.Get("filter[status]"); want == "" || strings.Contains(","+want+",", ","+st+",") {
					if animeID == "" {
						rows = append(rows, e)
					} else if animeRel, ok := e["relationships"].(map[string]any); ok {
						if anime, ok := animeRel["anime"].(map[string]any); ok {
							if data, ok := anime["data"].(map[string]any); ok {
								if id, ok := data["id"].(string); ok && id == animeID {
									rows = append(rows, e)
								}
							}
						}
					}
				}
			}
			end := min(offset+limit, len(rows))
			page := rows[min(offset, end):end]
			doc := map[string]any{"data": page, "included": s.lib.Included, "meta": map[string]any{"count": len(rows)}, "links": map[string]any{}}
			if end < len(rows) {
				doc["links"] = map[string]any{"next": "https://kitsu.io/api/edge/library-entries?page%5Boffset%5D=" + strconv.Itoa(end)}
			}
			_ = json.NewEncoder(w).Encode(doc)

		case http.MethodPost:
			if s.failPost > 0 {
				s.failPost--
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			// Parse request body.
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.bodies = append(s.bodies, body)
			data, ok := body["data"].(map[string]any)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			attrs, _ := data["attributes"].(map[string]any)
			rels, _ := data["relationships"].(map[string]any)
			animeRel, _ := rels["anime"].(map[string]any)
			animeData, _ := animeRel["data"].(map[string]any)
			animeID, _ := animeData["id"].(string)

			// Kitsu does not know this anime → 422.
			if !s.knownAnime[animeID] {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"errors":[{"title":"Invalid attribute","detail":"Unknown anime ID."}]}`))
				return
			}
			// Create entry.
			id := strconv.Itoa(s.nextID)
			s.nextID++
			entry := map[string]any{
				"id":   id,
				"type": "libraryEntries",
				"attributes": map[string]any{
					"status":      attrs["status"],
					"progress":    0,
					"updatedAt":   time.Now().UTC().Format(time.RFC3339),
					"reconsuming": false,
				},
				"relationships": map[string]any{
					"user":  map[string]any{"data": map[string]any{"type": "users", "id": "424242"}},
					"anime": map[string]any{"data": map[string]any{"type": "anime", "id": animeID}},
				},
			}
			if prog, ok := attrs["progress"].(float64); ok {
				entry["attributes"].(map[string]any)["progress"] = int(prog)
			}
			if rec, ok := attrs["reconsuming"].(bool); ok {
				entry["attributes"].(map[string]any)["reconsuming"] = rec
			}
			s.lib.Data = append(s.lib.Data, entry)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": asWritten(entry)})

		default:
			s.t.Errorf("unexpected method %s on /library-entries", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

	default:
		if strings.HasPrefix(r.URL.Path, "/library-entries/") {
			if !authed {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			entryID := strings.TrimPrefix(r.URL.Path, "/library-entries/")
			switch r.Method {
			case http.MethodPatch:
				if s.failPatch > 0 {
					s.failPatch--
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				// Find entry.
				var found *map[string]any
				for i := range s.lib.Data {
					if s.lib.Data[i]["id"] == entryID {
						found = &s.lib.Data[i]
						break
					}
				}
				if found == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				// Parse body.
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				s.bodies = append(s.bodies, body)
				data, ok := body["data"].(map[string]any)
				if !ok {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				attrs, _ := data["attributes"].(map[string]any)
				if st, ok := attrs["status"].(string); ok {
					(*found)["attributes"].(map[string]any)["status"] = st
				}
				if rec, ok := attrs["reconsuming"].(bool); ok {
					(*found)["attributes"].(map[string]any)["reconsuming"] = rec
				}
				if prog, ok := attrs["progress"].(float64); ok {
					(*found)["attributes"].(map[string]any)["progress"] = int(prog)
				}
				(*found)["attributes"].(map[string]any)["updatedAt"] = time.Now().UTC().Format(time.RFC3339)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": asWritten(*found)})

			case http.MethodDelete:
				// Find and remove entry.
				for i := range s.lib.Data {
					if s.lib.Data[i]["id"] == entryID {
						s.lib.Data = append(s.lib.Data[:i], s.lib.Data[i+1:]...)
						w.WriteHeader(http.StatusNoContent)
						return
					}
				}
				w.WriteHeader(http.StatusNotFound)

			default:
				s.t.Errorf("unexpected method %s on /library-entries/%s", r.Method, entryID)
				w.WriteHeader(http.StatusMethodNotAllowed)
			}

		} else {
			s.t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func noSleep(context.Context, time.Duration) error { return nil }

func build(t *testing.T, base string, secret func(context.Context, string) (string, error), set func(context.Context, string, string) error, opts ...Option) *listProvider {
	t.Helper()
	inst := provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"url": base}}
	p := providertest.CheckAdapter(t, animelist.APIVersion, Adapter(append([]Option{WithSleep(noSleep)}, opts...)...), inst, provider.Deps{
		Secrets: secret, SetSecrets: set,
	})
	return p.(*listProvider)
}

func staticToken(token string) func(context.Context, string) (string, error) {
	return func(_ context.Context, name string) (string, error) {
		if name != "lists.kitsu.token" {
			return "", errors.New("unexpected secret " + name)
		}
		return token, nil
	}
}

func TestListContract(t *testing.T) {
	animelisttest.Run(t, animelisttest.Harness{
		Secrets: []string{secretToken},
		New: func(t *testing.T, sc animelisttest.Scenario) animelist.Provider {
			token := secretToken
			if sc == animelisttest.Unauthorized {
				token = "rejected"
			}
			_, base := newService(t)
			return build(t, base, staticToken(token), nil)
		},
		Writable: true,
	})
}

func TestEntries(t *testing.T) {
	_, base := newService(t)
	p := build(t, base, staticToken(secretToken), nil)
	es, err := p.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 6 {
		t.Fatalf("%d entries, want 6", len(es))
	}
	// Death Note: Kitsu 1376 (current, 3 watched) with its MyAnimeList, AniList and AniDB mappings;
	// TheTVDB, Hulu, Aozora and Trakt mappings are not carried.
	first := es[0]
	if first.ID.String() != "kitsu:1376" || first.Status != animelist.StatusCurrent || first.Progress != 3 {
		t.Errorf("first entry = %+v", first)
	}
	want := map[provider.Namespace]string{provider.NSKitsu: "1376", provider.NSMAL: "1535", provider.NSAniList: "1535", provider.NSAniDB: "4563"}
	if len(first.IDs) != len(want) {
		t.Errorf("IDs = %v, want %v", first.IDs, want)
	}
	for ns, id := range want {
		if got, ok := first.IDs.Get(ns); !ok || got != id {
			t.Errorf("IDs[%s] = %q, want %q", ns, got, id)
		}
	}
	if first.UpdatedAt.IsZero() || first.Media != nil {
		t.Errorf("UpdatedAt %v, Media %v", first.UpdatedAt, first.Media)
	}
	// Every Kitsu status maps onto the vocabulary; a current entry that is being rewatched is REPEATING.
	got := map[animelist.Status]int{}
	for _, e := range es {
		got[e.Status]++
	}
	for _, st := range []animelist.Status{animelist.StatusCurrent, animelist.StatusPlanning, animelist.StatusCompleted, animelist.StatusPaused, animelist.StatusDropped, animelist.StatusRepeating} {
		if got[st] != 1 {
			t.Errorf("%d entries with status %s, want 1 (all: %v)", got[st], st, got)
		}
	}
}

func TestStatusFilter(t *testing.T) {
	svc, base := newService(t)
	p := build(t, base, staticToken(secretToken), nil)
	es, err := p.List(context.Background(), []animelist.Status{animelist.StatusRepeating})
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Status != animelist.StatusRepeating {
		t.Errorf("REPEATING gave %+v", es)
	}
	last := svc.reqs[len(svc.reqs)-1]
	u, _ := url.Parse(last)
	if u.Query().Get("filter[status]") != "current" {
		t.Errorf("status filter = %q, want current (a rewatch is a current entry)", u.Query().Get("filter[status]"))
	}
	if _, err := p.List(context.Background(), []animelist.Status{"WATCHING"}); err == nil {
		t.Error("an unknown status was accepted")
	}
}

// The listing follows the pages by offset, and never the absolute link the document carries.
func TestPagination(t *testing.T) {
	svc, base := newService(t)
	p := build(t, base, staticToken(secretToken), nil)
	p.c.pageSize = 2
	es, err := p.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 6 {
		t.Fatalf("%d entries over 3 pages, want 6", len(es))
	}
	var offsets []string
	for _, r := range svc.reqs {
		if u, _ := url.Parse(r); u.Path == "/library-entries" {
			offsets = append(offsets, u.Query().Get("page[offset]"))
		}
	}
	if strings.Join(offsets, ",") != "0,2,4" {
		t.Errorf("page offsets = %v, want 0,2,4", offsets)
	}
}

// A page that keeps failing fails the listing; the first pages are not returned as a short list.
func TestFailureMidwayIsAnError(t *testing.T) {
	svc, base := newService(t)
	svc.failFrom = 2
	p := build(t, base, staticToken(secretToken), nil)
	p.c.pageSize = 2
	es, err := p.List(context.Background(), nil)
	var api *APIError
	if err == nil || len(es) != 0 || !errors.As(err, &api) || api.Status != 503 {
		t.Fatalf("List = %d entries, %v; want no entries and the 503", len(es), err)
	}
}

func TestRateLimit(t *testing.T) {
	svc, base := newService(t)
	svc.throttle = 2
	var slept []time.Duration
	var mu sync.Mutex
	p := build(t, base, staticToken(secretToken), nil, WithSleep(func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		slept = append(slept, d)
		return nil
	}))
	// The clock does not move (sleeps are recorded, not taken), so the booked gaps add up:
	// a Retry-After of 7s pushes every later request back at least that far.
	if _, err := p.List(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var longest time.Duration
	for _, d := range slept {
		longest = max(longest, d)
	}
	if longest < 7*time.Second {
		t.Errorf("slept %v: a 429 with Retry-After 7s was not waited out", slept)
	}
}

func TestUnauthorizedShapes(t *testing.T) {
	ctx := context.Background()
	svc, base := newService(t)

	// No token stored.
	p := build(t, base, staticToken(""), nil)
	if _, err := p.List(ctx, nil); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("no token: %v, want ErrUnauthorized", err)
	}
	// Kitsu answers 200 with an empty account list to a bad token.
	p = build(t, base, staticToken("stale"), nil)
	if err := p.Check(ctx); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("bad token, Check: %v, want ErrUnauthorized", err)
	}
	// And 401 on the library once the token is revoked in between.
	p = build(t, base, staticToken(secretToken), nil)
	if err := p.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}
	svc.mu.Lock()
	svc.token = "other"
	svc.mu.Unlock()
	if _, err := p.List(ctx, nil); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("revoked token: %v, want ErrUnauthorized", err)
	}
}

// An expired token is refreshed with its refresh token before the request, and the new
// token set is stored.
func TestRefresh(t *testing.T) {
	ctx := context.Background()
	svc, base := newService(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	var refreshes int
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Method != http.MethodPost || r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "refresh-1" {
			t.Errorf("token request: %s %v", r.Method, r.PostForm)
		}
		if _, ok := r.PostForm["client_id"]; ok {
			t.Errorf("client_id sent, but Kitsu's public client takes none")
		}
		refreshes++
		_, _ = w.Write([]byte(`{"access_token":"` + secretToken + `","token_type":"Bearer","expires_in":2592000,"refresh_token":"refresh-2","scope":"public"}`))
	}))
	defer tok.Close()

	stored := oauth.Token{AccessToken: "expired", RefreshToken: "refresh-1", Expiry: now.Add(-time.Hour)}.Encode()
	var saved string
	inst := provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"url": base, "token_url": tok.URL}}
	p := providertest.CheckAdapter(t, animelist.APIVersion, Adapter(WithSleep(noSleep)), inst, provider.Deps{
		Now:     func() time.Time { return now },
		Secrets: func(context.Context, string) (string, error) { return stored, nil },
		SetSecrets: func(_ context.Context, name, v string) error {
			if name != "lists.kitsu.token" {
				t.Errorf("stored under %q", name)
			}
			saved = v
			stored = v
			return nil
		},
	})
	if _, err := p.List(ctx, nil); err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, err := p.List(ctx, nil); err != nil {
		t.Fatalf("List again: %v", err)
	}
	if refreshes != 1 {
		t.Errorf("%d refreshes, want 1", refreshes)
	}
	got, err := oauth.Parse(saved)
	if err != nil || got.AccessToken != secretToken || got.RefreshToken != "refresh-2" || !got.Expiry.Equal(now.Add(30*24*time.Hour)) {
		t.Errorf("stored token set = %+v, %v", got, err)
	}
	_ = svc
}

// A refresh token Kitsu no longer accepts ends in "connect again", matching ErrUnauthorized.
func TestRefreshRejected(t *testing.T) {
	_, base := newService(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"The provided authorization grant is invalid"}`))
	}))
	defer tok.Close()
	stored := oauth.Token{AccessToken: "expired", RefreshToken: "revoked", Expiry: now.Add(-time.Hour)}.Encode()
	inst := provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"url": base, "token_url": tok.URL}}
	p := providertest.CheckAdapter(t, animelist.APIVersion, Adapter(WithSleep(noSleep)), inst, provider.Deps{
		Now: func() time.Time { return now }, Secrets: func(context.Context, string) (string, error) { return stored, nil },
	})
	if _, err := p.List(context.Background(), nil); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("List = %v, want ErrUnauthorized", err)
	}
}

func TestDeclaration(t *testing.T) {
	d := Adapter().Descriptor
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	if len(d.Credentials) != 1 || d.Credentials[0].Kind != provider.CredentialOAuth || !d.Credentials[0].HasFlow(provider.FlowPassword) ||
		d.Credentials[0].OAuthSpec == nil || d.Credentials[0].OAuthSpec.TokenURL != TokenEndpoint {
		t.Errorf("credentials = %+v", d.Credentials)
	}
	bad := provider.Instance{Kind: provider.KindList, Name: Type, Type: Type, Settings: map[string]any{"statuses": []string{"WATCHING"}}}
	if _, err := Adapter().New(bad, provider.Deps{}); err == nil {
		t.Error("an unknown status in the settings was accepted")
	}
}

// TestWriteRequests checks the retry rules and request shapes of the write path.
// A progress given for a new entry is sent in the create request.
func TestCreateSendsProgress(t *testing.T) {
	svc, base := newService(t)
	p := build(t, base, staticToken(secretToken), nil)
	w, _ := animelist.Writer(p)
	id := provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"}
	_ = w.DeleteEntry(context.Background(), id)
	three := 3
	if _, err := w.SaveEntry(context.Background(), id,
		animelist.EntryUpdate{Status: animelist.StatusCurrent, Progress: &three}); err != nil {
		t.Fatal(err)
	}
	attrs, _ := svc.bodies[len(svc.bodies)-1]["data"].(map[string]any)["attributes"].(map[string]any)
	if attrs["progress"] != float64(3) {
		t.Fatalf("create body progress = %v, want 3", attrs["progress"])
	}
}

func TestWriteRequests(t *testing.T) {
	ctx := context.Background()
	svc, base := newService(t)
	p := build(t, base, staticToken(secretToken), nil)
	w, ok := animelist.Writer(p)
	if !ok {
		t.Fatal("no ListWriter")
	}

	// 1. REPEATING sends current with reconsuming: true.
	e, err := w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"},
		animelist.EntryUpdate{Status: animelist.StatusRepeating})
	if err != nil {
		t.Fatalf("SaveEntry REPEATING: %v", err)
	}
	if e.Status != animelist.StatusRepeating {
		t.Errorf("REPEATING gave status %s, want REPEATING", e.Status)
	}
	// Check the PATCH body contained reconsuming:true.
	if len(svc.bodies) == 0 {
		t.Fatal("no request body recorded")
	}
	lastBody := svc.bodies[len(svc.bodies)-1]
	attrs, _ := lastBody["data"].(map[string]any)["attributes"].(map[string]any)
	if rec, _ := attrs["reconsuming"].(bool); !rec {
		t.Errorf("PATCH body reconsuming = %v, want true", rec)
	}
	// The POST/PATCH body should have reconsuming:true; find it in the recorded requests.
	// We verify by listing and checking the entry's state.
	es, _ := p.List(ctx, nil)
	idx := slices.IndexFunc(es, func(x animelist.Entry) bool { return x.ID.ID == "1376" })
	if idx >= 0 && es[idx].Status != animelist.StatusRepeating {
		t.Errorf("after REPEATING save, entry has status %s, want REPEATING", es[idx].Status)
	}

	// 2. POST names the viewer and the anime in its relationships.
	// Use a known anime ID ("1376" = Death Note). First delete the entry so it's a POST.
	_ = w.DeleteEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"})
	// Now save again → POST.
	e, err = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"},
		animelist.EntryUpdate{Status: animelist.StatusPlanning})
	if err != nil {
		t.Fatalf("SaveEntry POST: %v", err)
	}
	if e.Status != animelist.StatusPlanning {
		t.Errorf("POST gave status %s, want PLANNING", e.Status)
	}
	// Verify the POST body named the viewer and the anime in its relationships.
	lastBody = svc.bodies[len(svc.bodies)-1]
	rels, _ := lastBody["data"].(map[string]any)["relationships"].(map[string]any)
	userRel, _ := rels["user"].(map[string]any)["data"].(map[string]any)
	if userRel["type"] != "users" || userRel["id"] != "424242" {
		t.Errorf("POST body user relationship = %+v, want users/424242", userRel)
	}
	animeRel, _ := rels["anime"].(map[string]any)["data"].(map[string]any)
	if animeRel["type"] != "anime" || animeRel["id"] != "1376" {
		t.Errorf("POST body anime relationship = %+v, want anime/1376", animeRel)
	}

	// 3. A save of an existing entry PATCHes it (no POST).
	// The entry from step 2 is now existing. Save again → should PATCH.
	e, err = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"},
		animelist.EntryUpdate{Status: animelist.StatusCurrent})
	if err != nil {
		t.Fatalf("SaveEntry PATCH: %v", err)
	}
	if e.Status != animelist.StatusCurrent {
		t.Errorf("PATCH gave status %s, want CURRENT", e.Status)
	}

	// 4. A 503 on the POST is not retried (one POST, an error).
	// Delete the entry first so the next save triggers a POST.
	_ = w.DeleteEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"})
	svc.failPost = 1
	posts := svc.posts
	_, err = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "1376"},
		animelist.EntryUpdate{Status: animelist.StatusPlanning})
	if err == nil {
		t.Error("503 on POST was not an error")
	}
	if n := svc.posts - posts; n != 1 {
		t.Errorf("a 503 on the POST made %d POSTs, want 1 (no retry)", n)
	}

	// 5. A 503 on a PATCH is retried.
	// Anime ID "3936" (Fullmetal Alchemist: Brotherhood) exists in the fixture (entry 900002, planned).
	// Updating it → PATCH. The first PATCH fails with 503, the retry succeeds.
	svc.failPatch = 1
	_, err = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSKitsu, ID: "3936"},
		animelist.EntryUpdate{Status: animelist.StatusCurrent})
	if err != nil {
		t.Fatalf("503 on PATCH should be retried and succeed: %v", err)
	}

	// 6. A MAL-namespace ID makes no request at all.
	beforeReqs := len(svc.reqs)
	_, err = w.SaveEntry(ctx, provider.ExternalID{Namespace: provider.NSMAL, ID: "1"},
		animelist.EntryUpdate{Status: animelist.StatusPlanning})
	if !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("MAL namespace gave %v, want ErrNotFound", err)
	}
	// No request should have been made (the check happens before any HTTP call).
	if len(svc.reqs) != beforeReqs {
		t.Errorf("MAL namespace made %d extra requests, want 0", len(svc.reqs)-beforeReqs)
	}
}

// asWritten is a library entry as Kitsu answers a write: attributes, and relationships
// with links only (Kitsu sends relationship data only for an include, which writes do not ask for).
func asWritten(entry map[string]any) map[string]any {
	self := "https://kitsu.io/api/edge/library-entries/" + entry["id"].(string)
	return map[string]any{
		"id":         entry["id"],
		"type":       "libraryEntries",
		"attributes": entry["attributes"],
		"relationships": map[string]any{
			"user":  map[string]any{"links": map[string]any{"self": self + "/relationships/user", "related": self + "/user"}},
			"anime": map[string]any{"links": map[string]any{"self": self + "/relationships/anime", "related": self + "/anime"}},
		},
	}
}
