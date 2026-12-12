// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/web/assetmin"
)

// Every stylesheet and script of ui/static has its minified copy in ui/min, made from the current
// source, and ui/min holds nothing else: the server sends these copies.
func TestMinifiedAssetsFresh(t *testing.T) {
	t.Parallel()
	src, err := fs.ReadDir(uiFS, "ui/static")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, e := range src {
		if e.IsDir() || !assetmin.Minified(e.Name()) {
			continue
		}
		want[e.Name()] = true
		b, err := fs.ReadFile(uiFS, "ui/static/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := assetmin.Minify(e.Name(), b)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		if got, err := fs.ReadFile(uiFS, "ui/min/"+e.Name()); err != nil || !bytes.Equal(got, fresh) {
			t.Errorf("ui/min/%s is missing or stale: run go generate ./internal/web", e.Name())
		}
	}
	got, err := fs.ReadDir(uiFS, "ui/min")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range got {
		if !want[e.Name()] {
			t.Errorf("ui/min/%s has no source in ui/static: run go generate ./internal/web", e.Name())
		}
	}
}

// The stylesheet as sent, gzip-compressed, stays within its budget (docs/UI.md, "Budget"); the
// whole page is checked by make ui-check.
func TestCSSBudget(t *testing.T) {
	t.Parallel()
	const budget = 10 * 1024
	rec := newEnv(t).get("/static/app.css", "Accept-Encoding", "gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Body.Len() > budget {
		t.Errorf("app.css: %d bytes sent (%q), budget %d compressed", rec.Body.Len(), rec.Header().Get("Content-Encoding"), budget)
	}
	t.Logf("app.css: %d bytes compressed", rec.Body.Len())
}

// Every <img> of a template reserves its box (width and height: no layout shift when it loads), and
// one that loads lazily decodes off the main thread too.
func TestImagesSized(t *testing.T) {
	t.Parallel()
	tpls, err := fs.Glob(uiFS, "ui/templates/*.html")
	if err != nil || len(tpls) == 0 {
		t.Fatal(tpls, err)
	}
	for _, name := range tpls {
		b, err := fs.ReadFile(uiFS, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, img := range regexp.MustCompile(`<img [^>]*>`).FindAllString(string(b), -1) {
			if !strings.Contains(img, ` width="`) || !strings.Contains(img, ` height="`) {
				t.Errorf("%s: %s has no width and height", name, img)
			}
			if strings.Contains(img, `loading="lazy"`) && !strings.Contains(img, `decoding="async"`) {
				t.Errorf("%s: %s is lazy but not decoding=async", name, img)
			}
		}
	}
}

// get requests target with the given headers (name, value pairs).
func (e *env) get(target string, header ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// A static file and a page come back gzip-encoded when the request accepts it and decode to the
// bytes sent without it; woff2 is never compressed.
func TestGzipStaticAndPages(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, target := range []string{"/static/app.css?v=test", "/static/htmx.min.js", "/static/icons.svg", "/"} {
		plain := e.get(target)
		zipped := e.get(target, "Accept-Encoding", "br, gzip;q=0.8")
		if plain.Code != 200 || zipped.Code != 200 {
			t.Fatalf("%s: status %d/%d", target, plain.Code, zipped.Code)
		}
		if ce := plain.Header().Get("Content-Encoding"); ce != "" {
			t.Errorf("%s without Accept-Encoding: Content-Encoding %q", target, ce)
		}
		for _, rec := range []*httptest.ResponseRecorder{plain, zipped} {
			if v := rec.Header().Get("Vary"); v != "Accept-Encoding" {
				t.Errorf("%s: Vary %q", target, v)
			}
		}
		if ce := zipped.Header().Get("Content-Encoding"); ce != "gzip" {
			t.Fatalf("%s with gzip: Content-Encoding %q", target, ce)
		}
		zr, err := gzip.NewReader(zipped.Body)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		got, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if target != "/" && !bytes.Equal(got, plain.Body.Bytes()) { // a page carries a fresh CSRF token
			t.Errorf("%s: gzip decodes to %d bytes, plain is %d", target, len(got), plain.Body.Len())
		}
		if target == "/" && !strings.Contains(string(got), "</html>") {
			t.Errorf("/: decoded page is not the page: %.200s", got)
		}
	}
	if rec := e.get("/static/app.css", "Accept-Encoding", "gzip;q=0"); rec.Header().Get("Content-Encoding") != "" {
		t.Error("gzip;q=0 still compressed")
	}
}

// A versioned static URL is cached for a year; an unversioned one (or an old version) briefly,
// with an ETag that answers If-None-Match with 304.
func TestStaticCaching(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if cc := e.get("/static/app.css?v=test").Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("versioned: Cache-Control %q", cc)
	}
	for _, target := range []string{"/static/app.css", "/static/app.css?v=old"} {
		for _, enc := range []string{"", "gzip"} {
			rec := e.get(target, "Accept-Encoding", enc)
			if cc := rec.Header().Get("Cache-Control"); strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=3600") {
				t.Errorf("%s: Cache-Control %q", target, cc)
			}
			tag := rec.Header().Get("ETag")
			if tag == "" {
				t.Fatalf("%s: no ETag", target)
			}
			if again := e.get(target, "Accept-Encoding", enc, "If-None-Match", tag); again.Code != http.StatusNotModified {
				t.Errorf("%s %q: If-None-Match answered %d", target, enc, again.Code)
			}
		}
	}
	if rec := e.get("/static/app.css", "If-None-Match", `"stale"`); rec.Code != 200 {
		t.Errorf("stale ETag answered %d", rec.Code)
	}
	if rec := e.get("/static/nope.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing file: %d", rec.Code)
	}
}

// Every src=/href= to /static/ in the templates carries the asset version, so nothing is fetched
// without the year-long cache. The stylesheet fetches nothing (TestNoWebFonts).
func TestStaticURLsVersioned(t *testing.T) {
	t.Parallel()
	tpls, err := fs.Glob(uiFS, "ui/templates/*.html")
	if err != nil || len(tpls) == 0 {
		t.Fatal(tpls, err)
	}
	ref := regexp.MustCompile(`(?:src|href)="/static/[^"]*"`)
	versioned := regexp.MustCompile(`\{\{(?:\$?\.Asset|asset)\}\}"$`)
	for _, name := range tpls {
		b, err := fs.ReadFile(uiFS, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ref.FindAllString(string(b), -1) {
			if !versioned.MatchString(m) {
				t.Errorf("%s: %s without the version", name, m)
			}
		}
	}
}

// Pages are revalidated (no-cache, back/forward cache allowed); a page with a password field or
// a link token stays no-store. The new-token view: TestAdvancedTokens.
func TestPageCacheControl(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for target, want := range map[string]string{
		"/":                         "no-cache",
		"/series":                   "no-cache",
		notificationsPath:           "no-store", // the ntfy and webhook tokens
		approval.LinkPath + "bogus": "no-store",
	} {
		rec := e.get(target)
		if rec.Code != 200 && rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != want {
			t.Errorf("%s: Cache-Control %q, want %q", target, cc, want)
		}
	}
}
