// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/organise"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func organiseSetup(t *testing.T, mode organise.Mode, removeTorrent bool) (*env, string) {
	t.Helper()
	tmpl, err := organise.ParseTemplate(organise.DefaultTemplate)
	if err != nil {
		t.Fatal(err)
	}
	e := setup(t, func(o *Options) {
		o.Organiser = organise.New(organise.Options{Mode: mode, Template: tmpl, VideoExtensions: []string{"mkv"}})
		o.MoveRemoveTorrent = removeTorrent
	})
	e.dispatch(plan(pick(1, "aaa", 1)))
	dir := filepath.Join(e.root, "Show One")
	name := "[Grp] Show One - 01 (1080p).mkv"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, name })
	return e, dir
}

func TestCompletionOrganisesBeforeRescan(t *testing.T) {
	e, dir := organiseSetup(t, organise.Hardlink, false)
	rep := e.track()
	want := filepath.Join(dir, "Show One - S01E01 [Grp][1080p].mkv")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("organised name missing: %v (%+v)", err, rep.Organised)
	}
	if len(rep.Organised) != 1 || rep.Organised[0].Action != organise.Linked || len(rep.Errors) != 0 {
		t.Errorf("report %+v errors %v", rep.Organised, rep.Errors)
	}
	if len(e.fc.removed) != 0 {
		t.Error("hardlink must leave the torrent alone")
	}
	if len(e.sc.scanned) != 1 {
		t.Error("series not rescanned")
	}
}

func TestMoveRefusesWhileTorrentIsInClient(t *testing.T) {
	e, dir := organiseSetup(t, organise.Move, false)
	rep := e.track()
	if len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0].Error(), "refusing to move") {
		t.Fatalf("errors = %v", rep.Errors)
	}
	if _, err := os.Stat(filepath.Join(dir, "[Grp] Show One - 01 (1080p).mkv")); err != nil {
		t.Error("the original must stay in place")
	}
	if len(e.fc.removed) != 0 || len(rep.Completed) != 1 {
		t.Errorf("removed %v, completed %v", e.fc.removed, rep.Completed)
	}
}

func TestMoveRemovesTorrentKeepingFiles(t *testing.T) {
	e, dir := organiseSetup(t, organise.Move, true)
	rep := e.track()
	if len(e.fc.removed) != 1 || e.fc.deleted[0] {
		t.Fatalf("torrent must be removed without its files: %v %v", e.fc.removed, e.fc.deleted)
	}
	if _, err := os.Stat(filepath.Join(dir, "Show One - S01E01 [Grp][1080p].mkv")); err != nil {
		t.Errorf("moved file missing: %v (%+v)", err, rep)
	}
}

func TestRescanErrorAfterMoveKeepsRowCompleted(t *testing.T) {
	e, _ := organiseSetup(t, organise.Move, true)
	e.sc.err = errors.New("disk busy")
	rep := e.track()
	if len(e.fc.removed) != 1 || len(rep.Errors) == 0 {
		t.Fatalf("removed %v, errors %v", e.fc.removed, rep.Errors)
	}
	if d := e.downloads()["aaa"]; d.State != store.DownloadCompleted || d.FinishedAt == nil {
		t.Errorf("row = %+v", d)
	}
	e.sc.err = nil
	e.track() // the torrent is gone: a completed row is not vanished
	if d := e.downloads()["aaa"]; d.State != store.DownloadCompleted {
		t.Errorf("row after the next pass = %+v", d)
	}
}

func TestOrganiseOffTouchesNothing(t *testing.T) {
	e := setup(t, nil)
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Name = client.StateCompleted, "x.mkv" })
	if rep := e.track(); len(rep.Organised) != 0 || len(rep.Errors) != 0 {
		t.Errorf("%+v", rep)
	}
}
