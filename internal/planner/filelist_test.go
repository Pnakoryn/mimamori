// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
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
