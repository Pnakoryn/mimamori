// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func ptr[T any](v T) *T { return &v }

type fixture struct {
	t   *testing.T
	ctx context.Context
	st  *store.Store
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, Monitored: true, AiringStatus: "FINISHED", Episodes: ptr(12)}); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, ctx: ctx, st: st, now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
}

func (f *fixture) file(path string, from, to float64, status store.FileStatus) {
	f.t.Helper()
	if err := f.st.UpsertLocalFile(f.ctx, store.LocalFile{Path: path, SeriesID: ptr(int64(1)), EpFrom: &from, EpTo: &to,
		Status: status}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) rm(path string) {
	f.t.Helper()
	if err := f.st.DeleteLocalFile(f.ctx, path); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) download(hash string, from, to int, state store.DownloadState, errText string) {
	f.t.Helper()
	if err := f.st.UpsertDownload(f.ctx, store.Download{InfoHash: hash, SeriesID: ptr(int64(1)), EpFrom: &from, EpTo: &to,
		State: state, AddedAt: f.now, Error: errText}); err != nil {
		f.t.Fatal(err)
	}
}

// reconcile runs Reconcile and returns its transitions as "ep:from>to(actor)".
func (f *fixture) reconcile() string {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	ts, err := Reconcile(f.ctx, f.st, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, t := range ts {
		out = append(out, fmt.Sprintf("%d:%s>%s(%s)", t.Episode, t.From, t.To, t.Actor))
	}
	return strings.Join(out, " ")
}

func (f *fixture) states() string {
	f.t.Helper()
	recs, err := f.st.ListEpisodeStates(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, fmt.Sprintf("%d=%s", r.Episode, r.State))
	}
	return strings.Join(out, " ")
}

func expect(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// TestDeleteAfterDownload is the reason for the ledger: a downloaded episode that is
// deleted is not wanted again, a user request brings it back.
func TestDeleteAfterDownload(t *testing.T) {
	f := newFixture(t)
	f.download("aa", 3, 3, store.DownloadQueued, "")
	expect(t, "added", f.reconcile(), "3:>downloading(dispatch)")
	expect(t, "again", f.reconcile(), "")

	f.download("aa", 3, 3, store.DownloadCompleted, "")
	f.file("S/03.mkv", 3, 3, store.FilePresent)
	expect(t, "completed", f.reconcile(), "3:downloading>on_disk(library)")
	recs, _ := f.st.ListEpisodeStates(f.ctx)
	if recs[0].DownloadID == nil || recs[0].LocalPath != "S/03.mkv" {
		t.Errorf("links lost: %+v", recs[0])
	}

	f.rm("S/03.mkv")
	expect(t, "deleted", f.reconcile(), "3:on_disk>acquired_removed(library)")
	expect(t, "stays removed", f.reconcile(), "")

	if err := f.st.UpsertSeries(f.ctx, store.Series{ID: 1, Progress: 3}); err != nil {
		t.Fatal(err)
	}
	expect(t, "watched", f.reconcile(), "3:acquired_removed>watched(list)")

	ts, err := Request(f.ctx, f.st, 1, []int{3}, "", f.now)
	if err != nil || len(ts) != 1 || ts[0].From != Watched || ts[0].Actor != ActorUser {
		t.Fatalf("request = %+v, %v", ts, err)
	}
	expect(t, "requested stays wanted", f.reconcile(), "")
	expect(t, "states", f.states(), "3=wanted")

	hist, err := f.st.ListEpisodeHistory(f.ctx, 1, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, h := range hist {
		reasons = append(reasons, h.Actor+": "+h.Reason)
	}
	want := "dispatch: downloading torrent aa | library: in the library: S/03.mkv | " +
		"library: removed_by_user | list: watched (list progress 3) | user: requested again"
	expect(t, "history", strings.Join(reasons, " | "), want)
}

func TestStallThenFallback(t *testing.T) {
	f := newFixture(t)
	f.download("aa", 5, 5, store.DownloadStalled, "")
	expect(t, "added", f.reconcile(), "5:>downloading(dispatch)")
	f.download("aa", 5, 5, store.DownloadRemoved, "stalled: no seeds for 6h0m0s")
	expect(t, "stalled", f.reconcile(), "5:downloading>wanted(dispatch)")
	recs, _ := f.st.ListEpisodeStates(f.ctx)
	if !strings.Contains(recs[0].Reason, "stalled: no seeds") {
		t.Errorf("reason %q", recs[0].Reason)
	}
	f.download("bb", 5, 5, store.DownloadQueued, "")
	expect(t, "fallback", f.reconcile(), "5:wanted>downloading(dispatch)")
	f.download("bb", 5, 5, store.DownloadFailed, "the client reports an error")
	expect(t, "failed", f.reconcile(), "5:downloading>wanted(dispatch)")
}

func TestCompletedButNotInLibrary(t *testing.T) {
	f := newFixture(t)
	f.download("aa", 1, 2, store.DownloadQueued, "")
	f.file("S/01.mkv", 1, 1, store.FilePresent)
	expect(t, "added", f.reconcile(), "1:>on_disk(library) 2:>downloading(dispatch)")
	f.download("aa", 1, 2, store.DownloadCompleted, "")
	expect(t, "completed", f.reconcile(), "2:downloading>acquired_removed(dispatch)")
	// A completed download the ledger never saw (adopted and finished in one pass).
	f.download("bb", 7, 7, store.DownloadCompleted, "")
	expect(t, "unseen", f.reconcile(), "7:>acquired_removed(dispatch)")
	// The file shows up after all.
	f.file("S/07.mkv", 7, 7, store.FilePresent)
	expect(t, "late file", f.reconcile(), "7:acquired_removed>on_disk(library)")
}

func TestRenameAndReidentify(t *testing.T) {
	f := newFixture(t)
	f.file("S/01.mkv", 1, 1, store.FilePresent)
	f.file("S/02.mkv", 2, 2, store.FilePresent)
	expect(t, "scan", f.reconcile(), "1:>on_disk(library) 2:>on_disk(library)")

	// Renamed (organise, or by hand): the episode follows the file without a transition.
	f.rm("S/01.mkv")
	f.file("S/Show - 01.mkv", 1, 1, store.FilePresent)
	expect(t, "renamed", f.reconcile(), "")
	recs, _ := f.st.ListEpisodeStates(f.ctx)
	if recs[0].LocalPath != "S/Show - 01.mkv" || recs[0].LocalFileID == nil {
		t.Errorf("not relinked: %+v", recs[0])
	}

	// Still there, no longer placed: wanted again, not removed.
	f.file("S/02.mkv", 2, 2, store.FileUnknown)
	expect(t, "re-identified", f.reconcile(), "2:on_disk>wanted(library)")
	expect(t, "states", f.states(), "1=on_disk 2=wanted")
}

func TestUserStatesAreKept(t *testing.T) {
	f := newFixture(t)
	if _, err := Skip(f.ctx, f.st, 1, []int{4}, "", f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := Block(f.ctx, f.st, 1, []int{5}, "batch only", f.now); err != nil {
		t.Fatal(err)
	}
	f.download("aa", 4, 5, store.DownloadQueued, "")
	f.file("S/05.mkv", 5, 5, store.FilePresent)
	expect(t, "facts", f.reconcile(), "")
	expect(t, "states", f.states(), "4=skipped 5=blocked")
}

func TestSetRejectsForbiddenTransitions(t *testing.T) {
	f := newFixture(t)
	if _, err := Set(f.ctx, f.st, 1, []int{1, 2}, Watched, ActorLibrary, "", f.now); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("library -> watched: %v", err)
	}
	if _, err := Set(f.ctx, f.st, 1, []int{1}, "gone", ActorUser, "", f.now); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("unknown state: %v", err)
	}
	expect(t, "nothing applied", f.states(), "")
	ts, err := Set(f.ctx, f.st, 1, []int{1, 1, 2}, Skipped, "approval", "rejected in the approval queue", f.now)
	if err != nil || len(ts) != 2 {
		t.Fatalf("approval skip = %+v, %v", ts, err)
	}
	if ts, err := Skip(f.ctx, f.st, 1, []int{1}, "", f.now); err != nil || len(ts) != 0 {
		t.Errorf("skipping again = %+v, %v", ts, err)
	}
}

func TestAllowed(t *testing.T) {
	cases := []struct {
		from, to State
		actor    string
		want     bool
	}{
		{"", OnDisk, ActorLibrary, true},
		{AcquiredRemoved, OnDisk, ActorLibrary, true},
		{Skipped, OnDisk, ActorLibrary, false},
		{OnDisk, AcquiredRemoved, ActorLibrary, true},
		{Downloading, AcquiredRemoved, ActorLibrary, false},
		{AcquiredRemoved, Downloading, ActorDispatch, false},
		{Wanted, Downloading, ActorDispatch, true},
		{Downloading, Wanted, ActorDispatch, true},
		{OnDisk, Wanted, ActorDispatch, false},
		{AcquiredRemoved, Watched, ActorList, true},
		{OnDisk, Watched, ActorList, false},
		{AcquiredRemoved, Wanted, ActorUser, true},
		{Wanted, OnDisk, ActorUser, false},
		{Wanted, Wanted, ActorUser, false},
	}
	for _, c := range cases {
		if got := Allowed(c.from, c.to, c.actor); got != c.want {
			t.Errorf("Allowed(%q, %q, %s) = %v", c.from, c.to, c.actor, got)
		}
	}
}

// TestFileOfActiveDownload: a torrent client creates a download's files before any data
// arrives, so a file counts only once its download completed.
func TestFileOfActiveDownload(t *testing.T) {
	// fileAt writes S/03.mkv (the same row on every call) with the given mtime.
	fileAt := func(f *fixture, mtime time.Time) {
		f.t.Helper()
		if err := f.st.UpsertLocalFile(f.ctx, store.LocalFile{Path: "S/03.mkv", SeriesID: ptr(int64(1)),
			EpFrom: ptr(3.0), EpTo: ptr(3.0), Status: store.FilePresent, MTime: mtime}); err != nil {
			f.t.Fatal(err)
		}
	}
	// dispatched starts download aa for episode 3 and lets it preallocate its file.
	dispatched := func(t *testing.T, f *fixture) {
		f.download("aa", 3, 3, store.DownloadQueued, "")
		expect(t, "dispatched", f.reconcile(), "3:>downloading(dispatch)")
		fileAt(f, f.now)
		f.download("aa", 3, 3, store.DownloadDownloading, "")
	}
	// vanish marks download aa gone from the client, last seen at progress p.
	vanish := func(f *fixture, p float64) {
		f.t.Helper()
		if err := f.st.UpsertDownload(f.ctx, store.Download{InfoHash: "aa", SeriesID: ptr(int64(1)), EpFrom: ptr(3), EpTo: ptr(3),
			State: store.DownloadRemoved, AddedAt: f.now, Error: store.VanishedError, Progress: p}); err != nil {
			f.t.Fatal(err)
		}
	}
	// uncounted ends download aa unfinished: the episode goes back to wanted with the file.
	uncounted := func(t *testing.T, f *fixture, state store.DownloadState, what string) {
		dispatched(t, f)
		expect(t, "active", f.reconcile(), "")
		f.download("aa", 3, 3, state, "gone")
		expect(t, "ended", f.reconcile(), "3:downloading>wanted(dispatch)")
		recs, _ := f.st.ListEpisodeStates(f.ctx)
		if recs[0].LocalFileID == nil || recs[0].LocalPath != "S/03.mkv" ||
			recs[0].Reason != "torrent aa: "+what+" before it finished; S/03.mkv is not counted" {
			t.Errorf("record: %+v", recs[0])
		}
	}
	for _, c := range []struct {
		name string
		run  func(t *testing.T, f *fixture)
	}{
		{"a: active download, file on disk -> stays downloading", func(t *testing.T, f *fixture) {
			dispatched(t, f)
			expect(t, "active", f.reconcile(), "")
			f.download("aa", 3, 3, store.DownloadStalled, "")
			expect(t, "stalled", f.reconcile(), "")
			expect(t, "states", f.states(), "3=downloading")
		}},
		{"b: completed -> on_disk", func(t *testing.T, f *fixture) {
			dispatched(t, f)
			expect(t, "active", f.reconcile(), "")
			f.download("aa", 3, 3, store.DownloadCompleted, "")
			expect(t, "completed", f.reconcile(), "3:downloading>on_disk(library)")
		}},
		{"c: removed -> wanted, file not counted", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadRemoved, "removed")
		}},
		{"c: failed -> wanted, file not counted", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadFailed, "failed")
		}},
		{"c: vanished last seen complete -> on_disk", func(t *testing.T, f *fixture) {
			dispatched(t, f)
			expect(t, "active", f.reconcile(), "")
			vanish(f, 1)
			expect(t, "vanished", f.reconcile(), "3:downloading>on_disk(library)")
		}},
		{"c: vanished at 40% -> wanted, file not counted", func(t *testing.T, f *fixture) {
			dispatched(t, f)
			expect(t, "active", f.reconcile(), "")
			vanish(f, 0.4)
			expect(t, "vanished", f.reconcile(), "3:downloading>wanted(dispatch)")
			recs, _ := f.st.ListEpisodeStates(f.ctx)
			if recs[0].LocalFileID == nil || recs[0].LocalPath != "S/03.mkv" ||
				recs[0].Reason != "torrent aa: gone from the client at 40%; S/03.mkv is not counted" {
				t.Errorf("record: %+v", recs[0])
			}
		}},
		{"c: on_disk, its old download vanished at 0% -> stays on_disk", func(t *testing.T, f *fixture) {
			// The file was counted when the download vanished before the progress column; the migration gave the row progress 0.
			dispatched(t, f)
			expect(t, "active", f.reconcile(), "")
			vanish(f, 1)
			expect(t, "counted", f.reconcile(), "3:downloading>on_disk(library)")
			vanish(f, 0)
			expect(t, "migrated", f.reconcile(), "")
			expect(t, "states", f.states(), "3=on_disk")
		}},
		{"c2: same unchanged file -> stays wanted", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadRemoved, "removed")
			expect(t, "again", f.reconcile(), "")
			fileAt(f, f.now.Add(-time.Minute)) // rescanned, not modified
			expect(t, "rescanned", f.reconcile(), "")
			expect(t, "states", f.states(), "3=wanted")
		}},
		{"c2: a new download over the uncounted file -> downloading", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadRemoved, "removed")
			f.download("bb", 3, 3, store.DownloadQueued, "")
			expect(t, "fallback", f.reconcile(), "3:wanted>downloading(dispatch)")
			expect(t, "active", f.reconcile(), "")
		}},
		{"c3: file modified after -> on_disk", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadRemoved, "removed")
			fileAt(f, f.now.Add(time.Second))
			expect(t, "modified", f.reconcile(), "3:wanted>on_disk(library)")
		}},
		{"c3: another file -> on_disk", func(t *testing.T, f *fixture) {
			uncounted(t, f, store.DownloadRemoved, "removed")
			f.file("S/03 v2.mkv", 3, 3, store.FilePresent)
			expect(t, "other file", f.reconcile(), "3:wanted>on_disk(library)")
			recs, _ := f.st.ListEpisodeStates(f.ctx)
			if recs[0].LocalPath != "S/03 v2.mkv" {
				t.Errorf("record: %+v", recs[0])
			}
		}},
		{"d: no download, file appears -> on_disk", func(t *testing.T, f *fixture) {
			fileAt(f, f.now)
			expect(t, "appeared", f.reconcile(), "3:>on_disk(library)")
		}},
		{"e: on_disk + upgrade download -> upgrading", func(t *testing.T, f *fixture) {
			f.file("S/03 720p.mkv", 3, 3, store.FilePresent)
			expect(t, "on disk", f.reconcile(), "3:>on_disk(library)")
			f.download("up", 3, 3, store.DownloadDownloading, "")
			f.upgrade("up", 3, store.UpgradeDownloading)
			expect(t, "upgrading", f.reconcile(), "3:on_disk>upgrading(dispatch)")
		}},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, newFixture(t)) })
	}
}
