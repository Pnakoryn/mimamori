// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

type fakeClock struct{ now time.Time }

func newTestClient(t *testing.T, h http.HandlerFunc, token string) (*Client, *[]time.Duration, *fakeClock) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	clk := &fakeClock{now: time.Unix(1_000_000, 0)}
	var sleeps []time.Duration
	c := New(Options{
		URL:   srv.URL,
		Token: StaticToken(token),
		Now:   func() time.Time { return clk.now },
		Sleep: func(_ context.Context, d time.Duration) error {
			if d > 0 {
				sleeps = append(sleeps, d)
				clk.now = clk.now.Add(d)
			}
			return nil
		},
	})
	return c, &sleeps, clk
}

const viewerOK = `{"data":{"Viewer":{"id":42,"name":"alice"}}}`

func TestViewerOK(t *testing.T) {
	var gotAuth, gotQuery string
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotQuery = req.Query
		_, _ = w.Write([]byte(viewerOK))
	}, "tok")
	u, err := c.Viewer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != 42 || u.Name != "alice" {
		t.Fatalf("got %+v", u)
	}
	if gotAuth != "Bearer tok" || !strings.Contains(gotQuery, "Viewer") {
		t.Fatalf("auth=%q query=%q", gotAuth, gotQuery)
	}
}

func TestRetryAfterOn429(t *testing.T) {
	var n atomic.Int32
	c, sleeps, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Too Many Requests.","status":429}]}`))
			return
		}
		_, _ = w.Write([]byte(viewerOK))
	}, "tok")
	if _, err := c.Viewer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatalf("requests = %d, want 2", n.Load())
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 7*time.Second {
		t.Fatalf("sleeps = %v, want [7s]", *sleeps)
	}
}

func TestGivesUpAfterRepeated429(t *testing.T) {
	var n atomic.Int32
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}, "tok")
	_, err := c.Viewer(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 429 {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != maxAttempts {
		t.Fatalf("requests = %d, want %d", n.Load(), maxAttempts)
	}
}

func TestRateLimitHeadersThrottle(t *testing.T) {
	var reset atomic.Int64
	c, sleeps, clk := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "30")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Load(), 10))
		_, _ = w.Write([]byte(viewerOK))
	}, "tok")
	reset.Store(clk.now.Add(20 * time.Second).Unix())

	if _, err := c.Viewer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*sleeps) != 0 {
		t.Fatalf("first request slept: %v", *sleeps)
	}
	if _, err := c.Viewer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 20*time.Second {
		t.Fatalf("sleeps = %v, want [20s]", *sleeps)
	}
}

func TestRetries5xxWithBackoff(t *testing.T) {
	var n atomic.Int32
	c, sleeps, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(viewerOK))
	}, "tok")
	if _, err := c.Viewer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*sleeps) != 2 || (*sleeps)[0] != time.Second || (*sleeps)[1] != 2*time.Second {
		t.Fatalf("sleeps = %v, want [1s 2s]", *sleeps)
	}
}

func TestUnauthorized(t *testing.T) {
	cases := map[string]func(http.ResponseWriter){
		"http 401": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusUnauthorized)
		},
		"invalid token (anilist style)": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Invalid token","status":400}],"data":{"Viewer":null}}`))
		},
		"graphql 401": func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Unauthorized","status":401}]}`))
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			var n atomic.Int32
			c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { n.Add(1); h(w) }, "bad")
			_, err := c.Viewer(context.Background())
			if !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("err = %v, want ErrUnauthorized", err)
			}
			if !strings.Contains(err.Error(), "Settings, Lists, AniList") {
				t.Fatalf("message not actionable: %v", err)
			}
			if n.Load() != 1 {
				t.Fatalf("auth errors must not be retried, got %d requests", n.Load())
			}
		})
	}
}

func TestGraphQLError(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"message":"Bad query","status":400}]}`))
	}, "tok")
	_, err := c.Viewer(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "Bad query") {
		t.Fatalf("err = %v", err)
	}
}

func TestNoToken(t *testing.T) {
	c := New(Options{Token: TokenSource("", nil)})
	if _, err := c.Viewer(context.Background()); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestTokenSource(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	v, err := secrets.New(st, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TokenSource("", v)(ctx); !errors.Is(err, ErrNoToken) {
		t.Fatalf("empty store: %v", err)
	}
	if err := SaveToken(ctx, v, " stored \n", "test"); err != nil {
		t.Fatal(err)
	}
	if tok, err := TokenSource("", v)(ctx); err != nil || tok != "stored" {
		t.Fatalf("stored: %q %v", tok, err)
	}
	if tok, _ := TokenSource("configured", v)(ctx); tok != "configured" {
		t.Fatalf("configured should win, got %q", tok)
	}
}

func TestAuthorizeURL(t *testing.T) {
	u := AuthorizeURL("123")
	for _, want := range []string{"client_id=123", "response_type=token",
		"redirect_uri=https%3A%2F%2Fanilist.co%2Fapi%2Fv2%2Foauth%2Fpin"} {
		if !strings.Contains(u, want) {
			t.Errorf("%q missing %q", u, want)
		}
	}
}

func TestMediaByIDsBatches(t *testing.T) {
	var reqs int
	var queries []string
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		reqs++
		var body struct {
			Query     string `json:"query"`
			Variables struct {
				IDs []int64 `json:"ids"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		queries = append(queries, body.Query)
		var media []string
		for _, id := range body.Variables.IDs {
			media = append(media, `{"id":`+strconv.FormatInt(id, 10)+`,"format":"TV","seasonYear":2020}`)
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"media":[` + strings.Join(media, ",") + `]}}}`))
	}, "")
	ids := make([]int64, 120)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	got, err := c.MediaByIDs(context.Background(), ids)
	if err != nil || len(got) != 120 || reqs != 3 {
		t.Fatalf("got %d media, %d requests, %v", len(got), reqs, err)
	}
	if !strings.Contains(queries[0], "id_in") {
		t.Errorf("query %q lacks id_in", queries[0])
	}
}
