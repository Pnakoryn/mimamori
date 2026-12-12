// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// incrementalClient is fakeClient that supports an incomplete dir, like qBittorrent.
type incrementalClient struct{ *fakeClient }

func (incrementalClient) SupportsIncompleteDir() bool { return true }

func TestDownloadDirPassedToCapableClient(t *testing.T) {
	dl := t.TempDir()
	e := setup(t, func(o *Options) { o.DownloadDir = dl })
	e.d.dl = incrementalClient{e.fc}
	e.dispatch(plan(pick(1, "aaa", 1)))
	req := e.fc.adds[0]
	if req.DownloadDir != dl || req.SavePath != filepath.Join(e.root, "Show One") {
		t.Errorf("request = %+v", req)
	}
}

func TestDownloadDirFallbackCopiesAfterCompletion(t *testing.T) {
	dl := t.TempDir()
	e := setup(t, func(o *Options) { o.DownloadDir = dl })
	e.dispatch(plan(pick(1, "aaa", 1)))
	if req := e.fc.adds[0]; req.DownloadDir != "" || req.SavePath != dl {
		t.Fatalf("incapable client must download straight into download_dir: %+v", req)
	}
	body := filepath.Join(dl, "Batch", "ep01.mkv")
	if err := os.MkdirAll(filepath.Dir(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(body, []byte("episode data"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, "Batch" })
	rep := e.track()
	if len(rep.Errors) != 0 || len(rep.Completed) != 1 {
		t.Fatalf("report %+v", rep)
	}
	dst := filepath.Join(e.root, "Show One", "Batch", "ep01.mkv")
	if b, err := os.ReadFile(dst); err != nil || string(b) != "episode data" {
		t.Fatalf("copy missing or wrong: %v %q", err, b)
	}
	if _, err := os.Stat(body); err != nil {
		t.Error("the source must stay so the torrent keeps seeding")
	}
	if tmp, _ := filepath.Glob(filepath.Join(e.root, "Show One", "Batch", ".*")); len(tmp) != 0 {
		t.Errorf("temporary files left: %v", tmp)
	}
	if d := e.downloads()["aaa"]; d.SavePath != filepath.Join(e.root, "Show One") {
		t.Errorf("save path = %q", d.SavePath)
	}
	if len(e.sc.scanned) != 1 {
		t.Error("series not rescanned")
	}
}

func TestDownloadDirFallbackRetriesWhenSourceMissing(t *testing.T) {
	dl := t.TempDir()
	e := setup(t, func(o *Options) { o.DownloadDir = dl })
	e.dispatch(plan(pick(1, "aaa", 1)))
	e.set("aaa", func(tr *client.Torrent) { tr.State, tr.Progress, tr.Name = client.StateCompleted, 1, "ep.mkv" })
	rep := e.track()
	if len(rep.Errors) != 1 || len(rep.Completed) != 0 || len(e.sc.scanned) != 0 {
		t.Fatalf("report %+v", rep)
	}
	if p := e.downloads()["aaa"].Progress; p != 1 {
		t.Errorf("progress after a failed move = %v, want 1", p)
	}
	if err := os.WriteFile(filepath.Join(dl, "ep.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep = e.track(); len(rep.Errors) != 0 || len(rep.Completed) != 1 {
		t.Fatalf("retry: %+v", rep)
	}
}

func TestCopyVerifiedNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(src, []byte("12345"), 0o644)
	_ = os.WriteFile(dst, []byte("123"), 0o644)
	if err := copyVerified(t.Context(), src, dst); err == nil {
		t.Error("a different file at the target must be an error")
	}
	_ = os.WriteFile(dst, []byte("abcde"), 0o644)
	if err := copyVerified(t.Context(), src, dst); err != nil {
		t.Errorf("same size is treated as done: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "abcde" {
		t.Error("existing file was changed")
	}
}

func TestApprovedItemUsesDownloadDirLikeAuto(t *testing.T) {
	approval := store.Approval{ID: 1, SeriesID: 1, InfoHash: "bbb", Title: "[Grp] Show - bbb", Link: "https://nyaa.si/download/bbb.torrent"}

	dl := t.TempDir()
	e := setup(t, func(o *Options) { o.DownloadDir = dl })
	e.d.dl = incrementalClient{e.fc}
	if _, err := e.d.Approve(context.Background(), approval); err != nil {
		t.Fatal(err)
	}
	if req := e.fc.adds[0]; req.DownloadDir != dl || req.SavePath != filepath.Join(e.root, "Show One") {
		t.Errorf("capable client: %+v", req)
	}

	e = setup(t, func(o *Options) { o.DownloadDir = dl })
	if _, err := e.d.Approve(context.Background(), approval); err != nil {
		t.Fatal(err)
	}
	if req := e.fc.adds[0]; req.DownloadDir != "" || req.SavePath != dl {
		t.Errorf("fallback client: %+v", req)
	}
}
