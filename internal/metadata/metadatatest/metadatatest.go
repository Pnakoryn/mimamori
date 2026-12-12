// SPDX-License-Identifier: GPL-3.0-or-later

// Package metadatatest is the contract suite for metadata.Provider, plus Fake, an in-memory
// provider for tests of the core. An adapter's test builds its provider against recorded
// fixtures (an httptest server, or a trimmed copy of an offline database) and calls Run:
//
//	func TestContract(t *testing.T) {
//		metadatatest.Run(t, metadatatest.Harness{
//			Known:   []provider.ExternalID{{Namespace: provider.NSAniList, ID: "154587"}},
//			Unknown: provider.ExternalID{Namespace: provider.NSAniList, ID: "999999999"},
//			New:     func(t *testing.T, sc metadatatest.Scenario) metadata.Provider { ... },
//		})
//	}
//
// The suite checks the contract documented on metadata.Provider.
package metadatatest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// Scenario is the state of the fake service a provider is built against.
type Scenario int

// Scenarios.
const (
	// Normal: the fixture answers.
	Normal Scenario = iota
	// Unavailable: every request fails (HTTP 503, an unreadable database file).
	Unavailable
)

// Harness adapts a metadata provider to the suite.
type Harness struct {
	New func(t *testing.T, sc Scenario) metadata.Provider
	// Known are IDs the fixture knows (at least one), in namespaces the provider resolves.
	Known []provider.ExternalID
	// Unknown is an ID of the provider's namespace the fixture does not know.
	Unknown provider.ExternalID
	// SearchQuery is a query the fixture answers with at least one entry, for providers
	// with the Search capability.
	SearchQuery string
	// Secrets are the credential values the provider was built with.
	Secrets []string
	// Log, when set, captured what the adapter logged (pass Log.Logger() as Deps.Log); the
	// suite checks it for the secrets too.
	Log *providertest.Log
}

// Run runs the contract suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	t.Cleanup(func() {
		if h.Log != nil {
			providertest.NoSecretsIn(t, h.Secrets, "the log", h.Log.String())
		}
	})
	ctx := context.Background()
	if len(h.Known) == 0 {
		t.Fatal("metadatatest: Harness.Known is empty")
	}

	t.Run("identity", func(t *testing.T) {
		p := h.New(t, Normal)
		c := p.Capabilities()
		if !provider.ValidName(p.Name()) || !provider.ValidName(string(p.Namespace())) {
			t.Errorf("Name() = %q, Namespace() = %q: not valid names", p.Name(), p.Namespace())
		}
		if len(c.Namespaces) == 0 || c.Namespaces[0] != p.Namespace() {
			t.Errorf("Capabilities().Namespaces = %v, want the provider's namespace %q first", c.Namespaces, p.Namespace())
		}
		if _, ok := p.(metadata.Searcher); ok != c.Search {
			t.Errorf("capability Search = %v, but Searcher is implemented: %v", c.Search, ok)
		}
		providertest.NoSecrets(t, h.Secrets, "the provider", p)
	})

	t.Run("lookup", func(t *testing.T) {
		p := h.New(t, Normal)
		ms, err := p.Lookup(ctx, append(slices.Clone(h.Known), h.Unknown))
		if err != nil {
			t.Fatalf("Lookup: %v", err)
		}
		CheckMedia(t, p, ms)
		for _, id := range h.Known {
			if !slices.ContainsFunc(ms, func(m metadata.Media) bool { v, ok := m.IDs.Get(id.Namespace); return ok && v == id.ID }) {
				t.Errorf("Lookup did not return the known ID %s", id)
			}
		}
		for _, m := range ms {
			if v, ok := m.IDs.Get(h.Unknown.Namespace); ok && v == h.Unknown.ID {
				t.Errorf("Lookup returned the unknown ID %s", h.Unknown)
			}
		}
		if len(ms) > len(h.Known) {
			t.Errorf("Lookup of %d known IDs returned %d entries", len(h.Known), len(ms))
		}
	})

	t.Run("unknown and foreign IDs", func(t *testing.T) {
		p := h.New(t, Normal)
		ms, err := p.Lookup(ctx, []provider.ExternalID{h.Unknown, {Namespace: "nosuchdb", ID: "1"}})
		if err != nil || len(ms) != 0 {
			t.Fatalf("unknown IDs gave %d entries and %v, want none and no error", len(ms), err)
		}
		if ms, err := p.Lookup(ctx, nil); err != nil || len(ms) != 0 {
			t.Fatalf("an empty lookup gave %d entries and %v", len(ms), err)
		}
	})

	t.Run("search", func(t *testing.T) {
		p := h.New(t, Normal)
		s, ok := p.(metadata.Searcher)
		if !ok {
			t.Skip("no Search capability")
		}
		if h.SearchQuery == "" {
			t.Fatal("the provider can search but Harness.SearchQuery is empty")
		}
		ms, err := s.Search(ctx, h.SearchQuery)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if len(ms) == 0 {
			t.Fatalf("Search(%q) found nothing", h.SearchQuery)
		}
		CheckMedia(t, p, ms)
	})

	t.Run("unavailable", func(t *testing.T) {
		p := h.New(t, Unavailable)
		_, err := p.Lookup(ctx, h.Known)
		if err == nil {
			t.Fatal("Lookup succeeded against an unavailable service")
		}
		providertest.NoSecrets(t, h.Secrets, "the error", err)
	})

	t.Run("cancelled", func(t *testing.T) {
		p := h.New(t, Normal)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := p.Lookup(cctx, h.Known); !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled context gave %v, want an error wrapping context.Canceled", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		p := h.New(t, Normal)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = p.Lookup(ctx, h.Known)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent lookups: %v", err)
		}
	})
}

// CheckMedia checks entries a provider returned: each passes Media.Check, has an ID of the
// provider's namespace and appears once.
func CheckMedia(t *testing.T, p metadata.Provider, ms []metadata.Media) {
	t.Helper()
	seen := map[provider.ExternalID]bool{}
	for _, m := range ms {
		if err := m.Check(); err != nil {
			t.Error(err)
		}
		if m.ID.Namespace != p.Namespace() {
			t.Errorf("media %s is not of the provider's namespace %q", m.ID, p.Namespace())
		}
		if seen[m.ID] {
			t.Errorf("media %s returned twice", m.ID)
		}
		seen[m.ID] = true
	}
}
