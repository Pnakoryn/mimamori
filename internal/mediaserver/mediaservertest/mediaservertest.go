// SPDX-License-Identifier: GPL-3.0-or-later

// Package mediaservertest is the contract suite for mediaserver.Server, plus Fake, an
// in-memory server for tests of the core. An adapter's test builds its server against
// recorded fixtures (an httptest server answering like Jellyfin, no network) for
// each Scenario and calls Run:
//
//	func TestContract(t *testing.T) {
//		mediaservertest.Run(t, mediaservertest.Harness{Root: "/mnt/anime",
//			Secrets: []string{"test-key"},
//			New: func(t *testing.T, sc mediaservertest.Scenario) mediaserver.Server { ... }})
//	}
//
// The suite checks the contract documented on mediaserver.Server.
package mediaservertest

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// Scenario is the state of the fake service a server is built against.
type Scenario int

// Scenarios.
const (
	// Normal: the credentials are accepted.
	Normal Scenario = iota
	// Unauthorized: the credentials are rejected.
	Unauthorized
)

// Harness adapts a media server to the suite.
type Harness struct {
	New func(t *testing.T, sc Scenario) mediaserver.Server
	// Root is a local library folder of the fixture (after path mapping).
	Root string
	// Secrets are the credential values the server was built with.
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

	t.Run("identity", func(t *testing.T) {
		s := h.New(t, Normal)
		if !provider.ValidName(s.Name()) {
			t.Errorf("Name() = %q is not a valid instance name", s.Name())
		}
		providertest.NoSecrets(t, h.Secrets, "the server", s)
	})

	t.Run("refresh", func(t *testing.T) {
		s := h.New(t, Normal)
		if err := s.Refresh(ctx, nil); err != nil {
			t.Fatalf("Refresh(whole library): %v", err)
		}
		if err := s.Refresh(ctx, []string{h.Root + "/mimamori-contract"}); err != nil {
			t.Fatalf("Refresh(one folder): %v", err)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		s := h.New(t, Unauthorized)
		rerr := s.Refresh(ctx, nil)
		if !errors.Is(rerr, provider.ErrUnauthorized) {
			t.Errorf("Refresh with rejected credentials gave %v, want provider.ErrUnauthorized", rerr)
		}
		providertest.NoSecrets(t, h.Secrets, "the error", rerr)
	})

	t.Run("cancelled", func(t *testing.T) {
		s := h.New(t, Normal)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.Refresh(cctx, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled context gave %v, want an error wrapping context.Canceled", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		s := h.New(t, Normal)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = s.Refresh(ctx, nil)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent calls: %v", err)
		}
	})
}
