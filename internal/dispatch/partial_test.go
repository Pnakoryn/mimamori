// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// selectorFake is a client that can select files. steps records what it was asked to do;
// failAt makes a step fail, and dead every call after it (the process or the client died).
type selectorFake struct {
	*fakeClient
	files  map[string][]client.File
	steps  []string
	failAt string
	dead   bool
	// ignore makes SelectFiles succeed without effect.
	ignore bool
}

var errDied = errors.New("died")

func (f *selectorFake) step(name string) error {
	if f.dead {
		return errDied
	}
	f.steps = append(f.steps, name)
	if f.failAt == name {
		return errDied
	}
	return nil
}

func (f *selectorFake) Capabilities() client.Capabilities {
	return client.Capabilities{FileSelection: true, StoppedAdd: true, Tags: true}
}

func (f *selectorFake) Add(ctx context.Context, req client.AddRequest) error {
	if err := f.fakeClient.Add(ctx, req); err != nil {
		return err
	}
	return f.step("add")
}

func (f *selectorFake) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	if f.dead {
		return nil, errDied
	}
	return f.fakeClient.List(ctx, tag)
}

func (f *selectorFake) Remove(ctx context.Context, hash string, del bool) error {
	if f.dead {
		return errDied
	}
	return f.fakeClient.Remove(ctx, hash, del)
}

func (f *selectorFake) FileList(_ context.Context, hash string) ([]client.File, error) {
	return slices.Clone(f.files[hash]), f.step("list")
}

func (f *selectorFake) SelectFiles(_ context.Context, hash string, on, off []int) error {
	if !f.ignore {
		for i, x := range f.files[hash] {
			if slices.Contains(on, x.Index) || slices.Contains(off, x.Index) {
				f.files[hash][i].Selected = slices.Contains(on, x.Index)
			}
		}
	}
	return f.step("select")
}

func (f *selectorFake) Start(_ context.Context, hash string) error {
	if err := f.step("start"); err != nil {
		return err
	}
	t := f.torrents[hash]
	t.Stopped = false
	f.torrents[hash] = t
	return nil
}

func (f *selectorFake) Retag(_ context.Context, hash string, add, remove []string) error {
	if err := f.step("tag"); err != nil {
		return err
	}
	t := f.torrents[hash]
	t.Tags = append(slices.DeleteFunc(slices.Clone(t.Tags), func(s string) bool { return slices.Contains(remove, s) }), add...)
	f.torrents[hash] = t
	return nil
}

func (f *selectorFake) selected(hash string) []string {
	var out []string
	for _, x := range f.files[hash] {
		if x.Selected {
			out = append(out, x.Path)
		}
	}
	slices.Sort(out)
	return out
}

func epFile(n int) string { return fmt.Sprintf("Batch/Show One - %02d.mkv", n) }

// partialSetup is a client that holds nothing yet but knows the files of batch "b1", episodes
// 1-4, in an order and with indexes of its own.
func partialSetup(t *testing.T) (*env, *selectorFake) {
	t.Helper()
	e := setup(t, nil)
	f := &selectorFake{fakeClient: e.fc, files: map[string][]client.File{}}
	for _, n := range []int{3, 1, 4, 2} {
		f.files["b1"] = append(f.files["b1"], client.File{Index: n * 10, Path: epFile(n), Selected: true})
	}
	e.fc.onAdd = func(t *client.Torrent) { t.Name = "Batch" }
	e.d = New(e.st, f, e.sc, e.d.opts)
	return e, f
}

// partialPick picks the episodes eps of batch b1.
func partialPick(eps ...int) planner.Pick {
	p := pick(1, "b1", eps...)
	p.Batch, p.Files = true, &store.FileSelection{Size: int64(100 * len(eps))}
	for n := 1; n <= 4; n++ {
		if slices.Contains(eps, n) {
			p.Files.Keep = append(p.Files.Keep, epFile(n))
		} else {
			p.Files.Skip = append(p.Files.Skip, epFile(n))
		}
	}
	return p
}

func (e *env) checkPartial(f *selectorFake, eps ...int) {
	e.t.Helper()
	var paths []string
	for _, n := range eps {
		paths = append(paths, epFile(n))
	}
	if got := f.selected("b1"); !slices.Equal(got, paths) {
		e.t.Errorf("selected %v, want %v", got, paths)
	}
	tr := f.torrents["b1"]
	if tr.Stopped || !slices.Equal(tr.Tags, []string{client.Tag, client.SeriesTag(1)}) {
		e.t.Errorf("torrent %+v is not started with our tags", tr)
	}
	d := e.downloads()["b1"]
	if !d.Partial || !slices.Equal(d.HeldEpisodes(), eps) {
		e.t.Errorf("row %+v, want only episodes %v", d, eps)
	}
}

func TestPartialAddSelectsBeforeStarting(t *testing.T) {
	e, f := partialSetup(t)
	rep := e.dispatch(plan(partialPick(3, 4)))
	if rep.Entries[0].Action != ActionAdded || rep.Entries[0].Err != nil {
		t.Fatalf("entry %+v", rep.Entries[0])
	}
	if want := []string{"add", "list", "select", "list", "start", "tag"}; !slices.Equal(f.steps, want) {
		t.Errorf("steps %v, want %v", f.steps, want)
	}
	if a := f.adds[0]; !a.Paused || !slices.Equal(a.Tags, []string{client.PendingTag}) {
		t.Errorf("add %+v is not stopped and pending", a)
	}
	e.checkPartial(f, 3, 4)
	recs, err := e.st.ListEpisodeStates(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Episode < 3 {
			t.Errorf("episode %d is %s, but it is not downloaded", r.Episode, r.State)
		}
	}
	if len(recs) != 2 {
		t.Errorf("%d episode states, want those of 3 and 4", len(recs))
	}
}

func TestPartialAddFailureRemovesTheTorrent(t *testing.T) {
	for name, c := range map[string]struct {
		mod   func(*selectorFake)
		noted bool // the planner leaves the part alone for a day
	}{
		"other files": {func(f *selectorFake) { f.files["b1"] = f.files["b1"][:3] }, true},
		"no effect":   {func(f *selectorFake) { f.ignore = true }, true},
		// A client or a run that stopped says nothing about the torrent.
		"select fails": {func(f *selectorFake) { f.failAt = "select" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, f := partialSetup(t)
			c.mod(f)
			rep := e.dispatch(plan(partialPick(3, 4)))
			if rep.Entries[0].Action != ActionFailed || len(f.torrents) != 0 || len(e.downloads()) != 0 {
				t.Errorf("entry %+v, torrents %v, rows %v", rep.Entries[0], f.torrents, e.downloads())
			}
			if slices.Contains(f.steps, "start") || slices.Contains(f.deleted, true) {
				t.Errorf("steps %v, deleted files %v", f.steps, f.deleted)
			}
			if _, err := e.st.CacheGet(t.Context(), "planner:noselect:b1"); (err == nil) != c.noted {
				t.Errorf("failure noted: %v, want %v", err == nil, c.noted)
			}
		})
	}
}

// A torrent that is in the client without our tags is the user's: it is not touched.
func TestPartialAddLeavesForeignTorrentAlone(t *testing.T) {
	e, f := partialSetup(t)
	f.torrents["b1"] = client.Torrent{Hash: "b1", Tags: []string{"mine"}}
	rep := e.dispatch(plan(partialPick(3, 4)))
	if rep.Entries[0].Action != ActionFailed || len(f.steps) != 0 || len(f.removed) != 0 {
		t.Errorf("entry %+v, steps %v, removed %v", rep.Entries[0], f.steps, f.removed)
	}
}

func TestPartialAddNeedsACapableClient(t *testing.T) {
	e := setup(t, nil)
	rep := e.dispatch(plan(partialPick(3, 4)))
	if rep.Entries[0].Action != ActionFailed || len(e.fc.adds) != 0 {
		t.Errorf("entry %+v, adds %v", rep.Entries[0], e.fc.adds)
	}
}

// The client (or this process) dies during a step; the next pass finishes the download when
// its row was written, and removes the torrent otherwise.
func TestPartialAddCrashRecovers(t *testing.T) {
	for _, c := range []struct {
		step     string
		finished bool
	}{{"add", false}, {"list", false}, {"select", false}, {"start", true}, {"tag", true}} {
		t.Run(c.step, func(t *testing.T) {
			e, f := partialSetup(t)
			f.failAt = c.step
			died := &dying{f}
			e.d.dl = died
			e.dispatch(plan(partialPick(3, 4)))
			if len(f.torrents) != 1 {
				t.Fatalf("torrents after the crash: %v", f.torrents)
			}
			f.failAt, f.dead = "", false
			e.d.dl = f
			e.track()
			if !c.finished {
				if len(f.torrents) != 0 || slices.Contains(f.deleted, true) || len(e.downloads()) != 0 {
					t.Errorf("torrents %v, deleted files %v, rows %v", f.torrents, f.deleted, e.downloads())
				}
				return
			}
			e.checkPartial(f, 3, 4)
		})
	}
}

// dying stops answering once a step failed.
type dying struct{ *selectorFake }

func (d *dying) after(err error) error {
	if err != nil {
		d.dead = true
	}
	return err
}

func (d *dying) Add(ctx context.Context, r client.AddRequest) error {
	return d.after(d.selectorFake.Add(ctx, r))
}

func (d *dying) FileList(ctx context.Context, h string) ([]client.File, error) {
	l, err := d.selectorFake.FileList(ctx, h)
	return l, d.after(err)
}

func (d *dying) SelectFiles(ctx context.Context, h string, on, off []int) error {
	return d.after(d.selectorFake.SelectFiles(ctx, h, on, off))
}

func (d *dying) Start(ctx context.Context, h string) error {
	return d.after(d.selectorFake.Start(ctx, h))
}

func (d *dying) Retag(ctx context.Context, h string, a, r []string) error {
	return d.after(d.selectorFake.Retag(ctx, h, a, r))
}

// finishPartial completes episodes 3 and 4 of b1 and puts their files into the library.
func (e *env) finishPartial(f *selectorFake) {
	e.t.Helper()
	e.dispatch(plan(partialPick(3, 4)))
	for i, x := range f.files["b1"] {
		if x.Selected {
			f.files["b1"][i].Progress = 1
		}
	}
	for _, n := range []int{3, 4} {
		e.write(filepath.Join(e.root, "Show One", "Batch"), filepath.Base(epFile(n)))
		id, ep := int64(1), float64(n)
		if err := e.st.UpsertLocalFile(e.t.Context(), store.LocalFile{Path: "Show One/" + epFile(n), SeriesID: &id, EpFrom: &ep, EpTo: &ep,
			Status: store.FilePresent}); err != nil {
			e.t.Fatal(err)
		}
	}
	e.set("b1", func(t *client.Torrent) { t.State, t.Progress = client.StateCompleted, 1 })
	e.track()
	if d := e.downloads()["b1"]; d.State != store.DownloadCompleted {
		e.t.Fatalf("row %+v", d)
	}
	f.steps = nil
}

func TestPartialDownloadIsExtended(t *testing.T) {
	e, f := partialSetup(t)
	e.finishPartial(f)
	rep := e.dispatch(plan(partialPick(1)))
	if rep.Entries[0].Action != ActionAdded || rep.Entries[0].Err != nil {
		t.Fatalf("entry %+v", rep.Entries[0])
	}
	if len(f.adds) != 1 || len(f.removed) != 0 || !slices.Equal(f.steps, []string{"list", "select", "start"}) {
		t.Errorf("adds %d, removed %v, steps %v", len(f.adds), f.removed, f.steps)
	}
	if got, want := f.selected("b1"), []string{epFile(1), epFile(3), epFile(4)}; !slices.Equal(got, want) {
		t.Errorf("selected %v, want %v", got, want)
	}
	d := e.downloads()["b1"]
	if d.State != store.DownloadQueued || !slices.Equal(d.HeldEpisodes(), []int{1}) || *d.EpFrom != 1 || *d.EpTo != 4 {
		t.Errorf("row %+v", d)
	}
}

// Episode 3 was downloaded and deleted since, so selecting it again would do nothing, also when
// another episode is asked for with it. Episode 4 is on disk and stays selected.
func TestPartialDownloadOfADeletedFileIsAddedAnew(t *testing.T) {
	e, f := partialSetup(t)
	e.finishPartial(f)
	if err := os.Remove(filepath.Join(e.root, "Show One", epFile(3))); err != nil {
		t.Fatal(err)
	}
	rep := e.dispatch(plan(partialPick(1, 3)))
	if rep.Entries[0].Action != ActionAdded || len(f.adds) != 2 || !slices.Equal(f.deleted, []bool{false}) {
		t.Fatalf("entry %+v, adds %d, deleted files %v", rep.Entries[0], len(f.adds), f.deleted)
	}
	if got, want := f.selected("b1"), []string{epFile(1), epFile(3), epFile(4)}; !slices.Equal(got, want) {
		t.Errorf("selected %v, want %v", got, want)
	}
	if d := e.downloads()["b1"]; !slices.Equal(d.HeldEpisodes(), []int{1, 3}) {
		t.Errorf("row %+v", d)
	}
}

// Removing a torrent with its files deletes all of them: the episodes that are in the library
// must survive when the one selected later stalls.
func TestStalledExtensionKeepsLibraryFiles(t *testing.T) {
	e, f := partialSetup(t)
	e.finishPartial(f)
	e.dispatch(plan(partialPick(1)))
	dir := filepath.Join(e.root, "Show One", "Batch")
	e.write(dir, filepath.Base(epFile(1))) // created by the client, not complete
	e.set("b1", func(t *client.Torrent) { t.State, t.Progress = client.StateStalled, 0.6 })
	e.track()
	e.now = e.now.Add(7 * 3600e9)
	e.track()
	e.now = e.now.Add(7 * 3600e9)
	e.track()
	if d := e.downloads()["b1"]; d.State != store.DownloadRemoved || !strings.HasPrefix(d.Error, "stalled") {
		t.Fatalf("row %+v", d)
	}
	if !slices.Equal(f.deleted, []bool{false}) {
		t.Errorf("deleted files: %v", f.deleted)
	}
	for n, want := range map[int]bool{1: false, 3: true, 4: true} {
		if _, err := os.Stat(filepath.Join(dir, filepath.Base(epFile(n)))); (err == nil) != want {
			t.Errorf("episode %d on disk: %v, want %v", n, err == nil, want)
		}
	}
}

// Without library files in the torrent a stalled part goes with its files, like any other.
func TestStalledPartialIsRemoved(t *testing.T) {
	e, f := partialSetup(t)
	e.dispatch(plan(partialPick(3, 4)))
	e.set("b1", func(t *client.Torrent) { t.State = client.StateStalled })
	e.track()
	e.now = e.now.Add(7 * 3600e9)
	e.track()
	if !slices.Equal(f.deleted, []bool{true}) {
		t.Errorf("deleted files: %v", f.deleted)
	}
}

func TestPartialApprovalKeepsItsSelection(t *testing.T) {
	e, f := partialSetup(t)
	ent, err := e.d.GrabQueued(t.Context(), 0, partialPick(3, 4), "token:x")
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.st.GetApproval(t.Context(), ent.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Files == nil || a.Size != 200 || *a.EpFrom != 3 || *a.EpTo != 4 {
		t.Fatalf("approval %+v", a)
	}
	if _, err := e.d.Approve(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	e.checkPartial(f, 3, 4)
}

func TestMatchFilesWithoutTorrentFolder(t *testing.T) {
	list := []client.File{{Index: 5, Path: "b.mkv"}, {Index: 2, Path: "Subs/a.ass"}}
	got := matchFiles(list, []string{"Batch/Subs/a.ass", "Batch/b.mkv", "Batch/c.mkv"})
	if !slices.Equal(indexes(got), []int{2, 5}) {
		t.Errorf("matched %v", got)
	}
}
