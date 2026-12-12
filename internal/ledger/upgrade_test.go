// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func (f *fixture) upgrade(hash string, ep int, state store.UpgradeState) int64 {
	f.t.Helper()
	id, err := f.st.DownloadID(f.ctx, hash)
	if err != nil {
		f.t.Fatal(err)
	}
	uid, err := f.st.InsertUpgrade(f.ctx, store.Upgrade{SeriesID: 1, InfoHash: hash, Title: "better " + hash, DownloadID: &id,
		UpgradeSpec: store.UpgradeSpec{Episode: ep, OldPath: "S/03 720p.mkv"}, State: state, CreatedAt: f.now})
	if err != nil {
		f.t.Fatal(err)
	}
	return uid
}

func (f *fixture) finishUpgrade(id int64, state store.UpgradeState, note string) {
	f.t.Helper()
	if ok, err := f.st.FinishUpgrade(f.ctx, id, state, note, f.now); err != nil || !ok {
		f.t.Fatalf("finish upgrade: %v %v", ok, err)
	}
}

// TestUpgradeReplaced: on_disk -> upgrading while the better release downloads (also once it
// completed, until the old file is replaced) -> on_disk, upgraded, linked to the new file.
func TestUpgradeReplaced(t *testing.T) {
	f := newFixture(t)
	f.file("S/03 720p.mkv", 3, 3, store.FilePresent)
	expect(t, "on disk", f.reconcile(), "3:>on_disk(library)")

	f.download("up", 3, 3, store.DownloadDownloading, "")
	uid := f.upgrade("up", 3, store.UpgradeDownloading)
	expect(t, "upgrading", f.reconcile(), "3:on_disk>upgrading(dispatch)")

	f.download("up", 3, 3, store.DownloadCompleted, "")
	f.file("S/03 1080p.mkv", 3, 3, store.FilePresent)
	expect(t, "completed, not replaced yet", f.reconcile(), "")

	f.rm("S/03 720p.mkv")
	f.finishUpgrade(uid, store.UpgradeReplaced, "replaced")
	expect(t, "replaced", f.reconcile(), "3:upgrading>on_disk(library)")
	recs, _ := f.st.ListEpisodeStates(f.ctx)
	if recs[0].LocalPath != "S/03 1080p.mkv" || recs[0].Reason != "upgraded: S/03 1080p.mkv replaced S/03 720p.mkv" {
		t.Errorf("record: %+v", recs[0])
	}
	expect(t, "stable", f.reconcile(), "")
}

// TestUpgradeFailed: a stalled upgrade leaves the episode on disk with the old file; it is
// never wanted, removed or downloading because of it.
func TestUpgradeFailed(t *testing.T) {
	f := newFixture(t)
	f.file("S/03 720p.mkv", 3, 3, store.FilePresent)
	f.reconcile()
	f.download("up", 3, 3, store.DownloadQueued, "")
	uid := f.upgrade("up", 3, store.UpgradeDownloading)
	expect(t, "upgrading", f.reconcile(), "3:on_disk>upgrading(dispatch)")

	f.download("up", 3, 3, store.DownloadRemoved, "stalled: no seeds for 6h0m0s")
	expect(t, "stalled", f.reconcile(), "3:upgrading>on_disk(dispatch)")
	f.finishUpgrade(uid, store.UpgradeFailed, "download removed")
	expect(t, "stable", f.reconcile(), "")
	expect(t, "states", f.states(), "3=on_disk")
}

// TestUpgradingFileDeleted: the user deletes the file while its upgrade downloads: the
// deletion counts as any other (acquired_removed), and the finished download brings it back.
func TestUpgradingFileDeleted(t *testing.T) {
	f := newFixture(t)
	f.file("S/03 720p.mkv", 3, 3, store.FilePresent)
	f.reconcile()
	f.download("up", 3, 3, store.DownloadDownloading, "")
	f.upgrade("up", 3, store.UpgradeDownloading)
	f.reconcile()
	f.rm("S/03 720p.mkv")
	expect(t, "deleted", f.reconcile(), "3:upgrading>acquired_removed(library)")
}

func TestAllowedUpgrading(t *testing.T) {
	for _, c := range []struct {
		from, to State
		actor    string
		want     bool
	}{
		{OnDisk, Upgrading, ActorDispatch, true},
		{Upgrading, OnDisk, ActorDispatch, true},
		{Upgrading, OnDisk, ActorLibrary, true},
		{Upgrading, AcquiredRemoved, ActorLibrary, true},
		{Upgrading, Wanted, ActorLibrary, true},
		{Wanted, Upgrading, ActorDispatch, false},
		{OnDisk, Upgrading, ActorLibrary, false},
		{Upgrading, Downloading, ActorDispatch, false},
		{Upgrading, Skipped, ActorUser, true},
		{Upgrading, Upgrading, ActorDispatch, false},
	} {
		if got := Allowed(c.from, c.to, c.actor); got != c.want {
			t.Errorf("Allowed(%s, %s, %s) = %v, want %v", c.from, c.to, c.actor, got, c.want)
		}
	}
	if Excludes(Upgrading) {
		t.Error("upgrading keeps nothing out: the file is on disk")
	}
}
