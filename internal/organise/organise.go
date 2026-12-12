// SPDX-License-Identifier: GPL-3.0-or-later

// Package organise gives the files of a finished download clean, consistent names in the
// series folder (docs/DESIGN.md §4.2.6).
//
// A download keeps its release name in the torrent; organising adds a second name made from
// a template ("Title - S01E05 [Group][1080p].mkv") by hard link (seeding continues from the
// original, no extra space), copy, or move. It never overwrites a file: a name that is taken
// by another file is reported and left alone. Copies are written under a temporary name and
// renamed into place, so a reader never sees half a file.
package organise

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Mode says how an organised name is made.
type Mode string

// Modes.
const (
	Off      Mode = "off"
	Hardlink Mode = "hardlink" // a second name for the same data; seeding continues
	Copy     Mode = "copy"     // a second copy of the data
	Move     Mode = "move"     // the file is renamed; the torrent loses it
)

// ParseMode validates a configured mode; the empty string is Off.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case "", Off:
		return Off, nil
	case Hardlink, Copy, Move:
		return m, nil
	}
	return Off, fmt.Errorf("%q is not \"off\", \"hardlink\", \"copy\" or \"move\"", s)
}

// Errors reported per file.
var (
	// ErrCrossDevice means a hard link was impossible because the source and the series
	// folder are on different file systems (or mounts).
	ErrCrossDevice = errors.New("source and destination are on different file systems")
	// ErrExists means the target name belongs to a different file; nothing was touched.
	ErrExists = errors.New("target name is taken by a different file")
)

// Action is what happened to one file.
type Action string

// Actions.
const (
	Linked  Action = "linked"
	Copied  Action = "copied"
	Moved   Action = "moved"
	Present Action = "present" // the target already is this file (an earlier pass)
	Skipped Action = "skipped" // left alone, see Result.Note / Err
	Failed  Action = "failed"
)

// Result is the outcome for one file.
type Result struct {
	Src, Dst string
	Action   Action
	Note     string
	Err      error
}

// Options configure an Organiser.
type Options struct {
	Mode     Mode
	Template *Template
	// VideoExtensions are the files considered, without the dot, any case.
	VideoExtensions []string
	// CopyAcrossDevices makes mode hardlink copy a file when a link is impossible because
	// the source is on another file system (a separate download folder), instead of failing.
	CopyAcrossDevices bool
}

// Organiser organises downloads. It is safe for concurrent use.
type Organiser struct {
	mode  Mode
	tmpl  *Template
	copyX bool
	exts  map[string]bool

	// Replaceable in tests.
	link   func(oldname, newname string) error
	rename func(oldname, newname string) error
}

// New returns an Organiser; it does nothing when the mode is Off or the template is nil.
func New(opts Options) *Organiser {
	exts := map[string]bool{}
	for _, e := range opts.VideoExtensions {
		exts["."+strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}
	return &Organiser{mode: opts.Mode, tmpl: opts.Template, copyX: opts.CopyAcrossDevices, exts: exts, link: os.Link, rename: os.Rename}
}

// Mode returns the configured mode.
func (o *Organiser) Mode() Mode {
	if o == nil || o.tmpl == nil {
		return Off
	}
	return o.mode
}

// Job is one finished download.
type Job struct {
	// Content is the downloaded file or folder (a local path).
	Content string
	// Dir is the folder the organised names go in (the series folder).
	Dir string
	// Series supplies the series fields of the template (title, year).
	Series Fields
}

// Run organises every episode file under job.Content. It returns one result per video
// file; an error is returned only when the content cannot be read or the context ends.
func (o *Organiser) Run(ctx context.Context, job Job) ([]Result, error) {
	if o.Mode() == Off {
		return nil, nil
	}
	files, err := o.episodeFiles(job.Content)
	if err != nil {
		return nil, err
	}
	var out []Result
	for _, src := range files {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out = append(out, o.one(src, job))
	}
	return out, nil
}

// episodeFiles lists the video files of the content, in name order.
func (o *Organiser) episodeFiles(content string) ([]string, error) {
	st, err := os.Stat(content)
	if err != nil {
		return nil, fmt.Errorf("organise: %w", err)
	}
	if !st.IsDir() {
		if o.isVideo(content) {
			return []string{content}, nil
		}
		return nil, nil
	}
	var files []string
	err = filepath.WalkDir(content, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != content && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && o.isVideo(p) {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("organise: %w", err)
	}
	sort.Strings(files)
	return files, nil
}

func (o *Organiser) isVideo(p string) bool {
	name := filepath.Base(p)
	return !strings.HasPrefix(name, ".") && o.exts[strings.ToLower(filepath.Ext(name))]
}

// one organises a single file.
func (o *Organiser) one(src string, job Job) Result {
	res := Result{Src: src}
	info := release.Parse(filepath.Base(src))
	switch {
	case info.Episodes == nil:
		res.Action, res.Note = Skipped, "no episode number in the name"
		return res
	case info.Type != release.TypeTV:
		res.Action, res.Note = Skipped, "not a regular episode ("+info.Type.String()+")"
		return res
	}
	f := job.Series
	f.Season = max(info.Season, 1)
	f.EpFrom, f.EpTo = info.Episodes.First, info.Episodes.Last
	f.Group, f.Resolution, f.Version = info.Group, info.Resolution, info.Version
	f.Ext = filepath.Ext(src)
	if f.Title == "" {
		f.Title = firstNonEmpty(f.TitleRomaji, f.TitleEnglish)
	}
	res.Dst = filepath.Join(job.Dir, o.tmpl.Render(f))

	if same, err := sameFile(src, res.Dst); err != nil {
		res.Action, res.Err = Failed, err
		return res
	} else if same {
		res.Action = Present
		return res
	}
	if _, err := os.Lstat(res.Dst); err == nil {
		res.Action, res.Err = Skipped, ErrExists
		return res
	} else if !errors.Is(err, fs.ErrNotExist) {
		res.Action, res.Err = Failed, err
		return res
	}

	switch o.mode {
	case Hardlink:
		res.Action, res.Err = Linked, o.hardlink(src, res.Dst)
		if o.copyX && errors.Is(res.Err, ErrCrossDevice) {
			res.Action, res.Err = Copied, o.copyFile(src, res.Dst)
			res.Note = "different file systems: copied instead of linked"
		}
	case Copy:
		res.Action, res.Err = Copied, o.copyFile(src, res.Dst)
	case Move:
		res.Action, res.Err = Moved, o.move(src, res.Dst)
	default:
		// Off: nothing to do.
	}
	if res.Err != nil {
		if errors.Is(res.Err, ErrExists) {
			res.Action = Skipped
		} else {
			res.Action = Failed
		}
	}
	return res
}

func (o *Organiser) hardlink(src, dst string) error {
	// Link fails with EEXIST rather than replacing, so this is atomic and never overwrites.
	err := o.link(src, dst)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return ErrExists
	case errors.Is(err, syscall.EXDEV):
		return fmt.Errorf("hardlink %s: %w; the download folder and the library must be on the same file system and mount (or use mode \"copy\")", filepath.Base(dst), ErrCrossDevice)
	}
	return fmt.Errorf("hardlink %s: %w (the file system may not support hard links; use mode \"copy\")", filepath.Base(dst), err)
}

func (o *Organiser) move(src, dst string) error {
	err := o.rename(src, dst)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("move %s: %w", filepath.Base(src), err)
	}
	// Another file system: copy under a temporary name, rename it into place, drop the source.
	if err := o.copyFile(src, dst); err != nil {
		return err
	}
	if err := os.Remove(src); err != nil {
		return fmt.Errorf("move %s: copied, but cannot remove the source: %w", filepath.Base(src), err)
	}
	return nil
}

// copyFile copies src to a temporary file next to dst and renames it into place.
func (o *Organiser) copyFile(src, dst string) (err error) {
	in, err := os.Open(src) //nolint:gosec // G304: source is a library or download file found by the scan
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	defer func() { _ = in.Close() }()
	st, err := in.Stat()
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	// A leading dot and the .tmp suffix keep the scanner and media servers away from it.
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".mimamori.tmp")
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // G302: library media is shared with the media server (DEPLOY.md, UMask=0002)
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	if err = out.Sync(); err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	if err = out.Close(); err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	_ = os.Chtimes(tmp, st.ModTime(), st.ModTime())
	// Rename replaces silently, so look again right before it.
	if _, serr := os.Lstat(dst); serr == nil {
		err = ErrExists
		return err
	}
	if err = os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
	}
	return nil
}

// sameFile reports whether dst exists and is the same file as src (the same inode).
func sameFile(src, dst string) (bool, error) {
	d, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	return os.SameFile(s, d), nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
