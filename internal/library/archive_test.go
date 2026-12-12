// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	frieren   = int64(154587)
	frieren2  = int64(182255)
	archiveAt = 1795000000
)

var archiveNow = time.Unix(archiveAt, 0).UTC()

func allCompleted(int64) bool  { return true }
func noneCompleted(int64) bool { return false }

// archiveEnv is a library root and an archive root with a store over the library.
func archiveEnv(t *testing.T) (lib, arch string, st *store.Store) {
	t.Helper()
	lib, arch = t.TempDir(), t.TempDir()
	st, _ = newFixture(t, lib)
	return lib, arch, st
}

func mapFolder(t *testing.T, st *store.Store, lib string, id int64, dir string) {
	t.Helper()
	if err := MapFolder(context.Background(), st, lib, id, dir); err != nil {
		t.Fatal(err)
	}
}

// tree lists the regular files under root (slash paths) with their contents.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(r)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func notArchived(t *testing.T, st *store.Store, id int64) {
	t.Helper()
	s, err := st.GetSeries(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if s.ArchivedAt != nil || s.ArchivePath != nil {
		t.Errorf("series %d archived: %v %v", id, s.ArchivedAt, s.ArchivePath)
	}
}

var bocchiFolder = map[string]string{
	"Bocchi the Rock!/ep01.mkv":      "episode one",
	"Bocchi the Rock!/ep02.mkv":      "episode two!",
	"Bocchi the Rock!/Subs/ep01.ass": "subs",
	"Bocchi the Rock!/poster.jpg":    "jpeg",
}

func seedBocchi(t *testing.T, st *store.Store, lib string) {
	t.Helper()
	for rel, data := range bocchiFolder {
		touch(t, lib, rel, data)
	}
	mapFolder(t, st, lib, bocchi, "Bocchi the Rock!")
	id := bocchi
	for i, p := range []string{"Bocchi the Rock!/ep01.mkv", "Bocchi the Rock!/ep02.mkv"} {
		ep := float64(i + 1)
		if err := st.UpsertLocalFile(context.Background(), store.LocalFile{Path: p, SeriesID: &id, EpFrom: &ep, EpTo: &ep,
			Status: store.FilePresent}); err != nil {
			t.Fatal(err)
		}
	}
}

func checkArchived(t *testing.T, st *store.Store, lib, arch string, res ArchiveResult) {
	t.Helper()
	ctx := context.Background()
	if want := filepath.Join(lib, "Bocchi the Rock!"); res.From != want {
		t.Errorf("From %q, want %q", res.From, want)
	}
	if want := filepath.Join(arch, "Bocchi the Rock!"); res.To != want {
		t.Errorf("To %q, want %q", res.To, want)
	}
	if res.Files != 4 || res.DryRun {
		t.Errorf("result %+v", res)
	}
	got := tree(t, arch)
	if len(got) != len(bocchiFolder) {
		t.Errorf("archive holds %v", got)
	}
	for rel, data := range bocchiFolder {
		if got[rel] != data {
			t.Errorf("archive %s = %q, want %q", rel, got[rel], data)
		}
	}
	if exists(res.From) {
		t.Errorf("library folder %s still there: %v", res.From, tree(t, lib))
	}
	if lfs, err := st.ListLocalFilesBySeries(ctx, bocchi); err != nil || len(lfs) != 0 {
		t.Errorf("local files %v (%v)", lfs, err)
	}
	s, err := st.GetSeries(ctx, bocchi)
	if err != nil {
		t.Fatal(err)
	}
	if s.ArchivedAt == nil || !s.ArchivedAt.Equal(archiveNow) || s.ArchivePath == nil || *s.ArchivePath != res.To {
		t.Errorf("series archived %v at %v", s.ArchivePath, s.ArchivedAt)
	}
}

func TestArchiveRename(t *testing.T) {
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	checkArchived(t, st, lib, arch, res)
	if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); !errors.Is(err, ErrAlreadyArchived) {
		t.Errorf("second archive: %v", err)
	}
}

func TestArchiveCopy(t *testing.T) {
	old := rename
	t.Cleanup(func() { rename = old })
	calls := 0
	rename = func(oldpath, newpath string) error {
		calls++
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
	}
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Errorf("rename called %d times", calls)
	}
	checkArchived(t, st, lib, arch, res)
	for rel := range tree(t, arch) {
		if strings.HasSuffix(rel, partSuffix) {
			t.Errorf("part file left: %s", rel)
		}
	}
}

func TestArchiveDestinationExists(t *testing.T) {
	ctx := context.Background()
	t.Run("same size", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		seedBocchi(t, st, lib)
		touch(t, arch, "Bocchi the Rock!/ep01.mkv", bocchiFolder["Bocchi the Rock!/ep01.mkv"])
		res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
		if err != nil {
			t.Fatal(err)
		}
		checkArchived(t, st, lib, arch, res)
	})
	t.Run("other size", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		seedBocchi(t, st, lib)
		touch(t, arch, "Bocchi the Rock!/ep02.mkv", "x")
		_, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
		if !errors.Is(err, ErrArchiveConflict) || !strings.Contains(err.Error(), "ep02.mkv") ||
			!strings.Contains(err.Error(), " 1 bytes") || !strings.Contains(err.Error(), " 12") {
			t.Fatalf("err %v", err)
		}
		got := tree(t, lib)
		for rel, data := range bocchiFolder {
			if got[rel] != data {
				t.Errorf("library %s = %q, want %q", rel, got[rel], data)
			}
		}
		if a := tree(t, arch); len(a) != 1 {
			t.Errorf("archive holds %v", a)
		}
		notArchived(t, st, bocchi)
		if lfs, _ := st.ListLocalFilesBySeries(ctx, bocchi); len(lfs) != 2 {
			t.Errorf("local files %v", lfs)
		}
	})
}

func TestArchiveCopyFailureKeepsLibrary(t *testing.T) {
	old := rename
	t.Cleanup(func() { rename = old })
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	// The archive cannot take ep02.mkv: a directory in the way of its part file.
	if err := os.MkdirAll(filepath.Join(arch, "Bocchi the Rock!", "ep02.mkv"+partSuffix, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	rename = func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
	}
	if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); err == nil {
		t.Fatal("no error")
	}
	got := tree(t, lib)
	for rel, data := range bocchiFolder {
		if got[rel] != data {
			t.Errorf("library %s = %q, want %q", rel, got[rel], data)
		}
	}
	notArchived(t, st, bocchi)
	// The obstacle is gone: the next attempt finishes, the files already copied count as done.
	if err := os.RemoveAll(filepath.Join(arch, "Bocchi the Rock!", "ep02.mkv"+partSuffix)); err != nil {
		t.Fatal(err)
	}
	res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	checkArchived(t, st, lib, arch, res)
}

func TestArchiveRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("no folder", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); !errors.Is(err, ErrNoFolder) {
			t.Errorf("err %v", err)
		}
		mapFolder(t, st, lib, bocchi, "Bocchi the Rock!") // recorded, but not on disk
		if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); !errors.Is(err, ErrNoFolder) {
			t.Errorf("missing directory: %v", err)
		}
	})
	t.Run("symlinked folder", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		target := t.TempDir()
		touch(t, target, "ep01.mkv", "x")
		if err := os.Symlink(target, filepath.Join(lib, "Bocchi the Rock!")); err != nil {
			t.Fatal(err)
		}
		mapFolder(t, st, lib, bocchi, "Bocchi the Rock!")
		if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); !errors.Is(err, ErrNoFolder) {
			t.Errorf("err %v", err)
		}
		notArchived(t, st, bocchi)
		if got := tree(t, target); got["ep01.mkv"] != "x" {
			t.Errorf("target changed: %v", got)
		}
		if a := tree(t, arch); len(a) != 0 {
			t.Errorf("archive holds %v", a)
		}
	})
	t.Run("already archived", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		seedBocchi(t, st, lib)
		if err := st.SetSeriesArchived(ctx, bocchi, "/elsewhere", archiveNow); err != nil {
			t.Fatal(err)
		}
		if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); !errors.Is(err, ErrAlreadyArchived) {
			t.Errorf("err %v", err)
		}
		if len(tree(t, lib)) != 4 {
			t.Errorf("library changed")
		}
	})
	t.Run("empty roots", func(t *testing.T) {
		lib, arch, st := archiveEnv(t)
		seedBocchi(t, st, lib)
		for _, roots := range [][2]string{{"", arch}, {lib, ""}} {
			if _, err := Archive(ctx, st, roots[0], roots[1], bocchi, allCompleted, false, archiveNow); err == nil {
				t.Errorf("roots %q: no error", roots)
			}
		}
		if len(tree(t, lib)) != 4 {
			t.Errorf("library changed")
		}
		notArchived(t, st, bocchi)
	})
}

func TestArchiveSharedFolder(t *testing.T) {
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	mapFolder(t, st, lib, frieren, "Bocchi the Rock!")
	_, err := Archive(ctx, st, lib, arch, bocchi, noneCompleted, false, archiveNow)
	if !errors.Is(err, ErrFolderShared) || !strings.Contains(err.Error(), "the folder also holds Sousou no Frieren") {
		t.Fatalf("err %v", err)
	}
	if len(tree(t, lib)) != 4 || len(tree(t, arch)) != 0 {
		t.Errorf("files moved: %v %v", tree(t, lib), tree(t, arch))
	}
	notArchived(t, st, bocchi)

	res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	checkArchived(t, st, lib, arch, res)
	s, err := st.GetSeries(ctx, frieren)
	if err != nil {
		t.Fatal(err)
	}
	if s.ArchivePath == nil || *s.ArchivePath != res.To {
		t.Errorf("frieren archive path %v", s.ArchivePath)
	}
}

// A file of another series inside the folder (its own folder is elsewhere) blocks the
// archive until that series is completed too; it is not marked archived.
func TestArchiveForeignFile(t *testing.T) {
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	const p = "Bocchi the Rock!/[SubsPlease] Sousou no Frieren - 03 (1080p).mkv"
	touch(t, lib, p, "frieren")
	id, ep := frieren, 3.0
	if err := st.UpsertLocalFile(ctx, store.LocalFile{Path: p, SeriesID: &id, EpFrom: &ep, EpTo: &ep,
		Status: store.FilePresent}); err != nil {
		t.Fatal(err)
	}
	onlyBocchi := func(id int64) bool { return id == bocchi }
	_, err := Archive(ctx, st, lib, arch, bocchi, onlyBocchi, false, archiveNow)
	if !errors.Is(err, ErrFolderShared) || !strings.Contains(err.Error(), "Sousou no Frieren") {
		t.Fatalf("err %v", err)
	}
	if len(tree(t, lib)) != 5 || len(tree(t, arch)) != 0 {
		t.Errorf("files moved: %v %v", tree(t, lib), tree(t, arch))
	}
	notArchived(t, st, bocchi)
	if lfs, _ := st.ListLocalFilesBySeries(ctx, frieren); len(lfs) != 1 {
		t.Errorf("frieren local files %v", lfs)
	}

	if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, arch); got[p] != "frieren" {
		t.Errorf("archive %v", got)
	}
	notArchived(t, st, frieren)
}

func TestArchiveDryRun(t *testing.T) {
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, true, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Files != 4 || res.From != filepath.Join(lib, "Bocchi the Rock!") || res.To != filepath.Join(arch, "Bocchi the Rock!") {
		t.Errorf("result %+v", res)
	}
	if len(tree(t, lib)) != 4 || exists(filepath.Join(arch, "Bocchi the Rock!")) {
		t.Errorf("files changed: %v %v", tree(t, lib), tree(t, arch))
	}
	notArchived(t, st, bocchi)
	if lfs, _ := st.ListLocalFilesBySeries(ctx, bocchi); len(lfs) != 2 {
		t.Errorf("local files %v", lfs)
	}
}

// The Jellyfin layout: seasons of one show folder are archived one by one; the show
// folder goes with its last season.
func TestArchiveSeasonFolders(t *testing.T) {
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	touch(t, lib, "Sousou no Frieren (2023)/Season 01/ep01.mkv", "s1")
	touch(t, lib, "Sousou no Frieren (2023)/Season 02/ep01.mkv", "s2")
	touch(t, lib, "Sousou no Frieren (2023)/Season 02/Subs/ep01.ass", "subs")
	mapFolder(t, st, lib, frieren, "Sousou no Frieren (2023)/Season 01")
	mapFolder(t, st, lib, frieren2, "Sousou no Frieren (2023)/Season 02")
	if err := st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Sousou no Frieren (2023)/Season 02",
		SeriesID: func() *int64 { id := frieren2; return &id }(), Method: store.FolderManual}); err != nil {
		t.Fatal(err)
	}

	res, err := Archive(ctx, st, lib, arch, frieren2, noneCompleted, false, archiveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(arch, "Sousou no Frieren (2023)", "Season 02"); res.To != want || res.Files != 2 {
		t.Errorf("result %+v, want To %s", res, want)
	}
	if got := tree(t, lib); len(got) != 1 || got["Sousou no Frieren (2023)/Season 01/ep01.mkv"] != "s1" {
		t.Errorf("library %v", got)
	}
	if got := tree(t, arch); len(got) != 2 || got["Sousou no Frieren (2023)/Season 02/Subs/ep01.ass"] != "subs" {
		t.Errorf("archive %v", got)
	}
	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folders {
		if f.Path == "Sousou no Frieren (2023)/Season 02" {
			t.Errorf("library folder row of the archived season kept")
		}
	}

	if _, err := Archive(ctx, st, lib, arch, frieren, noneCompleted, false, archiveNow); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(lib, "Sousou no Frieren (2023)")) {
		t.Errorf("show folder kept: %v", tree(t, lib))
	}
	if !exists(lib) {
		t.Fatal("library root removed")
	}
	if got := tree(t, arch); len(got) != 3 || got["Sousou no Frieren (2023)/Season 01/ep01.mkv"] != "s1" {
		t.Errorf("archive %v", got)
	}
}

// After Archive, the ledger moves the series' episodes to acquired_removed as archived, and
// the next scan raises no removal problem.
func TestArchiveLedger(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	arch := t.TempDir()
	for ep, r := range episodeStates(t, st) {
		if r.State != ledger.OnDisk {
			t.Fatalf("episode %d is %s before archiving", ep, r.State)
		}
	}
	mapFolder(t, st, root, bocchi, "Bocchi the Rock!")
	if _, err := Archive(ctx, st, root, arch, bocchi, allCompleted, false, archiveNow); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Held != 0 || len(rep.Problems) != 0 {
		t.Errorf("held %d problems %v", rep.Held, rep.Problems)
	}
	recs := episodeStates(t, st)
	if len(recs) != 6 {
		t.Errorf("ledger %v", recs)
	}
	for ep, r := range recs {
		if r.State != ledger.AcquiredRemoved || r.Reason != ledger.ReasonArchived {
			t.Errorf("episode %d: %s (%s)", ep, r.State, r.Reason)
		}
	}
	if ps, _ := LoadProblems(ctx, st); len(ps) != 0 {
		t.Errorf("problems %v", ps)
	}
}

// A rename that fails after some files were renamed puts those back: the library is as it
// was, so a scan before the retry does not record them as removed by the user.
func TestArchiveRenameFailureRestoresLibrary(t *testing.T) {
	old := rename
	t.Cleanup(func() { rename = old })
	ctx := context.Background()
	lib, arch, st := archiveEnv(t)
	seedBocchi(t, st, lib)
	calls := 0
	rename = func(oldpath, newpath string) error {
		calls++
		if calls == 3 {
			return errors.New("boom")
		}
		return old(oldpath, newpath)
	}
	if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); err == nil {
		t.Fatal("no error")
	}
	got := tree(t, lib)
	for rel, data := range bocchiFolder {
		if got[rel] != data {
			t.Errorf("library %s = %q, want %q", rel, got[rel], data)
		}
	}
	notArchived(t, st, bocchi)
}

// A records transaction that fails leaves the library as it was (the folder is only emptied
// after the commit), and a retry archives the series.
func TestArchiveRecordsFailureRestoresLibrary(t *testing.T) {
	for _, name := range []string{"rename", "copy"} {
		t.Run(name, func(t *testing.T) {
			old := rename
			t.Cleanup(func() { rename = old })
			if name == "copy" {
				rename = func(oldpath, newpath string) error {
					return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
				}
			}
			ctx := context.Background()
			lib, arch := t.TempDir(), t.TempDir()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, dbFile), seededDB, 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			seedBocchi(t, st, lib)
			before, err := st.ListLocalFilesBySeries(ctx, bocchi)
			if err != nil || len(before) != 2 {
				t.Fatalf("seeded rows %v (%v)", before, err)
			}

			db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, dbFile)+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER t BEFORE UPDATE OF archived_at ON series
				BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
				t.Fatal(err)
			}

			if _, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow); err == nil {
				t.Fatal("no error")
			}
			got := tree(t, lib)
			for rel, data := range bocchiFolder {
				if got[rel] != data {
					t.Errorf("library %s = %q, want %q", rel, got[rel], data)
				}
			}
			after, err := st.ListLocalFilesBySeries(ctx, bocchi)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Errorf("local files %v, want %v (%v)", after, before, err)
			}
			notArchived(t, st, bocchi)

			if _, err := db.ExecContext(ctx, `DROP TRIGGER t`); err != nil {
				t.Fatal(err)
			}
			res, err := Archive(ctx, st, lib, arch, bocchi, allCompleted, false, archiveNow)
			if err != nil {
				t.Fatal(err)
			}
			checkArchived(t, st, lib, arch, res)
		})
	}
}
