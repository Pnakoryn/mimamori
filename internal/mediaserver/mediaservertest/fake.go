// SPDX-License-Identifier: GPL-3.0-or-later

package mediaservertest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

var _ mediaserver.Server = (*Fake)(nil)

// Fake is an in-memory media server. It records the refreshes it is
// asked for. Safe for concurrent use.
type Fake struct {
	mu           sync.Mutex
	refreshed    [][]string
	unauthorized bool
}

// NewFake returns a Fake.
func NewFake() *Fake { return &Fake{} }

// SetUnauthorized makes every call fail with provider.ErrUnauthorized (or succeed again).
func (f *Fake) SetUnauthorized(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unauthorized = v
}

// Refreshed returns the paths of every Refresh call so far.
func (f *Fake) Refreshed() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refreshed)
}

// Name implements mediaserver.Server.
func (f *Fake) Name() string { return "fake" }

func (f *Fake) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.unauthorized {
		return fmt.Errorf("fake media server: %w", provider.ErrUnauthorized)
	}
	return nil
}

// Refresh implements mediaserver.Server.
func (f *Fake) Refresh(ctx context.Context, paths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return err
	}
	f.refreshed = append(f.refreshed, slices.Clone(paths))
	return nil
}
