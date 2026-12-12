// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// A torrent named like a folder of the series ("Season 01") lands in it; removing it with its
// data deletes only its own file, not the owner's files next to it, nor the folder.
func TestRemoveDeletesOnlyTheTorrentsFiles(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "Season 01"), 0o755); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join("Season 01", "Show - S01E02.mkv")
	if err := os.WriteFile(filepath.Join(src, theirs), bytes.Repeat([]byte{'t'}, 300<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	// A folder torrent of one file: BuildFromFilePath on the folder.
	file, hash := torrentOf(t, filepath.Join(src, "Season 01"))
	so := testOptions(t)
	storeTorrent(t, so, file, src, false)
	seed := open(t, so)
	waitFor(t, seed, hash, "the seeder's check", func(tr client.Torrent) bool { return tr.Progress == 1 })

	series := t.TempDir()
	mine := filepath.Join(series, "Season 01", "Show - S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("the owner's episode"), 0o600); err != nil {
		t.Fatal(err)
	}
	leech := open(t, testOptions(t))
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if _, err := os.Stat(filepath.Join(series, theirs)); err != nil {
		t.Fatalf("the torrent's file was not downloaded: %v", err)
	}
	if err := leech.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(series, theirs)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the torrent's own file is still there: %v", err)
	}
	if got, err := os.ReadFile(mine); err != nil || string(got) != "the owner's episode" {
		t.Errorf("the owner's file was touched: %q, %v", got, err)
	}
	if st, err := os.Stat(filepath.Dir(mine)); err != nil || !st.IsDir() {
		t.Errorf("the owner's folder is gone: %v", err)
	}
}

// Remove clears the folders it leaves empty, bottom-up, but never the save path.
func TestRemoveFilesPrunesEmptyFolders(t *testing.T) {
	root := t.TempDir()
	info := &metainfo.Info{Name: "Batch", Files: []metainfo.FileInfo{
		{Path: []string{"a", "b", "1.mkv"}, Length: 1},
		{Path: []string{"a", "2.mkv"}, Length: 1},
		{Path: []string{"never-written.mkv"}, Length: 1},
	}}
	for _, p := range []string{"a/b/1.mkv", "a/2.mkv"} {
		full := filepath.Join(root, "Batch", filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte{1}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeFiles(root, info); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Batch")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the emptied folder is still there: %v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("the save path was removed: %v", err)
	}
}

// A torrent whose file already exists is refused at add, and nothing is written over it.
func TestAddRefusesAnExistingFile(t *testing.T) {
	ctx := context.Background()
	file, hash, _ := makeTorrent(t, t.TempDir(), "Show - S01E01.mkv", 64<<10)
	series := t.TempDir()
	mine := filepath.Join(series, "Show - S01E01.mkv")
	want := []byte("the owner's episode")
	if err := os.WriteFile(mine, want, 0o600); err != nil {
		t.Fatal(err)
	}
	o := testOptions(t)
	e := open(t, o)
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}); err == nil {
		t.Fatal("a torrent whose file already exists was added")
	}
	if got, err := os.ReadFile(mine); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the existing file changed: %q, %v", got, err)
	}
	if ts, _ := e.List(ctx, ""); len(ts) != 0 {
		t.Errorf("the refused torrent is listed: %+v", ts)
	}
	if rows, _ := o.Store.ListEmbeddedTorrents(ctx, o.Instance); len(rows) != 0 {
		t.Errorf("the refused torrent is stored: %+v", rows)
	}
}

// "Download again": a batch is removed keeping its files and the same info hash is added
// again while they are still there. The add is accepted, the kept data is verified (a file
// damaged in between is repaired) and only what is missing is downloaded.
func TestAddAgainAfterRemoveKeepingFiles(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "Batch"), 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{"Show - 01.mkv", "Show - 02.mkv", "Show - 03.mkv"}
	payloads := map[string][]byte{}
	for i, name := range names {
		payloads[name] = bytes.Repeat([]byte{byte('a' + i)}, 600<<10)
		if err := os.WriteFile(filepath.Join(src, "Batch", name), payloads[name], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file, hash := torrentOf(t, filepath.Join(src, "Batch"))
	so := testOptions(t)
	so.Ratio = 0 // seed for ever
	storeTorrent(t, so, file, src, false)
	seed := open(t, so)
	waitFor(t, seed, hash, "the seeder's check", func(tr client.Torrent) bool { return tr.Progress == 1 })

	series := t.TempDir()
	o := testOptions(t)
	o.Ratio = 0
	leech := open(t, o)
	req := client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}
	if err := leech.Add(ctx, req); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if err := leech.Remove(ctx, hash, false); err != nil {
		t.Fatal(err)
	}
	// Episode 2 is asked for again; episode 3 was damaged while no torrent watched it.
	if err := os.Remove(filepath.Join(series, "Batch", names[1])); err != nil {
		t.Fatal(err)
	}
	damage(t, filepath.Join(series, "Batch", names[2]), 600<<10)
	if err := leech.Add(ctx, req); err != nil {
		t.Fatalf("adding the same info hash again over its kept files: %v", err)
	}
	if tr, _ := get(t, leech, hash); tr.State == client.StateCompleted {
		t.Fatalf("complete before the kept data was verified: %+v", tr)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	done := waitFor(t, leech, hash, "completion again", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	for _, name := range names {
		if got, err := os.ReadFile(filepath.Join(series, "Batch", name)); err != nil || !bytes.Equal(got, payloads[name]) {
			t.Errorf("%s differs from the seeder's after the second download (err %v)", name, err)
		}
	}
	// Episode 1 was kept and intact: about two files' worth is downloaded, not all three.
	if done.Downloaded >= 3*600<<10 {
		t.Errorf("Downloaded = %d: the kept file was downloaded again", done.Downloaded)
	}
}

// Files kept by a removal belong to that info hash at that save path only: another torrent with
// the same file name, and the same torrent in another folder, are still refused over a file.
func TestKeptFilesStayForeignToOtherTorrents(t *testing.T) {
	ctx := context.Background()
	series := t.TempDir()
	file, hash, _ := makeTorrent(t, series, "Show - S01E01.mkv", 64<<10)
	o := testOptions(t)
	storeTorrent(t, o, file, series, false)
	e := open(t, o)
	waitFor(t, e, hash, "the check", func(tr client.Torrent) bool { return tr.Progress == 1 })
	if err := e.Remove(ctx, hash, false); err != nil {
		t.Fatal(err)
	}

	otherFile, otherHash, _ := makeTorrent(t, t.TempDir(), "Show - S01E01.mkv", 64<<10)
	if err := e.Add(ctx, client.AddRequest{TorrentFile: otherFile, InfoHash: otherHash, SavePath: series}); err == nil {
		t.Error("another torrent was added over the kept file")
	}
	elsewhere := t.TempDir()
	want := []byte("the owner's episode")
	if err := os.WriteFile(filepath.Join(elsewhere, "Show - S01E01.mkv"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: elsewhere}); err == nil {
		t.Error("the torrent was added over a file in a folder it never used")
	}
	if got, _ := os.ReadFile(filepath.Join(elsewhere, "Show - S01E01.mkv")); !bytes.Equal(got, want) {
		t.Errorf("the owner's file changed: %q", got)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}); err != nil {
		t.Errorf("the torrent over its own kept file: %v", err)
	}
	waitFor(t, e, hash, "the kept data to verify", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })

	// Removing with the files ends the ownership: what lies there afterwards is not the torrent's.
	if err := e.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(series, "Show - S01E01.mkv"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}); err == nil {
		t.Error("the torrent was added over a file written after its own were deleted")
	}
}

// A magnet whose metadata names an existing file is refused when the metadata arrives: the
// torrent is listed as failed with the reason, and it stops asking peers for metadata.
func TestRefusedMagnetReportsItsError(t *testing.T) {
	ctx := context.Background()
	seed, _, hash, _ := seeder(t, "episode-05.mkv", 1<<20)
	save := t.TempDir()
	mine := filepath.Join(save, "episode-05.mkv")
	want := []byte("the owner's episode")
	if err := os.WriteFile(mine, want, 0o600); err != nil {
		t.Fatal(err)
	}
	leech := open(t, testOptions(t))
	if err := leech.Add(ctx, client.AddRequest{Magnet: "magnet:?xt=urn:btih:" + hash + "&dn=x", InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	tr := waitFor(t, leech, hash, "the refusal", func(tr client.Torrent) bool { return tr.State == client.StateFailed })
	if tr.ClientState != "refused" || !strings.Contains(tr.Error, "already exists") {
		t.Errorf("the refused torrent: %+v", tr)
	}
	if got := client.FileInTheWay(tr.Error); got != mine { // the file the owner is told about
		t.Errorf("file in the way %q, want %q", got, mine)
	}
	leech.mu.Lock()
	en := leech.torrents[hash]
	leech.mu.Unlock()
	select {
	case <-en.t.Closed():
	case <-time.After(10 * time.Second):
		t.Error("the refused torrent still runs in the engine (it would fetch the metadata again)")
	}
	if err := leech.Resume(hash); err == nil {
		t.Error("a refused torrent was resumed")
	}
	if got, _ := os.ReadFile(mine); !bytes.Equal(got, want) {
		t.Errorf("the existing file changed: %q", got)
	}
	if err := leech.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(mine); !bytes.Equal(got, want) {
		t.Errorf("removing the refused torrent with its files touched the owner's file: %q", got)
	}
}

// damage overwrites the last n bytes of a file and puts its modification time back, as bit rot or
// a careful copy would: size and time still say "the file the client left".
func damage(t *testing.T, path string, n int) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{'!'}, n), st.Size()-int64(n)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Time{}, st.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// The files a removal kept are owned file by file: once a kept file is gone and another torrent
// (or the owner) created a file at its path, the first torrent is refused there, and the other
// torrent's file is neither written over nor deleted.
func TestKeptRecordDoesNotOwnAnotherTorrentsFile(t *testing.T) {
	ctx := context.Background()
	const name = "Show - S01E01.mkv"
	series := t.TempDir()
	fileA, hashA, _ := makeTorrent(t, series, name, 300<<10)
	seedB, fileB, hashB, payloadB := seeder(t, name, 300<<10)
	o := testOptions(t)
	o.Ratio = 0
	storeTorrent(t, o, fileA, series, false)
	e := open(t, o)
	waitFor(t, e, hashA, "the check of A", func(tr client.Torrent) bool { return tr.Progress == 1 })
	// What organise's move mode does: the torrent is removed keeping its files, then they leave.
	if err := e.Remove(ctx, hashA, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(series, name)); err != nil {
		t.Fatal(err)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: fileB, InfoHash: hashB, SavePath: series}); err != nil {
		t.Fatalf("B where A's file no longer is: %v", err)
	}
	_ = e.AddPeer(hashB, seedB.Addr())
	waitFor(t, e, hashB, "B's completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })

	if err := e.Add(ctx, client.AddRequest{TorrentFile: fileA, InfoHash: hashA, SavePath: series}); err == nil {
		t.Error("A was added again over the file B created")
		_ = e.Remove(ctx, hashA, true)
	}
	if got, err := os.ReadFile(filepath.Join(series, name)); err != nil || !bytes.Equal(got, payloadB) {
		t.Errorf("B's file was written over or deleted (err %v)", err)
	}

	// The same for a file the owner put there by hand.
	if err := e.Remove(ctx, hashB, false); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{'o'}, 300<<10) // B's size, another time
	if err := os.WriteFile(filepath.Join(series, name), want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(series, name), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: fileB, InfoHash: hashB, SavePath: series}); err == nil {
		t.Error("B was added again over a file the owner wrote in place of the kept one")
	}
	if got, _ := os.ReadFile(filepath.Join(series, name)); !bytes.Equal(got, want) {
		t.Error("the owner's file changed")
	}
}

// A restart while the kept files are being verified must not trust the completion database of
// the earlier run: the damaged file is not complete (and not seeded) until it was hashed again.
func TestRestartDuringVerifyOfKeptFiles(t *testing.T) {
	ctx := context.Background()
	const name, size = "episode-07.mkv", 32 << 20
	seed, file, hash, payload := seeder(t, name, size)
	series := t.TempDir()
	if err := os.WriteFile(filepath.Join(series, name), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	o := testOptions(t)
	o.Ratio = 0
	storeTorrent(t, o, file, series, false)
	e, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, e, hash, "the first check", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if err := e.Remove(ctx, hash, false); err != nil {
		t.Fatal(err)
	}
	damage(t, filepath.Join(series, name), pieceLength)
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}); err != nil {
		t.Fatal(err)
	}
	// Shut down at once: the verification has not reached the damaged last piece.
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	again := open(t, o)
	tr := waitFor(t, again, hash, "the verification after the restart", func(tr client.Torrent) bool {
		return tr.ClientState != "checking" && tr.ClientState != "metadata"
	})
	if tr.State == client.StateCompleted {
		t.Fatalf("complete with a damaged file after the restart: %+v", tr)
	}
	_ = again.AddPeer(hash, seed.Addr())
	waitFor(t, again, hash, "the repair", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if got, _ := os.ReadFile(filepath.Join(series, name)); !bytes.Equal(got, payload) {
		t.Error("the damaged file was not repaired")
	}
	if rows, _ := o.Store.ListEmbeddedTorrents(ctx, o.Instance); len(rows) != 1 || rows[0].Verify {
		t.Errorf("the verification is still pending in the database: %+v", rows)
	}
}

// A torrent can be removed while its kept files are still being verified; the files stay its
// own and the next add starts the verification again.
func TestRemoveDuringVerifyOfKeptFiles(t *testing.T) {
	ctx := context.Background()
	series := t.TempDir()
	file, hash, _ := makeTorrent(t, series, "episode-08.mkv", 32<<20)
	o := testOptions(t)
	storeTorrent(t, o, file, series, false)
	e := open(t, o)
	waitFor(t, e, hash, "the first check", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	req := client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: series}
	for range 5 {
		if err := e.Remove(ctx, hash, false); err != nil {
			t.Fatal(err)
		}
		if err := e.Add(ctx, req); err != nil {
			t.Fatalf("adding again over the kept file: %v", err)
		}
	}
	waitFor(t, e, hash, "the verification", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
}

// A refused torrent can be tried again: once the file in its way is gone, adding the same info
// hash starts it anew instead of keeping the dead entry.
func TestRefusedTorrentIsRetriedByAdd(t *testing.T) {
	ctx := context.Background()
	seed, _, hash, payload := seeder(t, "episode-06.mkv", 1<<20)
	save := t.TempDir()
	mine := filepath.Join(save, "episode-06.mkv")
	if err := os.WriteFile(mine, []byte("the owner's episode"), 0o600); err != nil {
		t.Fatal(err)
	}
	leech := open(t, testOptions(t))
	req := client.AddRequest{Magnet: "magnet:?xt=urn:btih:" + hash + "&dn=x", InfoHash: hash, SavePath: save}
	if err := leech.Add(ctx, req); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "the refusal", func(tr client.Torrent) bool { return tr.State == client.StateFailed })
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if err := leech.Add(ctx, req); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion after the retry", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if got, _ := os.ReadFile(mine); !bytes.Equal(got, payload) {
		t.Error("the retried download differs from the seeder's file")
	}
}

// A fresh storage (an add, or a magnet's metadata) refuses an existing file; the storage of a
// restored torrent opens its own files.
func TestFreshStorageRefusesExistingFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Show - S01E01.mkv"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info := &metainfo.Info{Name: "Show - S01E01.mkv", Length: 1, PieceLength: pieceLength, Pieces: make([]byte, 20)}
	if _, err := newFileStorage(root, nil, true).OpenTorrent(context.Background(), info, metainfo.Hash{}); err == nil {
		t.Error("a fresh storage opened a torrent over an existing file")
	}
	if _, err := newFileStorage(root, nil, false).OpenTorrent(context.Background(), info, metainfo.Hash{}); err != nil {
		t.Errorf("a restored torrent's storage: %v", err)
	}
}

func TestLayoutRefusesUnsafeComponents(t *testing.T) {
	root := t.TempDir()
	for _, path := range [][]string{
		{"..", "Show - S01E01.mkv"},
		{"sub", "..", "..", "Show - S01E01.mkv"},
		{"sub", ".."},
		{"a/../../b.mkv"},
		{"/etc", "passwd"},
		{"", "x.mkv"},
		{".", "x.mkv"},
		{"x\x00.mkv"},
	} {
		info := &metainfo.Info{Name: "Batch", Files: []metainfo.FileInfo{{Path: path, Length: 1}}}
		if _, err := layout(root, info); err == nil {
			t.Errorf("layout accepted the path %q", path)
		}
	}
	for _, name := range []string{"..", ".", "a/b", "/abs"} {
		if _, err := layout(root, &metainfo.Info{Name: name, Length: 1}); err == nil {
			t.Errorf("layout accepted the torrent name %q", name)
		}
	}
	files, err := layout(root, &metainfo.Info{Name: "Batch", Files: []metainfo.FileInfo{{Path: []string{"extras", "NCOP.mkv"}, Length: 1}}})
	if err != nil || len(files) != 1 || files[0].path != filepath.Join(root, "Batch", "extras", "NCOP.mkv") {
		t.Errorf("a safe path: %+v, %v", files, err)
	}
}
