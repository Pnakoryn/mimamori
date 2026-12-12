// SPDX-License-Identifier: GPL-3.0-or-later

package offline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

func sample(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "sample.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ext(ns provider.Namespace, id string) provider.ExternalID {
	return provider.ExternalID{Namespace: ns, ID: id}
}

// fileProvider keeps the sample in a file the way the core finds it (a configured path),
// built through the registry; Unavailable replaces the file by one that is no database.
func fileProvider(t *testing.T, sc metadatatest.Scenario) metadata.Provider {
	t.Helper()
	reg := metadata.NewRegistry()
	reg.MustRegister(Adapter())
	path := filepath.Join(t.TempDir(), FileName)
	data := sample(t)
	if sc == metadatatest.Unavailable {
		data = []byte("this is not a database\n")
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := reg.Build(provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type,
		Settings: map[string]any{"path": path}}, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestContract(t *testing.T) {
	metadatatest.Run(t, metadatatest.Harness{
		New: fileProvider,
		Known: []provider.ExternalID{
			ext(provider.NSAniList, "154587"),
			ext(provider.NSMAL, "47917"),
			ext(provider.NSKitsu, "46474"),
			ext(provider.NSAniDB, "17617"),
		},
		Unknown: ext(provider.NSAniList, "999999999"),
	})
}

func TestLookupContent(t *testing.T) {
	p := fileProvider(t, metadatatest.Normal)
	ms, err := p.Lookup(context.Background(), []provider.ExternalID{ext(provider.NSMAL, "52991"), ext(provider.NSAniList, "154587"), ext(provider.NSAniList, "182255")})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 {
		t.Fatalf("got %d entries, want Frieren (asked for twice) and the sequel: %+v", len(ms), ms)
	}
	var f metadata.Media
	for _, m := range ms {
		if m.ID.ID == "154587" {
			f = m
		}
	}
	if f.Format != metadata.FormatTV || f.Status != metadata.StatusFinished || f.Episodes != 28 || f.Year != 2023 {
		t.Errorf("fields = %+v", f)
	}
	for _, ns := range []provider.Namespace{provider.NSAniList, provider.NSMAL, provider.NSKitsu, provider.NSAniDB} {
		if _, ok := f.IDs.Get(ns); !ok {
			t.Errorf("no %s ID in %v", ns, f.IDs)
		}
	}
	var texts []string
	for _, ti := range f.Titles {
		texts = append(texts, ti.Text)
	}
	// The main title first, then the synonyms without the duplicate of the title.
	want := []string{"Sousou no Frieren", "Frieren: Beyond Journey's End", "Frieren at the Funeral", "Frieren: Beyond Journey’s End", "葬送のフリーレン"}
	if !slices.Equal(texts, want) {
		t.Errorf("titles = %q, want %q", texts, want)
	}
	if f.Titles[0].Kind != metadata.TitleRomaji || f.Titles[1].Kind != metadata.TitleSynonym {
		t.Errorf("title kinds = %+v", f.Titles)
	}
	if f.NextAiring != nil || len(f.Relations) != 0 {
		t.Errorf("the database has no airing data or relations: %+v", f)
	}
}

func TestOnlyUnambiguousAniListEntries(t *testing.T) {
	p := fileProvider(t, metadatatest.Normal)
	ctx := context.Background()
	for _, id := range []provider.ExternalID{
		ext(provider.NSMAL, "99999"),    // no AniList ID
		ext(provider.NSAniList, "5001"), // an entry with two AniList IDs keeps neither
		ext(provider.NSMAL, "6000"),     // claimed by two entries
	} {
		if ms, err := p.Lookup(ctx, []provider.ExternalID{id}); err != nil || len(ms) != 0 {
			t.Errorf("Lookup(%s) = %d entries, %v; want none", id, len(ms), err)
		}
	}
	ms, err := p.Lookup(ctx, []provider.ExternalID{ext(provider.NSAniList, "6001")})
	if err != nil || len(ms) != 1 {
		t.Fatalf("Lookup(anilist:6001) = %d, %v", len(ms), err)
	}
	if _, ok := ms[0].IDs.Get(provider.NSMAL); ok {
		t.Errorf("the MAL ID another entry claims is kept: %v", ms[0].IDs)
	}
	if ms[0].Format != metadata.FormatTV || ms[0].Status != metadata.StatusNotYetReleased {
		t.Errorf("fields = %+v", ms[0])
	}
}

// server serves the sample and counts the requests; down makes it answer 503.
func server(t *testing.T, body func() []byte, down *atomic.Bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		if down != nil && down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(body())
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestDownloadAndRefresh(t *testing.T) {
	data := sample(t)
	var down atomic.Bool
	srv, n := server(t, func() []byte { return data }, &down)
	now := time.Now()
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "offline", FileName)
	p := New(Options{Path: path, Download: true, URL: srv.URL, MinEntries: 3, Now: clock})
	ctx := context.Background()
	id := []provider.ExternalID{ext(provider.NSAniList, "154587")}

	// The first lookup downloads the file, the next ones use it.
	for range 2 {
		if ms, err := p.Lookup(ctx, id); err != nil || len(ms) != 1 {
			t.Fatalf("Lookup = %d, %v", len(ms), err)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("%d downloads, want 1", n.Load())
	}
	// A stale file is fetched again; when the service is down the copy on disk keeps
	// serving, without asking the service on every lookup.
	now = now.Add(8 * 24 * time.Hour)
	down.Store(true)
	for range 3 {
		if ms, err := p.Lookup(ctx, id); err != nil || len(ms) != 1 {
			t.Fatalf("stale lookup = %d, %v", len(ms), err)
		}
	}
	if n.Load() != 2 {
		t.Fatalf("%d requests after the failure, want 2 (one attempt per hour)", n.Load())
	}
	now = now.Add(2 * time.Hour)
	down.Store(false)
	if _, err := p.Lookup(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 3 {
		t.Fatalf("%d requests, want a retry after an hour", n.Load())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "download-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestDownloadFailures(t *testing.T) {
	ctx := context.Background()
	id := []provider.ExternalID{ext(provider.NSAniList, "154587")}
	t.Run("nothing on disk and the service down", func(t *testing.T) {
		var down atomic.Bool
		down.Store(true)
		srv, _ := server(t, func() []byte { return sample(t) }, &down)
		p := New(Options{Path: filepath.Join(t.TempDir(), FileName), Download: true, URL: srv.URL})
		if _, err := p.Lookup(ctx, id); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("a truncated download does not replace the good copy", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(path, sample(t), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-30 * 24 * time.Hour)
		_ = os.Chtimes(path, old, old)
		srv, n := server(t, func() []byte { return []byte(`{"license":{"name":"ODbL"},"lastUpdate":"x"}` + "\n") }, nil)
		p := New(Options{Path: path, Download: true, URL: srv.URL, MinEntries: 3})
		if ms, err := p.Lookup(ctx, id); err != nil || len(ms) != 1 {
			t.Fatalf("Lookup = %d, %v", len(ms), err)
		}
		if n.Load() != 1 {
			t.Fatalf("%d requests", n.Load())
		}
		if got, _ := os.ReadFile(path); string(got) != string(sample(t)) {
			t.Fatal("the good copy was replaced")
		}
	})
	t.Run("a file under another licence is refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(path, []byte(`{"license":{"name":"proprietary"},"lastUpdate":"x"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(Options{Path: path}).Lookup(ctx, id); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestIndexFollowsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, sample(t), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(Options{Path: path})
	ctx := context.Background()
	if ms, _ := p.Lookup(ctx, []provider.ExternalID{ext(provider.NSAniList, "130003")}); len(ms) != 1 {
		t.Fatal("Bocchi not found")
	}
	// Someone replaces the file: the index is rebuilt.
	extra := `{"sources":["https://anilist.co/anime/7001"],"title":"New","type":"TV","episodes":1,"status":"FINISHED","animeSeason":{"year":2026},"synonyms":[]}` + "\n"
	if err := os.WriteFile(path, append(sample(t), extra...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ms, err := p.Lookup(ctx, []provider.ExternalID{ext(provider.NSAniList, "7001")}); err != nil || len(ms) != 1 {
		t.Fatalf("new entry: %d, %v", len(ms), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lookup(ctx, []provider.ExternalID{ext(provider.NSAniList, "7001")}); err == nil {
		t.Fatal("a missing file gave no error")
	}
}

func TestSettings(t *testing.T) {
	reg := metadata.NewRegistry()
	reg.MustRegister(Adapter())
	build := func(settings map[string]any, d provider.Deps) error {
		_, err := reg.Build(provider.Instance{Kind: provider.KindMetadata, Name: Type, Type: Type, Settings: settings}, d)
		return err
	}
	if err := build(nil, provider.Deps{DataDir: t.TempDir()}); err != nil {
		t.Errorf("defaults: %v", err)
	}
	if err := build(nil, provider.Deps{}); err == nil {
		t.Error("no data directory and no path: no error")
	}
	// max_age is not a setting of the adapter: it is an unknown setting.
	if err := build(map[string]any{"max_age": "soon"}, provider.Deps{DataDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "max_age") {
		t.Errorf("an unknown key: %v, want unknown setting", err)
	}
	if err := build(map[string]any{"max_agee": "48h"}, provider.Deps{DataDir: t.TempDir()}); err == nil {
		t.Error("a typo was accepted")
	}
	if err := reg.Validate([]provider.Instance{{Kind: provider.KindMetadata, Name: "second", Type: Type}}); err == nil {
		t.Error("a second name for the singleton was accepted")
	}
}
