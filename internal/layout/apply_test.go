// SPDX-License-Identifier: GPL-3.0-or-later

package layout_test

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const (
	frieren  = int64(154587)
	oldDir   = "Sousou no Frieren"
	seasonOK = "Sousou no Frieren (2023)/Season 01"
)

func oldFile(ep int) string {
	return oldDir + "/[SubsPlease] Sousou no Frieren - 0" + strconv.Itoa(ep) + " (1080p).mkv"
}

func newFile(ep int) string {
	return seasonOK + "/Sousou no Frieren - S01E0" + strconv.Itoa(ep) + " [SubsPlease][1080p].mkv"
}

// env is a library with episodes 1-3 of Frieren in its old folder (locked), scanned once,
// and a show mapping for it.
type env struct {
	st   *store.Store
	root string
	sc   *library.Scanner
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	year := 2023
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.UpsertSeries(ctx, store.Series{ID: frieren, TitleRomaji: "Sousou no Frieren", Format: "TV",
			SeasonYear: &year, ListStatus: "CURRENT", Monitored: true}); err != nil {
			return err
		}
		return tx.ReplaceTitles(ctx, frieren, store.TitleMain, []store.SeriesTitle{{Title: "Sousou no Frieren",
			Normalized: recognition.Normalize("Sousou no Frieren", recognition.LevelFull)}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := layout.Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for ep := 1; ep <= 3; ep++ {
		p := filepath.Join(root, filepath.FromSlash(oldFile(ep)))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("ep"+strconv.Itoa(ep)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := library.MapFolder(ctx, st, root, frieren, oldDir); err != nil {
		t.Fatal(err)
	}
	cat, err := recognition.LoadCatalog(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, root: root, sc: library.New(st, recognition.NewEngine(recognition.Options{}, cat...),
		library.Options{Root: root, VideoExtensions: []string{"mkv"}})}
	rep := e.scan(t)
	if n := len(rep.Present()); n != 3 {
		t.Fatalf("first scan: %d present files, %+v", n, rep.Files)
	}
	return e
}

func (e *env) scan(t *testing.T) *library.Report {
	t.Helper()
	rep, err := e.sc.Scan(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func (e *env) plan(t *testing.T) []layout.Move {
	t.Helper()
	moves, err := layout.Plan(context.Background(), e.st, e.root, []int64{frieren})
	if err != nil {
		t.Fatal(err)
	}
	return moves
}

func (e *env) apply(t *testing.T, dc client.DownloadClient, moves []layout.Move) (int, []layout.Move) {
	t.Helper()
	done, skipped, err := layout.Apply(context.Background(), e.st, dc, e.root, moves, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return done, skipped
}

// download tracks a torrent holding episode 1 (a single-file torrent saved in the old folder).
func (e *env) download(t *testing.T) client.Torrent {
	t.Helper()
	sid, ep := frieren, 1
	tor := client.Torrent{Hash: "abc", Name: path.Base(oldFile(1)), SavePath: filepath.Join(e.root, oldDir)}
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "abc", ClientID: "abc", SeriesID: &sid,
		EpFrom: &ep, EpTo: &ep, SavePath: tor.SavePath, State: store.DownloadCompleted}); err != nil {
		t.Fatal(err)
	}
	return tor
}

// done checks the library after every file moved: files at their new names, rows moved, the
// folder relocked, a scan without removals, and nothing left to plan.
func (e *env) done(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for ep := 1; ep <= 3; ep++ {
		b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(newFile(ep))))
		if err != nil || string(b) != "ep"+strconv.Itoa(ep) {
			t.Errorf("episode %d: %q, %v", ep, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.root, oldDir)); !os.IsNotExist(err) {
		t.Errorf("old folder still there: %v", err)
	}
	files, err := e.st.ListLocalFilesBySeries(ctx, frieren)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if want := []string{newFile(1), newFile(2), newFile(3)}; !slices.Equal(paths, want) {
		t.Errorf("local files %q, want %q", paths, want)
	}
	s, err := e.st.GetSeries(ctx, frieren)
	if err != nil {
		t.Fatal(err)
	}
	if s.FolderPath == nil || *s.FolderPath != seasonOK || !s.FolderLocked {
		t.Errorf("folder %v locked %v", s.FolderPath, s.FolderLocked)
	}
	rep := e.scan(t)
	if rep.Removed != 0 || rep.Held != 0 || len(rep.Problems) != 0 {
		t.Errorf("scan: removed %d held %d problems %+v", rep.Removed, rep.Held, rep.Problems)
	}
	if n := len(rep.Present()); n != 3 {
		t.Errorf("scan: %d present files, %+v", n, rep.Files)
	}
	if moves := e.plan(t); len(moves) != 0 {
		t.Errorf("Plan after Apply: %+v", moves)
	}
	// The incremental scan keeps moved rows as they are; a full rescan parses the names Plan
	// wrote again and must find the same series, episode and release group.
	if _, err := e.sc.Scan(ctx, true); err != nil {
		t.Fatal(err)
	}
	files, err = e.st.ListLocalFilesBySeries(ctx, frieren)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("full rescan: %d files for the series, want 3: %+v", len(files), files)
	}
	for i, f := range files {
		ep := float64(i + 1)
		if f.Path != newFile(i+1) || f.EpFrom == nil || *f.EpFrom != ep || f.EpTo == nil || *f.EpTo != ep ||
			f.Group != "SubsPlease" || f.Status != store.FilePresent {
			t.Errorf("full rescan, episode %d: %+v", i+1, f)
		}
	}
}

func TestApplyRenames(t *testing.T) {
	e := newEnv(t)
	moves := e.plan(t)
	if len(moves) != 3 || moves[0].To != newFile(1) || moves[0].Hash != "" {
		t.Fatalf("Plan: %+v", moves)
	}
	if done, skipped := e.apply(t, nil, moves); done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v", done, skipped)
	}
	e.done(t)
}

// fakeClient lists torrents and cannot move them.
type fakeClient struct {
	torrents []client.Torrent
}

func (f *fakeClient) Add(context.Context, client.AddRequest) error { return nil }
func (f *fakeClient) List(context.Context, string) ([]client.Torrent, error) {
	return f.torrents, nil
}
func (f *fakeClient) Remove(context.Context, string, bool) error { return nil }

// moverClient moves the files on disk like qBittorrent and records the calls.
//
// files lists a multi-file torrent's files relative to the save path (prefixed with the
// root folder, which is the torrent's Name). Without it the torrent is a single file named
// Name. setLocation moves the whole content; renameFile renames one file inside it and
// leaves the folder it came from behind, like qBittorrent.
type moverClient struct {
	fakeClient
	calls []string
	files []string
}

func (m *moverClient) SetLocation(_ context.Context, hash, dir string) error {
	m.calls = append(m.calls, "setLocation "+hash+" "+dir)
	t := &m.torrents[0]
	if t.ContentIsSavePath() { // no root folder: the files move one by one
		for _, f := range m.files {
			if err := os.Rename(filepath.Join(t.SavePath, f), filepath.Join(dir, f)); err != nil {
				return err
			}
		}
		t.ContentPath = dir
	} else {
		root := filepath.Base(t.Content())
		if err := os.Rename(filepath.Join(t.SavePath, root), filepath.Join(dir, root)); err != nil {
			return err
		}
		if t.ContentPath != "" {
			t.ContentPath = filepath.Join(dir, root)
		}
	}
	t.SavePath = dir
	return nil
}

func (m *moverClient) Files(_ context.Context, _ string) ([]string, error) {
	if m.files == nil {
		return []string{m.torrents[0].Name}, nil
	}
	return slices.Clone(m.files), nil
}

func (m *moverClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	m.calls = append(m.calls, "renameFile "+hash+" "+oldPath+" -> "+newPath)
	t := &m.torrents[0]
	if m.files == nil {
		t.Name = newPath
	} else {
		i := slices.Index(m.files, oldPath)
		if i < 0 {
			return fmt.Errorf("renameFile: %s is not in the torrent", oldPath)
		}
		m.files[i] = newPath
	}
	to := filepath.Join(t.SavePath, filepath.FromSlash(newPath))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.Rename(filepath.Join(t.SavePath, filepath.FromSlash(oldPath)), to)
}

func TestApplyThroughFileMover(t *testing.T) {
	e := newEnv(t)
	tor := e.download(t)
	moves := e.plan(t)
	if len(moves) != 3 || moves[0].Hash != "abc" || moves[1].Hash != "" {
		t.Fatalf("Plan: %+v", moves)
	}
	dc := &moverClient{fakeClient: fakeClient{torrents: []client.Torrent{tor}}}
	if done, skipped := e.apply(t, dc, moves); done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v", done, skipped)
	}
	newDir := filepath.Join(e.root, filepath.FromSlash(seasonOK))
	want := []string{"setLocation abc " + newDir, "renameFile abc " + tor.Name + " -> " + path.Base(newFile(1))}
	if !slices.Equal(dc.calls, want) {
		t.Errorf("client calls %q, want %q", dc.calls, want)
	}
	ds, err := e.st.ListDownloads(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].SavePath != newDir {
		t.Errorf("downloads %+v, want save path %s", ds, newDir)
	}
	e.done(t)
}

func TestApplyHeldWithoutFileMover(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	tor := e.download(t)
	done, skipped := e.apply(t, &fakeClient{torrents: []client.Torrent{tor}}, e.plan(t))
	if done != 2 || len(skipped) != 1 || skipped[0].From != oldFile(1) || skipped[0].Reason != layout.ReasonWaiting {
		t.Fatalf("Apply: %d done, skipped %+v", done, skipped)
	}
	if _, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(oldFile(1)))); err != nil {
		t.Errorf("held file: %v", err)
	}
	// One file is left behind: the series keeps its old folder.
	s, err := e.st.GetSeries(ctx, frieren)
	if err != nil {
		t.Fatal(err)
	}
	if s.FolderPath == nil || *s.FolderPath != oldDir {
		t.Errorf("folder %v", s.FolderPath)
	}
	rep := e.scan(t)
	if rep.Removed != 0 || len(rep.Problems) != 0 || len(rep.Present()) != 3 {
		t.Errorf("scan: removed %d problems %+v files %+v", rep.Removed, rep.Problems, rep.Files)
	}
	// Seeding ended: the torrent is gone from the client, the file moves directly.
	done, skipped = e.apply(t, &fakeClient{}, e.plan(t))
	if done != 1 || len(skipped) != 0 {
		t.Fatalf("second Apply: %d done, skipped %+v", done, skipped)
	}
	e.done(t)
}

// A torrent the client still lists whose content is not at SavePath/Name (renamed in the
// client, or saved without a root folder) keeps its file: it is not renamed while it seeds.
func TestApplyHeldElsewhereWaits(t *testing.T) {
	e := newEnv(t)
	tor := e.download(t)
	tor.Name = "renamed in qBittorrent"
	dc := &moverClient{fakeClient: fakeClient{torrents: []client.Torrent{tor}}}
	done, skipped := e.apply(t, dc, e.plan(t))
	if done != 2 || len(skipped) != 1 || skipped[0].From != oldFile(1) || skipped[0].Reason != layout.ReasonWaiting {
		t.Fatalf("Apply: %d done, skipped %+v", done, skipped)
	}
	if _, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(oldFile(1)))); err != nil {
		t.Errorf("held file: %v", err)
	}
	if len(dc.calls) != 0 {
		t.Errorf("client calls %q, want none", dc.calls)
	}
}

// A batch torrent whose content holds a file that cannot move is not moved at all: the
// client would carry that file along and leave its row at a path that no longer exists.
func TestApplyHeldTorrentMovesWhole(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	taken := filepath.Join(e.root, filepath.FromSlash(newFile(3)))
	if err := os.MkdirAll(filepath.Dir(taken), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(taken, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := frieren
	tor := client.Torrent{Hash: "abc", Name: oldDir, SavePath: e.root} // the batch: episodes 1-3
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "abc", ClientID: "abc", SeriesID: &sid,
		SavePath: tor.SavePath, State: store.DownloadCompleted}); err != nil {
		t.Fatal(err)
	}
	dc := &moverClient{fakeClient: fakeClient{torrents: []client.Torrent{tor}}}
	done, skipped := e.apply(t, dc, e.plan(t))
	if done != 0 || len(skipped) != 3 {
		t.Fatalf("Apply: %d done, skipped %+v", done, skipped)
	}
	for _, m := range skipped {
		if m.From != oldFile(3) && m.Reason != layout.ReasonTorrentHeld {
			t.Errorf("skipped %+v, want reason %q", m, layout.ReasonTorrentHeld)
		}
	}
	if len(dc.calls) != 0 {
		t.Errorf("client calls %q, want none", dc.calls)
	}
	rep := e.scan(t) // episodes 1-3 where they were, and the file in the way
	if rep.Removed != 0 || len(rep.Problems) != 0 || len(rep.Present()) != 4 {
		t.Errorf("scan: removed %d problems %+v files %+v", rep.Removed, rep.Problems, rep.Files)
	}
}

// batchEnv is a library with a series "Show" (2020) whose episodes 1-3 sit in the root
// folder "[G] Show Batch" of one tracked torrent saved in "Show/", plus the torrent.
func batchEnv(t *testing.T) (*env, int64, *moverClient) {
	t.Helper()
	ctx := context.Background()
	const id = int64(1)
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	year := 2020
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: "Show", Format: "TV",
			SeasonYear: &year, ListStatus: "CURRENT", Monitored: true}); err != nil {
			return err
		}
		return tx.ReplaceTitles(ctx, id, store.TitleMain, []store.SeriesTitle{{Title: "Show",
			Normalized: recognition.Normalize("Show", recognition.LevelFull)}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := layout.Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var files []string
	for ep := 1; ep <= 3; ep++ {
		rel := "[G] Show Batch/[G] Show - 0" + strconv.Itoa(ep) + " (1080p).mkv"
		files = append(files, rel)
		p := filepath.Join(root, "Show", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("ep"+strconv.Itoa(ep)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := library.MapFolder(ctx, st, root, id, "Show"); err != nil {
		t.Fatal(err)
	}
	cat, err := recognition.LoadCatalog(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, root: root, sc: library.New(st, recognition.NewEngine(recognition.Options{}, cat...),
		library.Options{Root: root, VideoExtensions: []string{"mkv"}})}
	if rep := e.scan(t); len(rep.Present()) != 3 {
		t.Fatalf("first scan: %+v", rep.Files)
	}
	sid := id
	tor := client.Torrent{Hash: "bat", Name: "[G] Show Batch", SavePath: filepath.Join(root, "Show")}
	if err := st.UpsertDownload(ctx, store.Download{InfoHash: "bat", ClientID: "bat", SeriesID: &sid,
		SavePath: tor.SavePath, State: store.DownloadCompleted}); err != nil {
		t.Fatal(err)
	}
	return e, id, &moverClient{fakeClient: fakeClient{torrents: []client.Torrent{tor}}, files: files}
}

func TestApplyBatchTorrentWithRootFolder(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 3 {
		t.Fatalf("Plan: %+v", moves)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	var want []string
	for ep := 1; ep <= 3; ep++ {
		rel := "Show (2020)/Season 01/Show - S01E0" + strconv.Itoa(ep) + " [G][1080p].mkv"
		want = append(want, rel)
		b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
		if err != nil || string(b) != "ep"+strconv.Itoa(ep) {
			t.Errorf("episode %d: %q, %v", ep, b, err)
		}
	}
	rows, err := e.st.ListLocalFilesBySeries(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range rows {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, want) {
		t.Errorf("local files %q, want %q", paths, want)
	}
	err = filepath.WalkDir(e.root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "[G] Show Batch" {
			t.Errorf("root folder left behind: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Show")); !os.IsNotExist(err) {
		t.Errorf("old folder still there: %v", err)
	}
}

// A root folder the client renamed (content path != SavePath/Name) is removed once empty.
func TestApplyBatchTorrentRenamedRootFolder(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	save := filepath.Join(e.root, "Show")
	if err := os.Rename(filepath.Join(save, "[G] Show Batch"), filepath.Join(save, "Renamed")); err != nil {
		t.Fatal(err)
	}
	for i, f := range dc.files {
		dc.files[i] = "Renamed/" + path.Base(f)
	}
	dc.torrents[0].ContentPath = filepath.Join(save, "Renamed")
	if rep := e.scan(t); len(rep.Present()) != 3 {
		t.Fatalf("scan: %+v", rep.Files)
	}
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil || len(moves) != 3 {
		t.Fatalf("Plan: %+v %v", moves, err)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	err = filepath.WalkDir(e.root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "Renamed" {
			t.Errorf("renamed root folder left behind: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A root folder that still holds a file that is not part of the library stays.
func TestApplyBatchTorrentKeepsNonEmptyRootFolder(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	extra := filepath.Join(e.root, "Show", "[G] Show Batch", "notes.txt")
	if err := os.WriteFile(extra, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil {
		t.Fatal(err)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	kept := filepath.Join(e.root, "Show (2020)", "Season 01", "[G] Show Batch", "notes.txt")
	if b, err := os.ReadFile(kept); err != nil || string(b) != "x" {
		t.Errorf("extra file: %q, %v", b, err)
	}
}

// A multi-file torrent without a root folder (ContentPath == SavePath) moves through the
// client when Plan names it as the files' holder.
func TestApplyTorrentWithoutRootFolder(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	save := filepath.Join(e.root, "Show")
	// Lift the files out of the root folder: they now sit directly in the save path.
	var files []string
	for ep := 1; ep <= 3; ep++ {
		n := "[G] Show - 0" + strconv.Itoa(ep) + " (1080p).mkv"
		files = append(files, n)
		if err := os.Rename(filepath.Join(save, "[G] Show Batch", n), filepath.Join(save, n)); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(filepath.Join(save, "[G] Show Batch"))
	if rep := e.scan(t); len(rep.Present()) != 3 {
		t.Fatalf("scan: %+v", rep.Files)
	}
	dc.files = files
	dc.torrents[0].Name = "renamed batch"
	dc.torrents[0].ContentPath = save
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil || len(moves) != 3 {
		t.Fatalf("Plan: %+v %v", moves, err)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	if len(dc.calls) != 4 || !strings.HasPrefix(dc.calls[0], "setLocation bat ") || !strings.HasPrefix(dc.calls[1], "renameFile bat ") {
		t.Errorf("client calls %q", dc.calls)
	}
}

// A file in a no-root-folder torrent's save path that the client does not list among the
// torrent's files is not the torrent's: it waits, and the torrent is not moved at all.
func TestApplyForeignFileInSavePathStays(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	save := filepath.Join(e.root, "Show")
	var files []string
	for ep := 1; ep <= 3; ep++ {
		n := "[G] Show - 0" + strconv.Itoa(ep) + " (1080p).mkv"
		files = append(files, n)
		if err := os.Rename(filepath.Join(save, "[G] Show Batch", n), filepath.Join(save, n)); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(filepath.Join(save, "[G] Show Batch"))
	if err := os.WriteFile(filepath.Join(save, "[A] Show - 04 (1080p).mkv"), []byte("ep4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := e.scan(t); len(rep.Present()) != 4 {
		t.Fatalf("scan: %+v", rep.Files)
	}
	dc.files = files
	dc.torrents[0].Name = "renamed batch"
	dc.torrents[0].ContentPath = save
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil {
		t.Fatal(err)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 3 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	for _, m := range skipped {
		if strings.Contains(m.From, "[A] Show - 04") && m.Reason != layout.ReasonWaiting {
			t.Errorf("foreign file skipped as %q, want waiting", m.Reason)
		}
	}
	for _, c := range dc.calls {
		if strings.Contains(c, "[A] Show - 04") {
			t.Errorf("client touched the foreign file: %q", dc.calls)
		}
	}
}
