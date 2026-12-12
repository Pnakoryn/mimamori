// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// moverFake is the fake client that can also move torrent files like qBittorrent.
type moverFake struct {
	*fakeClient
	calls []string
}

func (m *moverFake) SetLocation(_ context.Context, hash, dir string) error {
	m.calls = append(m.calls, "setLocation "+hash+" "+dir)
	t := m.torrents[hash]
	if t.SavePath != dir {
		if err := os.Rename(filepath.Join(t.SavePath, t.Name), filepath.Join(dir, t.Name)); err != nil {
			return err
		}
	}
	t.SavePath = dir
	m.torrents[hash] = t
	return nil
}

func (m *moverFake) Files(_ context.Context, hash string) ([]string, error) {
	return []string{m.torrents[hash].Name}, nil
}

func (m *moverFake) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	m.calls = append(m.calls, "renameFile "+hash+" "+oldPath+" -> "+newPath)
	t := m.torrents[hash]
	t.Name = newPath
	m.torrents[hash] = t
	return os.Rename(filepath.Join(t.SavePath, oldPath), filepath.Join(t.SavePath, newPath))
}

func layoutSetup(t *testing.T, on bool) (*env, *moverFake) {
	t.Helper()
	e := setup(t, func(o *Options) { o.Layout = on })
	year := 2023
	ctx := context.Background()
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 1, TitleRomaji: "Show One", Monitored: true, SeasonYear: &year}); err != nil {
		t.Fatal(err)
	}
	season := 1
	if err := e.st.SetShowMapping(ctx, 1, store.ShowMapping{Title: "Show One", Season: &season, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	mf := &moverFake{fakeClient: e.fc}
	e.d.dl = mf
	return e, mf
}

func TestLayoutNewDownloadSavePath(t *testing.T) {
	e, _ := layoutSetup(t, true)
	e.dispatch(plan(pick(1, "aaa", 1)))
	want := filepath.Join(e.root, "Show One (2023)", "Season 01")
	if len(e.fc.adds) != 1 || e.fc.adds[0].SavePath != want {
		t.Fatalf("adds %+v, want save path %s", e.fc.adds, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Errorf("season folder: %v", err)
	}
	s, err := e.st.GetSeries(context.Background(), 1)
	if err != nil || s.FolderPath == nil || *s.FolderPath != "Show One (2023)/Season 01" {
		t.Errorf("folder %v %v", s.FolderPath, err)
	}
	// A series without a mapping keeps today's folder.
	e.dispatch(plan(pick(2, "bbb", 1)))
	if got := e.fc.adds[1].SavePath; got != filepath.Join(e.root, "Show Two") {
		t.Errorf("unmapped save path %s", got)
	}
}

func TestLayoutOffKeepsFolder(t *testing.T) {
	e, _ := layoutSetup(t, false)
	e.dispatch(plan(pick(1, "aaa", 1)))
	if got := e.fc.adds[0].SavePath; got != filepath.Join(e.root, "Show One") {
		t.Errorf("save path %s", got)
	}
}

func TestLayoutRenamesOnCompletion(t *testing.T) {
	e, mf := layoutSetup(t, true)
	e.dispatch(plan(pick(1, "aaa", 1)))
	dir := filepath.Join(e.root, "Show One (2023)", "Season 01")
	name := "[Grp] Show One - 01 (1080p).mkv"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := "Show One (2023)/Season 01/" + name
	e.sc.onScan = func(id int64) {
		ep := 1.0
		sid := id
		err := e.st.UpsertLocalFile(context.Background(), store.LocalFile{SeriesID: &sid, Path: rel, EpFrom: &ep, EpTo: &ep,
			Group: "Grp", Resolution: "1080p", Status: store.FilePresent})
		if err != nil {
			t.Fatal(err)
		}
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, name })
	rep := e.track()
	if len(rep.Errors) != 0 {
		t.Fatalf("errors %v", rep.Errors)
	}
	want := "Show One - S01E01 [Grp][1080p].mkv"
	found := false
	for _, c := range mf.calls {
		if c == "renameFile aaa "+name+" -> "+want {
			found = true
		}
	}
	if !found {
		t.Errorf("client calls %q", mf.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
		t.Errorf("renamed file: %v", err)
	}
}

// TestLayoutCompletionMovesOnlyItsTorrent: a finished download renames its own files only;
// an older file of the series stays where it is (it moves through MCP reorganise).
func TestLayoutCompletionMovesOnlyItsTorrent(t *testing.T) {
	e, mf := layoutSetup(t, true)
	e.dispatch(plan(pick(1, "aaa", 1)))
	dir := filepath.Join(e.root, "Show One (2023)", "Season 01")
	name := "[Grp] Show One - 01 (1080p).mkv"
	old := "[Old] Show One - 03 (720p).mkv"
	for _, n := range []string{name, old} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.sc.onScan = func(id int64) {
		for _, f := range []struct {
			name, group, res string
			ep               float64
		}{{name, "Grp", "1080p", 1}, {old, "Old", "720p", 3}} {
			ep, sid := f.ep, id
			err := e.st.UpsertLocalFile(context.Background(), store.LocalFile{SeriesID: &sid, Path: "Show One (2023)/Season 01/" + f.name,
				EpFrom: &ep, EpTo: &ep, Group: f.group, Resolution: f.res, Status: store.FilePresent})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, name })
	if rep := e.track(); len(rep.Errors) != 0 {
		t.Fatalf("errors %v", rep.Errors)
	}
	if _, err := os.Stat(filepath.Join(dir, "Show One - S01E01 [Grp][1080p].mkv")); err != nil {
		t.Errorf("own file not renamed: %v (calls %q)", err, mf.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, old)); err != nil {
		t.Errorf("older file moved: %v", err)
	}
}

// TestLayoutPlannedFolderKeepsFilledFolder: the dry run and approve queue report the folder
// the add really uses: a mapped series with files in its old folder keeps that folder.
func TestLayoutPlannedFolderKeepsFilledFolder(t *testing.T) {
	e, _ := layoutSetup(t, true)
	ctx := context.Background()
	rel := "Show One"
	if err := e.st.SetSeriesFolder(ctx, 1, &rel, true); err != nil {
		t.Fatal(err)
	}
	if got, want := e.d.plannedFolder(ctx, 1), filepath.Join(e.root, "Show One (2023)", "Season 01"); got != want {
		t.Errorf("empty old folder: planned %s, want %s", got, want)
	}
	ep, sid := 3.0, int64(1)
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{SeriesID: &sid, Path: "Show One/[Old] Show One - 03 (720p).mkv",
		EpFrom: &ep, EpTo: &ep, Status: store.FilePresent}); err != nil {
		t.Fatal(err)
	}
	if got, want := e.d.plannedFolder(ctx, 1), filepath.Join(e.root, "Show One"); got != want {
		t.Errorf("filled old folder: planned %s, want %s", got, want)
	}
	e.dispatch(plan(pick(1, "aaa", 1)))
	if got := e.fc.adds[0].SavePath; got != filepath.Join(e.root, "Show One") {
		t.Errorf("add used %s", got)
	}
	// On completion the layout leaves the torrent and the folder lock alone.
	mf := e.d.dl.(*moverFake)
	name := "[Grp] Show One - 01 (1080p).mkv"
	if err := os.WriteFile(filepath.Join(e.root, "Show One", name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.sc.onScan = func(id int64) {
		ep1, sid := 1.0, id
		if err := e.st.UpsertLocalFile(ctx, store.LocalFile{SeriesID: &sid, Path: "Show One/" + name,
			EpFrom: &ep1, EpTo: &ep1, Group: "Grp", Resolution: "1080p", Status: store.FilePresent}); err != nil {
			t.Fatal(err)
		}
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, name })
	if rep := e.track(); len(rep.Errors) != 0 {
		t.Fatalf("errors %v", rep.Errors)
	}
	if len(mf.calls) != 0 {
		t.Errorf("client calls %q", mf.calls)
	}
	if s, err := e.st.GetSeries(ctx, 1); err != nil || s.FolderPath == nil || *s.FolderPath != "Show One" {
		t.Errorf("folder %v %v", s.FolderPath, err)
	}
}

// TestLayoutCompletionKeepsNewSavePath: a series mapped after its torrent was added (saved to
// today's folder) is moved into the layout on completion; the downloads row keeps the new
// save path that Apply stored after setLocation, so later reorganises still find the torrent.
func TestLayoutCompletionKeepsNewSavePath(t *testing.T) {
	e, mf := layoutSetup(t, true)
	ctx := context.Background()
	if err := e.st.SetShowMapping(ctx, 1, store.ShowMapping{Source: store.ShowSourceNone}); err != nil {
		t.Fatal(err)
	}
	e.dispatch(plan(pick(1, "aaa", 1)))
	if got := e.fc.adds[0].SavePath; got != filepath.Join(e.root, "Show One") {
		t.Fatalf("unmapped add used %s", got)
	}
	season := 1
	if err := e.st.SetShowMapping(ctx, 1, store.ShowMapping{Title: "Show One", Season: &season, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	name := "[Grp] Show One - 01 (1080p).mkv"
	if err := os.WriteFile(filepath.Join(e.root, "Show One", name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.sc.onScan = func(id int64) {
		ep, sid := 1.0, id
		if err := e.st.UpsertLocalFile(ctx, store.LocalFile{SeriesID: &sid, Path: "Show One/" + name,
			EpFrom: &ep, EpTo: &ep, Group: "Grp", Resolution: "1080p", Status: store.FilePresent}); err != nil {
			t.Fatal(err)
		}
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, name })
	if rep := e.track(); len(rep.Errors) != 0 {
		t.Fatalf("errors %v", rep.Errors)
	}
	want := filepath.Join(e.root, "Show One (2023)", "Season 01")
	if len(mf.calls) == 0 || mf.calls[0] != "setLocation aaa "+want {
		t.Fatalf("client calls %q", mf.calls)
	}
	downloads, err := e.st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range downloads {
		if x.InfoHash == "aaa" && x.SavePath != want {
			t.Errorf("downloads row save path %s, want %s", x.SavePath, want)
		}
	}
}

// layoutFile writes a downloaded file into the series' season folder and registers it as scanned.
func layoutFile(t *testing.T, e *env, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.sc.onScan = func(id int64) {
		ep, sid := 1.0, id
		err := e.st.UpsertLocalFile(context.Background(), store.LocalFile{SeriesID: &sid, Path: "Show One (2023)/Season 01/" + name,
			EpFrom: &ep, EpTo: &ep, Group: "Grp", Resolution: "1080p", Status: store.FilePresent})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestLayoutUsesContentPath: the client's content path, not SavePath/Name, says where the
// torrent's files are (a torrent renamed in the client).
func TestLayoutUsesContentPath(t *testing.T) {
	e, mf := layoutSetup(t, true)
	e.dispatch(plan(pick(1, "aaa", 1)))
	dir := filepath.Join(e.root, "Show One (2023)", "Season 01")
	name := "[Grp] Show One - 01 (1080p).mkv"
	layoutFile(t, e, dir, name)
	e.set("aaa", func(tr *client.Torrent) {
		tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, "renamed in the client"
		tr.SavePath, tr.ContentPath = dir, filepath.Join(dir, name)
	})
	if rep := e.track(); len(rep.Errors) != 0 {
		t.Fatalf("errors %v", rep.Errors)
	}
	want := "Show One - S01E01 [Grp][1080p].mkv"
	if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
		t.Errorf("renamed file: %v (calls %q)", err, mf.calls)
	}
}

// TestLayoutNoMoveInsideContentReports: a completed torrent with no planned move inside its
// content is reported once.
func TestLayoutNoMoveInsideContentReports(t *testing.T) {
	e, _ := layoutSetup(t, true)
	e.dispatch(plan(pick(1, "aaa", 1)))
	dir := filepath.Join(e.root, "Show One (2023)", "Season 01")
	layoutFile(t, e, dir, "[Grp] Show One - 01 (1080p).mkv")
	e.set("aaa", func(tr *client.Torrent) {
		tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, "elsewhere"
	})
	rep := e.track()
	if len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0].Error(), "no layout move inside") {
		t.Fatalf("errors %v", rep.Errors)
	}
}

// TestOwnsMove: Plan's holder names the torrent by its client id, info hash or the row's
// client id, like layout's sameTorrent.
func TestOwnsMove(t *testing.T) {
	row := store.Download{InfoHash: "AAA", ClientID: "ccc"}
	tor := client.Torrent{Hash: "bbb"}
	for hash, want := range map[string]bool{"BBB": true, "aaa": true, "CCC": true, "zzz": false, "": false} {
		if got := ownsMove(row, tor, hash); got != want {
			t.Errorf("ownsMove(%q) = %v, want %v", hash, got, want)
		}
	}
	if ownsMove(store.Download{InfoHash: "aaa"}, tor, "") {
		t.Error("empty hash owns a move")
	}
}
