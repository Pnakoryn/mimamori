// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// fixtureMedia is one entry of testdata/catalog/anilist.json (AniList's Media shape).
type fixtureMedia struct {
	ID    int64 `json:"id"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Synonyms          []string            `json:"synonyms"`
	Format            string              `json:"format"`
	Status            string              `json:"status"`
	Episodes          *int                `json:"episodes"`
	SeasonYear        *int                `json:"seasonYear"`
	StartDate         struct{ Year *int } `json:"startDate"`
	NextAiringEpisode *struct {
		Episode int `json:"episode"`
	} `json:"nextAiringEpisode"`
	Relations struct {
		Edges []struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID int64 `json:"id"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"relations"`
}

var (
	catalogOnce sync.Once
	catalogData []fixtureMedia
	catalogErr  error
)

func fixtureCatalog(t testing.TB) []fixtureMedia {
	t.Helper()
	catalogOnce.Do(func() {
		var b []byte
		b, catalogErr = os.ReadFile(filepath.Join("..", "..", "testdata", "catalog", "anilist.json"))
		if catalogErr == nil {
			catalogErr = json.Unmarshal(b, &catalogData)
		}
	})
	if catalogErr != nil {
		t.Fatal(catalogErr)
	}
	return catalogData
}

// seedStore writes the fixture catalog into st the way the AniList sync does.
func seedStore(t testing.TB, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		for _, m := range fixtureCatalog(t) {
			s := store.Series{ID: m.ID, TitleRomaji: m.Title.Romaji, TitleEnglish: m.Title.English,
				TitleNative: m.Title.Native, Format: m.Format, AiringStatus: m.Status, Episodes: m.Episodes,
				SeasonYear: m.SeasonYear, ListStatus: "CURRENT", Monitored: true}
			if s.SeasonYear == nil {
				s.SeasonYear = m.StartDate.Year
			}
			if m.NextAiringEpisode != nil {
				ep := m.NextAiringEpisode.Episode
				s.NextAiringEp = &ep
			}
			if err := tx.UpsertSeries(ctx, s); err != nil {
				return err
			}
			seen := map[string]bool{}
			add := func(titles ...string) []store.SeriesTitle {
				var out []store.SeriesTitle
				for _, x := range titles {
					if x = strings.TrimSpace(x); x != "" && !seen[x] {
						seen[x] = true
						out = append(out, store.SeriesTitle{Title: x, Normalized: recognition.Normalize(x, recognition.LevelFull)})
					}
				}
				return out
			}
			main := add(m.Title.Romaji, m.Title.English, m.Title.Native)
			if err := tx.ReplaceTitles(ctx, m.ID, store.TitleMain, main); err != nil {
				return err
			}
			if err := tx.ReplaceTitles(ctx, m.ID, store.TitleSynonym, add(m.Synonyms...)); err != nil {
				return err
			}
			var rels []store.Relation
			for _, e := range m.Relations.Edges {
				rels = append(rels, store.Relation{Namespace: "anilist", RelatedID: strconv.FormatInt(e.Node.ID, 10), RelationType: e.RelationType})
			}
			if err := tx.ReplaceRelations(ctx, m.ID, rels); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// seeded is a database file with the fixture catalog, written once and copied into every
// fixture (seeding 1,000 series is slow under -race).
var (
	seededOnce sync.Once
	seededDB   []byte
	seededErr  error
)

const dbFile = "mimamori.db"

// newFixture opens a store seeded with the fixture catalog and a scanner over root. The
// untracked series are left out of the scanner's engine.
func newFixture(t testing.TB, root string, untracked ...int64) (*store.Store, *Scanner) {
	t.Helper()
	ctx := context.Background()
	seededOnce.Do(func() {
		dir, err := os.MkdirTemp("", "library-seed-")
		if err != nil {
			seededErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		st, err := store.Open(ctx, dir)
		if err != nil {
			seededErr = err
			return
		}
		seedStore(t, st)
		if seededErr = st.Close(); seededErr == nil {
			seededDB, seededErr = os.ReadFile(filepath.Join(dir, dbFile))
		}
	})
	if seededErr != nil {
		t.Fatal(seededErr)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, dbFile), seededDB, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, newScanner(t, st, root, untracked...)
}

// newScanner builds an engine from the store's catalog without the untracked series (with
// the embedded anime-relations snapshot) and a scanner over root.
func newScanner(t testing.TB, st *store.Store, root string, untracked ...int64) *Scanner {
	t.Helper()
	cat, err := recognition.LoadCatalog(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := relations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	eng := recognition.NewEngine(recognition.Options{Relations: rel}, cat...)
	eng.Remove(untracked...)
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return New(st, eng, Options{Root: abs, VideoExtensions: []string{"mkv", "mp4"}})
}
