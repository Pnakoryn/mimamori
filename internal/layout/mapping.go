// SPDX-License-Identifier: GPL-3.0-or-later

// Package layout derives the Jellyfin library layout: which show, season and episode
// offset each series takes. Nothing here touches files.
package layout

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Derive fills the show mapping of every series that is not mapped by hand: a franchise
// is a connected component of the catalog over SEQUEL/PREQUEL relations. A TV, TV_SHORT or
// ONA entry takes its season from the first match of: a season marker in its title (only with
// a PREQUEL relation), the most common parsed season >= 2 of its files, the entry before it in
// airing order (+1, or the same season for a "Part N" or "Nth Cour" title), 1 without a
// PREQUEL relation; otherwise it gets no mapping. A "Part N" or "Nth Cour" entry takes as
// episode offset the episode counts of the earlier entries of its season, and no mapping
// when one of those counts is unknown; every other entry has offset 0. The show title is the lowest season's, with
// its markers stripped when it has a PREQUEL relation. SPECIAL entries are season 0, OVA entries
// season 0 too unless the franchise has no main entry and no SEQUEL/PREQUEL relation leaving
// the catalog (then its OVAs are seasons 1..N). A movie is its own show; MUSIC and unknown
// formats stay unmapped. It returns the number of series written.
func Derive(ctx context.Context, st *store.Store) (changed int, err error) {
	all, root, outside, roots, err := franchises(ctx, st)
	if err != nil {
		return 0, fmt.Errorf("layout: derive: %w", err)
	}
	groups := map[int64][]store.Series{}
	for _, s := range all {
		groups[root[s.ID]] = append(groups[root[s.ID]], s)
	}

	sig, err := loadSignals(ctx, st)
	if err != nil {
		return 0, fmt.Errorf("layout: derive: %w", err)
	}
	want := map[int64]store.ShowMapping{}
	for rep, members := range groups {
		for id, m := range mapFranchise(members, outside, sig, roots[rep].title) {
			want[id] = m
		}
	}
	for _, s := range all {
		if s.ShowMapping.Source == store.ShowSourceManual {
			continue
		}
		m, ok := want[s.ID]
		if !ok || m.Title == "" { // no mapping any more (MUSIC, unknown format, empty title): drop a stale derived one
			if s.ShowMapping.Source == store.ShowSourceAuto {
				wrote, err := st.ClearShowMappingAuto(ctx, s.ID)
				if err != nil {
					return changed, fmt.Errorf("layout: derive: %w", err)
				}
				if wrote {
					changed++
				}
			}
			continue
		}
		m.Source = store.ShowSourceAuto
		if sameMapping(s.ShowMapping, m) {
			continue
		}
		wrote, err := st.SetShowMappingAuto(ctx, s.ID, m)
		if err != nil {
			return changed, fmt.Errorf("layout: derive: %w", err)
		}
		if wrote {
			changed++
		}
	}
	return changed, nil
}

// franchises returns the catalog and, per series ID, its franchise: a representative series
// ID of its connected component over SEQUEL/PREQUEL relations. The third result holds the
// series with a SEQUEL/PREQUEL relation to a series outside the catalog.
func franchises(ctx context.Context, st *store.Store) ([]store.Series, map[int64]int64, map[int64]bool, map[int64]rootInfo, error) {
	all, err := st.ListSeries(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rels, err := st.ListAllRelations(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ids, err := st.ListExternalIDs(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	byID := make(map[int64]store.Series, len(all))
	for _, s := range all {
		byID[s.ID] = s
	}
	ext := make(map[[2]string]int64, len(ids))
	hasIDs := make(map[int64]bool, len(ids))
	for _, x := range ids {
		ext[[2]string{x.Namespace, x.ID}] = x.SeriesID
		hasIDs[x.SeriesID] = true
	}
	target := func(rel store.Relation) (int64, bool) {
		if sid, ok := ext[[2]string{rel.Namespace, rel.RelatedID}]; ok {
			return sid, true
		}
		if rel.Namespace == "anilist" { // a catalog keyed by AniList ID
			if n, err := strconv.ParseInt(rel.RelatedID, 10, 64); err == nil {
				_, ok := byID[n]
				return n, ok && !hasIDs[n]
			}
		}
		return 0, false
	}

	outside := map[int64]bool{}
	// Union-find over series IDs.
	parent := make(map[int64]int64, len(all))
	for _, s := range all {
		parent[s.ID] = s.ID
	}
	find := func(x int64) int64 {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for _, rel := range rels {
		if rel.RelationType != "SEQUEL" && rel.RelationType != "PREQUEL" {
			continue
		}
		if _, ok := byID[rel.SeriesID]; !ok {
			continue
		}
		if to, ok := target(rel); ok {
			parent[find(rel.SeriesID)] = find(to)
		} else {
			outside[rel.SeriesID] = true
		}
	}
	root := make(map[int64]int64, len(all))
	for _, s := range all {
		root[s.ID] = find(s.ID)
	}

	cache, err := st.ListAniListMedia(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	media := make(map[int64]store.AniListMedia, len(cache))
	for _, m := range cache {
		media[m.AniListID] = m
	}
	prequelsOf := map[int64][]store.Relation{}
	for _, rel := range rels {
		if rel.RelationType == "PREQUEL" {
			prequelsOf[rel.SeriesID] = append(prequelsOf[rel.SeriesID], rel)
		}
	}
	// node is a catalog series (series != 0) or a cached AniList entry.
	type node struct{ series, media int64 }
	// next resolves an AniList id to a catalog series or a cached entry.
	next := func(rel store.Relation) (node, bool) {
		if sid, ok := target(rel); ok {
			return node{series: sid}, true
		}
		if rel.Namespace == "anilist" {
			if n, err := strconv.ParseInt(rel.RelatedID, 10, 64); err == nil {
				if _, ok := media[n]; ok {
					return node{media: n}, true
				}
			}
		}
		return node{}, false
	}
	type cand struct {
		n     node
		id    int64
		year  *int
		title string
	}
	best := map[int64]*cand{} // per franchise: the root candidate
	visited := map[int64]map[node]bool{}
	var walk func(rep int64, n node)
	walk = func(rep int64, n node) {
		if visited[rep][n] {
			return
		}
		visited[rep][n] = true
		var c cand
		var preds []node
		if n.series != 0 {
			s := byID[n.series]
			c = cand{n: n, id: s.ID, year: s.SeasonYear, title: displayTitle(s)}
			if !isMain(metadata.Format(s.Format)) {
				c.id = 0
			}
			for _, rel := range prequelsOf[s.ID] {
				if p, ok := next(rel); ok {
					preds = append(preds, p)
				}
			}
		} else {
			m := media[n.media]
			c = cand{n: n, id: m.AniListID, year: m.SeasonYear,
				title: store.DisplayTitle(m.AniListID, m.TitleRomaji, m.TitleEnglish, m.TitleNative)}
			if !isMain(metadata.Format(m.Format)) {
				c.id = 0
			}
			for _, id := range m.Prequels {
				if p, ok := next(store.Relation{Namespace: "anilist", RelatedID: strconv.FormatInt(id, 10)}); ok {
					preds = append(preds, p)
				}
			}
		}
		if c.id != 0 { // a TV, TV_SHORT or ONA entry
			b := best[rep]
			if b == nil || cmp.Or(cmpYearPtr(c.year, b.year), cmp.Compare(c.id, b.id)) < 0 {
				best[rep] = &c
			}
		}
		for _, p := range preds {
			walk(rep, p)
		}
	}
	roots := map[int64]rootInfo{}
	for _, s := range all {
		rep := root[s.ID]
		if visited[rep] == nil {
			visited[rep] = map[node]bool{}
		}
		walk(rep, node{series: s.ID})
	}
	for rep, b := range best {
		if b.n.series != 0 && root[b.n.series] == rep { // in this franchise's catalog part: the catalog rules apply
			continue
		}
		title := b.title
		if b.n.series != 0 && len(prequelsOf[b.n.series]) > 0 { // another component's series: name it like the catalog rules would
			title = stripMarkers(title)
		}
		ri := rootInfo{title: SanitizeName(title)}
		if b.year != nil {
			ri.year = *b.year
		}
		roots[rep] = ri
	}
	return all, root, outside, roots, nil
}

// rootInfo is the franchise root found outside the catalog (the earliest TV, TV_SHORT or
// ONA entry on the PREQUEL chain): its sanitized display title and season year (0 unknown).
type rootInfo struct {
	title string
	year  int
}

func isMain(f metadata.Format) bool {
	return f == metadata.FormatTV || f == metadata.FormatTVShort || f == metadata.FormatONA
}

// cmpYearPtr orders by season year, unknown last.
func cmpYearPtr(a, b *int) int {
	return cmpYear(store.Series{SeasonYear: a}, store.Series{SeasonYear: b})
}

func sameMapping(a, b store.ShowMapping) bool {
	return a.Title == b.Title && a.EpOffset == b.EpOffset && a.Source == b.Source &&
		(a.Season == nil) == (b.Season == nil) && (a.Season == nil || *a.Season == *b.Season)
}

// signals are the per-series inputs of the season rules besides the title.
type signals struct {
	hasPrequel map[int64]bool // the series has a PREQUEL relation, in or out of the catalog
	fileSeason map[int64]int  // the most common parsed season >= 2 of the present files
}

// loadSignals reads the PREQUEL relations and the local files once for the whole catalog.
func loadSignals(ctx context.Context, st *store.Store) (signals, error) {
	sig := signals{hasPrequel: map[int64]bool{}, fileSeason: map[int64]int{}}
	rels, err := st.ListAllRelations(ctx)
	if err != nil {
		return sig, err
	}
	for _, r := range rels {
		if r.RelationType == "PREQUEL" {
			sig.hasPrequel[r.SeriesID] = true
		}
	}
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		return sig, err
	}
	counts := map[int64]map[int]int{}
	for _, f := range files {
		if f.Status != store.FilePresent || f.SeriesID == nil {
			continue
		}
		var p struct {
			Season int `json:"season"`
		}
		if json.Unmarshal([]byte(f.ParsedJSON), &p) != nil || p.Season < 2 {
			continue
		}
		if counts[*f.SeriesID] == nil {
			counts[*f.SeriesID] = map[int]int{}
		}
		counts[*f.SeriesID][p.Season]++
	}
	for id, c := range counts {
		best, bestN := 0, 0
		for season, n := range c {
			if n > bestN || (n == bestN && season < best) {
				best, bestN = season, n
			}
		}
		sig.fileSeason[id] = best
	}
	return sig, nil
}

var (
	ordinalSeasonRe = regexp.MustCompile(`(?i)(\d+)(?:st|nd|rd|th) Season`)
	seasonNRe       = regexp.MustCompile(`(?i)Season (\d+)`)
	romanRe         = regexp.MustCompile(`(?:^|\s)(II|III|IV|VI|VII|VIII|IX)(?:$|:|\s)`)
	trailingNumRe   = regexp.MustCompile(`\s(\d{1,2})$`)
	partRe          = regexp.MustCompile(`(?i)Part (\d+)`)
	courRe          = regexp.MustCompile(`(?i)(\d+)(?:st|nd|rd|th) Cour`)

	stripRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\s+\d+(?:st|nd|rd|th) Season`),
		regexp.MustCompile(`(?i)\s+Season \d+`),
		regexp.MustCompile(`(?i)\s+Part \d+(?:\s*&\s*\d+)?`),
		regexp.MustCompile(`(?i)\s+\d+(?:st|nd|rd|th) Cour`),
	}
	stripRomanRe = regexp.MustCompile(`\s(?:II|III|IV|VI|VII|VIII|IX)(:|\s|$)`)
)

var romans = map[string]int{"II": 2, "III": 3, "IV": 4, "VI": 6, "VII": 7, "VIII": 8, "IX": 9}

// titleMarker reads the season marker of one title; trailing reports a bare trailing number.
func titleMarker(title string) (season int, trailing, ok bool) {
	num := func(re *regexp.Regexp) (int, bool) {
		m := re.FindStringSubmatch(title)
		if m == nil {
			return 0, false
		}
		n, err := strconv.Atoi(m[1])
		return n, err == nil
	}
	if n, ok := num(ordinalSeasonRe); ok {
		return n, false, true
	}
	if n, ok := num(seasonNRe); ok {
		return n, false, true
	}
	if m := romanRe.FindStringSubmatch(title); m != nil {
		return romans[m[1]], false, true
	}
	if loc := trailingNumRe.FindStringSubmatchIndex(title); loc != nil {
		// "Part 2" and "Cour 2" continue the season before; they are not a season number.
		head := strings.ToLower(title[:loc[0]])
		if n, err := strconv.Atoi(title[loc[2]:loc[3]]); err == nil && n >= 2 &&
			!strings.HasSuffix(head, "part") && !strings.HasSuffix(head, "cour") {
			return n, true, true
		}
	}
	return 0, false, false
}

// stripMarkers removes the season markers from a title.
func stripMarkers(title string) string {
	_, trailing, _ := titleMarker(title)
	for _, re := range stripRes {
		title = re.ReplaceAllString(title, "")
	}
	title = stripRomanRe.ReplaceAllString(title, "$1")
	if trailing {
		title = trailingNumRe.ReplaceAllString(title, "")
	}
	return title
}

// titles returns the romaji then the English title.
func titles(s store.Series) []string {
	var out []string
	for _, t := range []string{s.TitleRomaji, s.TitleEnglish} {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// continuesSeason reports a "Part N" (N >= 2) or "Nth Cour" (N >= 2) title: a cour of the
// season before it.
func continuesSeason(s store.Series) bool {
	for _, t := range titles(s) {
		for _, re := range []*regexp.Regexp{partRe, courRe} {
			if m := re.FindStringSubmatch(t); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && n >= 2 {
					return true
				}
			}
		}
	}
	return false
}

// seasonOf applies the season rules to the main entry s; prev is the season of the main
// entry before it in airing order (nil when there is none or it has no season).
func seasonOf(s store.Series, sig signals, prev *int) (int, bool) {
	if sig.hasPrequel[s.ID] {
		for _, t := range titles(s) {
			if n, _, ok := titleMarker(t); ok {
				return n, true
			}
		}
	}
	if n := sig.fileSeason[s.ID]; n >= 2 {
		return n, true
	}
	if prev != nil {
		if continuesSeason(s) {
			return *prev, true
		}
		return *prev + 1, true
	}
	if !sig.hasPrequel[s.ID] {
		return 1, true
	}
	return 0, false
}

// courOffset is the episode offset of the main entry s: for a "Part N" or "Nth Cour" title,
// the episodes of the earlier entries (in airing order) of its season, so the cours of one
// season number on in one sequence; 0 for any other entry and for a continuation that
// shares its season with no earlier entry. ok is false when an earlier cour's episode count
// is unknown.
func courOffset(s store.Series, earlier []store.Series, seasons map[int64]int) (off int, ok bool) {
	if !continuesSeason(s) {
		return 0, true
	}
	n := seasons[s.ID]
	for _, p := range earlier {
		if pn, ok := seasons[p.ID]; !ok || pn != n {
			continue
		}
		if p.Episodes == nil || *p.Episodes <= 0 {
			return 0, false
		}
		off += *p.Episodes
	}
	return off, true
}

// mapFranchise maps the members of one franchise. Only a continuation cour gets an episode
// offset (courOffset); it stays unmapped when that offset is unknown. outside holds the series with a SEQUEL/PREQUEL relation
// to a series outside the catalog.
func mapFranchise(members []store.Series, outside map[int64]bool, sig signals, rootTitle string) map[int64]store.ShowMapping {
	out := make(map[int64]store.ShowMapping, len(members))
	var tv, ova, special []store.Series
	anyOutside := false
	for _, s := range members {
		anyOutside = anyOutside || outside[s.ID]
		switch metadata.Format(s.Format) {
		case metadata.FormatMovie:
			out[s.ID] = store.ShowMapping{Title: SanitizeName(displayTitle(s))}
		case metadata.FormatOVA:
			ova = append(ova, s)
		case metadata.FormatSpecial:
			special = append(special, s)
		case metadata.FormatTV, metadata.FormatTVShort, metadata.FormatONA:
			tv = append(tv, s)
		default: // MUSIC and unknown formats get no mapping and no season slot
		}
	}
	// A standalone OVA series (no main entry, nothing leaving the catalog) has OVAs as seasons.
	if len(tv) == 0 && !anyOutside {
		tv, ova = ova, nil
	}
	special = append(special, ova...)
	byAiring := func(a, b store.Series) int {
		return cmp.Or(cmpYear(a, b), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(tv, byAiring)
	slices.SortFunc(special, byAiring)

	seasons := make(map[int64]int, len(tv))
	var prev *int
	for _, s := range tv {
		n, ok := seasonOf(s, sig, prev)
		if !ok {
			prev = nil
			continue
		}
		seasons[s.ID] = n
		prev = &n
	}
	// The show title is the lowest season's, markers stripped; without a season, the first
	// main entry's, else the first special's.
	showTitle := func(s store.Series) string {
		if sig.hasPrequel[s.ID] {
			return SanitizeName(stripMarkers(displayTitle(s)))
		}
		return SanitizeName(displayTitle(s))
	}
	var title string
	var lowest *store.Series
	for i, s := range tv {
		if n, ok := seasons[s.ID]; ok && (lowest == nil || n < seasons[lowest.ID]) {
			lowest = &tv[i]
		}
	}
	switch {
	case lowest != nil:
		title = showTitle(*lowest)
	case len(tv) > 0:
		title = showTitle(tv[0])
	case len(special) > 0:
		title = SanitizeName(displayTitle(special[0]))
	}
	if rootTitle != "" { // the root outside the catalog names the show
		title = rootTitle
	}
	for i, s := range tv {
		n, ok := seasons[s.ID]
		if !ok {
			continue
		}
		off, ok := courOffset(s, tv[:i], seasons)
		if !ok {
			continue // an earlier cour has no known length: no mapping rather than a wrong one
		}
		out[s.ID] = store.ShowMapping{Title: title, Season: &n, EpOffset: off}
	}
	for _, s := range special {
		season := 0
		out[s.ID] = store.ShowMapping{Title: title, Season: &season}
	}
	return out
}

// cmpYear orders by season year, series without one last.
func cmpYear(a, b store.Series) int {
	switch {
	case a.SeasonYear == nil && b.SeasonYear == nil:
		return 0
	case a.SeasonYear == nil:
		return 1
	case b.SeasonYear == nil:
		return -1
	}
	return cmp.Compare(*a.SeasonYear, *b.SeasonYear)
}

func displayTitle(s store.Series) string {
	return store.DisplayTitle(s.ID, s.TitleRomaji, s.TitleEnglish, s.TitleNative)
}

// SanitizeName makes a name safe as a path component on Windows/SMB: it drops the characters
// that are not allowed in file names (< > : " / \ | ? *) and control characters, collapses
// whitespace runs to one space, and strips trailing dots and spaces. A leading dot stays.
// It returns "" when nothing is left.
func SanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, s)
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), ". ")
}

// Franchise returns the catalog series in the franchise of seriesID (itself included),
// seasons first: by season (specials first, series without a season last), then ID.
func Franchise(ctx context.Context, st *store.Store, seriesID int64) ([]store.Series, error) {
	all, root, _, _, err := franchises(ctx, st)
	if err != nil {
		return nil, fmt.Errorf("layout: franchise: %w", err)
	}
	rootID, ok := root[seriesID]
	if !ok {
		return nil, fmt.Errorf("layout: franchise: series %d: %w", seriesID, store.ErrNotFound)
	}
	var out []store.Series
	for _, s := range all {
		if root[s.ID] == rootID {
			out = append(out, s)
		}
	}
	rank := func(s store.Series) int {
		if s.ShowMapping.Season == nil {
			return 1000
		}
		return *s.ShowMapping.Season
	}
	slices.SortFunc(out, func(a, b store.Series) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.ID, b.ID)) })
	return out, nil
}
