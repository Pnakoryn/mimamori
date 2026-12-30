// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

func spyFile(n int, ext string) string {
	return fmt.Sprintf("[SubsPlease] %s - %02d (1080p).%s", spy.romaji, n, ext)
}

// spyBatch is a 1-12 batch of spy whose torrent holds the named files.
func spyBatch(f *torrents, names ...string) source.Release {
	r := f.pack("SubsPlease", names...)
	r.Title = batch("SubsPlease", spy.romaji, 1, 12, 1080).Title
	return r
}

func spyFiles(from, to int) []string {
	var out []string
	for n := from; n <= to; n++ {
		out = append(out, spyFile(n, "mkv"))
	}
	return out
}

func partialEnv(t *testing.T, f *torrents, rels ...source.Release) *env {
	t.Helper()
	e := newEnv(t, spy)
	e.o.FetchTorrent, e.o.SelectFiles = f.fetch, true
	for ep := 1; ep <= 12; ep++ {
		rels = append(rels, single("SubsPlease", spy.romaji, ep, 1080))
	}
	e.answer("Spy x Family", rels...)
	return e
}

func wantSpy(eps ...int) Request {
	return Request{Wanted: []wanted.Result{want(spy.id, eps...)}, IgnoreBackoff: true}
}

func TestPartialBatchBeatsSingles(t *testing.T) {
	f := &torrents{}
	// The order is not the episodes', and some files belong to no episode.
	files := append(spyFiles(7, 12), spyFiles(1, 6)...)
	files = append(files, "Subs/"+spyFile(2, "ass"), "Subs/"+spyFile(8, "ass"), "Fonts/a.ttf", "NCOP/"+spy.romaji+" NCOP - 01.mkv")
	r := spyBatch(f, files...)
	e := partialEnv(t, f, r)
	p := e.plan(wantSpy(span(6, 12)...))
	if len(p.Picks) != 1 || p.Picks[0].Release.InfoHash != r.InfoHash || !slices.Equal(p.Picks[0].Episodes, span(6, 12)) {
		t.Fatalf("picks %v", pickTitles(p))
	}
	sel := p.Picks[0].Files
	if sel == nil {
		t.Fatal("the whole batch is picked")
	}
	folder := fmt.Sprintf("[SubsPlease] %s (1080p) [Batch]/", unknownTitle)
	var skip []string
	for _, n := range append(spyFiles(1, 5), "Subs/"+spyFile(2, "ass")) {
		skip = append(skip, folder+n)
	}
	if !slices.Equal(sel.Skip, skip) || len(sel.Keep) != len(files)-len(skip) || sel.Size != int64(100*len(sel.Keep)) {
		t.Errorf("selection %+v, want only %v left out", sel, skip)
	}
	if why := strings.Join(p.Picks[0].Reasons, "|"); !strings.Contains(why, "downloads only episodes 6-12 of 1-12 (10 of 16 files") {
		t.Errorf("reasons %s", why)
	}
}

// Without the capability, or without a list that maps to the batch's episodes, the 70 % rule holds.
func TestPartialBatchNeedsUsableList(t *testing.T) {
	for name, c := range map[string]struct {
		files []string
		mod   func(*env, source.Release)
		why   string
	}{
		"no capability": {spyFiles(1, 12), func(e *env, _ source.Release) { e.o.SelectFiles = false }, "need 70%)"},
		"missing file":  {spyFiles(1, 11), nil, "its files are episodes 1-11"},
		"unnamed file":  {append(spyFiles(1, 11), "12.mkv"), nil, "is not identified as this series"},
		"failed before": {spyFiles(1, 12), func(e *env, r source.Release) {
			if err := MarkUnselectable(t.Context(), e.st, r.InfoHash); err != nil {
				t.Fatal(err)
			}
		}, "the client could not select its files"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &torrents{}
			r := spyBatch(f, c.files...)
			e := partialEnv(t, f, r)
			if c.mod != nil {
				c.mod(e, r)
			}
			p := e.plan(wantSpy(span(6, 12)...))
			if len(p.Picks) != 7 || p.Picks[0].Files != nil {
				t.Fatalf("picks %v, want the singles", pickTitles(p))
			}
			if why := strings.Join(reasonsOf(p, r), "|"); !strings.Contains(why, "only 7 of its 12 episodes") || !strings.Contains(why, c.why) {
				t.Errorf("reasons %s", why)
			}
		})
	}
}

func TestWholeBatchNeedsNoList(t *testing.T) {
	f := &torrents{}
	e := partialEnv(t, f, spyBatch(f, spyFiles(1, 12)...))
	p := e.plan(wantSpy(span(1, 12)...))
	if len(p.Picks) != 1 || p.Picks[0].Files != nil || len(f.calls) != 0 {
		t.Errorf("picks %v, %d fetches", pickTitles(p), len(f.calls))
	}
}

// A completed partial download is picked again for the episodes it left out, a whole one is not.
func TestPartialDownloadIsPickedAgainForTheRest(t *testing.T) {
	for _, partial := range []bool{true, false} {
		f := &torrents{}
		r := spyBatch(f, spyFiles(1, 12)...)
		e := partialEnv(t, f, r)
		id, from, to := spy.id, 6, 12
		if err := e.st.UpsertDownload(t.Context(), store.Download{InfoHash: r.InfoHash, SeriesID: &id, EpFrom: &from, EpTo: &to,
			Episodes: span(6, 12), Partial: partial, State: store.DownloadCompleted, AddedAt: time.Now().Add(-48 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		p := e.plan(wantSpy(3, 4))
		again := len(p.Picks) == 1 && p.Picks[0].Release.InfoHash == r.InfoHash && p.Picks[0].Files != nil
		if again != partial {
			t.Errorf("partial %v: picks %v", partial, pickTitles(p))
		}
	}
}
