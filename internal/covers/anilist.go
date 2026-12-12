// SPDX-License-Identifier: GPL-3.0-or-later

package covers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxParallel bounds the downloads FetchAniList runs at once.
const maxParallel = 4

// AniListDir is where the covers of season entries live, apart from the series covers: they
// are keyed by AniList ID and pruned by age.
func AniListDir(coversDir string) string { return filepath.Join(coversDir, "anilist") }

// FetchAniList downloads the cover of every AniList ID in want (ID → cover URL) that has a URL
// and no file in dir yet. A failure is logged and does not stop the others.
func FetchAniList(ctx context.Context, hc *http.Client, dir string, want map[int64]string) (Result, error) {
	return fetchAniList(ctx, hc, dir, want, allowedURL)
}

func fetchAniList(ctx context.Context, hc *http.Client, dir string, want map[int64]string, allow func(string) bool) (Result, error) {
	var res Result
	c := http.Client{}
	if hc != nil {
		c = *hc
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // as fetch
	hc = &c
	made := false
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, maxParallel)
	)
	for id, raw := range want {
		if raw == "" {
			continue
		}
		if _, ok := FileOf(dir, id); ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return res, err
		}
		if !allow(raw) {
			slog.Warn("covers: URL not allowed, skipped", "anilist", id, "url", raw)
			res.Skipped++
			continue
		}
		if !made {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return res, fmt.Errorf("covers: %w", err)
			}
			made = true
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_, err := fetchOne(ctx, hc, dir, id, raw)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				slog.Warn("covers: fetch failed", "anilist", id, "err", err)
				res.Failed++
				return
			}
			res.Fetched++
		}()
	}
	wg.Wait()
	return res, nil
}

// FileOf returns the stored file name of an AniList ID's cover in dir.
func FileOf(dir string, id int64) (string, bool) {
	for _, ext := range []string{"jpg", "png", "webp", "gif"} {
		name := strconv.FormatInt(id, 10) + "." + ext
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return name, true
		}
	}
	return "", false
}

// PruneAniList deletes the files in dir (and their small versions) last modified more than
// maxAge before now, and returns how many covers it removed. A missing dir is 0 and nil.
func PruneAniList(dir string, maxAge time.Duration, now time.Time) (int, error) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".small.jpg") {
			continue
		}
		fi, err := e.Info()
		if err != nil || now.Sub(fi.ModTime()) <= maxAge {
			continue
		}
		Remove(dir, e.Name())
		n++
	}
	return n, nil
}
