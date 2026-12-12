// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/covers"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// coversDir is where the cover images live (internal/covers).
func (s *Server) coversDir() string {
	return filepath.Join(s.o.Config.DataDir, "covers")
}

// coverContentTypes maps the stored file extension to its Content-Type; anything else is
// not served.
var coverContentTypes = map[string]string{
	".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif",
}

// coverPath is the template helper: the URL of a series' cover, "" without a fetched one.
func coverPath(id int64, file string) string {
	if file == "" {
		return ""
	}
	return fmt.Sprintf("/covers/%d", id)
}

// smallCoverPath is coverPath of the small version, for the list thumbnails.
func smallCoverPath(id int64, file string) string {
	if file == "" {
		return ""
	}
	return coverPath(id, file) + "?size=small"
}

// coverPage serves GET /covers/{id}: the stored cover file, 404 without one. With
// ?size=small it serves the version that fits covers.SmallW×SmallH (made on the first request).
func (s *Server) coverPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	ser, err := s.o.Store.GetSeries(r.Context(), id)
	if err != nil {
		return err
	}
	ct := coverContentTypes[strings.ToLower(filepath.Ext(ser.CoverFile))]
	if ser.CoverFile == "" || !covers.SafeName(ser.CoverFile) || ct == "" || s.o.Config.DataDir == "" {
		return store.ErrNotFound
	}
	file := ser.CoverFile
	if r.URL.Query().Get("size") == "small" {
		small, err := covers.Small(s.coversDir(), file)
		if err != nil {
			s.log.Warn("covers: small version", "series", id, "err", err) // the full cover still serves
		} else if small != file {
			file, ct = small, "image/jpeg"
		}
	}
	b, err := os.ReadFile(filepath.Join(s.coversDir(), file)) //nolint:gosec // a SafeName or covers.Small's name for it
	if err != nil {
		return store.ErrNotFound
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
	return nil
}

// anilistCoverPath is the template helper (as "anilistCover"): the URL of the stored cover of
// an AniList ID, "" without one.
func anilistCoverPath(coversDir string, id int64) string {
	if _, ok := covers.FileOf(covers.AniListDir(coversDir), id); !ok {
		return ""
	}
	return fmt.Sprintf("/covers/anilist/%d", id)
}

// anilistCoverPage serves GET /covers/anilist/{id}: the cover of a season entry, 404 without
// one. ?size=small works as for coverPage.
func (s *Server) anilistCoverPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	dir := covers.AniListDir(s.coversDir())
	file, ok := covers.FileOf(dir, id)
	ct := coverContentTypes[strings.ToLower(filepath.Ext(file))]
	if !ok || ct == "" || s.o.Config.DataDir == "" {
		return store.ErrNotFound
	}
	if r.URL.Query().Get("size") == "small" {
		small, err := covers.Small(dir, file)
		if err != nil {
			s.log.Warn("covers: small version", "anilist", id, "err", err)
		} else if small != file {
			file, ct = small, "image/jpeg"
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, file)) //nolint:gosec // FileOf's or covers.Small's name
	if err != nil {
		return store.ErrNotFound
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b) //nolint:gosec // a stored image served with its image type and nosniff
	return nil
}
