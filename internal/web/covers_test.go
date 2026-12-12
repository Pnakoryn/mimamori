// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestCoverRoute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = dir })
	if err := a.st.UpsertSeries(ctx, store.Series{ID: 130003, TitleRomaji: "Bocchi", CoverURL: "https://s4.anilist.co/x.jpg", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	html := header("Accept", "text/html")
	anon, page := a.do("GET", "/covers/130003", "", html), a.do("GET", "/torrents", "", html)
	path := func(loc string) string { p, _, _ := strings.Cut(loc, "?"); return p } // ?next= names the page
	if anon.Code != page.Code || path(anon.Header().Get("Location")) != path(page.Header().Get("Location")) {
		t.Errorf("anonymous cover = %d %q, other pages %d %q", anon.Code, anon.Header().Get("Location"), page.Code, page.Header().Get("Location"))
	}
	c, _ := a.login()
	a.want(a.do("GET", "/covers/130003", "", cookie(c)), 404)

	if err := os.MkdirAll(filepath.Join(dir, "covers"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.want(a.do("GET", "/covers/130003", "", cookie(c)), 404) // no cover_file yet
	if err := a.st.SetSeriesCoverFile(ctx, 130003, "https://s4.anilist.co/x.jpg", "130003.jpg"); err != nil {
		t.Fatal(err)
	}
	a.want(a.do("GET", "/covers/130003", "", cookie(c)), 404) // file missing
	body := []byte("\xff\xd8\xffjpeg")
	if err := os.WriteFile(filepath.Join(dir, "covers", "130003.jpg"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	rec := a.do("GET", "/covers/130003", "", cookie(c))
	a.want(rec, 200)
	if rec.Body.String() != string(body) || rec.Header().Get("Content-Type") != "image/jpeg" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "private, max-age=86400" {
		t.Errorf("cover = %q %v", rec.Body.String(), rec.Header())
	}
	if got := coverPath(130003, "130003.jpg"); got != "/covers/130003" || coverPath(1, "") != "" {
		t.Errorf("coverPath = %q", got)
	}
	// A cover that cannot be decoded has no small version: the full one serves.
	if rec := a.do("GET", "/covers/130003?size=small", "", cookie(c)); rec.Code != 200 || rec.Body.String() != string(body) {
		t.Errorf("small of an undecodable cover = %d %q", rec.Code, rec.Body.String())
	}
}

// TestDashboardSmallCovers: the dashboard's thumbnails (shown at 40×56) load a version
// of the cover at most twice that size, not the stored one.
func TestDashboardSmallCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.cfg.DataDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(e.cfg.DataDir, "covers"), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 230, 325))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.DataDir, "covers", "130003.png"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 130003, TitleRomaji: "Bocchi the Rock!", CoverURL: "https://s4.anilist.co/x.png", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetSeriesCoverFile(ctx, 130003, "https://s4.anilist.co/x.png", "130003.png"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "aa", SeriesID: ptr(int64(130003)), State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/", nil, 200).Body.String()
	if !strings.Contains(body, `<img src="/covers/130003?size=small" alt="" loading="lazy" decoding="async" width="40" height="56">`) {
		t.Fatalf("no small cover in the dashboard:\n%s", body)
	}
	for range 2 { // made on the first request, read from the file on the second
		rec := e.page("GET", "/covers/130003?size=small", nil, 200)
		cfg, format, err := image.DecodeConfig(rec.Body)
		if err != nil || format != "jpeg" || rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("small cover: %v %q %q", err, format, rec.Header().Get("Content-Type"))
		}
		if cfg.Width < 1 || cfg.Width > 2*40 || cfg.Height < 1 || cfg.Height > 2*56 {
			t.Errorf("small cover is %d×%d, want at most 80×112", cfg.Width, cfg.Height)
		}
	}
	if _, err := os.Stat(filepath.Join(e.cfg.DataDir, "covers", "130003.small.jpg")); err != nil {
		t.Errorf("small cover not kept: %v", err)
	}
}

func TestAniListCoverRoute(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := newAuthEnv(t, func(c *config.Config) { c.DataDir = dir })
	html := header("Accept", "text/html")
	anon, page := a.do("GET", "/covers/anilist/5", "", html), a.do("GET", "/torrents", "", html)
	if anon.Code != page.Code {
		t.Errorf("anonymous = %d, other pages %d", anon.Code, page.Code)
	}
	c, _ := a.login()
	a.want(a.do("GET", "/covers/anilist/5", "", cookie(c)), 404)
	if got := anilistCoverPath(dir, 5); got != "" {
		t.Errorf("path without file = %q", got)
	}
	ad := filepath.Join(dir, "covers", "anilist")
	if err := os.MkdirAll(ad, 0o750); err != nil {
		t.Fatal(err)
	}
	body := []byte("\x89PNG data")
	if err := os.WriteFile(filepath.Join(ad, "5.png"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := a.do("GET", "/covers/anilist/5", "", cookie(c))
	a.want(rec, 200)
	if rec.Body.String() != string(body) || rec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("cover = %q %v", rec.Body.String(), rec.Header())
	}
	if got := anilistCoverPath(dir+"/covers", 5); got != "/covers/anilist/5" {
		t.Errorf("path = %q", got)
	}
	for _, bad := range []string{"abc", "-1", "0"} {
		if rec := a.do("GET", "/covers/anilist/"+bad, "", cookie(c)); rec.Code != 400 && rec.Code != 404 {
			t.Errorf("%s = %d", bad, rec.Code)
		}
	}
}
