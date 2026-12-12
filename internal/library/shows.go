// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Show folders (the Jellyfin layout): a top-level folder "<Show> (<Year>)" whose
// "Season NN" subfolders belong to different series of one franchise ("Season 00" and
// "Specials" are season 0). Each Season folder is mapped like a top-level folder: a locked
// mapping first, then the series whose show mapping names this show and season, then
// identification of the show folder's name with the season. Files directly in the show
// folder belong to its season-1 series. Everything else in a show folder is scanned as in
// any other folder.

var (
	// reShowSeason: a Season folder of the Jellyfin layout, "Season 01" .. "Season 99".
	reShowSeason = regexp.MustCompile(`(?i)^season\s*(\d{1,2})$`)
	// reShowYear: "<Show> (<Year>)".
	reShowYear = regexp.MustCompile(`^(.*\S)\s*\((\d{4})\)$`)
)

// showSeason returns the season a Season folder of a show folder stands for.
func showSeason(name string) (int, bool) {
	n := strings.TrimSpace(name)
	if m := reShowSeason.FindStringSubmatch(n); m != nil {
		season, _ := strconv.Atoi(m[1])
		return season, true
	}
	if strings.EqualFold(n, "specials") {
		return 0, true
	}
	return 0, false
}

// isShowFolder reports whether the top-level folder name holds at least one "Season NN"
// folder.
func (r *scan) isShowFolder(name string) bool {
	entries, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(name)))
	if err != nil {
		return false // walk deals with a folder that cannot be read
	}
	for _, e := range entries {
		if e.IsDir() && reShowSeason.MatchString(strings.TrimSpace(e.Name())) {
			return true
		}
	}
	return false
}

// byShowMapping returns the series whose show mapping names the show folder folder and the
// season, 0 when none or several do. Titles compare case-insensitively after the layout's
// character cleaning; a year in the folder name ("Show (2019)") tells two franchises of
// the same title apart by the year of their season 1.
func (r *scan) byShowMapping(folder string, season int) int64 {
	full := layout.SanitizeName(folder)
	title, year := full, 0
	if m := reShowYear.FindStringSubmatch(full); m != nil {
		title = m[1]
		year, _ = strconv.Atoi(m[2])
	}
	named := func(s store.Series, n int) bool {
		sm := s.ShowMapping
		if sm.Season == nil || *sm.Season != n || sm.Title == "" {
			return false
		}
		t := layout.SanitizeName(sm.Title)
		return strings.EqualFold(t, full) || (year != 0 && strings.EqualFold(t, title))
	}
	var hits []int64
	for id, s := range r.series {
		if named(s, season) {
			hits = append(hits, id)
		}
	}
	if len(hits) > 1 && year != 0 {
		var anchors []int64
		for id, s := range r.series {
			if named(s, 1) && s.SeasonYear != nil && *s.SeasonYear == year {
				anchors = append(anchors, id)
			}
		}
		if len(anchors) != 1 {
			return 0
		}
		var kept []int64
		for _, id := range hits {
			if id == anchors[0] || r.sameFranchise(id, anchors[0]) {
				kept = append(kept, id)
			}
		}
		hits = kept
	}
	if len(hits) != 1 {
		return 0
	}
	return hits[0]
}

// showSub maps the Season folder name (season n, at path p) of the show folder show. ok is
// false when the folder is left to the rules of other subfolders: a season 0 folder no
// show mapping names, and a season of a mapped show folder (the franchise lookup there is
// the same as for a top-level folder).
func (r *scan) showSub(p, show string, n int, parent folderCtx) (folderCtx, bool) {
	if id := r.byShowMapping(show, n); id != 0 {
		r.outFolders[p] = store.LibraryFolder{Path: p, SeriesID: &id, Confidence: 1, Method: store.FolderAuto,
			Notes: "show mapping " + strconv.Quote(show) + " season " + strconv.Itoa(n), ScannedAt: r.now}
		r.claim(id, p)
		fc := folderCtx{series: id, conf: 1, strong: parent.strong}
		r.layoutOffset(&fc, id, p[strings.LastIndexByte(p, '/')+1:])
		return fc, true
	}
	if n == 0 || parent.series != 0 {
		return folderCtx{}, false
	}
	// The show folder is unmapped: identify its name, then the season within the franchise.
	what := "season " + strconv.Itoa(n) + " of show " + strconv.Quote(show)
	m, _ := r.identifyFolderName(show)
	if m.Identified {
		base := folderCtx{series: m.SeriesID, conf: m.Confidence}
		m = r.eng.IdentifyIn(release.Info{Season: n, Version: 1}, m.SeriesID, m.Confidence)
		fc := r.derived(p, base, m, what, true)
		if fc.series == 0 {
			fc.season = n
		}
		return fc, true
	}
	fc := r.derived(p, parent, recognition.Match{}, what, false)
	fc.season, fc.suggestion = n, parent.suggestion
	return fc, true
}

// showOne returns the season-1 series of the show folder name by show mapping, 0 when name
// is no show folder or no mapping names it.
func (r *scan) showOne(name string) int64 {
	if !r.shows[name] {
		return 0
	}
	return r.byShowMapping(name, 1)
}

// layoutOffset marks fc as a layout season folder when name is "Season NN" of the series'
// show mapping and the mapping has an episode offset: its files are named
// S{NN}E{episode+offset} (layout.Plan), which recognition.IdentifyInLayout reverses. This holds for a
// folder found through the show mapping and for one the series is locked to (layout.Apply
// locks the series to its season folder).
func (r *scan) layoutOffset(fc *folderCtx, id int64, name string) {
	sm := r.series[id].ShowMapping
	n, ok := showSeason(name)
	if !ok || sm.EpOffset == 0 || sm.Season == nil || *sm.Season != n {
		return
	}
	fc.showSeason, fc.epOffset = n, sm.EpOffset
}
