// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// unknown is a finished series without a known episode count.
var unknown = show{4, "Kono Anime wa Dare mo Shiranai", "", wanted.StatusFinished, 0, nil}

const unknownTitle = "Kono Anime wa Dare mo Shiranai"

// torrents fakes Options.FetchTorrent: files by link, counting the requests.
type torrents struct {
	files map[string][]byte
	err   error
	calls []string
}

func (f *torrents) fetch(_ context.Context, _, link string) (source.Download, error) {
	f.calls = append(f.calls, link)
	return source.Download{Torrent: f.files[link]}, f.err
}

// pack is a release of the unknown series whose torrent holds the named files.
func (f *torrents) pack(group string, names ...string) source.Release {
	var list strings.Builder
	for _, n := range names {
		list.WriteString("d6:lengthi100e4:pathl")
		for _, p := range strings.Split(n, "/") {
			fmt.Fprintf(&list, "%d:%s", len(p), p)
		}
		list.WriteString("ee")
	}
	title := fmt.Sprintf("[%s] %s (1080p) [Batch]", group, unknownTitle)
	file := fmt.Appendf(nil, "d4:infod5:filesl%se4:name%d:%s6:pieces0:ee", list.String(), len(title), title)
	h, err := torrentfile.InfoHash(file)
	if err != nil {
		panic(err)
	}
	r := rel(title, 12, 30)
	r.InfoHash, r.Link = h, "https://indexer.invalid/"+h+".torrent"
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[r.Link] = file
	return r
}

func episodeFile(n int) string { return fmt.Sprintf("[X] %s - %02d (1080p).mkv", unknownTitle, n) }

func episodeFiles(from, to int) []string {
	var out []string
	for n := from; n <= to; n++ {
		out = append(out, episodeFile(n))
	}
	return out
}

func listEnv(t *testing.T, f *torrents, rels ...source.Release) *env {
	t.Helper()
	e := newEnv(t, unknown, frieren)
	e.o.FetchTorrent = f.fetch
	e.answer(unknownTitle, rels...)
	return e
}

// reasonsOf are the decision's reasons; pack's info hash is not the title's, so decision()
// does not find it.
func reasonsOf(p *Plan, r source.Release) []string {
	for _, d := range p.Decisions(0) {
		if d.InfoHash == r.InfoHash {
			return d.Reasons
		}
	}
	return nil
}

func wantUnknown() Request {
	return Request{Wanted: []wanted.Result{want(4, 1, 2, 3)}, IgnoreBackoff: true}
}

func TestFileListGivesEpisodes(t *testing.T) {
	f := &torrents{}
	files := append(episodeFiles(1, 3), "Extras/interview.mkv", "Sample/x.mkv", unknownTitle+" NCOP - 01.mkv",
		unknownTitle+" - 04.ass", "readme.txt")
	r := f.pack("SubsPlease", files...)
	e := listEnv(t, f, r)
	p := e.plan(wantUnknown())
	if len(p.Picks) != 1 || !p.Picks[0].Batch || !slices.Equal(p.Picks[0].Episodes, []int{1, 2, 3}) {
		t.Fatalf("picks %+v", p.Picks)
	}
	if m := p.Picks[0].Match.Episodes; m == nil || m.First != 1 || m.Last != 3 {
		t.Errorf("match episodes %+v", m)
	}
	const note = "episodes 1-3 read from the torrent's file list"
	if !slices.Contains(p.Picks[0].Reasons, note) || !slices.Contains(reasonsOf(p, r), note) {
		t.Errorf("reasons %q", p.Picks[0].Reasons)
	}

	// A second run takes the list from the cache.
	p = e.plan(wantUnknown())
	if len(f.calls) != 1 || len(p.Picks) != 1 {
		t.Errorf("%d fetches, %d picks", len(f.calls), len(p.Picks))
	}
}

func TestFileListStaysSkipped(t *testing.T) {
	for name, c := range map[string]struct {
		files  []string
		change func(*torrents, *source.Release)
		why    string
	}{
		"gap":            {files: []string{episodeFile(1), episodeFile(3)}, why: "not one gap-free range"},
		"another series": {files: []string{episodeFile(1), "Sousou no Frieren - 02.mkv"}, why: "not identified as this series"},
		"unparsable":     {files: []string{episodeFile(1), unknownTitle + ".mkv"}, why: "no episode of this series"},
		"no video":       {files: []string{"readme.txt"}, why: "no video files"},
		"hash mismatch": {files: episodeFiles(1, 3), why: "info hash is not the release's",
			change: func(_ *torrents, r *source.Release) { r.InfoHash = hash("other") }},
		"magnet": {files: episodeFiles(1, 3), why: "a magnet link has no file list",
			change: func(_ *torrents, r *source.Release) { r.Link = "magnet:?xt=urn:btih:" + r.InfoHash }},
		"fetch error": {files: episodeFiles(1, 3), why: "fetching the .torrent file failed",
			change: func(f *torrents, _ *source.Release) { f.err = errors.New("get https://x/?apikey=SECRET") }},
		"HTTP status": {files: episodeFiles(1, 3), why: "HTTP 429",
			change: func(f *torrents, _ *source.Release) { f.err = &source.StatusError{Code: 429} }},
	} {
		t.Run(name, func(t *testing.T) {
			f := &torrents{}
			r := f.pack("SubsPlease", c.files...)
			if c.change != nil {
				c.change(f, &r)
			}
			p := listEnv(t, f, r).plan(wantUnknown())
			got := strings.Join(reasonsOf(p, r), "\n")
			if len(p.Picks) != 0 || !strings.Contains(got, "episodes unknown") || !strings.Contains(got, c.why) {
				t.Errorf("picks %d, reasons %q", len(p.Picks), got)
			}
			if strings.Contains(got, "SECRET") {
				t.Errorf("the error's text is in the reason: %q", got)
			}
		})
	}
}

func TestFileListNotFetched(t *testing.T) {
	f := &torrents{}
	// The name's number is not an episode of the series: identification decided.
	numbered := f.pack("SubsPlease", episodeFiles(1, 3)...)
	numbered.Title = "[SubsPlease] " + unknownTitle + " - 00 (1080p).mkv"
	done := f.pack("Erai-raws", episodeFiles(1, 3)...)
	e := listEnv(t, f, numbered, done)
	if err := e.st.UpsertDownload(t.Context(), store.Download{InfoHash: done.InfoHash, State: store.DownloadFailed}); err != nil {
		t.Fatal(err)
	}
	p := e.plan(wantUnknown())
	if len(f.calls) != 0 || len(p.Picks) != 0 {
		t.Errorf("fetched %q, %d picks", f.calls, len(p.Picks))
	}
}

func TestFileListFetchLimit(t *testing.T) {
	f := &torrents{}
	var rels []source.Release
	for i := range maxTorrentFetches + 3 {
		rels = append(rels, f.pack(fmt.Sprintf("Group%d", i), episodeFile(1), episodeFile(3+i)))
	}
	p := listEnv(t, f, rels...).plan(wantUnknown())
	if len(f.calls) != maxTorrentFetches {
		t.Errorf("%d fetches, want %d", len(f.calls), maxTorrentFetches)
	}
	var limited int
	for _, d := range p.Decisions(0) {
		if strings.Contains(strings.Join(d.Reasons, "\n"), "limit of 5 torrent files") {
			limited++
		}
	}
	if limited != 3 {
		t.Errorf("%d releases over the limit, want 3", limited)
	}
}

func TestFileListCancelled(t *testing.T) {
	f := &torrents{}
	e := listEnv(t, f, f.pack("SubsPlease", episodeFiles(1, 3)...))
	ctx, cancel := context.WithCancel(t.Context())
	e.o.FetchTorrent = func(context.Context, string, string) (source.Download, error) {
		cancel()
		return source.Download{}, ctx.Err()
	}
	_, err := New(e.st, e.src, e.eng, e.rl, e.o).Plan(ctx, wantUnknown())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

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
		"no capability": {spyFiles(1, 12), func(e *env, _ source.Release) { e.o.SelectFiles = false }, "only 7 of its 12 episodes are wanted (58%, need 70%)"},
		"missing file":  {spyFiles(1, 11), nil, "its files are episodes 1-11"},
		"unnamed file":  {append(spyFiles(1, 11), "12.mkv"), nil, "is not identified as this series"},
		"failed before": {spyFiles(1, 12), func(e *env, r source.Release) {
			if err := MarkUnselectable(t.Context(), e.st, r.InfoHash); err != nil {
				t.Fatal(err)
			}
		}, "only a part of it is wanted: the client could not select its files"},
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
			if why := strings.Join(reasonsOf(p, r), "|"); !strings.Contains(why, c.why) {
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

// A batch taken for episode 8 only does not bring the replacement of episode 3.
func TestPartialBatchKeepsOtherSingles(t *testing.T) {
	f := &torrents{}
	r := spyBatch(f, spyFiles(1, 12)...)
	e := newEnv(t, spy)
	e.o.FetchTorrent, e.o.SelectFiles = f.fetch, true
	three := single("SubsPlease", spy.romaji, 3, 1080)
	e.answer("Spy x Family", r, three)
	w := want(spy.id, 3, 8)
	w.Replace, w.Requested = []int{3}, []int{3}
	if err := e.st.RequestReplacement(t.Context(), store.Replacement{SeriesID: spy.id, Episode: 3, OldFileID: 1, OldPath: "x.mkv", RequestedAt: time.Now(), RequestedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	p := e.plan(Request{Wanted: []wanted.Result{w}, IgnoreBackoff: true})
	if len(p.Picks) != 2 || p.Picks[0].Release.InfoHash != three.InfoHash || !slices.Equal(p.Picks[1].Episodes, []int{8}) || p.Picks[1].Files == nil {
		t.Errorf("picks %v", pickTitles(p))
	}
}

// The gap-filling batch waits, rather than coming whole, when its files could not be selected.
func TestUnselectableBatchIsNotTakenWhole(t *testing.T) {
	f := &torrents{}
	r := spyBatch(f, spyFiles(1, 12)...)
	e := newEnv(t, spy)
	e.o.FetchTorrent, e.o.SelectFiles = f.fetch, true
	e.answer("Spy x Family", r)
	if err := MarkUnselectable(t.Context(), e.st, r.InfoHash); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(wantSpy(8)); len(p.Picks) != 0 {
		t.Errorf("picks %v", pickTitles(p))
	}
}

func TestPaddingIsNotSelected(t *testing.T) {
	m := &torrentMap{files: []torrentfile.File{{Path: "B/1.mkv", Size: 5}, {Path: "B/.pad/3", Size: 3, Pad: true}, {Path: "B/2.mkv", Size: 7}},
		video: []fileEpisodes{{Index: 0, Episodes: release.Episodes{First: 1, Last: 1}}, {Index: 2, Episodes: release.Episodes{First: 2, Last: 2}}}}
	sel := m.selection(nil, spy.id, []int{2})
	if sel == nil || !slices.Equal(sel.Keep, []string{"B/2.mkv"}) || !slices.Equal(sel.Skip, []string{"B/1.mkv"}) || sel.Size != 7 {
		t.Errorf("selection %+v", sel)
	}
}
