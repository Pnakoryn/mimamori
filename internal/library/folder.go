// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// FolderName renders folder_template for a series. Placeholders: {title_romaji},
// {title_english}, {title_native}, {title} (romaji, else English, else native), {id} and
// {year}. Characters that are not allowed in file names are replaced, so the result is a
// single path element; it falls back to the series ID when nothing is left.
func FolderName(template string, s store.Series) string {
	title := s.TitleRomaji
	if title == "" {
		title = s.TitleEnglish
	}
	if title == "" {
		title = s.TitleNative
	}
	year := ""
	if s.SeasonYear != nil {
		year = strconv.Itoa(*s.SeasonYear)
	}
	name := strings.NewReplacer(
		"{title_romaji}", s.TitleRomaji, "{title_english}", s.TitleEnglish,
		"{title_native}", s.TitleNative, "{title}", title,
		"{id}", strconv.FormatInt(s.ID, 10), "{year}", year,
	).Replace(template)
	name = sanitize(name)
	if name == "" {
		return strconv.FormatInt(s.ID, 10)
	}
	return name
}

// sanitize makes name a safe single path element on Linux, Windows and SMB shares.
func sanitize(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case strings.ContainsRune(`/\:*?"<>|`, r), unicode.IsControl(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	name = strings.Join(strings.Fields(b.String()), " ")
	// Empty brackets left by an unset placeholder ("Title ()").
	for _, e := range []string{"()", "[]", "{}"} {
		name = strings.Join(strings.Fields(strings.ReplaceAll(name, e, "")), " ")
	}
	name = strings.TrimRight(name, ". ") // Windows drops trailing dots and spaces
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// EnsureFolder returns the absolute path of the series' library folder, creating it when
// needed. A series without a folder gets one named by folder_template, which is recorded
// as its folder_path (unlocked) and as a library folder mapped to it. If that name is
// taken by a folder of another series, the series ID is appended.
//
// Only the dispatcher calls this, right before it adds a download; scans never create
// folders.
func EnsureFolder(ctx context.Context, st *store.Store, root, template string, seriesID int64) (string, error) {
	s, err := st.GetSeries(ctx, seriesID)
	if err != nil {
		return "", fmt.Errorf("library: ensure folder: %w", err)
	}
	sc := &Scanner{root: filepath.Clean(root)}
	if s.FolderPath != nil {
		rel, ok := sc.rel(*s.FolderPath)
		if !ok {
			return "", fmt.Errorf("library: folder %q of series %d is not inside the library root", *s.FolderPath, seriesID)
		}
		abs := filepath.Join(sc.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(abs, 0o775); err != nil { //nolint:gosec // G301: series folders are group-writable for qBittorrent (DEPLOY.md, UMask=0002)
			return "", fmt.Errorf("library: ensure folder: %w", err)
		}
		return abs, nil
	}
	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		return "", err
	}
	taken := func(rel string) bool {
		for _, f := range folders {
			if strings.EqualFold(f.Path, rel) && f.SeriesID != nil && *f.SeriesID != seriesID {
				return true
			}
		}
		return false
	}
	rel := FolderName(template, s)
	if taken(rel) {
		rel = sanitize(rel + " [" + strconv.FormatInt(seriesID, 10) + "]")
	}
	abs := filepath.Join(sc.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(abs, 0o775); err != nil { //nolint:gosec // G301: series folders are group-writable for qBittorrent (DEPLOY.md, UMask=0002)
		return "", fmt.Errorf("library: ensure folder: %w", err)
	}
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.SetSeriesFolder(ctx, seriesID, &rel, false); err != nil {
			return err
		}
		id := seriesID
		return tx.UpsertLibraryFolder(ctx, store.LibraryFolder{
			Path: rel, SeriesID: &id, Confidence: 1, Method: store.FolderCreated, ScannedAt: time.Now(),
		})
	})
	if err != nil {
		return "", fmt.Errorf("library: ensure folder: %w", err)
	}
	return abs, nil
}

// MapFolder locks a library folder to a series by hand: the manual mapping that beats any
// auto-match. dir is absolute (inside root) or relative to root; it does not have to exist
// yet. An empty dir removes the lock and the folder (the next scan maps it again).
func MapFolder(ctx context.Context, st *store.Store, root string, seriesID int64, dir string) error {
	if dir == "" {
		return st.SetSeriesFolder(ctx, seriesID, nil, false)
	}
	sc := &Scanner{root: filepath.Clean(root)}
	rel, ok := sc.rel(dir)
	if !ok {
		return errors.New("library: " + strconv.Quote(dir) + " is not inside the library root")
	}
	rel = path.Clean(rel)
	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		return err
	}
	return st.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.SetSeriesFolder(ctx, seriesID, &rel, true); err != nil {
			return err
		}
		// A scanned folder row takes the mapping now, so "needs attention" about the folder's
		// files clears without waiting for the next scan.
		for _, f := range folders {
			if f.Path == rel {
				id := seriesID
				f.SeriesID, f.Confidence, f.Method, f.Suggestion, f.Candidates = &id, 1, store.FolderManual, nil, nil
				return tx.UpsertLibraryFolder(ctx, f)
			}
		}
		return nil
	})
}
