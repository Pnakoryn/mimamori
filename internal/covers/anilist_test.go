// SPDX-License-Identifier: GPL-3.0-or-later

package covers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchAniList(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("pngdata"))
	}))
	t.Cleanup(srv.Close)
	allow := func(u string) bool { return strings.HasPrefix(u, srv.URL) }
	dir := filepath.Join(t.TempDir(), "anilist")
	want := map[int64]string{5: srv.URL + "/a", 6: srv.URL + "/b", 7: "", 8: "https://evil.example/x.jpg"}
	ctx := context.Background()
	res, err := fetchAniList(ctx, srv.Client(), dir, want, allow)
	if err != nil || res.Fetched != 2 || res.Skipped != 1 || res.Failed != 0 {
		t.Fatalf("first = %+v, %v", res, err)
	}
	if f, ok := FileOf(dir, 5); !ok || f != "5.png" {
		t.Errorf("FileOf(5) = %q, %v", f, ok)
	}
	if _, ok := FileOf(dir, 8); ok {
		t.Error("foreign host stored")
	}
	if _, err := fetchAniList(ctx, srv.Client(), dir, want, allow); err != nil || hits.Load() != 2 {
		t.Errorf("second call: err %v, hits %d, want 2", err, hits.Load())
	}
	// The real allowlist refuses the test server's host.
	if res, _ := FetchAniList(ctx, srv.Client(), dir, map[int64]string{9: srv.URL + "/c"}); res.Skipped != 1 || hits.Load() != 2 {
		t.Errorf("FetchAniList foreign = %+v, hits %d", res, hits.Load())
	}
}

func TestPruneAniList(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{"1.jpg": 40 * 24 * time.Hour, "1.small.jpg": 40 * 24 * time.Hour, "2.png": time.Hour} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := PruneAniList(dir, 30*24*time.Hour, now)
	if err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "2.png" {
		t.Errorf("left = %v", ents)
	}
	if n, err := PruneAniList(filepath.Join(dir, "none"), time.Hour, now); n != 0 || err != nil {
		t.Errorf("missing dir = %d, %v", n, err)
	}
}
