// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// copyLayout copies testdata/layouts/<name>/library into a temporary root.
func copyLayout(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", "layouts", name, "library")
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return os.WriteFile(target, nil, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func touch(t *testing.T, root, rel string, data string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileByPath(rep *Report, p string) (store.LocalFile, bool) {
	for _, f := range rep.Files {
		if f.Path == p {
			return f, true
		}
	}
	return store.LocalFile{}, false
}

func TestSkippedFiles(t *testing.T) {
	_, sc := newFixture(t, filepath.Join("testdata", "layouts", "flat", "library"))
	rep, err := sc.Scan(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Files {
		if !strings.HasSuffix(f.Path, ".mkv") || strings.Contains(f.Path, "/.") {
			t.Errorf("scanned %s: partials, subtitles and hidden files must be skipped", f.Path)
		}
	}
	if len(rep.Files) != 24 {
		t.Errorf("scanned %d files, want 24", len(rep.Files))
	}
}

func TestIncrementalRescan(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "flat")
	st, sc := newFixture(t, root)
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rescanned != 24 {
		t.Fatalf("first scan rescanned %d, want 24", rep.Rescanned)
	}

	// Nothing changed: every result is kept.
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rescanned != 0 || len(rep.Present()) != 24 {
		t.Fatalf("unchanged rescan: rescanned %d, present %d", rep.Rescanned, len(rep.Present()))
	}

	// A replaced file (new size), a new file and a deleted file.
	touch(t, root, "Laid-Back Camp/03.mkv", "v2")
	touch(t, root, "Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - 05v2 (1080p).mkv", "")
	if err := os.Remove(filepath.Join(root, "Laid-Back Camp", "12.mkv")); err != nil {
		t.Fatal(err)
	}
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rescanned != 2 || rep.Removed != 1 {
		t.Fatalf("rescanned %d removed %d, want 2 and 1", rep.Rescanned, rep.Removed)
	}
	if f, ok := fileByPath(rep, "Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - 05v2 (1080p).mkv"); !ok || f.Version != 2 || f.Status != store.FilePresent {
		t.Errorf("new v2 file: %+v", f)
	}
	inv, err := LoadInventory(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatRanges(inv[98444]); got != "1-11" {
		t.Errorf("Laid-Back Camp inventory after deleting 12 = %q", got)
	}

	// A full rescan identifies everything again.
	rep, err = sc.Scan(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rescanned != 24 {
		t.Errorf("full rescan rescanned %d, want 24", rep.Rescanned)
	}
}

func TestUnknownFilesAreRetried(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "batch")
	st, sc := newFixture(t, root)
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(rep.Unknown()); n != 12 {
		t.Fatalf("%d unknown files, want the 12 of the ambiguous Kaguya-sama season 1 folder", n)
	}

	// The user maps the ambiguous top-level folder by hand; the next incremental scan
	// places the files that were unknown.
	if err := MapFolder(ctx, st, root, 101921, filepath.Join(root, "Kaguya-sama wa Kokurasetai")); err != nil {
		t.Fatal(err)
	}
	sc = newScanner(t, st, root)
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(rep.Unknown()); n != 0 {
		t.Errorf("%d unknown files after mapping the folder: %v", n, rep.Unknown())
	}
	if got := FormatRanges(BuildInventory(rep.Files)[101921]); got != "1-12" {
		t.Errorf("Kaguya-sama season 1 = %q, want 1-12", got)
	}
	for _, f := range rep.Folders {
		if f.Path == "Kaguya-sama wa Kokurasetai" && (f.Method != store.FolderManual || f.SeriesID == nil || *f.SeriesID != 101921) {
			t.Errorf("manual folder row: %+v", f)
		}
	}
	titles, err := st.ListTitles(ctx, 101921)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ti := range titles {
		found = found || (ti.Kind == store.TitleFolder && ti.Title == "Kaguya-sama wa Kokurasetai")
	}
	if !found {
		t.Error("the manually mapped folder name was not added as a folder title")
	}
	// Season 2 is still season 2: the sub-folder's own name decides.
	if got := FormatRanges(BuildInventory(rep.Files)[112641]); got != "1-12" {
		t.Errorf("Kaguya-sama season 2 = %q, want 1-12", got)
	}
}

func TestManualMappingBeatsFileNames(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	touch(t, root, "My Bocchi/[SubsPlease] Sousou no Frieren - 03 (1080p).mkv", "")
	touch(t, root, "Auto Bocchi/Bocchi the Rock!/[SubsPlease] Sousou no Frieren - 03 (1080p).mkv", "")
	st, _ := newFixture(t, root)
	if err := MapFolder(ctx, st, root, 130003, "My Bocchi"); err != nil {
		t.Fatal(err)
	}
	rep, err := newScanner(t, st, root).Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	// In a folder the user locked, the folder wins over a name of another franchise.
	f, _ := fileByPath(rep, "My Bocchi/[SubsPlease] Sousou no Frieren - 03 (1080p).mkv")
	if f.SeriesID == nil || *f.SeriesID != 130003 {
		t.Errorf("file in a locked folder: %+v", f)
	}
	// In an auto-mapped folder the name of another franchise wins.
	f, _ = fileByPath(rep, "Auto Bocchi/Bocchi the Rock!/[SubsPlease] Sousou no Frieren - 03 (1080p).mkv")
	if f.SeriesID == nil || *f.SeriesID != 154587 {
		t.Errorf("misplaced file: %+v", f)
	}
	if err := MapFolder(ctx, st, root, 130003, filepath.Join(filepath.Dir(root), "elsewhere")); err == nil {
		t.Error("a folder outside the root must be rejected")
	}
}

func TestFolderClaims(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "seasons")
	st, sc := newFixture(t, root)
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{21507: "Mob Psycho 100", 101338: "Mob Psycho 100/Season 2", 140439: "Mob Psycho 100/S03"}
	for id, p := range want {
		s, err := st.GetSeries(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if s.FolderPath == nil || *s.FolderPath != p || s.FolderLocked {
			t.Errorf("series %d folder = %v locked=%v, want %q", id, s.FolderPath, s.FolderLocked, p)
		}
	}
	// A locked folder is never replaced.
	if err := MapFolder(ctx, st, root, 21507, "Elsewhere"); err != nil {
		t.Fatal(err)
	}
	if _, err := newScanner(t, st, root).Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	s, _ := st.GetSeries(ctx, 21507)
	if s.FolderPath == nil || *s.FolderPath != "Elsewhere" || !s.FolderLocked {
		t.Errorf("locked folder replaced: %v", s.FolderPath)
	}
}

// A file named by the default organise template, the sequel's own title plus its season
// number, is that sequel's episode, not the next season's.
func TestScanSequelTitleWithSeason(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	const p = "Mob Psycho 100 II/Mob Psycho 100 II - S02E05.mkv"
	touch(t, root, p, "")
	_, sc := newFixture(t, root)
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := fileByPath(rep, p)
	if !ok || f.SeriesID == nil || *f.SeriesID != 101338 || f.EpFrom == nil || *f.EpFrom != 5 {
		t.Errorf("%s = %+v, want Mob Psycho 100 II (101338) episode 5", p, f)
	}
}

// A season the catalog lacks, right after the folder's series, is suggested by its AniList
// ID (negative), so it can be added.
func TestScanSuggestsUntrackedNextSeason(t *testing.T) {
	root := t.TempDir()
	const p = "Mob Psycho 100 II/Mob Psycho 100 II - S03E01.mkv"
	touch(t, root, p, "")
	_, sc := newFixture(t, root, 140439)
	rep, err := sc.Scan(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := fileByPath(rep, p)
	if !ok || f.Status != store.FileUnknown || f.Suggestion == nil || *f.Suggestion != -140439 {
		t.Errorf("%s = %+v, want unknown with suggestion -140439", p, f)
	}
}

func TestScanSeries(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "flat")
	st, sc := newFixture(t, root)
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	// A download finishes in Bocchi's folder; Laid-Back Camp changes too but is not rescanned.
	touch(t, root, "Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - 12v2 (1080p).mkv", "")
	touch(t, root, "Laid-Back Camp/13.mkv", "")
	if err := os.Remove(filepath.Join(root, "Laid-Back Camp", "01.mkv")); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.ScanSeries(ctx, 130003, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rescanned != 1 || rep.Removed != 0 {
		t.Errorf("rescanned %d removed %d, want 1 and 0", rep.Rescanned, rep.Removed)
	}
	for _, f := range rep.Files {
		if !strings.HasPrefix(f.Path, "Bocchi the Rock!/") {
			t.Errorf("series scan touched %s", f.Path)
		}
	}
	inv, _ := LoadInventory(ctx, st)
	if got := FormatRanges(inv[98444]); got != "1-12" {
		t.Errorf("Laid-Back Camp must be untouched, got %q", got)
	}
	rep, err = sc.ScanSeries(ctx, 999999999, false)
	if err != nil || len(rep.Files) != 0 {
		t.Errorf("unknown series: %v, %d files", err, len(rep.Files))
	}
}

// What qBittorrent keeps of files left out of a torrent (pieces cross file borders) is no episode.
func TestScanIgnoresFragmentsOfDeselectedFiles(t *testing.T) {
	root := t.TempDir()
	const dir = "Mob Psycho 100 II/[G] Mob Psycho 100 II [Batch]/"
	touch(t, root, dir+"[G] Mob Psycho 100 II - 05.mkv", "")
	touch(t, root, dir+".unwanted/[G] Mob Psycho 100 II - 04.mkv", "")
	touch(t, root, "Mob Psycho 100 II/.5e6adb66f54ba57d6bc42d2b36843f673a644781.parts", "")
	_, sc := newFixture(t, root)
	rep, err := sc.Scan(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Files) != 1 || rep.Files[0].EpFrom == nil || *rep.Files[0].EpFrom != 5 {
		t.Errorf("files %+v, want only episode 5", rep.Files)
	}
}

func TestScanNeverCreatesFolders(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	st, sc := newFixture(t, root)
	if err := MapFolder(ctx, st, root, 130003, "Bocchi"); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.ScanSeries(ctx, 130003, false); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("scan created %v", entries)
	}
}

func TestEnsureFolder(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	st, _ := newFixture(t, root)

	abs, err := EnsureFolder(ctx, st, root, "{title_romaji}", 130003)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "Bocchi the Rock!"); abs != want {
		t.Errorf("folder = %s, want %s", abs, want)
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		t.Fatalf("folder not created: %v", err)
	}
	s, _ := st.GetSeries(ctx, 130003)
	if s.FolderPath == nil || *s.FolderPath != "Bocchi the Rock!" || s.FolderLocked {
		t.Errorf("folder_path = %v locked=%v", s.FolderPath, s.FolderLocked)
	}
	again, err := EnsureFolder(ctx, st, root, "{title_romaji}", 130003)
	if err != nil || again != abs {
		t.Errorf("second call = %s, %v", again, err)
	}

	// The template's name is taken by another series' folder.
	if err := st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Mob Psycho 100", SeriesID: ptr(int64(1)),
		Method: store.FolderAuto, ScannedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	abs, err = EnsureFolder(ctx, st, root, "{title_romaji}", 21507)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(abs) != "Mob Psycho 100 [21507]" {
		t.Errorf("collision folder = %s", abs)
	}

	// The created folder is mapped by the next scan even though the name would not match.
	abs, err = EnsureFolder(ctx, st, root, "anime {id}", 16498)
	if err != nil {
		t.Fatal(err)
	}
	touch(t, root, "anime 16498/01.mkv", "")
	rep, err := newScanner(t, st, root).Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := fileByPath(rep, "anime 16498/01.mkv")
	if f.SeriesID == nil || *f.SeriesID != 16498 || f.Status != store.FilePresent {
		t.Errorf("file in a created folder: %+v (%s)", f, abs)
	}
}

func ptr[T any](v T) *T { return &v }

func TestFolderName(t *testing.T) {
	year := 2022
	s := store.Series{ID: 140960, TitleRomaji: "SPY×FAMILY", TitleEnglish: "SPY x FAMILY", SeasonYear: &year}
	tests := []struct{ tmpl, want string }{
		{"{title_romaji}", "SPY×FAMILY"},
		{"{title_english} ({year})", "SPY x FAMILY (2022)"},
		{"{title} [{id}]", "SPY×FAMILY [140960]"},
		{"{title_native}", "140960"},
		{"{title_native} ({year})", "(2022)"},
		{"Re:Zero / {id}?", "Re Zero 140960"},
		{"Title...", "Title"},
		{"..", "140960"},
	}
	for _, tt := range tests {
		if got := FolderName(tt.tmpl, s); got != tt.want {
			t.Errorf("FolderName(%q) = %q, want %q", tt.tmpl, got, tt.want)
		}
	}
}

func TestClassifyFolder(t *testing.T) {
	tests := []struct {
		name   string
		kind   folderKind
		season int
		typ    release.Type
	}{
		{"Season 2", folderSeason, 2, release.TypeTV},
		{"season.02", folderSeason, 2, release.TypeTV},
		{"S03", folderSeason, 3, release.TypeTV},
		{"2nd Season", folderSeason, 2, release.TypeTV},
		{"Season 0", folderSpecial, 0, release.TypeSpecial},
		{"S00", folderSpecial, 0, release.TypeSpecial},
		{"Specials", folderSpecial, 0, release.TypeSpecial},
		{"OVAs", folderSpecial, 0, release.TypeOVA},
		{"Movies", folderSpecial, 0, release.TypeMovie},
		{"Extras", folderExtras, 0, release.TypeTV},
		{"NCOP", folderExtras, 0, release.TypeTV},
		{"[Judas] Show S2 (01-12)", folderOther, 0, release.TypeTV},
		{"Show", folderOther, 0, release.TypeTV},
	}
	for _, tt := range tests {
		k, s, typ := classifyFolder(tt.name)
		if k != tt.kind || s != tt.season || typ != tt.typ {
			t.Errorf("classifyFolder(%q) = %v %d %v, want %v %d %v", tt.name, k, s, typ, tt.kind, tt.season, tt.typ)
		}
	}
}

func TestParseFileLayoutGroup(t *testing.T) {
	for name, want := range map[string]string{
		"Show - S01E13 [SubsPlease][1080p].mkv":    "SubsPlease",
		"Show - S01E01-E02 [Erai-raws].mkv":        "Erai-raws",
		"Show - S01E01 [1080p].mkv":                "",
		"Show - S01E01.mkv":                        "",
		"[SubsPlease] Show - 01 (1080p).mkv":       "SubsPlease",
		"[Group] Show - S01E01 [Other][1080p].mkv": "Group",
	} {
		if info, _ := parseFile(name); info.Group != want {
			t.Errorf("%s: group %q, want %q", name, info.Group, want)
		}
	}
}

func TestParseFile(t *testing.T) {
	tests := []struct {
		name     string
		title    string
		eps      []float64
		typ      release.Type
		version  int
		extra    bool
		batch    bool
		noEpisod bool
	}{
		{name: "01.mkv", eps: []float64{1, 1}, version: 1},
		{name: "012v2.mkv", eps: []float64{12, 12}, version: 2},
		{name: "12.5.mkv", eps: []float64{12.5, 12.5}, typ: release.TypeSpecial, version: 1},
		{name: "Episode 05.mkv", eps: []float64{5, 5}, version: 1},
		{name: "SP01.mkv", eps: []float64{1, 1}, typ: release.TypeSpecial, version: 1},
		{name: "Show - SP2.mkv", title: "Show", eps: []float64{2, 2}, typ: release.TypeSpecial, version: 1},
		{name: "Show - OVA 01.mkv", title: "Show", eps: []float64{1, 1}, typ: release.TypeOVA, version: 1},
		{name: "Show - 01-02.mkv", title: "Show", eps: []float64{1, 2}, version: 1, batch: true},
		{name: "Show S2.mkv", title: "Show", version: 1, noEpisod: true},
		{name: "NCOP1.mkv", extra: true},
		{name: "[Group] Show - NCED.mkv", extra: true},
		{name: "Menu.mkv", extra: true},
	}
	for _, tt := range tests {
		info, extra := parseFile(tt.name)
		if extra != tt.extra {
			t.Errorf("%s: extra = %v", tt.name, extra)
			continue
		}
		if tt.extra {
			continue
		}
		if info.Title != tt.title || info.Type != tt.typ || info.Version != tt.version || info.IsBatch != tt.batch {
			t.Errorf("%s: title %q type %v version %d batch %v", tt.name, info.Title, info.Type, info.Version, info.IsBatch)
		}
		switch {
		case tt.noEpisod && info.Episodes != nil:
			t.Errorf("%s: episodes %v", tt.name, info.Episodes)
		case !tt.noEpisod && (info.Episodes == nil || info.Episodes.First != tt.eps[0] || info.Episodes.Last != tt.eps[1]):
			t.Errorf("%s: episodes %v, want %v", tt.name, info.Episodes, tt.eps)
		}
	}
}

func TestSkipRules(t *testing.T) {
	for _, n := range []string{".DS_Store", "x.mkv.!qB", "x.mkv.part", ".hidden.mkv"} {
		if !skipFile(n) {
			t.Errorf("skipFile(%q) = false", n)
		}
	}
	for _, n := range []string{".git", "@eaDir", "$RECYCLE.BIN"} {
		if !skipDir(n) {
			t.Errorf("skipDir(%q) = false", n)
		}
	}
	if skipFile("Show - 01.mkv") || skipDir("Show") {
		t.Error("regular names skipped")
	}
}

func TestFormatRanges(t *testing.T) {
	if got := FormatRanges([]int{1, 2, 3, 5, 7, 8}); got != "1-3, 5, 7-8" {
		t.Errorf("got %q", got)
	}
	if got := FormatRanges(nil); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestFileOverridesApplyOnNextScan(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "batch")
	st, sc := newFixture(t, root)
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	unk := rep.Unknown()
	if len(unk) < 3 {
		t.Fatalf("%d unknown files", len(unk))
	}
	ep, extra, ign := unk[0].Path, unk[1].Path, unk[2].Path
	for _, o := range []store.FileOverride{
		{Path: ep, Kind: store.OverrideEpisode, SeriesID: 101921, EpFrom: 3, EpTo: 3},
		{Path: extra, Kind: store.OverrideExtra},
		{Path: ign, Kind: store.OverrideIgnore},
	} {
		if err := st.SetFileOverride(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	byPath := func(rep *Report) map[string]store.LocalFile {
		m := map[string]store.LocalFile{}
		for _, f := range rep.Files {
			m[f.Path] = f
		}
		return m
	}
	rep, err = newScanner(t, st, root).Scan(ctx, false) // incremental: no full scan
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(rep)
	if f := m[ep]; f.Status != store.FilePresent || f.SeriesID == nil || *f.SeriesID != 101921 || *f.EpFrom != 3 || f.Reason != "assigned by hand" {
		t.Errorf("episode override: %+v", f)
	}
	if f := m[extra]; f.Status != store.FileIgnored || f.Reason != "kept as an extra by hand" {
		t.Errorf("extra override: %+v", f)
	}
	if f := m[ign]; f.Status != store.FileIgnored || f.Reason != "ignored by hand" {
		t.Errorf("ignore override: %+v", f)
	}
	for _, p := range []string{ep, extra, ign} {
		if err := st.DeleteFileOverride(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	rep, err = newScanner(t, st, root).Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	m = byPath(rep)
	for _, p := range []string{ep, extra, ign} {
		if m[p].Status != store.FileUnknown {
			t.Errorf("%s after deleting its override: %+v", p, m[p])
		}
	}
}

// An override set on a file an earlier scan already placed is applied by the next incremental
// scan, kept while it is unchanged, and applied again when it changes.
func TestFileOverrideOnPlacedFile(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "flat")
	st, sc := newFixture(t, root)
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	const lbc, ep3, ep12 = int64(98444), "Laid-Back Camp/03.mkv", "Laid-Back Camp/12.mkv"
	scan := func(wantRescanned int) *Report {
		t.Helper()
		rep, err := newScanner(t, st, root).Scan(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Rescanned != wantRescanned {
			t.Fatalf("rescanned %d, want %d", rep.Rescanned, wantRescanned)
		}
		return rep
	}
	set := func(o store.FileOverride) {
		t.Helper()
		if err := st.SetFileOverride(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if f, _ := fileByPath(&Report{Files: mustFiles(t, st)}, ep3); f.Status != store.FilePresent {
		t.Fatalf("%s before the override: %+v", ep3, f)
	}

	set(store.FileOverride{Path: ep3, Kind: store.OverrideIgnore})
	set(store.FileOverride{Path: ep12, Kind: store.OverrideEpisode, SeriesID: lbc, EpFrom: 20, EpTo: 20})
	rep := scan(2)
	if f, _ := fileByPath(rep, ep3); f.Status != store.FileIgnored || f.Reason != "ignored by hand" {
		t.Errorf("ignore on a present file: %+v", f)
	}
	if f, _ := fileByPath(rep, ep12); f.Status != store.FilePresent || f.EpFrom == nil || *f.EpFrom != 20 {
		t.Errorf("episode override on a present file: %+v", f)
	}
	scan(0) // unchanged override: the stored rows are kept

	set(store.FileOverride{Path: ep12, Kind: store.OverrideEpisode, SeriesID: lbc, EpFrom: 21, EpTo: 21})
	if f, _ := fileByPath(scan(1), ep12); f.EpFrom == nil || *f.EpFrom != 21 {
		t.Errorf("changed override: %+v", f)
	}
}

func mustFiles(t *testing.T, st *store.Store) []store.LocalFile {
	t.Helper()
	files, err := st.ListLocalFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// An episode override whose series is not in the catalog is ignored: the file is identified
// as if it had none.
func TestFileOverrideOfMissingSeriesIsIgnored(t *testing.T) {
	ctx := context.Background()
	st, sc := newFixture(t, copyLayout(t, "flat"))
	run, err := sc.begin(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	const p = "Laid-Back Camp/03.mkv"
	run.overrides = map[string]store.FileOverride{p: {Path: p, Kind: store.OverrideEpisode, SeriesID: 4242, EpFrom: 3, EpTo: 3}}
	run.file(p, "03.mkv", folderCtx{series: 98444, conf: 1})
	if f := run.outFiles[p]; f.Method == overrideMethod || f.Reason == "assigned by hand" {
		t.Errorf("override of a missing series applied: %+v", f)
	}
	_ = st
}
