// SPDX-License-Identifier: GPL-3.0-or-later

package recognition_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/metadata/offline"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// TestCorpusWithOfflineTitles runs the golden corpus against the catalog with the titles of
// the offline database merged in as synonyms (what Syncer.MergeTitles stores). It needs
// the offline database's entries of the catalog (testdata/catalog/offline-subset.jsonl); the
// MIMAMORI_OFFLINE_DB environment variable names the full anime-offline-database.jsonl instead.
// The merged titles must not cost accuracy or add a wrong ID above the threshold.
func TestCorpusWithOfflineTitles(t *testing.T) {
	path := os.Getenv("MIMAMORI_OFFLINE_DB")
	if path == "" {
		path = filepath.Join("..", "..", "testdata", "catalog", "offline-subset.jsonl")
	}
	catalog, _ := recognition.LoadFixtureCatalog(t)
	p := offline.New(offline.Options{Path: path})
	var ask []provider.ExternalID
	for _, s := range catalog {
		ask = append(ask, provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.FormatInt(s.ID, 10)})
	}
	ms, err := p.Lookup(context.Background(), ask)
	if err != nil {
		t.Fatal(err)
	}
	have := map[int64][]string{}
	for _, s := range catalog {
		for _, ti := range s.Titles {
			have[s.ID] = append(have[s.ID], ti.Text)
		}
	}
	names := map[int64][]string{}
	for _, m := range ms {
		id, _ := strconv.ParseInt(m.ID.ID, 10, 64)
		for _, ti := range m.Titles {
			names[id] = append(names[id], ti.Text)
		}
	}
	take := recognition.MergeCatalogNames(have, names)
	merged := make([]recognition.Series, len(catalog))
	added := 0
	for i, s := range catalog {
		merged[i] = s
		merged[i].Titles = append([]recognition.Title(nil), s.Titles...)
		for _, n := range take[s.ID] {
			merged[i].Titles = append(merged[i].Titles, recognition.Title{Text: n, Kind: store.TitleSynonym})
			added++
		}
	}
	t.Logf("%d of %d catalog series found, %d synonyms merged", len(ms), len(catalog), added)
	recognition.RunCorpus(t, "with offline titles", merged)
}
