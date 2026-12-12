// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

const (
	oldName  = "[Grp] Show One - 03 (720p).mkv"
	linkName = "Show One - S01E03.mkv"
	newName  = "[Grp] Show One - 03 (1080p).mkv"
)

// upgradeSetup has episode 3 of series 1 on disk from the completed download "old" (still
// seeding in the client), with a second, hard-linked name the scanner ignores, and an
// upgrade "new" of it dispatched.
func upgradeSetup(t *testing.T) (e *env, dir string) {
	t.Helper()
	ctx := context.Background()
	e = setup(t, nil)
	e.dispatch(plan(pick(1, "old", 3)))
	dir = filepath.Join(e.root, "Show One")
	e.write(dir, oldName)
	if err := os.Link(filepath.Join(dir, oldName), filepath.Join(dir, linkName)); err != nil {
		t.Skip("hard links not supported here:", err)
	}
	e.set("old", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, oldName })
	e.sc.onScan = func(int64) {
		e.fileRow("Show One/"+oldName, store.FilePresent)
		e.fileRow("Show One/"+linkName, store.FileIgnored)
	}
	e.track()
	e.sc.onScan = nil
	var oldID int64
	for _, f := range e.files() {
		if f.Path == "Show One/"+oldName {
			oldID = f.ID
		}
	}
	p := pick(1, "new", 3)
	p.Upgrade = &store.UpgradeSpec{Episode: 3, OldFileID: oldID, OldPath: "Show One/" + oldName,
		OldQuality: "Grp 720p", NewQuality: "Grp 1080p", Reason: "upgrade of Show One/" + oldName}
	if rep := e.dispatch(plan(p)); rep.Count(ActionAdded) != 1 {
		t.Fatalf("upgrade not added: %+v", rep.Entries)
	}
	if got := e.state(ctx, 3); got != ledger.Upgrading {
		t.Fatalf("episode 3 = %s, want upgrading", got)
	}
	return e, dir
}

func (e *env) write(dir, name string) {
	e.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) fileRow(rel string, status store.FileStatus) {
	e.t.Helper()
	ep := 3.0
	sid := int64(1)
	f := store.LocalFile{Path: rel, SeriesID: &sid, EpFrom: &ep, EpTo: &ep, Status: status}
	if status == store.FileIgnored {
		f.Reason = "hard link of Show One/" + oldName
	}
	if err := e.st.UpsertLocalFile(context.Background(), f); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) files() []store.LocalFile {
	e.t.Helper()
	fs, err := e.st.ListLocalFiles(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return fs
}

func (e *env) state(ctx context.Context, ep int) store.EpisodeState {
	e.t.Helper()
	recs, err := ledger.Load(ctx, e.st, 1)
	if err != nil {
		e.t.Fatal(err)
	}
	return recs[1][ep].State
}

func (e *env) upgrades() []store.Upgrade {
	e.t.Helper()
	ups, err := e.st.ListUpgrades(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return ups
}

func TestUpgradeReplacesOldFile(t *testing.T) {
	e, dir := upgradeSetup(t)
	ctx := context.Background()
	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	e.sc.onScan = func(int64) {
		e.write(dir, newName)
		e.fileRow("Show One/"+newName, store.FilePresent)
	}
	rep := e.track()
	if len(rep.Upgraded) != 1 || len(rep.Errors) != 0 {
		t.Fatalf("upgraded %+v, errors %v", rep.Upgraded, rep.Errors)
	}
	bin := filepath.Join(e.root, RecycleDir, e.now.Format("2006-01-02"), "Show One")
	for _, name := range []string{oldName, linkName} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still in the library: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(bin, name)); err != nil {
			t.Errorf("%s not in the recycle folder: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, newName)); err != nil {
		t.Errorf("new file gone: %v", err)
	}
	// The old torrent left the client with its files kept; the new one keeps seeding.
	if len(e.fc.removed) != 1 || e.fc.removed[0] != "old" || e.fc.deleted[0] {
		t.Errorf("removed %v deleted %v", e.fc.removed, e.fc.deleted)
	}
	if _, ok := e.fc.torrents["new"]; !ok {
		t.Error("the new torrent must stay in the client")
	}
	if fs := e.files(); len(fs) != 1 || fs[0].Path != "Show One/"+newName {
		t.Errorf("file rows = %+v", fs)
	}
	ups := e.upgrades()
	if len(ups) != 1 || ups[0].State != store.UpgradeReplaced || !strings.Contains(ups[0].Note, "replaced Show One/"+oldName) {
		t.Errorf("upgrades = %+v", ups)
	}
	recs, _ := ledger.Load(ctx, e.st, 1)
	if r := recs[1][3]; r.State != ledger.OnDisk || r.LocalPath != "Show One/"+newName || !strings.HasPrefix(r.Reason, "upgraded:") {
		t.Errorf("ledger = %+v", r)
	}
	// Nothing happens on later passes.
	if rep := e.track(); len(rep.Upgraded)+len(rep.UpgradeFailed) != 0 {
		t.Errorf("second pass: %+v", rep)
	}
}

func TestUpgradeWithoutUsableFileKeepsOld(t *testing.T) {
	e, dir := upgradeSetup(t)
	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	rep := e.track() // the scan finds nothing that counts as episode 3
	if len(rep.UpgradeFailed) != 1 || !strings.Contains(rep.UpgradeFailed[0].Note, "no file that counts as episode 3") {
		t.Fatalf("report %+v", rep.UpgradeFailed)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		t.Errorf("old file touched: %v", err)
	}
	if len(e.fc.removed) != 0 {
		t.Errorf("removed %v", e.fc.removed)
	}
	if got := e.state(context.Background(), 3); got != ledger.OnDisk {
		t.Errorf("episode 3 = %s", got)
	}
}

func TestVanishedUpgradeKeepsOld(t *testing.T) {
	e, dir := upgradeSetup(t)
	delete(e.fc.torrents, "new")
	e.now = e.now.Add(vanishGrace + 1)
	rep := e.track()
	if len(rep.Vanished) != 1 || len(rep.UpgradeFailed) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		t.Errorf("old file touched: %v", err)
	}
	if got := e.state(context.Background(), 3); got != ledger.OnDisk {
		t.Errorf("episode 3 = %s", got)
	}
}

// requestReplacement stores the user's replacement request of episode 3, the one
// upgradeSetup's "new" download carries out. Show One becomes a finished 12-episode series,
// so the wanted calculation expects episode 3.
func (e *env) requestReplacement() {
	e.t.Helper()
	n := 12
	if err := e.st.UpsertSeries(context.Background(), store.Series{ID: 1, TitleRomaji: "Show One", Monitored: true,
		AiringStatus: "FINISHED", Episodes: &n}); err != nil {
		e.t.Fatal(err)
	}
	var oldID int64
	for _, f := range e.files() {
		if f.Path == "Show One/"+oldName {
			oldID = f.ID
		}
	}
	if err := e.st.RequestReplacement(context.Background(), store.Replacement{SeriesID: 1, Episode: 3, OldFileID: oldID,
		OldPath: "Show One/" + oldName, InfoHash: "old", RequestedAt: e.now, RequestedBy: "user"}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) replacements() []store.Replacement {
	e.t.Helper()
	xs, err := e.st.ListReplacements(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return xs
}

// A replacement the user asked for keeps the old file while the new release downloads; once
// it completed and the scan identified the new file as the episode, the old file is gone, the
// new one is the episode's only file, and the request has ended.
func TestReplacementReplacesTheFileOnceScanned(t *testing.T) {
	e, dir := upgradeSetup(t)
	ctx := context.Background()
	e.requestReplacement()
	if rep := e.track(); len(rep.Upgraded)+len(rep.UpgradeFailed) != 0 {
		t.Fatalf("settled while downloading: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		t.Fatalf("old file gone while the replacement downloads: %v", err)
	}
	if len(e.replacements()) != 1 {
		t.Fatalf("replacement ended early: %+v", e.replacements())
	}
	if res, err := wanted.New(e.st, nil).Series(ctx, 1); err != nil || !slices.Equal(res.Replace, []int{3}) || slices.Contains(res.Wanted, 3) {
		t.Fatalf("while downloading: replace %v wanted %v %v", res.Replace, res.Wanted, err)
	}

	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	e.sc.onScan = func(int64) {
		e.write(dir, newName)
		e.fileRow("Show One/"+newName, store.FilePresent)
	}
	if rep := e.track(); len(rep.Upgraded) != 1 || len(rep.Errors) != 0 {
		t.Fatalf("upgraded %+v, errors %v", rep.Upgraded, rep.Errors)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); !os.IsNotExist(err) {
		t.Errorf("old file still in the library: %v", err)
	}
	if xs := e.replacements(); len(xs) != 0 {
		t.Errorf("replacement not ended: %+v", xs)
	}
	recs, _ := ledger.Load(ctx, e.st, 1)
	if r := recs[1][3]; r.State != ledger.OnDisk || r.LocalPath != "Show One/"+newName {
		t.Errorf("ledger = %+v", r)
	}
	res, err := wanted.New(e.st, nil).Series(ctx, 1)
	if err != nil || len(res.Replace) != 0 || !slices.Equal(res.ExcludedBy(wanted.ReasonLocal), []int{3}) {
		t.Errorf("after: replace %v local %v %v", res.Replace, res.ExcludedBy(wanted.ReasonLocal), err)
	}
	var holders []string
	for _, f := range e.files() {
		if slices.Contains(f.WholeEpisodes(), 3) {
			holders = append(holders, f.Path)
		}
	}
	if !slices.Equal(holders, []string{"Show One/" + newName}) {
		t.Errorf("files of episode 3 = %v", holders)
	}
}

// A replacement that is downloaded but cannot move the old file away yet stays open, and the
// episode is not wanted meanwhile: the planner must not start a second replacement of the
// same file. Once the move works, the file is replaced and nothing is wanted.
func TestReplacementThatCannotRecycleIsNotWantedAgain(t *testing.T) {
	e, dir := upgradeSetup(t)
	ctx := context.Background()
	e.requestReplacement()
	// A file where the recycle folder goes: the old file cannot be moved there.
	e.write(e.root, RecycleDir)
	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	e.sc.onScan = func(int64) {
		e.write(dir, newName)
		e.fileRow("Show One/"+newName, store.FilePresent)
	}
	for pass := range 2 {
		if rep := e.track(); len(rep.Errors) != 1 || len(rep.Upgraded)+len(rep.UpgradeFailed) != 0 {
			t.Fatalf("pass %d: errors %v upgraded %+v failed %+v", pass, rep.Errors, rep.Upgraded, rep.UpgradeFailed)
		}
		if ups := e.upgrades(); len(ups) != 1 || ups[0].State != store.UpgradeDownloading || len(e.replacements()) != 1 {
			t.Fatalf("pass %d: upgrades %+v replacements %+v", pass, ups, e.replacements())
		}
		if res, err := wanted.New(e.st, nil).Series(ctx, 1); err != nil || slices.Contains(res.Wanted, 3) || !slices.Equal(res.Replace, []int{3}) {
			t.Fatalf("pass %d: wanted %v replace %v %v", pass, res.Wanted, res.Replace, err)
		}
	}

	if err := os.Remove(filepath.Join(e.root, RecycleDir)); err != nil {
		t.Fatal(err)
	}
	if rep := e.track(); len(rep.Upgraded) != 1 || len(rep.Errors) != 0 {
		t.Fatalf("upgraded %+v, errors %v", rep.Upgraded, rep.Errors)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); !os.IsNotExist(err) {
		t.Errorf("old file still in the library: %v", err)
	}
	if res, err := wanted.New(e.st, nil).Series(ctx, 1); err != nil || slices.Contains(res.Wanted, 3) || len(res.Replace) != 0 {
		t.Errorf("after: wanted %v replace %v %v", res.Wanted, res.Replace, err)
	}
}

// A replacement whose download fails or is removed leaves the old file and the episode on
// disk, and the request ends: nothing else is looked for.
func TestFailedReplacementKeepsTheFile(t *testing.T) {
	e, dir := upgradeSetup(t)
	ctx := context.Background()
	e.requestReplacement()
	delete(e.fc.torrents, "new")
	e.now = e.now.Add(vanishGrace + 1)
	if rep := e.track(); len(rep.UpgradeFailed) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		t.Errorf("old file touched: %v", err)
	}
	if got := e.state(ctx, 3); got != ledger.OnDisk {
		t.Errorf("episode 3 = %s", got)
	}
	if xs := e.replacements(); len(xs) != 0 {
		t.Errorf("replacement not ended: %+v", xs)
	}
	if res, err := wanted.New(e.st, nil).Series(ctx, 1); err != nil || slices.Contains(res.Wanted, 3) || len(res.Replace) != 0 {
		t.Errorf("wanted %v replace %v %v", res.Wanted, res.Replace, err)
	}
}

// Only a regular file inside library_root is ever moved out of the library: no folder, no
// symbolic link, nothing outside the root, also not through a linked folder.
func TestPlainFileStaysInsideTheLibrary(t *testing.T) {
	e := setup(t, nil)
	outside := t.TempDir()
	e.write(outside, "outside.mkv")
	e.write(filepath.Join(e.root, "Show One"), "real.mkv")
	if err := os.Symlink(filepath.Join(outside, "outside.mkv"), filepath.Join(e.root, "Show One", "link.mkv")); err != nil {
		t.Skip("symbolic links not supported here:", err)
	}
	if err := os.Symlink(outside, filepath.Join(e.root, "Linked")); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(e.root, filepath.Join(outside, "outside.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"Show One/real.mkv":    true,
		"Show One":             false,
		"Show One/link.mkv":    false,
		"Linked/outside.mkv":   false,
		filepath.ToSlash(rel):  false,
		"/etc/hostname":        false,
		"Show One/missing.mkv": false,
	} {
		if got := e.d.plainFile(path); got != want {
			t.Errorf("plainFile(%q) = %v, want %v", path, got, want)
		}
	}
}

// A folder where the old file was is never moved: the replacement ends with it kept.
func TestReplacementNeverMovesAFolder(t *testing.T) {
	e, dir := upgradeSetup(t)
	e.requestReplacement()
	for _, name := range []string{oldName, linkName} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, oldName), 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(dir, oldName), "inside.txt")
	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	e.sc.onScan = func(int64) {
		e.write(dir, newName)
		e.fileRow("Show One/"+newName, store.FilePresent)
	}
	rep := e.track()
	if len(rep.UpgradeFailed) != 1 || !strings.Contains(rep.UpgradeFailed[0].Note, "not a plain file") {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName, "inside.txt")); err != nil {
		t.Errorf("the folder was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, RecycleDir)); !os.IsNotExist(err) {
		t.Errorf("something was recycled: %v", err)
	}
}

func TestDryRunAndApproveModeUpgrades(t *testing.T) {
	p := pick(1, "new", 3)
	p.Upgrade = &store.UpgradeSpec{Episode: 3, OldPath: "Show One/" + oldName}
	t.Run("dry run", func(t *testing.T) {
		e := setup(t, func(o *Options) { o.DryRun = true })
		if rep := e.dispatch(plan(p)); rep.Count(ActionWouldAdd) != 1 || e.fc.calls() != 0 || len(e.upgrades()) != 0 {
			t.Fatalf("dry run: %+v calls %d", rep.Entries, e.fc.calls())
		}
	})
	t.Run("approve", func(t *testing.T) {
		e := setup(t, func(o *Options) { o.Queue = true })
		rep := e.dispatch(plan(p))
		if rep.Count(ActionQueued) != 1 || e.fc.calls() != 0 || len(e.upgrades()) != 0 {
			t.Fatalf("queue: %+v", rep.Entries)
		}
		a, err := e.st.GetApproval(context.Background(), rep.Entries[0].ApprovalID)
		if err != nil || a.Upgrade == nil || a.Upgrade.Episode != 3 {
			t.Fatalf("approval %+v %v", a, err)
		}
		if _, err := e.d.Approve(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		if ups := e.upgrades(); len(ups) != 1 || ups[0].State != store.UpgradeDownloading || ups[0].DownloadID == nil {
			t.Errorf("upgrades after approval = %+v", ups)
		}
	})
}
