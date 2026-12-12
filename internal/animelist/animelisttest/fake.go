// SPDX-License-Identifier: GPL-3.0-or-later

package animelisttest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Fake is an in-memory list of the AniList namespace with the Media, WriteProgress and
// WriteList capabilities. SaveEntry adds the anime it knows: those of its entries (also after
// they were deleted) and those given to AddMedia. Safe for concurrent use.
type Fake struct {
	mu           sync.Mutex
	account      animelist.Account
	entries      []animelist.Entry
	known        map[provider.ExternalID]metadata.Media
	unauthorized bool
}

var (
	_ animelist.ProgressWriter = (*Fake)(nil)
	_ animelist.ListWriter     = (*Fake)(nil)
)

// NewFake returns a Fake of the account holding entries.
func NewFake(account animelist.Account, entries ...animelist.Entry) *Fake {
	f := &Fake{account: account, entries: slices.Clone(entries), known: map[provider.ExternalID]metadata.Media{}}
	for _, e := range entries {
		if e.Media != nil {
			f.known[e.ID] = *e.Media
		}
	}
	return f
}

// AddMedia makes anime known that are not on the list, so SaveEntry can add them.
func (f *Fake) AddMedia(ms ...metadata.Media) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range ms {
		f.known[m.ID] = m
	}
}

// SetUnauthorized makes every call fail with provider.ErrUnauthorized (or succeed again).
func (f *Fake) SetUnauthorized(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unauthorized = v
}

// Name implements animelist.Provider.
func (f *Fake) Name() string { return "fake" }

// Namespace implements animelist.Provider.
func (f *Fake) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities implements animelist.Provider.
func (f *Fake) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{Media: true, WriteProgress: true, WriteList: true}
}

func (f *Fake) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.unauthorized {
		return fmt.Errorf("fake list: %w", provider.ErrUnauthorized)
	}
	return nil
}

// Viewer implements animelist.Provider.
func (f *Fake) Viewer(ctx context.Context) (animelist.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return animelist.Account{}, err
	}
	return f.account, nil
}

// List implements animelist.Provider.
func (f *Fake) List(ctx context.Context, statuses []animelist.Status) ([]animelist.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return nil, err
	}
	var out []animelist.Entry
	for _, e := range f.entries {
		if len(statuses) == 0 || slices.Contains(statuses, e.Status) {
			out = append(out, e)
		}
	}
	return out, nil
}

// SetProgress implements animelist.ProgressWriter.
func (f *Fake) SetProgress(ctx context.Context, id provider.ExternalID, progress int, status animelist.Status) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return err
	}
	for i := range f.entries {
		if f.entries[i].ID == id {
			f.entries[i].Progress, f.entries[i].Status = progress, status
			return nil
		}
	}
	return fmt.Errorf("fake list: %s is not on the list", id)
}

// SaveEntry implements animelist.ListWriter.
func (f *Fake) SaveEntry(ctx context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return animelist.Entry{}, err
	}
	if f := u.AniListOnly(); f != "" {
		return animelist.Entry{}, fmt.Errorf("fake list: writing the %s is not supported", f)
	}
	if !slices.Contains(animelist.Statuses, u.Status) {
		return animelist.Entry{}, fmt.Errorf("fake list: unknown status %q", u.Status)
	}
	if u.Progress != nil && *u.Progress < 0 {
		return animelist.Entry{}, fmt.Errorf("fake list: progress %d", *u.Progress)
	}
	i := slices.IndexFunc(f.entries, func(e animelist.Entry) bool { return e.ID == id })
	if i < 0 {
		m, ok := f.known[id]
		if !ok {
			return animelist.Entry{}, fmt.Errorf("fake list: %s: %w", id, provider.ErrNotFound)
		}
		f.entries = append(f.entries, animelist.Entry{ID: m.ID, IDs: m.IDs, Media: &m})
		i = len(f.entries) - 1
	}
	e := &f.entries[i]
	e.Status = u.Status
	if u.Progress != nil {
		e.Progress = *u.Progress
	}
	return *e, nil
}

// DeleteEntry implements animelist.ListWriter.
func (f *Fake) DeleteEntry(ctx context.Context, id provider.ExternalID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return err
	}
	if id.Namespace != provider.NSAniList {
		return fmt.Errorf("fake list: %s: %w", id, provider.ErrNotFound)
	}
	f.entries = slices.DeleteFunc(f.entries, func(e animelist.Entry) bool { return e.ID == id })
	return nil
}

// Sample returns a list of metadatatest.Sample's entries: the first season completed, the
// second being watched.
func Sample() (animelist.Account, []animelist.Entry) {
	var es []animelist.Entry
	for i, m := range metadatatest.Sample() {
		e := animelist.Entry{ID: m.ID, IDs: m.IDs, Status: animelist.StatusCompleted, Progress: m.Episodes, Media: &m}
		if i > 0 {
			e.Status, e.Progress = animelist.StatusCurrent, 2
		}
		es = append(es, e)
	}
	return animelist.Account{ID: "1", Name: "tester"}, es
}
