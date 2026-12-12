// SPDX-License-Identifier: GPL-3.0-or-later

package layout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Skip reasons of a Move.
const (
	ReasonNoMapping = "no show mapping"
	ReasonNoEpisode = "no episode number"
	ReasonWaiting   = "waiting for seeding to end"
	// ReasonTorrentHeld: the file's torrent also holds a library file that cannot move, and
	// the client moves a torrent's content only as a whole.
	ReasonTorrentHeld = "another file of its torrent cannot move"
)

// Move is one file of the library and where the Jellyfin layout puts it. From and To are
// relative to library_root, slash-separated.
type Move struct {
	SeriesID int64
	From, To string
	// Hash is the info hash of the tracked download that holds the file, "" when none does.
	Hash string
	// Reason is why the file is not moved, "" when it is.
	Reason string
}

// Plan works out the moves that put the files of the series into the layout:
// "<Show> (<Year>)/Season NN/<Show> - SxxEyy [Group][res].ext" (the episode plus the
// mapping's offset), a movie "<Movie> (<Year>)/<Movie> (<Year>) [Group][res].ext": one
// name per file. A file already at its name is left out; of several files with one name the
// one already there keeps it, else the first in path order. Every other file, and one whose
// name is taken by a file outside the plan, is a conflict and stays. Nothing on disk changes.
func Plan(ctx context.Context, st *store.Store, libRoot string, seriesIDs []int64) ([]Move, error) {
	all, root, _, roots, err := franchises(ctx, st)
	if err != nil {
		return nil, fmt.Errorf("layout: plan: %w", err)
	}
	downloads, err := st.ListDownloads(ctx)
	if err != nil {
		return nil, fmt.Errorf("layout: plan: %w", err)
	}
	byID := make(map[int64]store.Series, len(all))
	for _, s := range all {
		byID[s.ID] = s
	}
	libRoot = filepath.Clean(libRoot)
	taken := map[string]bool{} // targets assigned in this plan
	var out []Move
	for _, id := range seriesIDs {
		s, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("layout: plan: series %d: %w", id, store.ErrNotFound)
		}
		files, err := st.ListLocalFilesBySeries(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("layout: plan: %w", err)
		}
		files = slices.DeleteFunc(files, func(f store.LocalFile) bool { return f.Status != store.FilePresent })
		if s.ShowMapping.Source == store.ShowSourceNone || s.ShowMapping.Title == "" {
			for _, f := range files {
				out = append(out, Move{SeriesID: id, From: f.Path, Reason: ReasonNoMapping})
			}
			continue
		}
		dir := SeriesFolder(s, showYear(s, all, root, roots))
		// Files by episode, in path order; of files with one name, the one already there
		// keeps it, else the first.
		type cand struct {
			f      store.LocalFile
			name   string
			reason string
		}
		var order []string
		byEp := map[string][]*cand{}
		for _, f := range files {
			c := &cand{f: f}
			key, base, reason := fileBase(s, dir, f)
			if reason != "" {
				c.reason, key = reason, "\x00"+f.Path
			} else {
				c.name = name(base, f)
			}
			if _, ok := byEp[key]; !ok {
				order = append(order, key)
			}
			byEp[key] = append(byEp[key], c)
		}
		for _, key := range order {
			cands := byEp[key]
			var rest []*cand
			for _, c := range cands {
				switch {
				case c.reason != "":
					out = append(out, Move{SeriesID: id, From: c.f.Path, Reason: c.reason})
				case c.f.Path == c.name:
					taken[c.name] = true
				default:
					rest = append(rest, c)
				}
			}
			for _, c := range rest {
				m := Move{SeriesID: id, From: c.f.Path, To: c.name, Hash: holder(downloads, libRoot, id, c.f)}
				if taken[c.name] || exists(libRoot, c.name) {
					m.Reason = "conflict: " + path.Base(c.name) + " exists"
				} else {
					taken[c.name] = true
				}
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// SeriesFolder is the series' folder in the layout, relative to library_root: the movie
// folder "<Movie> (<Year>)", else "<Show> (<Year>)/Season NN". year 0 leaves out " (<Year>)".
func SeriesFolder(s store.Series, year int) string {
	show := s.ShowMapping.Title
	if year > 0 {
		show += " (" + strconv.Itoa(year) + ")"
	}
	show = SanitizeName(show)
	if s.ShowMapping.Season == nil {
		return show
	}
	return show + "/" + fmt.Sprintf("Season %02d", *s.ShowMapping.Season)
}

// FolderFor is the layout folder (relative to library_root, slash-separated) of a series
// with a show mapping; ok is false when it has none yet.
func FolderFor(ctx context.Context, st *store.Store, seriesID int64) (rel string, ok bool, err error) {
	all, root, _, roots, err := franchises(ctx, st)
	if err != nil {
		return "", false, fmt.Errorf("layout: folder: %w", err)
	}
	for _, s := range all {
		if s.ID != seriesID {
			continue
		}
		if s.ShowMapping.Source == store.ShowSourceNone || s.ShowMapping.Title == "" {
			return "", false, nil
		}
		return SeriesFolder(s, showYear(s, all, root, roots)), true, nil
	}
	return "", false, fmt.Errorf("layout: folder: series %d: %w", seriesID, store.ErrNotFound)
}

// showYear is the year of the series' show: a movie's own; the franchise root's (found
// outside the catalog) when the show title is the root's; else that of the show's season
// 1 (in the series' franchise, else the only season 1 of that title); 0 when unknown.
func showYear(s store.Series, all []store.Series, root map[int64]int64, roots map[int64]rootInfo) int {
	yearOf := func(x store.Series) int {
		if x.SeasonYear == nil {
			return 0
		}
		return *x.SeasonYear
	}
	if s.ShowMapping.Season == nil {
		return yearOf(s)
	}
	title := SanitizeName(s.ShowMapping.Title)
	if ri, ok := roots[root[s.ID]]; ok && strings.EqualFold(title, ri.title) {
		return ri.year
	}
	var inFranchise, anywhere []store.Series
	for _, x := range all {
		sm := x.ShowMapping
		if sm.Source == store.ShowSourceNone || sm.Season == nil || *sm.Season != 1 ||
			!strings.EqualFold(SanitizeName(sm.Title), title) {
			continue
		}
		anywhere = append(anywhere, x)
		if root[x.ID] == root[s.ID] {
			inFranchise = append(inFranchise, x)
		}
	}
	switch {
	case len(inFranchise) == 1:
		return yearOf(inFranchise[0])
	case len(inFranchise) == 0 && len(anywhere) == 1:
		return yearOf(anywhere[0])
	}
	return 0
}

// fileBase returns the episode key and the name stem of a file in the layout (without
// the group, resolution and extension), or why the file has no place in it.
func fileBase(s store.Series, dir string, f store.LocalFile) (key, base, reason string) {
	sm := s.ShowMapping
	if sm.Season == nil { // a movie: one show, one "episode"
		return "movie", dir + "/" + path.Base(dir), ""
	}
	if f.EpFrom == nil {
		return "", "", ReasonNoEpisode
	}
	from, to := *f.EpFrom, *f.EpFrom
	if f.EpTo != nil {
		to = *f.EpTo
	}
	if from != math.Trunc(from) || to != math.Trunc(to) {
		return "", "", "episode " + strconv.FormatFloat(from, 'f', -1, 64) + " is not a whole number"
	}
	a, b := int(from)+sm.EpOffset, int(to)+sm.EpOffset
	if a < 0 {
		return "", "", "episode " + strconv.Itoa(a) + " after the offset"
	}
	ep := fmt.Sprintf("S%02dE%02d", *sm.Season, a)
	if b > a {
		ep += fmt.Sprintf("-E%02d", b)
	}
	return ep, dir + "/" + SanitizeName(sm.Title) + " - " + ep, ""
}

// name is a file's one name in the layout: the stem, the [Group][res] tags if any, the extension.
func name(base string, f store.LocalFile) string {
	var tag string
	if g := SanitizeName(f.Group); g != "" {
		tag += "[" + g + "]"
	}
	if r := SanitizeName(f.Resolution); r != "" {
		tag += "[" + r + "]"
	}
	ext := strings.ToLower(path.Ext(f.Path))
	if tag == "" {
		return base + ext
	}
	return base + " " + tag + ext
}

// holder returns the info hash of the newest tracked download of the series whose save
// path holds the file and whose episodes cover it ("" when none). Apply asks the client
// which torrent really holds it.
func holder(downloads []store.Download, libRoot string, seriesID int64, f store.LocalFile) string {
	abs := filepath.Join(libRoot, filepath.FromSlash(f.Path))
	for _, d := range slices.Backward(downloads) {
		if d.State == store.DownloadRemoved || d.SeriesID == nil || *d.SeriesID != seriesID || d.SavePath == "" {
			continue
		}
		if !within(filepath.Clean(d.SavePath), abs) {
			continue
		}
		if d.EpFrom != nil && f.EpFrom != nil {
			to := *f.EpFrom
			if f.EpTo != nil {
				to = *f.EpTo
			}
			last := *d.EpFrom
			if d.EpTo != nil {
				last = *d.EpTo
			}
			if *f.EpFrom > float64(last) || to < float64(*d.EpFrom) {
				continue
			}
		}
		return d.InfoHash
	}
	return ""
}

// within reports whether p is dir or inside it.
func within(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// exists reports whether the library path rel is taken (an error other than "not there"
// counts as taken).
func exists(libRoot, rel string) bool {
	_, err := os.Lstat(filepath.Join(libRoot, filepath.FromSlash(rel)))
	return !errors.Is(err, fs.ErrNotExist)
}
