// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Editor changes the user's aliases, pins, ignore patterns and extra queries in the store
// and brings the engine's index up to date in the same call, so a change takes effect on
// the next identification. Engine may be nil to only write the store.
type Editor struct {
	Store  *store.Store
	Engine *Engine
}

// LoadOverrides reads the pins and ignore patterns from the store.
func LoadOverrides(ctx context.Context, st *store.Store) (Overrides, error) {
	pins, err := st.ListPins(ctx)
	if err != nil {
		return Overrides{}, err
	}
	igs, err := st.ListIgnorePatterns(ctx)
	if err != nil {
		return Overrides{}, err
	}
	var o Overrides
	for _, p := range pins {
		o.Pins = append(o.Pins, Pin{Kind: p.Kind, Key: p.Key, SeriesID: p.SeriesID})
	}
	for _, i := range igs {
		o.Ignores = append(o.Ignores, Ignore{SeriesID: i.SeriesID, Pattern: i.Pattern})
	}
	return o, nil
}

// Reload rebuilds the whole index and the overrides from the store.
func (ed *Editor) Reload(ctx context.Context) error {
	if ed.Engine == nil {
		return nil
	}
	cat, err := LoadCatalog(ctx, ed.Store)
	if err != nil {
		return err
	}
	keep := make(map[int64]bool, len(cat))
	for _, s := range cat {
		keep[s.ID] = true
	}
	ed.Engine.retain(keep) // series merged into another (or deleted) leave the index
	ed.Engine.Upsert(cat...)
	return ed.reloadOverrides(ctx)
}

func (ed *Editor) reloadOverrides(ctx context.Context) error {
	if ed.Engine == nil {
		return nil
	}
	o, err := LoadOverrides(ctx, ed.Store)
	if err != nil {
		return err
	}
	ed.Engine.SetOverrides(o)
	return nil
}

// refreshSeries re-reads one series (with its titles) into the index.
func (ed *Editor) refreshSeries(ctx context.Context, id int64) error {
	if ed.Engine == nil {
		return nil
	}
	cat, err := LoadCatalog(ctx, ed.Store)
	if err != nil {
		return err
	}
	for _, s := range cat {
		if s.ID == id {
			ed.Engine.Upsert(s)
			return nil
		}
	}
	ed.Engine.Remove(id)
	return nil
}

func (ed *Editor) requireSeries(ctx context.Context, id int64) error {
	if _, err := ed.Store.GetSeries(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("series %d is not in the catalog (run sync first)", id)
		}
		return err
	}
	return nil
}

// AddAlias adds a user title to a series. User titles beat every other kind and match with
// full confidence.
func (ed *Editor) AddAlias(ctx context.Context, seriesID int64, text string) error {
	text = strings.TrimSpace(text)
	norm := normalizeForms(text).lookup
	if norm == "" {
		return fmt.Errorf("alias %q has no letters or digits to match on", text)
	}
	if err := ed.requireSeries(ctx, seriesID); err != nil {
		return err
	}
	titles, err := ed.Store.ListTitles(ctx, seriesID)
	if err != nil {
		return err
	}
	for _, t := range titles {
		if t.Title == text && t.Kind != store.TitleUser {
			return fmt.Errorf("%q is already a %s title of series %d", text, t.Kind, seriesID)
		}
	}
	if err := ed.Store.UpsertTitle(ctx, store.SeriesTitle{SeriesID: seriesID, Title: text,
		Kind: store.TitleUser, Normalized: Normalize(text, LevelFull)}); err != nil {
		return err
	}
	return ed.refreshSeries(ctx, seriesID)
}

// RemoveAlias deletes a user title; other kinds of title are never touched.
func (ed *Editor) RemoveAlias(ctx context.Context, seriesID int64, text string) error {
	text = strings.TrimSpace(text)
	titles, err := ed.Store.ListTitles(ctx, seriesID)
	if err != nil {
		return err
	}
	found := false
	for _, t := range titles {
		found = found || (t.Title == text && t.Kind == store.TitleUser)
	}
	if !found {
		return fmt.Errorf("series %d has no alias %q: %w", seriesID, text, store.ErrNotFound)
	}
	if err := ed.Store.DeleteTitle(ctx, seriesID, text); err != nil {
		return err
	}
	return ed.refreshSeries(ctx, seriesID)
}

// ListAliases returns the user titles of a series.
func (ed *Editor) ListAliases(ctx context.Context, seriesID int64) ([]string, error) {
	titles, err := ed.Store.ListTitles(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range titles {
		if t.Kind == store.TitleUser {
			out = append(out, t.Title)
		}
	}
	return out, nil
}

// AddPin pins releases to a series. For store.PinInfoHash key is a hex info hash; for
// store.PinPrefix it is the start of the release title.
func (ed *Editor) AddPin(ctx context.Context, kind store.PinKind, key string, seriesID int64) error {
	key, err := normalizePinKey(kind, key)
	if err != nil {
		return err
	}
	if err := ed.requireSeries(ctx, seriesID); err != nil {
		return err
	}
	if err := ed.Store.AddPin(ctx, store.Pin{Kind: kind, Key: key, SeriesID: seriesID}, time.Now()); err != nil {
		return err
	}
	return ed.reloadOverrides(ctx)
}

// RemovePin deletes a pin.
func (ed *Editor) RemovePin(ctx context.Context, kind store.PinKind, key string) error {
	key, err := normalizePinKey(kind, key)
	if err != nil {
		return err
	}
	if err := ed.Store.DeletePin(ctx, kind, key); err != nil {
		return err
	}
	return ed.reloadOverrides(ctx)
}

func normalizePinKey(kind store.PinKind, key string) (string, error) {
	switch kind {
	case store.PinInfoHash:
		return NormalizeInfoHash(key)
	case store.PinPrefix:
		return NormalizePrefix(key)
	}
	return "", fmt.Errorf("unknown pin kind %q", kind)
}

// AddIgnore adds an ignore pattern; seriesID 0 makes it global.
func (ed *Editor) AddIgnore(ctx context.Context, seriesID int64, pattern string) error {
	if err := ValidatePattern(pattern); err != nil {
		return err
	}
	if seriesID != 0 {
		if err := ed.requireSeries(ctx, seriesID); err != nil {
			return err
		}
	}
	if err := ed.Store.AddIgnorePattern(ctx, seriesID, pattern); err != nil {
		return err
	}
	return ed.reloadOverrides(ctx)
}

// RemoveIgnore deletes an ignore pattern.
func (ed *Editor) RemoveIgnore(ctx context.Context, seriesID int64, pattern string) error {
	if err := ed.Store.DeleteIgnorePattern(ctx, seriesID, pattern); err != nil {
		return err
	}
	return ed.reloadOverrides(ctx)
}

// AddQuery adds an extra search query for a series. It does not affect identification.
func (ed *Editor) AddQuery(ctx context.Context, seriesID int64, query string) error {
	query = strings.TrimSpace(query)
	if query == "" {
		return errors.New("empty query")
	}
	if err := ed.requireSeries(ctx, seriesID); err != nil {
		return err
	}
	return ed.Store.AddSeriesQuery(ctx, seriesID, query)
}

// RemoveQuery deletes an extra search query.
func (ed *Editor) RemoveQuery(ctx context.Context, seriesID int64, query string) error {
	return ed.Store.DeleteSeriesQuery(ctx, seriesID, strings.TrimSpace(query))
}
