// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestHardlinkedNamesCountOnce(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "flat")
	st, sc := newFixture(t, root)
	base, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}

	// The torrent's original name in a subfolder, plus the organise step's name next to it.
	orig := "Bocchi the Rock!/dl/[SubsPlease] Bocchi the Rock! - 05 (1080p).mkv"
	link := "Bocchi the Rock!/Bocchi the Rock! - S01E05 [SubsPlease][1080p].mkv"
	touch(t, root, orig, "episode data")
	if err := os.Link(filepath.Join(root, filepath.FromSlash(orig)), filepath.Join(root, filepath.FromSlash(link))); err != nil {
		t.Skipf("hard links not supported here: %v", err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(rep.Present()), len(base.Present())+1; got != want {
		t.Errorf("present files = %d, want %d (two names, one file)", got, want)
	}
	kept, _ := fileByPath(rep, link)
	other, _ := fileByPath(rep, orig)
	if kept.Status != store.FilePresent {
		t.Errorf("the organised name in the series folder should keep the result: %+v", kept)
	}
	if other.Status != store.FileIgnored || !strings.HasPrefix(other.Reason, "hard link of "+link) {
		t.Errorf("the original should be ignored as a link: %+v", other)
	}
	inv, err := LoadInventory(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, ep := range inv[*kept.SeriesID] {
		if ep == 5 {
			count++
		}
	}
	if count != 1 {
		t.Errorf("episode 5 counted %d times", count)
	}

	// An unchanged rescan keeps the decision.
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, _ := fileByPath(rep, orig); f.Status != store.FileIgnored {
		t.Errorf("rescan changed the link decision: %+v", f)
	}

	// The organised name goes away: the original counts again.
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(link))); err != nil {
		t.Fatal(err)
	}
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, _ := fileByPath(rep, orig); f.Status != store.FilePresent {
		t.Errorf("original after the link is gone: %+v", f)
	}
}
