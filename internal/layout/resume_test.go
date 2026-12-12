package layout_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/layout"
)

// failRename fails the nth RenameFile call (a client timeout) and passes the others on.
type failRename struct {
	*moverClient
	n, calls int
}

func (f *failRename) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	f.calls++
	if f.calls == f.n {
		return errors.New("timeout")
	}
	return f.moverClient.RenameFile(ctx, hash, oldPath, newPath)
}

// A torrent whose rename failed half-way finishes on the next Apply.
func TestApplyResumesHalfRenamedTorrent(t *testing.T) {
	ctx := context.Background()
	e, id, mc := batchEnv(t)
	// No root folder: the files sit in the save path, so file 1 stays inside the torrent's content.
	save := filepath.Join(e.root, "Show")
	var files []string
	for ep := 1; ep <= 3; ep++ {
		n := "[G] Show - 0" + strconv.Itoa(ep) + " (1080p).mkv"
		files = append(files, n)
		if err := os.Rename(filepath.Join(save, "[G] Show Batch", n), filepath.Join(save, n)); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(filepath.Join(save, "[G] Show Batch"))
	e.scan(t)
	mc.files = files
	mc.torrents[0].Name = "renamed batch"
	mc.torrents[0].ContentPath = save
	dc := &failRename{moverClient: mc, n: 2}
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil || len(moves) != 3 {
		t.Fatalf("Plan: %+v %v", moves, err)
	}
	done, _, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err == nil || done != 1 {
		t.Fatalf("first Apply: %d done, %v; want 1 done and an error", done, err)
	}
	e.scan(t) // the scan after the failed run reads the files where SetLocation left them
	moves, err = layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil || len(moves) != 2 {
		t.Fatalf("second Plan: %+v %v", moves, err)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, moves, time.Now())
	if err != nil || done != 2 || len(skipped) != 0 {
		t.Fatalf("second Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	for ep := 1; ep <= 3; ep++ {
		p := "Show (2020)/Season 01/Show - S01E0" + strconv.Itoa(ep) + " [G][1080p].mkv"
		if _, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(p))); err != nil {
			t.Errorf("episode %d: %v", ep, err)
		}
	}
}

// A torrent with a library file that cannot move to the new save path stays whole.
func TestApplyTorrentWithUnmovableFileStays(t *testing.T) {
	ctx := context.Background()
	e, id, dc := batchEnv(t)
	extra := filepath.Join(e.root, "Show", "[G] Show Batch", "[G] Show - 07 (1080p).mkv")
	if err := os.WriteFile(extra, []byte("ep7"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := e.scan(t); len(rep.Present()) != 4 {
		t.Fatalf("scan: %+v", rep.Files)
	}
	// Episode 7 cannot move: its layout name is taken by a file the library does not know.
	target := filepath.Join(e.root, "Show (2020)", "Season 01")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "Show - S01E07 [G][1080p].mkv"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	moves, err := layout.Plan(ctx, e.st, e.root, []int64{id})
	if err != nil {
		t.Fatal(err)
	}
	var group []layout.Move
	for _, m := range moves {
		if !strings.Contains(m.From, " - 07 ") {
			group = append(group, m)
		}
	}
	if len(group) != 3 {
		t.Fatalf("moves %+v", moves)
	}
	done, skipped, err := layout.Apply(ctx, e.st, dc, e.root, group, time.Now())
	if err != nil || done != 0 || len(skipped) != 3 {
		t.Fatalf("Apply: %d done, skipped %+v, %v", done, skipped, err)
	}
	if len(dc.calls) != 0 {
		t.Errorf("client calls %q", dc.calls)
	}
}

// The layout's own file names read back to the same group and resolution after a full scan.
func TestLayoutNameRoundTrip(t *testing.T) {
	ctx := context.Background()
	for i, c := range []struct{ in, group, res string }{
		{"[SubsPlease] Sousou no Frieren - 0%d (1080p).mkv", "SubsPlease", "1080p"},
		{"[Sub Group] Sousou no Frieren - 0%d (720p).mkv", "Sub Group", "720p"},
		{"[Erai-raws] Sousou no Frieren - 0%d (1080p).mkv", "Erai-raws", "1080p"},
		{"Sousou no Frieren - 0%d (1080p).mkv", "", "1080p"},
		{"[Group] Sousou no Frieren - 0%d.mkv", "Group", ""},
	} {
		e := newEnv(t)
		ep := i + 4
		p := filepath.Join(e.root, oldDir, strings.Replace(c.in, "%d", strconv.Itoa(ep), 1))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		e.scan(t)
		if done, skipped := e.apply(t, nil, e.plan(t)); done != 4 || len(skipped) != 0 {
			t.Fatalf("%s: Apply: %d done, skipped %+v", c.in, done, skipped)
		}
		if _, err := e.sc.Scan(ctx, true); err != nil {
			t.Fatal(err)
		}
		if moves := e.plan(t); len(moves) != 0 {
			t.Errorf("%s: Plan after a full scan: %+v", c.in, moves)
		}
		rows, err := e.st.ListLocalFilesBySeries(ctx, frieren)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, f := range rows {
			if strings.Contains(f.Path, "S01E0"+strconv.Itoa(ep)) {
				found = true
				if f.Group != c.group || f.Resolution != c.res || f.EpFrom == nil || *f.EpFrom != float64(ep) {
					t.Errorf("%s: row %q group %q res %q", c.in, f.Path, f.Group, f.Resolution)
				}
			}
		}
		if !found {
			t.Errorf("%s: no row for episode %d in %+v", c.in, ep, rows)
		}
	}
	// the file keeps its tag on disk
	e := newEnv(t)
	e.apply(t, nil, e.plan(t))
	if _, err := e.sc.Scan(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(newFile(1)))); err != nil {
		t.Errorf("after a full scan: %v", err)
	}
}
