// SPDX-License-Identifier: GPL-3.0-or-later

package organise

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const srcName = "[SubsPlease] Bocchi the Rock! - 05 (1080p) [ABCD1234].mkv"
const wantName = "Bocchi the Rock! - S01E05 [SubsPlease][1080p].mkv"

func newOrg(t *testing.T, mode Mode) *Organiser {
	t.Helper()
	tmpl, err := ParseTemplate(DefaultTemplate)
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Mode: mode, Template: tmpl, VideoExtensions: []string{"mkv", "MP4"}})
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, o *Organiser, content, dir string) []Result {
	t.Helper()
	res, err := o.Run(context.Background(), Job{Content: content, Dir: dir, Series: Fields{TitleRomaji: "Bocchi the Rock!", Year: 2022}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestHardlinkKeepsOriginalAndSharesInode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "episode data")
	res := run(t, newOrg(t, Hardlink), src, dir)
	if len(res) != 1 || res[0].Action != Linked || res[0].Err != nil {
		t.Fatalf("results %+v", res)
	}
	dst := filepath.Join(dir, wantName)
	if res[0].Dst != dst {
		t.Errorf("dst %q", res[0].Dst)
	}
	a, _ := os.Stat(src)
	b, err := os.Stat(dst)
	if err != nil || !os.SameFile(a, b) {
		t.Fatalf("not the same file: %v", err)
	}
	// A second pass is a no-op, not an error.
	res = run(t, newOrg(t, Hardlink), src, dir)
	if res[0].Action != Present || res[0].Err != nil {
		t.Errorf("second pass %+v", res[0])
	}
}

func TestTorrentFolderIsWalked(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "[SubsPlease] Bocchi the Rock! (01-12)")
	for _, n := range []string{"01", "02"} {
		write(t, filepath.Join(folder, "[SubsPlease] Bocchi the Rock! - "+n+" (1080p).mkv"), "ep"+n)
	}
	write(t, filepath.Join(folder, "[SubsPlease] Bocchi the Rock! - 03 (1080p).nfo"), "not video")
	write(t, filepath.Join(folder, "Extras", "NCOP1.mkv"), "creditless")
	res := run(t, newOrg(t, Hardlink), folder, dir)
	linked := 0
	for _, r := range res {
		if r.Action == Linked {
			linked++
		}
	}
	if linked != 2 {
		t.Fatalf("results %+v", res)
	}
	for _, n := range []string{"E01", "E02"} {
		if !exists(filepath.Join(dir, "Bocchi the Rock! - S01"+n+" [SubsPlease][1080p].mkv")) {
			t.Errorf("missing %s", n)
		}
	}
	for _, r := range res {
		if strings.Contains(r.Src, "NCOP1") && r.Action != Skipped {
			t.Errorf("creditless op: %+v", r)
		}
	}
}

func TestNeverOverwrites(t *testing.T) {
	for _, mode := range []Mode{Hardlink, Copy, Move} {
		t.Run(string(mode), func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, srcName)
			dst := filepath.Join(dir, wantName)
			write(t, src, "new")
			write(t, dst, "precious")
			res := run(t, newOrg(t, mode), src, dir)
			if res[0].Action != Skipped || !errors.Is(res[0].Err, ErrExists) {
				t.Fatalf("result %+v", res[0])
			}
			if read(t, dst) != "precious" || read(t, src) != "new" {
				t.Error("a file was changed")
			}
		})
	}
}

func TestCopyIsIndependentAtomicAndKeepsMtime(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "episode data")
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(src, old, old); err != nil {
		t.Fatal(err)
	}
	res := run(t, newOrg(t, Copy), src, dir)
	if res[0].Action != Copied || res[0].Err != nil {
		t.Fatalf("result %+v", res[0])
	}
	dst := filepath.Join(dir, wantName)
	a, _ := os.Stat(src)
	b, _ := os.Stat(dst)
	if os.SameFile(a, b) || read(t, dst) != "episode data" || !b.ModTime().Equal(old) {
		t.Errorf("copy: same=%v mtime=%v", os.SameFile(a, b), b.ModTime())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("temporary file left behind: %v", entries)
	}
}

func TestMoveRenames(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "torrent", srcName)
	write(t, src, "episode data")
	res := run(t, newOrg(t, Move), src, dir)
	if res[0].Action != Moved || res[0].Err != nil {
		t.Fatalf("result %+v", res[0])
	}
	if exists(src) || read(t, filepath.Join(dir, wantName)) != "episode data" {
		t.Error("file not moved")
	}
}

func TestMoveAcrossDevicesCopiesThenRemoves(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "episode data")
	o := newOrg(t, Move)
	o.rename = func(oldname, newname string) error {
		if strings.HasSuffix(newname, ".mimamori.tmp") { // the final publish step is a normal rename
			return os.Rename(oldname, newname)
		}
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	res := run(t, o, src, dir)
	if res[0].Action != Moved || res[0].Err != nil {
		t.Fatalf("result %+v", res[0])
	}
	if exists(src) || read(t, filepath.Join(dir, wantName)) != "episode data" {
		t.Error("cross-device move did not copy and remove")
	}
}

func TestHardlinkAcrossDevicesIsAClearError(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "episode data")
	o := newOrg(t, Hardlink)
	o.link = func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	res := run(t, o, src, dir)
	if res[0].Action != Failed || !errors.Is(res[0].Err, ErrCrossDevice) {
		t.Fatalf("result %+v", res[0])
	}
	for _, want := range []string{"same file system", "mount", "copy"} {
		if !strings.Contains(res[0].Err.Error(), want) {
			t.Errorf("error %q does not mention %q", res[0].Err, want)
		}
	}
	if exists(filepath.Join(dir, wantName)) || !exists(src) {
		t.Error("files changed after a failed link")
	}
}

func TestOtherLinkFailureSuggestsCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "x")
	o := newOrg(t, Hardlink)
	o.link = func(_, _ string) error { return errors.New("operation not permitted") }
	res := run(t, o, src, dir)
	if res[0].Action != Failed || !strings.Contains(res[0].Err.Error(), "copy") {
		t.Errorf("result %+v", res[0])
	}
}

func TestSkipsWhatIsNotAnEpisode(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Bocchi the Rock! Movie.mkv"), "m")
	res := run(t, newOrg(t, Hardlink), dir, dir)
	if len(res) != 1 || res[0].Action != Skipped || res[0].Note == "" {
		t.Errorf("results %+v", res)
	}
}

func TestOffAndMissingContent(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, srcName)
	write(t, src, "x")
	if res := run(t, newOrg(t, Off), src, dir); res != nil || exists(filepath.Join(dir, wantName)) {
		t.Errorf("mode off did something: %v", res)
	}
	if _, err := newOrg(t, Hardlink).Run(context.Background(), Job{Content: filepath.Join(dir, "gone"), Dir: dir}); err == nil {
		t.Error("missing content must be an error")
	}
	var nilOrg *Organiser
	if nilOrg.Mode() != Off {
		t.Error("nil organiser must be off")
	}
}

func TestHardlinkCopiesAcrossDevicesWhenAllowed(t *testing.T) {
	tmpl, _ := ParseTemplate(DefaultTemplate)
	o := New(Options{Mode: Hardlink, Template: tmpl, VideoExtensions: []string{"mkv"}, CopyAcrossDevices: true})
	o.link = func(string, string) error { return syscall.EXDEV }
	dl, lib := t.TempDir(), t.TempDir()
	src := filepath.Join(dl, "[Grp] Show - 01 (1080p).mkv")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := o.Run(context.Background(), Job{Content: src, Dir: lib, Series: Fields{Title: "Show"}})
	if err != nil || len(res) != 1 || res[0].Action != Copied || res[0].Err != nil {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(res[0].Dst); string(b) != "data" {
		t.Error("copy has the wrong content")
	}
}
