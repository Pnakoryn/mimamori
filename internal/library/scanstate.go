// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

const scanStateKey = "library:scan"

// ScanState records when the library was last scanned in full and the catalog it was scanned
// against. A catalog that differs (series added, titles changed) means files may be placed
// differently now, so the stored inventory is stale until the next scan.
type ScanState struct {
	At      time.Time `json:"at"`
	Catalog string    `json:"catalog"`
}

// CatalogSignature fingerprints what recognition matches files against: the ids and titles of
// the catalog's series.
func CatalogSignature(ss []store.Series) string {
	slices.SortFunc(ss, func(a, b store.Series) int { return int(a.ID - b.ID) })
	h := sha256.New()
	for _, s := range ss {
		_, _ = fmt.Fprintf(h, "%d|%s|%s|%s\n", s.ID, s.TitleRomaji, s.TitleEnglish, s.TitleNative)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// LoadScanState returns the state of the last full scan; ok is false if none was recorded.
func LoadScanState(ctx context.Context, c Cache) (st ScanState, ok bool, err error) {
	b, err := c.CacheGet(ctx, scanStateKey)
	if errors.Is(err, store.ErrNotFound) || (err == nil && len(b) == 0) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, false, fmt.Errorf("library scan state: %w", err)
	}
	return st, true, nil
}

// ScanStale reports whether the stored inventory predates the current catalog: the library
// was never scanned, or was scanned against a different set of series or titles.
func ScanStale(ctx context.Context, st *store.Store) (ScanState, bool, error) {
	state, ok, err := LoadScanState(ctx, st)
	if err != nil {
		return state, false, err
	}
	ss, err := st.ListSeries(ctx)
	if err != nil {
		return state, false, err
	}
	return state, !ok || state.Catalog != CatalogSignature(ss), nil
}

// saveScanState records a full scan against the catalog as it was before the scan started.
func saveScanState(ctx context.Context, c Cache, at time.Time, catalog string) error {
	b, err := json.Marshal(ScanState{At: at, Catalog: catalog})
	if err != nil {
		return err
	}
	return c.CacheSet(ctx, scanStateKey, b, 0)
}
