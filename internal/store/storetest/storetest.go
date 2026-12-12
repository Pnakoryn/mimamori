// SPDX-License-Identifier: GPL-3.0-or-later

// Package storetest gives tests a data directory with an already migrated database.
// Applying every migration to a fresh database is the costliest part of opening a store
// in tests (several times more than opening a migrated one, and far more under -race),
// so the migrations run once per test binary and each test gets its own copy of the
// result. store.Open on such a directory finds nothing to migrate.
package storetest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

var (
	once     sync.Once
	template map[string][]byte // file name -> contents of a freshly migrated data dir
	errTmpl  error
)

// Dir returns a new temporary directory (removed when the test ends) holding a
// freshly migrated, empty database, ready for store.Open.
func Dir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	Seed(t, dir)
	return dir
}

// Seed writes a freshly migrated, empty database into dir, which must not hold one yet.
func Seed(t testing.TB, dir string) {
	t.Helper()
	once.Do(build)
	if errTmpl != nil {
		t.Fatalf("storetest: build template: %v", errTmpl)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, b := range template {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func build() {
	dir, err := os.MkdirTemp("", "storetest-*")
	if err != nil {
		errTmpl = err
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		errTmpl = err
		return
	}
	// Closing the last connection checkpoints the WAL into the main file.
	if errTmpl = st.Close(); errTmpl != nil {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		errTmpl = err
		return
	}
	template = map[string][]byte{}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // G304: migration files in the repository
		if err != nil {
			errTmpl = err
			return
		}
		template[e.Name()] = b
	}
}

// AniListID records the AniList ID of a series written by hand (keyed by that ID), as a list
// sync does, so that the next sync finds the series instead of creating another one.
func AniListID(ctx context.Context, t testing.TB, st *store.Store, seriesID int64) {
	t.Helper()
	if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist",
		ID: strconv.FormatInt(seriesID, 10), SeriesID: seriesID, Source: "list:anilist", Entry: true}); err != nil {
		t.Fatalf("storetest: AniList ID of %d: %v", seriesID, err)
	}
}
