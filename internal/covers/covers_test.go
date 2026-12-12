// SPDX-License-Identifier: GPL-3.0-or-later

package covers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestFetch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte(strings.Repeat("x", 3<<20)))
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		case "/ok":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("jpegdata"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	for i, p := range []string{"/big", "/html", "/missing", "/ok"} {
		if err := st.UpsertSeries(ctx, store.Series{ID: int64(i + 1), CoverURL: srv.URL + p}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpsertSeries(ctx, store.Series{ID: 9, CoverURL: "http://evil.example/x.jpg"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "covers")
	res, err := fetch(ctx, st, srv.Client(), dir, func(u string) bool { return strings.HasPrefix(u, srv.URL) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 1 || res.Failed != 3 || res.Skipped != 1 {
		t.Errorf("result = %+v", res)
	}
	for id, want := range map[int64]string{1: "", 2: "", 3: "", 4: "4.jpg", 9: ""} {
		s, err := st.GetSeries(ctx, id)
		if err != nil || s.CoverFile != want {
			t.Errorf("series %d cover_file = %q (%v), want %q", id, s.CoverFile, err, want)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "4.jpg" {
		t.Errorf("files = %v", ents)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "4.jpg")); string(b) != "jpegdata" {
		t.Errorf("content = %q", b)
	}
	// The real Fetch never touches a non-AniList URL.
	if res, err := Fetch(ctx, st, srv.Client(), dir); err != nil || res.Fetched != 0 {
		t.Errorf("Fetch = %+v, %v", res, err)
	}
}

func TestFetchDoesNotFollowRedirects(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hit := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			hit = true
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png"))
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, CoverURL: srv.URL + "/start"}); err != nil {
		t.Fatal(err)
	}
	res, err := fetch(ctx, st, srv.Client(), t.TempDir(), func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if hit || res.Fetched != 0 || res.Failed != 1 {
		t.Errorf("redirect followed: hit=%v res=%+v", hit, res)
	}
}
