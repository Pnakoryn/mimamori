// SPDX-License-Identifier: GPL-3.0-or-later

// Package sourcetest is the contract suite for source.Source. An adapter's test builds its
// source against recorded fixtures (an httptest server, no network) for each Scenario and
// calls Run:
//
//	func TestContract(t *testing.T) {
//		sourcetest.Run(t, sourcetest.Harness{New: func(t *testing.T, sc sourcetest.Scenario) source.Source {
//			srv := httptest.NewServer(fixtureFor(sc)) // results, empty, protection page, 503
//			t.Cleanup(srv.Close)
//			c, err := New(Options{BaseURL: srv.URL, MinInterval: time.Millisecond, CacheTTL: -1, MaxRetries: -1})
//			...
//		}})
//	}
//
// The suite checks the contract documented on source.Source. Record fixtures politely (one
// request, through the adapter's own rate limiter, trimmed to a few items) and keep them in
// the adapter's testdata with a README naming the date and the query.
package sourcetest

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// Scenario is the state of the fake service a source is built against.
type Scenario int

// Scenarios.
const (
	// Results: every query is answered with the recorded results (at least one release).
	Results Scenario = iota
	// Empty: every query is answered with a valid feed without releases.
	Empty
	// Blocked: every request gets an anti-bot or other HTML page (status 200 or 503).
	Blocked
	// Unavailable: every request fails with HTTP 503. Build the source without retries.
	Unavailable
)

func (s Scenario) String() string {
	return [...]string{"results", "empty", "blocked", "unavailable"}[s]
}

// Harness adapts a source to the suite.
type Harness struct {
	// New builds the source under test, served the scenario. It is called once per subtest.
	New func(t *testing.T, sc Scenario) source.Source
	// Query is a text query the Results fixture answers; default Query{Text: "frieren"}.
	Query source.Query
	// Secrets are the credential values the source was built with; they must not appear in
	// any error or in the formatted source.
	Secrets []string
	// Log, when set, captured what the adapter logged (pass Log.Logger() as Deps.Log); the
	// suite checks it for the secrets too.
	Log *providertest.Log
}

var infoHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Run runs the contract suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	t.Cleanup(func() {
		if h.Log != nil {
			providertest.NoSecretsIn(t, h.Secrets, "the log", h.Log.String())
		}
	})
	if h.Query.Text == "" {
		h.Query.Text = "frieren"
	}
	caps := func(t *testing.T, s source.Source) source.Capabilities {
		t.Helper()
		c, ok := source.CapabilitiesOf(s)
		if !ok {
			t.Fatalf("%T does not implement source.Capable", s)
		}
		return c
	}
	query := func(t *testing.T, s source.Source) source.Query {
		t.Helper()
		if caps(t, s).TextSearch {
			return h.Query
		}
		return source.Query{}
	}

	t.Run("identity", func(t *testing.T) {
		s := h.New(t, Results)
		c := caps(t, s)
		if !provider.ValidName(s.Name()) {
			t.Errorf("Name() = %q is not a valid instance name", s.Name())
		}
		if s.Name() != h.New(t, Results).Name() {
			t.Error("Name() differs between two sources built the same way")
		}
		if !c.TextSearch && !c.LatestFeed {
			t.Error("the source can neither search nor list the latest releases")
		}
		providertest.NoSecrets(t, h.Secrets, "the source", s)
	})

	t.Run("results", func(t *testing.T) {
		s := h.New(t, Results)
		rels, err := s.Search(context.Background(), query(t, s))
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if len(rels) == 0 {
			t.Fatal("Search returned no releases for the results fixture")
		}
		CheckReleases(t, s, rels)
	})

	t.Run("latest feed", func(t *testing.T) {
		s := h.New(t, Results)
		rels, err := s.Search(context.Background(), source.Query{})
		if !caps(t, s).LatestFeed {
			if err == nil {
				t.Error("an empty query succeeded without the LatestFeed capability")
			}
			providertest.NoSecrets(t, h.Secrets, "the error", err)
			return
		}
		if err != nil {
			t.Fatalf("Search(empty query): %v", err)
		}
		if len(rels) == 0 {
			t.Fatal("the latest feed returned no releases for the results fixture")
		}
		CheckReleases(t, s, rels)
	})

	t.Run("empty", func(t *testing.T) {
		s := h.New(t, Empty)
		rels, err := s.Search(context.Background(), query(t, s))
		if err != nil {
			t.Fatalf("no results must not be an error: %v", err)
		}
		if len(rels) != 0 {
			t.Fatalf("got %d releases from an empty feed", len(rels))
		}
	})

	t.Run("blocked", func(t *testing.T) {
		s := h.New(t, Blocked)
		_, err := s.Search(context.Background(), query(t, s))
		if !errors.Is(err, source.ErrBlocked) {
			t.Fatalf("a protection page gave %v, want source.ErrBlocked", err)
		}
		providertest.NoSecrets(t, h.Secrets, "the error", err)
	})

	t.Run("unavailable", func(t *testing.T) {
		s := h.New(t, Unavailable)
		_, err := s.Search(context.Background(), query(t, s))
		var se *source.StatusError
		switch {
		case err == nil:
			t.Fatal("HTTP 503 was not an error")
		case errors.Is(err, source.ErrBlocked):
			t.Fatalf("HTTP 503 without a protection page was reported as blocked: %v", err)
		case !errors.As(err, &se) || se.Code != 503:
			t.Fatalf("HTTP 503 gave %v, want a *source.StatusError with code 503", err)
		}
		providertest.NoSecrets(t, h.Secrets, "the error", err)
	})

	t.Run("cancelled", func(t *testing.T) {
		s := h.New(t, Results)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.Search(ctx, query(t, s))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled context gave %v, want an error wrapping context.Canceled", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		s := h.New(t, Results)
		q := query(t, s)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = s.Search(context.Background(), q)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent searches: %v", err)
		}
	})
}

// CheckReleases checks releases a source returned against the contract. The live suite
// (internal/live) uses it on real answers too.
func CheckReleases(t *testing.T, s source.Source, rels []source.Release) {
	t.Helper()
	c, _ := source.CapabilitiesOf(s)
	seen := map[string]bool{}
	for i, r := range rels {
		switch {
		case strings.TrimSpace(r.Title) == "":
			t.Errorf("release %d has no title: %+v", i, r)
		case r.Source != s.Name():
			t.Errorf("release %q has source %q, want %q", r.Title, r.Source, s.Name())
		case r.Link == "" && r.ViewURL == "":
			t.Errorf("release %q has neither a link nor a page", r.Title)
		case c.InfoHash && !infoHash.MatchString(r.InfoHash):
			t.Errorf("release %q has info hash %q, want 40 lower-case hex digits", r.Title, r.InfoHash)
		case r.Size < 0 || r.Seeders < 0 || r.Leechers < 0 || r.Downloads < 0:
			t.Errorf("release %q has negative numbers: %+v", r.Title, r)
		case c.InfoHash && seen[r.InfoHash]:
			t.Errorf("info hash %s returned twice", r.InfoHash)
		}
		seen[r.InfoHash] = true
	}
}
