// SPDX-License-Identifier: GPL-3.0-or-later

// Package library scans the library folder and works out which episodes of each series
// are on disk (DESIGN §4.2 step 2).
//
// Every top-level folder is mapped to a series: a locked manual mapping first, then a
// folder created by mimamori, then an auto-match of the folder name through the
// recognition engine, else it stays unmapped. A name that several series share ("Love is
// War" and "Love is War?" without punctuation) is settled by what the folder holds and by
// the other folders (see settle); when that fails too, the folder stays unmapped and the
// series it could be need attention (see Attention). Subfolders refine the mapping: "Season 2"
// moves to the sequel, "Specials" or "OVA" to the franchise's special entry, a batch folder
// "[Group] Show S2 (01-12)" to whatever it names, and "Extras" holds no episodes. A show
// folder of the Jellyfin layout maps each of its "Season NN" folders on its own (shows.go). Each
// video file is then parsed and identified with its folder's series as a strong hint.
//
// A file is only counted (status present) when the engine identifies it above the
// confidence threshold and its episodes are known. Everything else is recorded as unknown
// with the reason and a suggestion, never assigned with low confidence.
//
// Scans never create folders; EnsureFolder does that for the dispatcher.
package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Options configure a Scanner.
type Options struct {
	// Root is library_root, an absolute path.
	Root string
	// VideoExtensions are the episode file extensions, without the dot, any case.
	VideoExtensions []string
	// Now returns the current time; nil means time.Now.
	Now func() time.Time
	// MaxRemovedPercent is the share of a series' files (or of the library's) that may vanish
	// in one scan before the removal is held back as a probable unmount (see removals.go);
	// 0 means DefaultMaxRemovedPercent. MinMassFiles and MinMassLibrary are the smallest
	// series and library the rule applies to; 0 means the defaults.
	MaxRemovedPercent int
	MinMassFiles      int
	MinMassLibrary    int
}

// Scanner scans the library into the store's local_files and library_folders. Scans
// run one at a time.
type Scanner struct {
	mu   sync.Mutex // one scan at a time
	st   *store.Store
	eng  *recognition.Engine
	root string
	exts map[string]bool
	now  func() time.Time

	maxPct, minSeries, minLibrary int // deletion guards, see removals.go
}

// New returns a Scanner. The engine should be loaded with the catalog; the scanner adds
// folder titles to it as it maps folders.
func New(st *store.Store, eng *recognition.Engine, opts Options) *Scanner {
	exts := make(map[string]bool, len(opts.VideoExtensions))
	for _, e := range opts.VideoExtensions {
		exts["."+strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	pct, minSeries, minLib := opts.MaxRemovedPercent, opts.MinMassFiles, opts.MinMassLibrary
	if pct <= 0 {
		pct = DefaultMaxRemovedPercent
	}
	if minSeries <= 0 {
		minSeries = DefaultMinMassFiles
	}
	if minLib <= 0 {
		minLib = DefaultMinMassLibrary
	}
	return &Scanner{st: st, eng: eng, root: filepath.Clean(opts.Root), exts: exts, now: now,
		maxPct: pct, minSeries: minSeries, minLibrary: minLib}
}

// Report is the result of a scan.
type Report struct {
	// Folders are the library folders the scan mapped (or failed to map), by path.
	Folders []store.LibraryFolder
	// Files are every video file in the scanned folders, by path.
	Files []store.LocalFile
	// Rescanned counts files that were parsed and identified; the rest were unchanged
	// since the previous scan (same size and modification time) and kept their result.
	Rescanned int
	// Removed counts rows of files that are gone.
	Removed int
	// Held counts rows of vanished files that were kept because the disappearance looks like
	// a missing mount rather than a deletion; Problems say why (removals.go).
	Held     int
	Problems []Problem
	// Ledger are the episode transitions the scan caused (docs/DESIGN.md §4.2.7).
	Ledger []store.EpisodeTransition
	// Attention are the series whose episodes may be among the scanned files without the
	// scan being able to count them (see FindAttention). A ScanSeries report only covers
	// the folders it scanned; LoadAttention covers the whole library.
	Attention Attention
}

// Present returns the files that count towards the inventory.
func (r *Report) Present() []store.LocalFile { return r.filter(store.FilePresent) }

// Unknown returns the files the scanner could not place.
func (r *Report) Unknown() []store.LocalFile { return r.filter(store.FileUnknown) }

func (r *Report) filter(st store.FileStatus) []store.LocalFile {
	var out []store.LocalFile
	for _, f := range r.Files {
		if f.Status == st {
			out = append(out, f)
		}
	}
	return out
}

// Scan scans the whole library. With full, every file is parsed and identified again;
// otherwise files whose size and modification time are unchanged keep their placement.
// Rows of files and folders that no longer exist are removed.
func (s *Scanner) Scan(ctx context.Context, full bool) (*Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The catalog the scan matches against, noted before the scan starts: a sync that lands
	// meanwhile leaves the inventory stale again.
	series, err := s.st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	catalog, started := CatalogSignature(series), s.now()
	rep, err := s.scan(ctx, full)
	if err != nil {
		return rep, err
	}
	if err := saveScanState(ctx, s.st, started, catalog); err != nil {
		return rep, fmt.Errorf("library: record the scan: %w", err)
	}
	return rep, nil
}

func (s *Scanner) scan(ctx context.Context, full bool) (*Report, error) {
	run, err := s.begin(ctx, full)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("library: read %s: %w", s.root, err)
	}
	if err := s.checkRoot(ctx, len(entries)); err != nil {
		return nil, err
	}
	var tops []string
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := e.Name()
		if e.IsDir() {
			if !skipDir(name) {
				tops = append(tops, name)
			}
			continue
		}
		run.file(name, name, folderCtx{reason: "not in a series folder"})
	}
	for _, name := range tops {
		run.top(name)
	}
	run.settle()
	if err := run.refreshEngine(ctx); err != nil {
		return nil, err
	}
	for _, name := range tops {
		if err := run.walk(ctx, name, run.tops[name]); err != nil {
			return nil, err
		}
	}
	run.dedupe()
	return run.commit(ctx, func(string) bool { return true }, true)
}

// ScanSeries rescans the top-level folders that hold a series: its mapped folders, its
// folder_path and the folders its files were found in. Call it when a download for the
// series finishes. Other folders and their rows are left alone.
func (s *Scanner) ScanSeries(ctx context.Context, seriesID int64, full bool) (*Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.begin(ctx, full)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("library: read %s: %w", s.root, err)
	}
	if err := s.checkRoot(ctx, len(entries)); err != nil {
		return nil, err
	}
	topSet := map[string]bool{}
	addTop := func(rel string) {
		if top, _, _ := strings.Cut(rel, "/"); top != "" && top != "." && top != ".." {
			topSet[top] = true
		}
	}
	for _, f := range run.folders {
		if f.SeriesID != nil && *f.SeriesID == seriesID {
			addTop(f.Path)
		}
	}
	for _, f := range run.files {
		if f.SeriesID != nil && *f.SeriesID == seriesID {
			addTop(f.Path)
		}
	}
	if sr, ok := run.series[seriesID]; ok && sr.FolderPath != nil {
		if rel, ok := s.rel(*sr.FolderPath); ok {
			addTop(rel)
		}
	}
	var tops []string
	for top := range topSet {
		if st, err := os.Stat(filepath.Join(s.root, filepath.FromSlash(top))); err == nil && st.IsDir() {
			tops = append(tops, top)
		}
	}
	sort.Strings(tops)
	for _, name := range tops {
		run.top(name)
	}
	run.settle()
	if err := run.refreshEngine(ctx); err != nil {
		return nil, err
	}
	for _, name := range tops {
		if err := run.walk(ctx, name, run.tops[name]); err != nil {
			return nil, err
		}
	}
	inScope := func(p string) bool {
		top, _, _ := strings.Cut(p, "/")
		return topSet[top]
	}
	run.dedupe()
	return run.commit(ctx, inScope, false)
}

// folderCtx is what a folder says about the files inside it.
type folderCtx struct {
	// series is the folder's series, 0 when it has none.
	series int64
	conf   float64
	// strong marks a mapping the user made (or mimamori created): a file name
	// that names another series does not override it.
	strong bool
	// typ is the release type of the files inside (a "Specials" folder).
	typ release.Type
	// extras holds the reason when the folder holds no episodes.
	extras string
	// showSeason and epOffset are set in a "Season NN" folder of a show folder whose series
	// has a show mapping with an episode offset: a name carrying S<showSeason>Eyy holds
	// episode yy-epOffset of the series.
	showSeason, epOffset int
	// reason explains why there is no series, for the files' report.
	reason string
	// suggestion is the best guess when there is no series.
	suggestion int64
	// season is a season the folder states but the catalog could not resolve ("Season 4"
	// of a show with three). Files that state none inherit it, so "Show - 01.mkv" inside
	// is not taken for season 1.
	season int
	// outer is the series of the nearest folder above that had one, for a folder that has
	// none itself (a batch folder the catalog does not know): the specials inside are kept
	// as extras of it.
	outer int64
}

// context encodes what of fc, beyond its series, changes how a file inside is identified:
// the layout season and offset, the folder's release type and stated season. Never empty,
// so rows stored before the column existed are identified once more.
func (fc folderCtx) context() string {
	return fmt.Sprintf("layout=%d+%d type=%d season=%d", fc.showSeason, fc.epOffset, fc.typ, fc.season)
}

// scan is the state of one scan run.
type scan struct {
	*Scanner
	full    bool
	now     time.Time
	series  map[int64]store.Series
	locked  map[string]int64 // folder path -> series, from series.folder_locked
	folders map[string]store.LibraryFolder
	files   map[string]store.LocalFile
	// overrides are the owner's by-hand choices by file path; they win over identification.
	overrides map[string]store.FileOverride

	tops       map[string]folderCtx
	shows      map[string]bool // top-level folders holding "Season NN" folders (shows.go)
	outFolders map[string]store.LibraryFolder
	outFiles   map[string]store.LocalFile
	changed    map[string]bool        // files to write
	infos      map[string]fs.FileInfo // video files seen, to find hard links to one file
	claims     map[int64]string
	ties       map[string][]int64 // top-level folder -> the series its name ties between
	newTitles  []store.SeriesTitle
	franchise  map[[2]int64]bool
	rescanned  int
	unstable   []string  // folders that were listed but disappeared while they were walked
	problems   []Problem // unreadable folders and files
}

func (s *Scanner) begin(ctx context.Context, full bool) (*scan, error) {
	run := &scan{
		Scanner: s, full: full, now: s.now(),
		series: map[int64]store.Series{}, locked: map[string]int64{},
		folders: map[string]store.LibraryFolder{}, files: map[string]store.LocalFile{},
		tops: map[string]folderCtx{}, shows: map[string]bool{}, outFolders: map[string]store.LibraryFolder{},
		outFiles: map[string]store.LocalFile{}, changed: map[string]bool{}, infos: map[string]fs.FileInfo{}, claims: map[int64]string{},
		ties: map[string][]int64{}, franchise: map[[2]int64]bool{},
	}
	series, err := s.st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	for _, sr := range series {
		run.series[sr.ID] = sr
		if sr.FolderLocked && sr.FolderPath != nil {
			if rel, ok := s.rel(*sr.FolderPath); ok {
				run.locked[rel] = sr.ID
				// A folder the user mapped by hand names the series: files named like it
				// are recognised too. Not a "Season 02" or "Specials" folder: that names no
				// series.
				if kind, _, _ := classifyFolder(path.Base(rel)); kind == folderOther {
					run.addFolderTitle(sr.ID, path.Base(rel))
				}
			}
		}
	}
	folders, err := s.st.ListLibraryFolders(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range folders {
		run.folders[f.Path] = f
	}
	files, err := s.st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		run.files[f.Path] = f
	}
	if run.overrides, err = s.st.ListFileOverrides(ctx); err != nil {
		return nil, err
	}
	return run, nil
}

// rel turns a stored folder path (relative to the root, or absolute inside it) into a
// slash-separated path relative to the root.
func (s *Scanner) rel(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) && !strings.HasPrefix(p, "/") {
		r := path.Clean(filepath.ToSlash(p))
		return r, r != "." && !strings.HasPrefix(r, "../") && r != ".."
	}
	r, err := filepath.Rel(s.root, filepath.FromSlash(p))
	if err != nil {
		return "", false
	}
	r = filepath.ToSlash(r)
	return r, r != "." && !strings.HasPrefix(r, "../") && r != ".."
}

// top maps a top-level folder.
func (r *scan) top(name string) {
	f := store.LibraryFolder{Path: name, ScannedAt: r.now}
	var fc folderCtx
	r.shows[name] = r.isShowFolder(name)
	if id, ok := r.locked[name]; ok {
		fc = folderCtx{series: id, conf: 1, strong: true}
		f.SeriesID, f.Confidence, f.Method = &id, 1, store.FolderManual
	} else if old, ok := r.folders[name]; ok && old.Method == store.FolderCreated && old.SeriesID != nil &&
		r.series[*old.SeriesID].ID != 0 {
		id := *old.SeriesID
		fc = folderCtx{series: id, conf: 1, strong: true}
		f.SeriesID, f.Confidence, f.Method = &id, 1, store.FolderCreated
	} else if id := r.showOne(name); id != 0 {
		// A show folder: the files directly inside belong to its season 1. Its name is the
		// show's title, so it becomes season 1's folder and folder title as in the flat
		// layout ("Vinland Saga" with a "Season 2" folder).
		fc = folderCtx{series: id, conf: 1}
		f.SeriesID, f.Confidence, f.Method = &id, 1, store.FolderAuto
		f.Notes = "show mapping " + strconv.Quote(name) + " season 1"
		r.addFolderTitle(id, name)
		r.claim(id, name)
	} else {
		m, clean := r.identifyFolderName(name)
		if m.Identified {
			id := m.SeriesID
			fc = folderCtx{series: id, conf: m.Confidence}
			f.SeriesID, f.Confidence, f.Method = &id, m.Confidence, store.FolderAuto
			f.Notes = strings.Join(m.Notes, "; ")
			if clean {
				r.addFolderTitle(id, name)
				r.claim(id, name)
			}
		} else {
			f.Method, f.Confidence = store.FolderNone, m.Confidence
			fc.reason = "folder " + strconv.Quote(name) + " is not mapped to a series"
			if len(m.Tied) > 1 {
				r.ties[name] = m.Tied
			}
			if m.SeriesID != 0 && m.Confidence >= minSuggestion {
				sid := m.SeriesID
				f.Suggestion, fc.suggestion = &sid, sid
				f.Notes = "best guess " + r.title(sid) + " at " + conf(m.Confidence)
				if len(m.Notes) > 0 {
					f.Notes += ": " + strings.Join(m.Notes, "; ")
				}
			}
		}
	}
	r.tops[name] = fc
	r.outFolders[name] = f
}

// identifyFolderName identifies a top-level folder name: as a bare title first ("Mob
// Psycho 100", "Show (2019)"), then parsed as a release name ("[Group] Show S2 (01-12)
// [1080p]"). clean is true for a bare-title match: only those folders become a series'
// folder and add a folder title.
func (r *scan) identifyFolderName(name string) (recognition.Match, bool) {
	m := r.eng.IdentifyTitle(name)
	if m.Identified {
		return m, true
	}
	info := release.Parse(name)
	if info.Title == "" {
		return m, false
	}
	m2 := r.eng.Identify(info)
	if m2.Identified || m2.Confidence > m.Confidence {
		return m2, false
	}
	return m, false
}

// addFolderTitle records a folder name as a "folder" title of the series, unless one of
// its titles already normalises to the same text.
func (r *scan) addFolderTitle(id int64, name string) {
	r.newTitles = append(r.newTitles, store.SeriesTitle{
		SeriesID: id, Title: name, Kind: store.TitleFolder,
		Normalized: recognition.Normalize(name, recognition.LevelFull),
	})
}

// claim makes name the series' folder_path when it has none (or an unlocked one that is
// gone).
func (r *scan) claim(id int64, name string) {
	if _, ok := r.claims[id]; ok {
		return
	}
	sr := r.series[id]
	if sr.FolderPath != nil {
		if sr.FolderLocked {
			return
		}
		if rel, ok := r.rel(*sr.FolderPath); ok {
			if st, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(rel))); err == nil && st.IsDir() {
				return
			}
		}
	}
	r.claims[id] = name
}

// refreshEngine stores new folder titles and re-indexes their series, so files named
// like their folder are recognised.
func (r *scan) refreshEngine(ctx context.Context) error {
	if len(r.newTitles) == 0 {
		return nil
	}
	added := map[int64]bool{}
	err := r.st.WithTx(ctx, func(tx *store.Tx) error {
		for _, t := range r.newTitles {
			existing, err := tx.ListTitles(ctx, t.SeriesID)
			if err != nil {
				return err
			}
			dup := false
			for _, e := range existing {
				dup = dup || e.Normalized == t.Normalized || e.Title == t.Title
			}
			if dup {
				continue
			}
			ok, err := tx.AddTitleIfMissing(ctx, t)
			if err != nil {
				return err
			}
			added[t.SeriesID] = added[t.SeriesID] || ok
		}
		return nil
	})
	if err != nil || len(added) == 0 {
		return err
	}
	cat, err := recognition.LoadCatalog(ctx, r.st)
	if err != nil {
		return err
	}
	var upd []recognition.Series
	for _, s := range cat {
		if added[s.ID] {
			upd = append(upd, s)
		}
	}
	r.eng.Upsert(upd...)
	return nil
}

// walk scans the folder rel (relative to the root) with context fc, recursively.
func (r *scan) walk(ctx context.Context, rel string, fc folderCtx) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(r.root, filepath.FromSlash(rel))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Removed while scanning, or the share dropped out. The files on record under it
			// are kept rather than taken for deleted.
			r.unstable = append(r.unstable, rel)
			return nil
		}
		r.unreadable(rel, true, fc, err)
		return nil
	}
	var subdirs []string
	for _, e := range entries {
		name := e.Name()
		p := rel + "/" + name
		if e.IsDir() {
			if !skipDir(name) {
				subdirs = append(subdirs, name)
			}
			continue
		}
		r.file(p, name, fc)
	}
	for _, name := range subdirs {
		p := rel + "/" + name
		if err := r.walk(ctx, p, r.sub(p, name, fc)); err != nil {
			return err
		}
	}
	return nil
}

// sub derives the context of subfolder name (at path p) from its parent's.
func (r *scan) sub(p, name string, parent folderCtx) folderCtx {
	fc := r.subCtx(p, name, parent)
	if fc.series == 0 && fc.outer == 0 {
		fc.outer = cmp.Or(parent.series, parent.outer)
	}
	return fc
}

func (r *scan) subCtx(p, name string, parent folderCtx) folderCtx {
	if id, ok := r.locked[p]; ok {
		id := id
		r.outFolders[p] = store.LibraryFolder{Path: p, SeriesID: &id, Confidence: 1, Method: store.FolderManual, ScannedAt: r.now}
		fc := folderCtx{series: id, conf: 1, strong: true}
		r.layoutOffset(&fc, id, name)
		return fc
	}
	if show, _, _ := strings.Cut(p, "/"); show+"/"+name == p && r.shows[show] {
		if n, ok := showSeason(name); ok {
			if fc, ok := r.showSub(p, show, n, parent); ok {
				return fc
			}
		}
	}
	if parent.extras != "" {
		return parent
	}
	kind, season, typ := classifyFolder(name)
	switch kind {
	case folderExtras:
		return folderCtx{extras: "in the extras folder " + strconv.Quote(name)}
	case folderSpecial:
		fc := parent
		fc.typ = typ
		return fc
	case folderSeason:
		if parent.series == 0 {
			return folderCtx{reason: "season folder " + strconv.Quote(p) + " is inside an unmapped folder",
				suggestion: parent.suggestion, season: season}
		}
		m := r.eng.IdentifyIn(release.Info{Season: season, Version: 1}, parent.series, parent.conf)
		fc := r.derived(p, parent, m, "season "+strconv.Itoa(season)+" of "+r.title(parent.series), true)
		if fc.series == 0 {
			fc.season = season
		}
		return fc
	default:
		// Other folders: parsed below.
	}
	info := release.Parse(name)
	if info.Title == "" && info.Season == 0 && info.Part <= 1 && info.Type == release.TypeTV {
		return parent // a folder name that says nothing ("1080p", "BD")
	}
	m := r.place(&info, parent)
	if m.Identified {
		if m.SeriesID == parent.series {
			return parent
		}
		return r.derived(p, parent, m, "", false)
	}
	if info.Season <= 1 && info.Part <= 1 && info.Type == release.TypeTV {
		// Nothing in the name contradicts the parent ("[Group] Show (01-12) [1080p]" whose
		// title the catalog does not know): the files inside decide on their own names.
		return parent
	}
	fc := r.derived(p, parent, m, strconv.Quote(name), false)
	fc.season, fc.typ = info.Season, info.Type
	return fc
}

// derived records a subfolder that maps to another series than its parent (or fails to)
// and returns its context. With claim, the folder may become the series' folder_path (a
// "Season 2" folder may, a batch download folder may not).
func (r *scan) derived(p string, parent folderCtx, m recognition.Match, what string, claim bool) folderCtx {
	f := store.LibraryFolder{Path: p, ScannedAt: r.now, Confidence: m.Confidence, Notes: strings.Join(m.Notes, "; ")}
	if m.Identified {
		id := m.SeriesID
		f.SeriesID, f.Method = &id, store.FolderAuto
		r.outFolders[p] = f
		if claim {
			r.claim(id, p)
		}
		return folderCtx{series: id, conf: m.Confidence, strong: parent.strong}
	}
	f.Method, f.Candidates = store.FolderNone, m.Tied
	fc := folderCtx{reason: "could not resolve " + what + " for folder " + strconv.Quote(p)}
	if len(m.Notes) > 0 {
		fc.reason += ": " + strings.Join(m.Notes, "; ")
	}
	if m.SeriesID != 0 && m.Confidence >= minSuggestion {
		sid := m.SeriesID
		f.Suggestion, fc.suggestion = &sid, sid
	}
	r.outFolders[p] = f
	return fc
}

// place identifies a parsed name inside a folder: by its own name and with the folder's
// series as a hint, then picks the result (see choose).
func (r *scan) place(info *release.Info, fc folderCtx) recognition.Match {
	var own, hinted recognition.Match
	if info.Title != "" {
		own = r.eng.Identify(*info)
	}
	if fc.series != 0 {
		// In a layout season folder, IdentifyInLayout undoes layout.Plan's episode offset.
		hinted = r.eng.IdentifyInLayout(*info, fc.series, fc.conf, recognition.Layout{Season: fc.showSeason, Offset: fc.epOffset})
	}
	return r.choose(own, hinted, fc)
}

// choose decides between the identification of a name on its own (own) and with the
// folder's series as a hint (hinted):
//  1. the name identifies a series of another franchise: the file is misplaced, the name
//     wins (unless the user mapped the folder by hand);
//  2. the name identifies a later entry of the folder's franchise by that entry's own
//     title ("Mob Psycho 100 III - 01" in "Season 1"): the name wins. Not when the episode
//     number was read as part of that title ("Kaguya-sama - 03" as "Kaguya-sama 3"): in
//     a folder the number is an episode;
//  3. the episodes fit the folder's series as they are: the folder wins ("Show - 05" in
//     "Season 2" is season 2, not season 1);
//  4. the name identifies the folder's series: take it;
//  5. the folder hint identifies after redirection (absolute numbering): take it;
//  6. the name identifies another entry of the franchise: take it;
//  7. otherwise nothing is identified; the better of the two is the suggestion.
func (r *scan) choose(own, hinted recognition.Match, fc folderCtx) recognition.Match {
	same := own.Identified && fc.series != 0 && r.sameFranchise(own.SeriesID, fc.series)
	switch {
	case own.Identified && fc.series != 0 && !same && !fc.strong:
		own.Notes = append(own.Notes, "the name belongs to another series than its folder ("+r.title(fc.series)+")")
		return own
	case same && own.SeriesID != fc.series && !own.Redirected && own.Method != recognition.MethodMerged &&
		own.SeriesID != r.eng.Root(own.SeriesID):
		return own
	case hinted.Identified && hinted.SeriesID == fc.series && !hinted.Redirected:
		return hinted
	case own.Identified && (own.SeriesID == fc.series || fc.series == 0):
		return own
	case hinted.Identified:
		return hinted
	case own.Identified:
		return own
	}
	if own.Confidence > hinted.Confidence {
		return own
	}
	return hinted
}

func (r *scan) sameFranchise(a, b int64) bool {
	k := [2]int64{min(a, b), max(a, b)}
	v, ok := r.franchise[k]
	if !ok {
		v = r.eng.SameFranchise(a, b)
		r.franchise[k] = v
	}
	return v
}

// file scans one file at path p (relative to the root). A file that cannot be read keeps
// its row and is recorded as a problem (see unreadable).
func (r *scan) file(p, name string, fc folderCtx) {
	if skipFile(name) || !r.exts[strings.ToLower(filepath.Ext(name))] {
		return
	}
	st, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(p)))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.unreadable(p, false, fc, err)
		}
		return
	}
	if st.IsDir() {
		return
	}
	r.infos[p] = st
	size, mtime := st.Size(), st.ModTime().Unix()
	ov, hasOv := r.overrides[p]
	if _, known := r.series[ov.SeriesID]; hasOv && ov.Kind == store.OverrideEpisode && !known {
		hasOv = false // its series is gone: identify the file as if it had no override
	}
	if old, ok := r.files[p]; ok && !r.full && old.Size == size && old.MTime.Unix() == mtime && (hasOv && sameOverride(old, ov) || !hasOv && old.Method != overrideMethod && r.unchanged(old, fc)) {
		r.outFiles[p] = old
		return
	}
	r.rescanned++
	f := store.LocalFile{Path: p, Size: size, MTime: time.Unix(mtime, 0).UTC(), ScannedAt: r.now, Version: 1, Context: fc.context()}
	if fc.series != 0 {
		id := fc.series
		f.FolderSeriesID = &id
	}
	info, extra := parseFile(name)
	f.Group, f.Version = info.Group, max(info.Version, 1)
	if info.Resolution > 0 {
		f.Resolution = strconv.Itoa(info.Resolution) + "p"
	}
	f.ParsedJSON = parsedJSON(&info)
	switch {
	case hasOv:
		applyOverride(&f, ov)
	case fc.extras != "":
		f.Status, f.Reason = store.FileIgnored, fc.extras
	case extra:
		f.Status, f.Reason = store.FileIgnored, "not an episode (opening, ending, preview or menu)"
	default:
		r.identify(&f, &info, fc)
	}
	r.outFiles[p] = f
	r.changed[p] = true
}

// overrideMethod marks a row that a by-hand choice placed; without its override the row is judged afresh.
const overrideMethod = "override"

// applyOverride sets f to the owner's by-hand choice.
func applyOverride(f *store.LocalFile, o store.FileOverride) {
	f.Confidence = 1
	f.Method = overrideMethod
	switch o.Kind {
	case store.OverrideEpisode:
		id, from, to := o.SeriesID, o.EpFrom, o.EpTo
		f.Status, f.Reason, f.SeriesID, f.EpFrom, f.EpTo = store.FilePresent, "assigned by hand", &id, &from, &to
	case store.OverrideExtra:
		f.Status, f.Reason = store.FileIgnored, "kept as an extra by hand"
	default:
		f.Status, f.Reason = store.FileIgnored, "ignored by hand"
	}
}

// sameOverride reports whether a stored row already shows the choice o.
func sameOverride(old store.LocalFile, o store.FileOverride) bool {
	var want store.LocalFile
	applyOverride(&want, o)
	if old.Status != want.Status || old.Reason != want.Reason {
		return false
	}
	if want.SeriesID == nil {
		return true
	}
	return old.SeriesID != nil && *old.SeriesID == *want.SeriesID &&
		old.EpFrom != nil && *old.EpFrom == *want.EpFrom && old.EpTo != nil && *old.EpTo == *want.EpTo
}

// unreadable handles a folder (dir) or file at p that exists but cannot be read (no
// permission, an I/O error): like a folder that vanished, its rows stay on record, and a
// problem names the path and the error. The rest of the scan goes on.
func (r *scan) unreadable(p string, dir bool, fc folderCtx, err error) {
	kept := 0
	for fp, f := range r.files {
		if _, ok := r.outFiles[fp]; !ok && (fp == p || dir && strings.HasPrefix(fp, p+"/")) {
			r.outFiles[fp] = f
			kept++
		}
	}
	if dir {
		for fp, f := range r.folders {
			if _, ok := r.outFolders[fp]; !ok && (fp == p || strings.HasPrefix(fp, p+"/")) {
				r.outFolders[fp] = f
			}
		}
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err // the message names the library-relative path instead
	}
	what := "file"
	if dir {
		what = "folder"
	}
	r.problems = append(r.problems, Problem{Kind: ProblemUnreadable, SeriesID: fc.series, At: r.now, Files: []string{p},
		Message: fmt.Sprintf("the %s %s cannot be read (%v); kept %d %s on record, nothing marked removed",
			what, strconv.Quote(p), err, kept, plural(kept, "file", "files"))})
}

// unchanged reports whether a file's previous result still stands: it was ignored, or
// placed with the same folder hint and context (a show mapping's edited offset changes the
// episodes of files at layout names). Unknown files are always identified again, since the
// catalog or the user's aliases may have changed.
func (r *scan) unchanged(old store.LocalFile, fc folderCtx) bool {
	switch old.Status {
	case store.FileIgnored:
		if strings.HasPrefix(old.Reason, hardlinkReason) {
			return false // decided against its links, which may be gone
		}
		if strings.HasPrefix(old.Reason, specialReason) {
			return false // a later-added entry for the special places it
		}
		return (fc.extras != "") == strings.HasPrefix(old.Reason, "in the extras folder")
	case store.FilePresent:
		var hint int64
		if old.FolderSeriesID != nil {
			hint = *old.FolderSeriesID
		}
		return hint == fc.series && old.Context == fc.context() && old.SeriesID != nil && r.series[*old.SeriesID].ID != 0
	default:
		// Unknown files are always identified again.
	}
	return false
}

// identify places one episode file.
func (r *scan) identify(f *store.LocalFile, info *release.Info, fc folderCtx) {
	if fc.season > 0 && info.Season == 0 {
		info.Season = fc.season
	}
	if fc.typ != release.TypeTV && info.Type == release.TypeTV &&
		(info.Episodes == nil || info.Episodes.First == float64(int(info.Episodes.First))) {
		info.Type = fc.typ
	}
	m := r.place(info, fc)
	f.Confidence, f.Method = m.Confidence, string(m.Method)
	notes := strings.Join(m.Notes, "; ")
	if (!m.Identified || m.Episodes == nil) && r.keepSpecial(f, info, fc, m) {
		return
	}
	switch {
	case m.Identified && m.Episodes != nil:
		id := m.SeriesID
		f.SeriesID, f.Status = &id, store.FilePresent
		from, to := m.Episodes.First, m.Episodes.Last
		f.EpFrom, f.EpTo = &from, &to
		f.Reason = notes
		return
	case m.Identified:
		f.Status = store.FileUnknown
		f.Reason = "identified as " + r.title(m.SeriesID) + " but the episode number is unknown"
	case m.SeriesID != 0 && m.Confidence >= minSuggestion:
		f.Status = store.FileUnknown
		f.Reason = "best guess " + r.title(m.SeriesID) + " at " + conf(m.Confidence) + " is below the threshold"
		if notes != "" {
			f.Reason += ": " + notes
		}
	case fc.reason != "":
		f.Status, f.Reason = store.FileUnknown, fc.reason
	default:
		f.Status, f.Reason = store.FileUnknown, "no series matches the name"
	}
	if m.SeriesID != 0 && m.Confidence >= minSuggestion {
		id := m.SeriesID
		f.Suggestion = &id
	} else if fc.suggestion != 0 {
		id := fc.suggestion
		f.Suggestion = &id
	}
}

// specialReason starts the reason of a special kept as an extra; unchanged identifies such
// files again on every scan.
const specialReason = "a special of "

// keepSpecial ignores a file that is marked as a special (season 0, a Season 00 or Specials
// folder, type OVA/OAD/special, a fractional episode) and that the scan ties to the folder's
// series or its franchise: it stays an extra of that series instead of an unknown file. It
// reports whether it did.
func (r *scan) keepSpecial(f *store.LocalFile, info *release.Info, fc folderCtx, m recognition.Match) bool {
	folder := cmp.Or(fc.series, fc.outer)
	if folder == 0 || m.SeriesID == 0 || (!m.Identified && m.Confidence < minSuggestion) {
		return false
	}
	special := info.Type == release.TypeSpecial || info.Type == release.TypeOVA ||
		fc.typ == release.TypeSpecial || fc.typ == release.TypeOVA ||
		reUnderscoreHalf.MatchString(info.Title) ||
		info.Episodes != nil && info.Episodes.First != math.Trunc(info.Episodes.First)
	if !special || m.SeriesID != folder && !r.sameFranchise(m.SeriesID, folder) {
		return false
	}
	f.Status, f.Reason = store.FileIgnored, specialReason+r.title(folder)+", kept as an extra"
	id := m.SeriesID
	f.Suggestion = &id
	return true
}

// parsed is what parsed_json stores about a file name.
type parsed struct {
	Title    string   `json:"title,omitempty"`
	Group    string   `json:"group,omitempty"`
	Season   int      `json:"season,omitempty"`
	Episodes []string `json:"episodes,omitempty"`
	Type     string   `json:"type,omitempty"`
	Version  int      `json:"version,omitempty"`
}

func parsedJSON(info *release.Info) string {
	p := parsed{Title: info.Title, Group: info.Group, Season: info.Season, Version: info.Version}
	if info.Type != release.TypeTV {
		p.Type = info.Type.String()
	}
	if e := info.Episodes; e != nil {
		p.Episodes = []string{fmtEp(e.First), fmtEp(e.Last)}
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// commit writes the scan's results: changed files, folder rows and folder claims, and
// removes rows of files (and, on a full-library scan, folders) in scope that are gone.
func (r *scan) commit(ctx context.Context, inScope func(string) bool, wholeLibrary bool) (*Report, error) {
	rep := &Report{Rescanned: r.rescanned}
	held, problems, examined := r.guard(ctx, inScope)
	for _, p := range r.problems {
		examined[p.SeriesID] = true // replaces the series' earlier problems, not added twice
	}
	problems = append(problems, r.problems...)
	rep.Held, rep.Problems = len(held), problems
	err := r.st.WithTx(ctx, func(tx *store.Tx) error {
		for p := range r.changed {
			if err := tx.UpsertLocalFile(ctx, r.outFiles[p]); err != nil {
				return err
			}
		}
		for p := range r.files {
			if _, ok := r.outFiles[p]; !ok && inScope(p) && !held[p] {
				if err := tx.DeleteLocalFile(ctx, p); err != nil {
					return err
				}
				rep.Removed++
			}
		}
		for _, f := range r.outFolders {
			if err := tx.UpsertLibraryFolder(ctx, f); err != nil {
				return err
			}
		}
		for p, old := range r.folders {
			if _, ok := r.outFolders[p]; ok || !inScope(p) {
				continue
			}
			gone := wholeLibrary
			if !gone {
				_, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(p)))
				gone = errors.Is(err, fs.ErrNotExist)
			}
			if gone && old.Method != store.FolderManual {
				if err := tx.DeleteLibraryFolder(ctx, p); err != nil {
					return err
				}
			}
		}
		for id, p := range r.claims {
			p := p
			if err := tx.SetSeriesFolder(ctx, id, &p, false); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := r.mergeProblems(ctx, examined, wholeLibrary, problems...); err != nil {
		return nil, fmt.Errorf("library: problems: %w", err)
	}
	// Files that appeared or disappeared move their episodes in the ledger.
	if rep.Ledger, err = ledger.Reconcile(ctx, r.st, r.now); err != nil {
		return nil, fmt.Errorf("library: episode ledger: %w", err)
	}
	for _, f := range r.outFolders {
		rep.Folders = append(rep.Folders, f)
	}
	sort.Slice(rep.Folders, func(i, k int) bool { return rep.Folders[i].Path < rep.Folders[k].Path })
	for _, f := range r.outFiles {
		rep.Files = append(rep.Files, f)
	}
	sort.Slice(rep.Files, func(i, k int) bool { return rep.Files[i].Path < rep.Files[k].Path })
	rep.Attention = FindAttention(rep.Folders, rep.Files)
	return rep, nil
}

// minSuggestion is the lowest confidence worth showing as a best guess.
const minSuggestion = 0.5

// title is a display name for a series.
func (r *scan) title(id int64) string {
	sr, ok := r.series[id]
	if !ok {
		return "AniList " + strconv.FormatInt(id, 10)
	}
	return DisplayTitle(sr)
}

// DisplayTitle is the name a series is shown with: romaji, else English, else native,
// plus its series ID.
func DisplayTitle(s store.Series) string {
	t := s.TitleRomaji
	if t == "" {
		t = s.TitleEnglish
	}
	if t == "" {
		t = s.TitleNative
	}
	return t + " [" + strconv.FormatInt(s.ID, 10) + "]"
}

func conf(c float64) string { return strconv.FormatFloat(c, 'f', 2, 64) }

func fmtEp(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
