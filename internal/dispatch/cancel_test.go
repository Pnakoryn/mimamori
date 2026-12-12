// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// skip skips episode 3 the way the web UI does: the ledger, the request, the upgrade.
func (e *env) skip() map[int]CancelOutcome {
	e.t.Helper()
	ctx := context.Background()
	if _, err := ledger.Skip(ctx, e.st, 1, []int{3}, "skipped in the web UI", e.now); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.EndReplacement(ctx, 1, 3); err != nil {
		e.t.Fatal(err)
	}
	outs, err := e.d.CancelUpgrades(ctx, 1, []int{3}, ledger.ActorUser, "skipped in the web UI")
	if err != nil {
		e.t.Fatal(err)
	}
	return outs
}

// checkCancelled checks what a cancelled replacement of episode 3 leaves: the upgrade ended
// as cancelled, its torrent (only that one) removed with its data, the old file and its row
// kept, the download recorded as removed, and nothing wanted for the episode.
func (e *env) checkCancelled(dir string) {
	e.t.Helper()
	ctx := context.Background()
	if ups := e.upgrades(); len(ups) != 1 || ups[0].State != store.UpgradeCancelled {
		e.t.Errorf("upgrades %+v", ups)
	}
	// The old torrent may have left the client before (a replacement step that came that
	// far), but never with its data.
	for i, h := range e.fc.removed {
		if e.fc.deleted[i] != (h == "new") {
			e.t.Errorf("removed %v (with data %v), want only new with its data", e.fc.removed, e.fc.deleted)
		}
	}
	if !slices.Contains(e.fc.removed, "new") {
		e.t.Errorf("removed %v, want new", e.fc.removed)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		e.t.Errorf("old file touched: %v", err)
	}
	if !slices.ContainsFunc(e.files(), func(f store.LocalFile) bool { return f.Path == "Show One/"+oldName }) {
		e.t.Errorf("old file row gone: %+v", e.files())
	}
	if d := e.downloads()["new"]; d.State != store.DownloadRemoved {
		e.t.Errorf("download new = %+v", d)
	}
	res, err := wanted.New(e.st, nil).Series(ctx, 1)
	if err != nil || slices.Contains(res.Wanted, 3) || len(res.Replace) != 0 {
		e.t.Errorf("wanted %v replace %v %v", res.Wanted, res.Replace, err)
	}
	// The next pass settles nothing: the old file is never replaced.
	if rep := e.track(); len(rep.Upgraded)+len(rep.UpgradeFailed)+len(rep.Errors) != 0 {
		e.t.Errorf("after the cancel: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		e.t.Errorf("old file replaced after the cancel: %v", err)
	}
}

// Skipping an episode whose replacement is downloading cancels the replacement.
func TestSkipCancelsDownloadingReplacement(t *testing.T) {
	e, dir := upgradeSetup(t)
	e.requestReplacement()
	outs := e.skip()
	if o := outs[3]; !o.Cancelled || o.Shared || len(o.Problems) != 0 {
		t.Fatalf("outcome %+v", outs)
	}
	e.checkCancelled(dir)
}

// Skipping an episode whose replacement is downloaded but could not be put in place yet (the
// recycle folder is blocked) cancels it too, and the downloaded file leaves the library.
func TestSkipCancelsReplacementWaitingToBePutInPlace(t *testing.T) {
	e, dir := upgradeSetup(t)
	e.requestReplacement()
	e.write(e.root, RecycleDir)
	e.set("new", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, newName })
	e.sc.onScan = func(int64) {
		e.write(dir, newName)
		e.fileRow("Show One/"+newName, store.FilePresent)
	}
	if rep := e.track(); len(rep.Errors) != 1 || len(rep.Upgraded) != 0 {
		t.Fatalf("errors %v upgraded %+v", rep.Errors, rep.Upgraded)
	}
	e.sc.onScan = nil
	if o := e.skip()[3]; !o.Cancelled || len(o.Problems) != 0 {
		t.Fatalf("outcome %+v", o)
	}
	if _, err := os.Stat(filepath.Join(dir, newName)); !os.IsNotExist(err) {
		t.Errorf("downloaded file left in the library: %v", err)
	}
	if slices.ContainsFunc(e.files(), func(f store.LocalFile) bool { return f.Path == "Show One/"+newName }) {
		t.Errorf("downloaded file's row left: %+v", e.files())
	}
	e.checkCancelled(dir)
}

// A replacement waiting in the approval queue leaves the queue.
func TestSkipRemovesQueuedReplacement(t *testing.T) {
	e := setup(t, nil)
	ctx := context.Background()
	spec := &store.UpgradeSpec{Episode: 3, OldFileID: 1, OldPath: "Show One/" + oldName}
	id, err := e.st.InsertApproval(ctx, store.Approval{SeriesID: 1, InfoHash: "new", Title: newName, Episodes: []int{3},
		Upgrade: spec, CreatedAt: e.now, ExpiresAt: e.now.Add(24 * 3600e9)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.st.InsertApproval(ctx, store.Approval{SeriesID: 1, InfoHash: "four", Title: "four", Episodes: []int{4},
		CreatedAt: e.now, ExpiresAt: e.now.Add(24 * 3600e9)})
	if err != nil {
		t.Fatal(err)
	}
	outs, err := e.d.CancelUpgrades(ctx, 1, []int{3}, ledger.ActorUser, "skipped")
	if err != nil || outs[3].Approvals != 1 {
		t.Fatalf("outcome %+v %v", outs, err)
	}
	if a, _ := e.st.GetApproval(ctx, id); a.Status == store.ApprovalPending {
		t.Errorf("queued replacement still pending: %+v", a)
	}
	if a, _ := e.st.GetApproval(ctx, other); a.Status != store.ApprovalPending {
		t.Errorf("another pick left the queue: %+v", a)
	}
}

// A download that other episodes still wait for goes on; the last cancel removes it.
func TestCancelKeepsSharedDownload(t *testing.T) {
	e, dir := upgradeSetup(t)
	ctx := context.Background()
	ups := e.upgrades()
	four := ups[0]
	four.ID, four.Episode = 0, 4
	if _, err := e.st.InsertUpgrade(ctx, four); err != nil {
		t.Fatal(err)
	}
	outs, err := e.d.CancelUpgrades(ctx, 1, []int{3}, ledger.ActorUser, "skipped")
	if err != nil || !outs[3].Shared || outs[3].Cancelled {
		t.Fatalf("outcome %+v %v", outs, err)
	}
	if len(e.fc.removed) != 0 {
		t.Errorf("shared download removed: %v", e.fc.removed)
	}
	if _, err := os.Stat(filepath.Join(dir, oldName)); err != nil {
		t.Errorf("old file touched: %v", err)
	}
	outs, err = e.d.CancelUpgrades(ctx, 1, []int{4}, ledger.ActorUser, "skipped")
	if err != nil || !outs[4].Cancelled {
		t.Fatalf("outcome %+v %v", outs, err)
	}
	if !slices.Equal(e.fc.removed, []string{"new"}) {
		t.Errorf("removed %v", e.fc.removed)
	}
}

// blockingList is a client whose List waits until release is closed, after closing entered.
type blockingList struct {
	*fakeClient
	once             sync.Once
	entered, release chan struct{}
}

func (b *blockingList) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.fakeClient.List(ctx, tag)
}

// A cancel from the web UI's own Dispatcher waits for the orchestrator's Track pass on
// another Dispatcher of the same store to end: their store writes never interleave.
func TestCancelWaitsForTrackOfAnotherDispatcher(t *testing.T) {
	e := setup(t, nil)
	ctx := context.Background()
	bl := &blockingList{fakeClient: e.fc, entered: make(chan struct{}), release: make(chan struct{})}
	tracker := New(e.st, bl, e.sc, e.d.opts)
	trackDone := make(chan error, 1)
	go func() {
		_, err := tracker.Track(ctx)
		trackDone <- err
	}()
	<-bl.entered

	cancelDone := make(chan error, 1)
	go func() {
		_, err := e.d.CancelUpgrades(ctx, 1, []int{3}, ledger.ActorUser, "skipped in the web UI")
		cancelDone <- err
	}()
	select {
	case err := <-cancelDone:
		t.Fatalf("CancelUpgrades ran while Track was inside its pass (err %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(bl.release)
	if err := <-trackDone; err != nil {
		t.Fatal(err)
	}
	if err := <-cancelDone; err != nil {
		t.Fatal(err)
	}
}
