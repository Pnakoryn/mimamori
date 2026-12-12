// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestGrabAddsLikeADispatchedPick(t *testing.T) {
	// Mode approve (Queue) does not matter: the user's choice is the approval.
	e := setup(t, func(o *Options) { o.Queue = true })
	ctx := context.Background()
	entry, err := e.d.Grab(ctx, 0, pick(1, "aaa", 3, 4))
	if err != nil || entry.Action != ActionAdded || len(e.fc.adds) != 1 {
		t.Fatalf("entry %+v, err %v, adds %d", entry, err, len(e.fc.adds))
	}
	req := e.fc.adds[0]
	if req.SavePath != filepath.Join(e.root, "Show One") || len(req.Tags) != 2 || req.Tags[0] != client.Tag {
		t.Errorf("request %+v", req)
	}
	if d := e.downloads()["aaa"]; d.State != store.DownloadQueued || *d.EpFrom != 3 || *d.EpTo != 4 {
		t.Errorf("row %+v", d)
	}
	recs, _ := ledger.Load(ctx, e.st, 1)
	if recs[1][3].State != ledger.Downloading || recs[1][4].State != ledger.Downloading {
		t.Errorf("ledger %+v", recs[1])
	}

	// Tracked already: not added again.
	entry, err = e.d.Grab(ctx, 0, pick(1, "aaa", 3, 4))
	if err != nil || entry.Action != ActionSkipped || len(e.fc.adds) != 1 {
		t.Errorf("second grab %+v, %v, adds %d", entry, err, len(e.fc.adds))
	}

	// A torrent the client holds already is adopted.
	e.fc.torrents["ccc"] = client.Torrent{Hash: "ccc", State: client.StateDownloading, SavePath: "/dl/x",
		Tags: []string{client.Tag, "mimamori-1"}}
	if entry, err = e.d.Grab(ctx, 0, pick(1, "ccc", 5)); err != nil || entry.Action != ActionAdopted || len(e.fc.adds) != 1 {
		t.Errorf("adopt %+v, %v", entry, err)
	}

	// A completed download is added again: the user asks for it.
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "ddd", SeriesID: ptrTo(int64(1)), EpFrom: ptrTo(7), EpTo: ptrTo(7),
		State: store.DownloadCompleted, AddedAt: e.now}); err != nil {
		t.Fatal(err)
	}
	if entry, err = e.d.Grab(ctx, 0, pick(1, "ddd", 7)); err != nil || entry.Action != ActionAdded || len(e.fc.adds) != 2 {
		t.Errorf("again %+v, %v, adds %d", entry, err, len(e.fc.adds))
	}
	if d := e.downloads()["ddd"]; d.State != store.DownloadQueued {
		t.Errorf("row after again %+v", d)
	}

	// A failed download is retried, and the dead torrent the client still lists (the built-in
	// client: refused over an existing file) is removed keeping its files, not adopted.
	e.set("ddd", func(t *client.Torrent) {
		t.State, t.ClientState, t.Error = client.StateFailed, client.ClientStateRefused, "ep.mkv already exists"
	})
	e.track()
	if d := e.downloads()["ddd"]; d.State != store.DownloadFailed {
		t.Fatalf("row of the failed torrent %+v", d)
	}
	removed := len(e.fc.removed)
	if entry, err = e.d.Grab(ctx, 0, pick(1, "ddd", 7)); err != nil || entry.Action != ActionAdded || len(e.fc.adds) != 3 {
		t.Errorf("retry %+v, %v, adds %d", entry, err, len(e.fc.adds))
	}
	if len(e.fc.removed) != removed+1 || e.fc.removed[removed] != "ddd" || e.fc.deleted[removed] {
		t.Errorf("the failed torrent was not removed keeping its files: %v %v", e.fc.removed, e.fc.deleted)
	}
	if d := e.downloads()["ddd"]; d.State != store.DownloadQueued || d.Error != "" {
		t.Errorf("row after the retry %+v", d)
	}

	// The same without a row: a refused entry found in the client is not adopted either.
	e.fc.torrents["eee"] = client.Torrent{Hash: "eee", State: client.StateFailed, ClientState: client.ClientStateRefused,
		SavePath: "/dl/x", Tags: []string{client.Tag, "mimamori-1"}}
	if entry, err = e.d.Grab(ctx, 0, pick(1, "eee", 8)); err != nil || entry.Action != ActionAdded || len(e.fc.adds) != 4 {
		t.Errorf("a refused torrent without a row %+v, %v, adds %d", entry, err, len(e.fc.adds))
	}
}

// A scheduled run never retries a download the built-in client refused: the release is
// picked again, but nothing is removed or added for its hash and the row keeps the refusal.
// The owner retries it ("Try again", a grab).
func TestDispatchDoesNotRetryARefusedDownload(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	reason := (&client.InTheWayError{Path: "/library/Show One/Show - 01.mkv"}).Error()
	e.set("aaa", func(t *client.Torrent) {
		t.State, t.ClientState, t.Error = client.StateFailed, client.ClientStateRefused, reason
	})
	e.track()
	adds, removed := len(e.fc.adds), len(e.fc.removed)

	rep := e.dispatch(plan(pick(1, "aaa", 1)))
	if rep.Count(ActionSkipped) != 1 || len(e.fc.adds) != adds || len(e.fc.removed) != removed {
		t.Errorf("report %+v, adds %d, removed %v", rep.Entries, len(e.fc.adds)-adds, e.fc.removed[removed:])
	}
	if d := e.downloads()["aaa"]; d.State != store.DownloadFailed || d.Error != reason {
		t.Errorf("row %+v", d)
	}
}

// A torrent that failed once (a share that was away) and recovered in the client is the owner's
// progress: grabbing the release again adopts it where it is, and removes nothing.
func TestGrabOfAFailedDownloadAdoptsTheRecoveredTorrent(t *testing.T) {
	e := setup(t, nil)
	ctx := context.Background()
	e.dispatch(plan(pick(1, "aaa", 1), pick(1, "bbb", 2), pick(1, "ccc", 3)))
	for _, h := range []string{"aaa", "bbb", "ccc"} {
		e.set(h, func(t *client.Torrent) { t.State, t.ClientState = client.StateFailed, "error" })
	}
	e.track()
	e.set("aaa", func(t *client.Torrent) {
		t.State, t.ClientState, t.Progress, t.SavePath = client.StateDownloading, "downloading", 0.9, "/mnt/owner/Show"
	})
	delete(e.fc.torrents, "ccc")
	adds := len(e.fc.adds)

	// Recovered: adopted, the row follows the live torrent.
	entry, err := e.d.Grab(ctx, 0, pick(1, "aaa", 1))
	if err != nil || entry.Action != ActionAdopted || len(e.fc.adds) != adds || len(e.fc.removed) != 0 {
		t.Fatalf("grab of the recovered torrent %+v, %v, adds %d, removed %v", entry, err, len(e.fc.adds)-adds, e.fc.removed)
	}
	if d := e.downloads()["aaa"]; d.State != store.DownloadDownloading || d.SavePath != "/mnt/owner/Show" || d.Error != "" || d.FinishedAt != nil {
		t.Errorf("row of the recovered torrent %+v", d)
	}
	if tr := e.fc.torrents["aaa"]; tr.Progress != 0.9 || tr.SavePath != "/mnt/owner/Show" {
		t.Errorf("the recovered torrent changed: %+v", tr)
	}

	// Still failed in the client, and not a refusal: left alone.
	entry, err = e.d.Grab(ctx, 0, pick(1, "bbb", 2))
	if err != nil || entry.Action != ActionSkipped || len(e.fc.adds) != adds || len(e.fc.removed) != 0 {
		t.Errorf("grab of a torrent that is still failed %+v, %v, removed %v", entry, err, e.fc.removed)
	}

	// Gone from the client: added anew.
	entry, err = e.d.Grab(ctx, 0, pick(1, "ccc", 3))
	if err != nil || entry.Action != ActionAdded || len(e.fc.adds) != adds+1 || len(e.fc.removed) != 0 {
		t.Errorf("grab of a failed download whose torrent is gone %+v, %v, removed %v", entry, err, e.fc.removed)
	}
	if d := e.downloads()["ccc"]; d.State != store.DownloadQueued || d.Error != "" {
		t.Errorf("row after adding anew %+v", d)
	}
}

// A failed torrent without a row (a database reset) that is not a refusal is adopted by a run
// and by a grab like any other torrent the client holds: never removed.
func TestFailedTorrentWithoutRowIsNotRemoved(t *testing.T) {
	e := setup(t, nil)
	failed := client.Torrent{State: client.StateFailed, ClientState: "error", Progress: 0.5, SavePath: "/mnt/owner/Show",
		Tags: []string{client.Tag, "mimamori-1"}}
	failed.Hash = "aaa"
	e.fc.torrents["aaa"] = failed
	failed.Hash = "bbb"
	e.fc.torrents["bbb"] = failed

	rep := e.dispatch(plan(pick(1, "aaa", 1)))
	if len(rep.Entries) != 1 || rep.Entries[0].Action != ActionAdopted {
		t.Errorf("run over a failed torrent without a row: %+v", rep.Entries)
	}
	entry, err := e.d.Grab(context.Background(), 0, pick(1, "bbb", 2))
	if err != nil || entry.Action != ActionAdopted {
		t.Errorf("grab of a failed torrent without a row: %+v, %v", entry, err)
	}
	if len(e.fc.removed) != 0 || len(e.fc.adds) != 0 {
		t.Errorf("removed %v, adds %d: want the torrents left as they are", e.fc.removed, len(e.fc.adds))
	}
	if dl := e.downloads(); dl["aaa"].State != store.DownloadFailed || dl["aaa"].SavePath != "/mnt/owner/Show" || dl["bbb"].State != store.DownloadFailed {
		t.Errorf("rows %+v", dl)
	}
}

func TestGrabFailureChangesNothing(t *testing.T) {
	e := setup(t, nil)
	e.fc.addErr = os.ErrPermission
	entry, err := e.d.Grab(context.Background(), 0, pick(1, "aaa", 3))
	if err == nil || entry.Action != ActionFailed || len(e.downloads()) != 0 {
		t.Errorf("entry %+v, err %v, rows %v", entry, err, e.downloads())
	}
	if _, err := e.d.Grab(context.Background(), 0, pick(1, "", 3)); err == nil {
		t.Error("a release without info hash was grabbed")
	}
}

func TestGrabInDryRunOnlyReports(t *testing.T) {
	e := setup(t, func(o *Options) { o.DryRun = true })
	entry, err := e.d.Grab(context.Background(), 0, pick(1, "aaa", 3))
	if err != nil || entry.Action != ActionWouldAdd || entry.SavePath != filepath.Join(e.root, "Show One") {
		t.Fatalf("entry %+v, %v", entry, err)
	}
	if e.fc.calls() != 0 || len(e.downloads()) != 0 {
		t.Errorf("dry run: %d client calls, rows %v", e.fc.calls(), e.downloads())
	}
	if _, err := os.Stat(filepath.Join(e.root, "Show One")); err == nil {
		t.Error("dry run created a folder")
	}
}

func ptrTo[T any](v T) *T { return &v }
