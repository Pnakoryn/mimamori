// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Errors of Archive, for errors.Is.
var (
	// ErrNoFolder: the series has no folder in the library (none recorded, or it does not
	// exist).
	ErrNoFolder = errors.New("library: the series has no folder")
	// ErrAlreadyArchived: the series was archived before; it is never archived again.
	ErrAlreadyArchived = errors.New("library: the series is already archived")
	// ErrFolderShared: another series that is not completed uses the folder (or a folder
	// inside it).
	ErrFolderShared = errors.New("library: the folder is shared")
	// ErrArchiveConflict: a file is already in the archive with another size. Nothing was
	// moved or deleted.
	ErrArchiveConflict = errors.New("library: archive conflict")
)

// partSuffix is appended to a file while it is copied into the archive.
const partSuffix = ".mimamori-part"

// rename is os.Rename; tests replace it to force the copy path (a cross-device move).
var rename = os.Rename

// ArchiveResult is what Archive did (or, with DryRun, would do).
type ArchiveResult struct {
	// From is the series folder in the library, To its place in the archive.
	From, To string
	// Files is the number of regular files under From.
	Files  int
	DryRun bool
}

// archiveFile is one regular file of the series folder.
type archiveFile struct {
	rel      string // relative to From, OS separators
	src, dst string
	size     int64
}

// Archive moves the folder of a series from libRoot to archiveRoot, at the same path
// relative to the root. completed tells which series are completed: every other
// series whose folder is the same folder or one inside it must be, else ErrFolderShared;
// when they all are, they are archived with it (their folders move along). A series that
// owns files under the folder (local_files) must be completed as well; its files move, but
// it is not marked archived.
//
// Every file is checked first: one already in the archive with the same size counts as
// done, one with another size stops everything (ErrArchiveConflict). Then each file is
// renamed, or across file systems copied to <dest>.mimamori-part, synced, size-checked and
// renamed into place. A failure up to here leaves the library untouched and the series
// unarchived; the files already in the archive count as done on the next attempt.
//
// Once every file arrived, the records are committed: the series' local_files rows (and
// those of files that were under the folder) are deleted and the series is marked archived.
// Only then comes the best-effort cleanup: the library copies are deleted and the empty
// directories removed bottom-up, up to and including the series folder and its parents that
// are left empty (a show folder whose last season left), and the library_folders rows of the
// removed directories are deleted. Failures in the cleanup are only logged; they do not
// undo the archive. With dryRun nothing is touched.
func Archive(ctx context.Context, st *store.Store, libRoot, archiveRoot string, seriesID int64,
	completed func(seriesID int64) bool, dryRun bool, now time.Time) (ArchiveResult, error) {
	if libRoot == "" || archiveRoot == "" {
		return ArchiveResult{}, errors.New("library: archive: library_root and archive_root must be set")
	}
	libRoot, archiveRoot = filepath.Clean(libRoot), filepath.Clean(archiveRoot)
	if !filepath.IsAbs(libRoot) || !filepath.IsAbs(archiveRoot) {
		return ArchiveResult{}, errors.New("library: archive: library_root and archive_root must be absolute")
	}
	if within(libRoot, archiveRoot) || within(archiveRoot, libRoot) {
		return ArchiveResult{}, fmt.Errorf("library: archive: %s and %s must not contain each other", libRoot, archiveRoot)
	}
	s, err := st.GetSeries(ctx, seriesID)
	if err != nil {
		return ArchiveResult{}, fmt.Errorf("library: archive: %w", err)
	}
	if s.ArchivedAt != nil {
		return ArchiveResult{}, ErrAlreadyArchived
	}
	sc := &Scanner{root: libRoot}
	if s.FolderPath == nil {
		return ArchiveResult{}, ErrNoFolder
	}
	rel, ok := sc.rel(*s.FolderPath)
	if !ok {
		return ArchiveResult{}, fmt.Errorf("library: archive: folder %q of series %d is not inside the library root", *s.FolderPath, seriesID)
	}
	rel = path.Clean(rel)
	res := ArchiveResult{
		From:   filepath.Join(libRoot, filepath.FromSlash(rel)),
		To:     filepath.Join(archiveRoot, filepath.FromSlash(rel)),
		DryRun: dryRun,
	}
	// Lstat: WalkDir does not descend into a symlinked root, so a symlinked series folder
	// would archive zero files and drop the series' records.
	if fi, err := os.Lstat(res.From); err != nil || !fi.IsDir() {
		return res, fmt.Errorf("%w: %s is not a directory (or is a symlink)", ErrNoFolder, res.From)
	}

	// The other series in the folder.
	all, err := st.ListSeries(ctx)
	if err != nil {
		return res, fmt.Errorf("library: archive: %w", err)
	}
	var along []store.Series // the other series archived with this one
	var waiting []string
	seen := map[int64]bool{} // series already in waiting
	for _, o := range all {
		if o.ID == seriesID || o.FolderPath == nil || o.ArchivedAt != nil {
			continue
		}
		orel, ok := sc.rel(*o.FolderPath)
		if !ok || !relWithin(rel, path.Clean(orel)) {
			continue
		}
		if completed == nil || !completed(o.ID) {
			seen[o.ID] = true
			waiting = append(waiting, o.Title())
			continue
		}
		along = append(along, o)
	}
	// Series whose files sit under the folder (their own folder is elsewhere): the files move
	// with it, so each such series must be completed too, else the ledger would record its
	// episodes as removed by the user.
	byID := make(map[int64]store.Series, len(all))
	for _, o := range all {
		byID[o.ID] = o
	}
	lfs, err := st.ListLocalFiles(ctx)
	if err != nil {
		return res, fmt.Errorf("library: archive: %w", err)
	}
	for _, lf := range lfs {
		if lf.SeriesID == nil || *lf.SeriesID == seriesID || !relWithin(rel, lf.Path) {
			continue
		}
		o, ok := byID[*lf.SeriesID]
		if !ok || o.ArchivedAt != nil || slices.ContainsFunc(along, func(a store.Series) bool { return a.ID == o.ID }) {
			continue
		}
		if (completed == nil || !completed(o.ID)) && !seen[o.ID] {
			seen[o.ID] = true
			waiting = append(waiting, o.Title())
		}
	}
	if len(waiting) > 0 {
		return res, fmt.Errorf("%w: the folder also holds %s", ErrFolderShared, strings.Join(waiting, ", "))
	}

	files, err := archiveFiles(res.From, res.To)
	if err != nil {
		return res, fmt.Errorf("library: archive: %w", err)
	}
	res.Files = len(files)
	if dryRun {
		return res, nil
	}

	// Check pass: nothing moves while a file in the archive could conflict.
	for _, f := range files {
		di, err := os.Lstat(f.dst)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return res, fmt.Errorf("library: archive: %w", err)
		case !di.Mode().IsRegular():
			return res, fmt.Errorf("%w: %s exists in the archive and is not a regular file", ErrArchiveConflict, f.dst)
		case di.Size() != f.size:
			return res, fmt.Errorf("%w: %s exists in the archive with %d bytes, the library file has %d",
				ErrArchiveConflict, f.dst, di.Size(), f.size)
		}
	}

	// Move pass. leftovers are library files that still have to be deleted (copied, or
	// already in the archive).
	var leftovers []string
	var renamed []archiveFile
	// undo puts the files renamed so far back: a failure must leave the library as it was,
	// else a scan before the retry records them as removed by the user.
	undo := func() {
		for _, f := range renamed {
			if err := rename(f.dst, f.src); err != nil {
				slog.Warn("archive: undo rename failed", "from", f.dst, "to", f.src, "err", err)
			}
		}
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			undo()
			return res, err
		}
		moved, err := archiveOne(ctx, f)
		if err != nil {
			undo()
			return res, fmt.Errorf("library: archive %s: %w", f.rel, err)
		}
		if moved {
			renamed = append(renamed, f)
		} else {
			leftovers = append(leftovers, f.src)
		}
	}

	// Records come first: the library is only emptied once they are committed, else a failed
	// transaction leaves an empty folder whose episodes a scan records as removed by the user.
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		ids := []int64{seriesID}
		for _, o := range along {
			ids = append(ids, o.ID)
		}
		for _, id := range ids {
			lfs, err := tx.ListLocalFilesBySeries(ctx, id)
			if err != nil {
				return err
			}
			for _, lf := range lfs {
				if err := tx.DeleteLocalFile(ctx, lf.Path); err != nil {
					return err
				}
			}
		}
		for _, f := range files { // rows of other series' files that were in the folder
			if err := tx.DeleteLocalFile(ctx, path.Join(rel, filepath.ToSlash(f.rel))); err != nil {
				return err
			}
		}
		if err := tx.SetSeriesArchived(ctx, seriesID, res.To, now); err != nil {
			return err
		}
		for _, o := range along {
			orel, _ := sc.rel(*o.FolderPath)
			to := filepath.Join(archiveRoot, filepath.FromSlash(path.Clean(orel)))
			if err := tx.SetSeriesArchived(ctx, o.ID, to, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		undo()
		return res, fmt.Errorf("library: archive: %w", err)
	}

	// Every file arrived and the records are committed: delete the library copies and the
	// empty directories. The archive is done, so failures here are only logged.
	for _, p := range leftovers {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("archive: library copy not deleted", "path", p, "err", err)
		}
	}
	removed := removeEmptyDirs(libRoot, res.From)
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		folders, err := tx.ListLibraryFolders(ctx)
		if err != nil {
			return err
		}
		for _, lf := range folders {
			abs := filepath.Join(libRoot, filepath.FromSlash(lf.Path))
			if slices.Contains(removed, abs) {
				if err := tx.DeleteLibraryFolder(ctx, lf.Path); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("archive: library folder rows not deleted", "err", err)
	}
	return res, nil
}

// archiveFiles lists the regular files under from with their place under to.
func archiveFiles(from, to string) ([]archiveFile, error) {
	var out []archiveFile
	err := filepath.WalkDir(from, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !de.Type().IsRegular() {
			return nil
		}
		fi, err := de.Info()
		if err != nil {
			return err
		}
		r, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		out = append(out, archiveFile{rel: r, src: p, dst: filepath.Join(to, r), size: fi.Size()})
		return nil
	})
	return out, err
}

// archiveOne puts one file into the archive. moved reports whether the library file is gone
// (renamed); otherwise it is still there and is deleted once every file arrived.
func archiveOne(ctx context.Context, f archiveFile) (moved bool, err error) {
	if err := os.MkdirAll(filepath.Dir(f.dst), 0o775); err != nil { //nolint:gosec // G301: archive folders are shared with the media server like the library (DEPLOY.md, UMask=0002)
		return false, err
	}
	if di, err := os.Lstat(f.dst); err == nil {
		if di.Mode().IsRegular() && di.Size() == f.size {
			return false, nil // arrived on an earlier attempt
		}
		return false, fmt.Errorf("%w: %s exists in the archive with %d bytes, the library file has %d",
			ErrArchiveConflict, f.dst, di.Size(), f.size)
	}
	err = rename(f.src, f.dst)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return false, err
	}
	return false, copyToArchive(ctx, f)
}

// copyToArchive copies f to <dst>.mimamori-part, syncs it, checks the size and renames it
// into place. On any failure the part file is removed.
func copyToArchive(ctx context.Context, f archiveFile) (err error) {
	in, err := os.Open(f.src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	si, err := in.Stat()
	if err != nil {
		return err
	}
	part := f.dst + partSuffix
	out, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, si.Mode().Perm()) //nolint:gosec // G302: keeps the library file's mode (media shared with the media server)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(part)
		}
	}()
	n, err := io.Copy(out, archiveReader{ctx, in})
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if pi, serr := os.Stat(part); serr != nil || n != si.Size() || pi.Size() != si.Size() {
		err = fmt.Errorf("copy: size mismatch (library %d bytes, copied %d)", si.Size(), n)
		return err
	}
	_ = os.Chtimes(part, si.ModTime(), si.ModTime())
	if err = os.Rename(part, f.dst); err != nil {
		return err
	}
	return nil
}

type archiveReader struct {
	ctx context.Context
	r   io.Reader
}

func (c archiveReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// removeEmptyDirs removes the empty directories under from bottom-up, from itself, and then
// its parents below root that are left empty. It returns the removed directories; one that
// is not empty stays and is logged.
func removeEmptyDirs(root, from string) []string {
	var dirs []string
	_ = filepath.WalkDir(from, func(p string, de fs.DirEntry, err error) error {
		if err == nil && de.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	var removed []string
	for i := len(dirs) - 1; i >= 0; i-- { // WalkDir is lexical: children come after parents
		if err := os.Remove(dirs[i]); err != nil {
			slog.Warn("archive: directory not removed", "dir", dirs[i], "err", err)
			continue
		}
		removed = append(removed, dirs[i])
	}
	if !slices.Contains(removed, from) {
		return removed
	}
	for p := filepath.Dir(from); p != root && within(root, p); p = filepath.Dir(p) {
		if entries, err := os.ReadDir(p); err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(p); err != nil {
			slog.Warn("archive: directory not removed", "dir", p, "err", err)
			break
		}
		removed = append(removed, p)
	}
	return removed
}

// within reports whether p is root or inside it (OS paths, both clean and absolute).
func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// relWithin reports whether the slash path p is dir or inside it.
func relWithin(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}
