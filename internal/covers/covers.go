// SPDX-License-Identifier: GPL-3.0-or-later

// Package covers fetches the cover images of the series into <data_dir>/covers.
// Fetching fails closed: only https URLs on the AniList image host, only image types, at
// most 2 MiB, 15 s per request.
package covers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	host     = "s4.anilist.co"
	maxBytes = 2 << 20
	timeout  = 15 * time.Second
)

// Result counts what a Fetch did.
type Result struct {
	Fetched, Failed, Skipped int
}

// allowedURL reports whether raw may be fetched: https, exactly the AniList image host,
// no userinfo and no port.
func allowedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Host == host && u.User == nil && u.Port() == "" && u.Hostname() == host
}

// extFor returns the file extension for an image Content-Type, "" for anything else.
func extFor(contentType string) string {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	switch mt {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	}
	return ""
}

// Fetch downloads the cover of every series that has a cover URL and no file yet into dir.
// A failure is logged and does not stop the others.
func Fetch(ctx context.Context, st *store.Store, hc *http.Client, dir string) (Result, error) {
	return fetch(ctx, st, hc, dir, allowedURL)
}

func fetch(ctx context.Context, st *store.Store, hc *http.Client, dir string, allow func(string) bool) (Result, error) {
	var res Result
	all, err := st.ListSeries(ctx)
	if err != nil {
		return res, err
	}
	// Never follow redirects: the allowlist applies to the stored URL only, so a
	// redirect would fetch from a host that was not checked (fail closed).
	c := http.Client{}
	if hc != nil {
		c = *hc
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	hc = &c
	made := false
	for _, s := range all {
		if s.CoverURL == "" || s.CoverFile != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if !allow(s.CoverURL) {
			slog.Warn("covers: URL not allowed, skipped", "series", s.ID, "url", s.CoverURL)
			res.Skipped++
			continue
		}
		if !made {
			if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // covers are public images
				return res, fmt.Errorf("covers: %w", err)
			}
			made = true
		}
		file, err := fetchOne(ctx, hc, dir, s.ID, s.CoverURL)
		if err == nil {
			err = st.SetSeriesCoverFile(ctx, s.ID, s.CoverURL, file)
		}
		if err != nil {
			slog.Warn("covers: fetch failed", "series", s.ID, "err", err)
			res.Failed++
			continue
		}
		res.Fetched++
	}
	return res, nil
}

func fetchOne(ctx context.Context, hc *http.Client, dir string, id int64, raw string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	ext := extFor(resp.Header.Get("Content-Type"))
	if ext == "" {
		return "", fmt.Errorf("content type %q is not an allowed image", resp.Header.Get("Content-Type"))
	}
	tmp, err := os.CreateTemp(dir, ".cover-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxBytes+1))
	if err == nil && n > maxBytes {
		err = errors.New("larger than 2 MiB")
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil { //nolint:gosec // covers are public images
		return "", err
	}
	name := strconv.FormatInt(id, 10) + "." + ext
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return "", err
	}
	old, _ := filepath.Glob(filepath.Join(dir, strconv.FormatInt(id, 10)+".*"))
	for _, f := range old { // a cover of another type left by an earlier URL
		if filepath.Base(f) != name {
			_ = os.Remove(f)
		}
	}
	return name, nil
}

// Remove deletes the cover file of a series and its small version; a missing file or an
// unsafe name is ignored.
func Remove(dir, file string) {
	if file == "" || !SafeName(file) {
		return
	}
	_ = os.Remove(filepath.Join(dir, file))
	_ = os.Remove(filepath.Join(dir, smallName(file)))
}

// SafeName reports whether a stored cover file name is a plain file name.
func SafeName(file string) bool {
	return file != "" && file == filepath.Base(file) && !strings.Contains(file, "..") &&
		!strings.ContainsAny(file, `/\`)
}
