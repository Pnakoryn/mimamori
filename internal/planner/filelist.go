// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Episodes from the torrent's file list (docs/DESIGN.md §4.2.3): when neither a release's
// name nor its match gives episodes, the .torrent file is read and the episodes come from
// the names of the video files inside. This happens before the selection (choose), which
// makes no network calls.

const (
	// maxTorrentFetches caps the .torrent files asked for in one run.
	maxTorrentFetches = 5
	// A torrent never changes under its info hash; the TTL only bounds the cache.
	fileListTTL = 30 * 24 * time.Hour
	// A failed fetch is tried again after this long.
	fileListRetry = 6 * time.Hour
	// torrentInterval spaces the .torrent requests to one host, as searches are.
	torrentInterval = 3 * time.Second
)

// cachedList is the kv_cache value of one torrent: its files, or why they could not be read.
type cachedList struct {
	Files []torrentfile.File `json:"files,omitempty"`
	Err   string             `json:"err,omitempty"`
}

func fileListKey(infoHash string) string { return "planner:files:" + strings.ToLower(infoHash) }

func candidateKey(seriesID int64, infoHash string) string {
	return strconv.FormatInt(seriesID, 10) + "/" + infoHash
}

// FetchTorrent is the Options.FetchTorrent of a real run: the source's link resolver where
// it has one (it holds the credential and paces its own requests), else the link itself,
// spaced per host. The key of the nyaa source's limiter is the same, so both share it.
func FetchTorrent(ctx context.Context, sourceName, link string) (source.Download, error) {
	if d, ok, err := source.ResolveLink(ctx, sourceName, link); ok || err != nil {
		return d, err
	}
	u, err := url.Parse(link)
	if err != nil {
		return source.Download{}, errors.New("invalid link")
	}
	lim := source.SharedLimiter(sourceName+" "+u.Host, torrentInterval)
	if err := lim.Wait(ctx); err != nil {
		return source.Download{}, err
	}
	b, err := torrentfile.Fetch(ctx, nil, link)
	var se *torrentfile.StatusError
	if errors.As(err, &se) {
		if se.Code == http.StatusTooManyRequests || se.Code >= http.StatusInternalServerError {
			// Capped: the limiter may be a source's own, and its next request waits this out.
			lim.Delay(min(source.ParseRetryAfter(se.RetryAfter, time.Now()), time.Minute))
		}
		return source.Download{}, &source.StatusError{Code: se.Code}
	}
	if err != nil {
		return source.Download{}, err
	}
	if source.LooksLikeHTML(b) {
		return source.Download{}, source.ErrBlocked
	}
	return source.Download{Torrent: b}, nil
}

// pending is a candidate whose file list is needed: to give its episodes, or (eps set) to
// download only some of them.
type pending struct {
	t    *target
	idx  int // into run.cands
	rank int
	eps  []int
}

// torrentMap is a torrent's file list with its video files mapped to the series' episodes.
type torrentMap struct {
	files []torrentfile.File
	video []fileEpisodes
}

// noSelectTTL is how long a torrent whose files the client could not select is planned as a
// whole again (or not at all) instead of being tried the same way every run.
const noSelectTTL = 24 * time.Hour

func noSelectKey(infoHash string) string { return "planner:noselect:" + strings.ToLower(infoHash) }

// MarkUnselectable records that the client could not select files of the torrent: for a day
// the planner does not ask for a part of it.
func MarkUnselectable(ctx context.Context, st Store, infoHash string) error {
	return st.CacheSet(ctx, noSelectKey(infoHash), []byte("1"), noSelectTTL)
}

// resolve reads the episodes of the series' candidates that have none from their torrents'
// file lists, best-ranked first: candidates the rules accept, identified, not downloaded
// before, with no episode numbers in the name. It sets Match.Episodes on the ones whose
// files give one gap-free range of the series, and notes on the target why the others stay
// unknown. When the client can select files it then reads the lists of the batches of which
// only a part is wanted (target.maps). Only store failures and cancellation are errors.
func (r *run) resolve(ctx context.Context, ids ...int64) error {
	if r.pl.opts.FetchTorrent == nil {
		return nil
	}
	var todo []pending
	for _, id := range ids {
		t := r.targets[id]
		if t == nil || len(t.wanted) == 0 {
			continue
		}
		cands := make([]rules.Candidate, len(t.cands))
		for i, ci := range t.cands {
			cands[i] = r.cands[ci]
		}
		res := r.pl.rules.Evaluate(cands)
		for i := range cands {
			c := &cands[i]
			st, downloaded := r.dl[c.Release.InfoHash]
			if !res[i].Accepted || !c.Match.Identified || unmatchedNumbers(c) {
				continue
			}
			eps, _ := episodesOf(c, t.series)
			switch {
			case len(eps) == 0:
				if !downloaded && c.Match.Episodes == nil {
					todo = append(todo, pending{t: t, idx: t.cands[i], rank: res[i].Rank})
				}
			case r.pl.opts.SelectFiles && (!downloaded || st == store.DownloadCompleted) && t.maps[c.Release.InfoHash] == nil &&
				partlyWanted(eps, t.want):
				todo = append(todo, pending{t: t, idx: t.cands[i], rank: res[i].Rank, eps: eps})
			}
		}
	}
	sort.SliceStable(todo, func(i, j int) bool {
		if a, b := todo[i].eps == nil, todo[j].eps == nil; a != b {
			return a // unknown episodes first: without the list the release is of no use
		}
		if todo[i].rank != todo[j].rank {
			return todo[i].rank < todo[j].rank
		}
		return r.cands[todo[i].idx].Release.Seeders > r.cands[todo[j].idx].Release.Seeders
	})
	for _, p := range todo {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := &r.cands[p.idx]
		hash := c.Release.InfoHash
		if p.t.listWhy == nil {
			p.t.listWhy, p.t.fromList = map[string]string{}, map[string]string{}
			p.t.maps, p.t.wholeWhy = map[string]*torrentMap{}, map[string]string{}
		}
		if p.eps != nil {
			m, why, err := r.mapBatch(ctx, c.Release, p.t.series.ID, p.eps)
			if err != nil {
				return err
			}
			if why != "" {
				p.t.wholeWhy[hash] = why
			} else {
				p.t.maps[hash] = m
			}
			continue
		}
		files, why, err := r.fileList(ctx, c.Release)
		if err != nil {
			return err
		}
		var (
			eps   release.Episodes
			video []fileEpisodes
		)
		if why == "" {
			video, eps, err = mapFiles(r.pl.ident, files, p.t.series.ID)
			if err != nil {
				why = "its file list does not give them: " + err.Error()
			}
		}
		if why != "" {
			p.t.listWhy[hash] = why
			continue
		}
		c.Match.Episodes = &eps
		if r.pl.opts.SelectFiles {
			p.t.maps[hash] = &torrentMap{files: files, video: video}
		}
		r.listed[candidateKey(p.t.series.ID, hash)] = eps
		p.t.fromList[hash] = fmt.Sprintf("episodes %s-%s read from the torrent's file list",
			strconv.FormatFloat(eps.First, 'f', -1, 64), strconv.FormatFloat(eps.Last, 'f', -1, 64))
	}
	return nil
}

// fileList returns the files of a release's torrent, from the cache or by fetching it (at
// most maxTorrentFetches times a run). why says why there is no list. Failures are cached
// for fileListRetry; after one that is not about the file asked for, the host is left
// alone for the rest of the run.
func (r *run) fileList(ctx context.Context, rel source.Release) (files []torrentfile.File, why string, err error) {
	if rel.Link == "" || strings.HasPrefix(strings.ToLower(rel.Link), "magnet:") {
		return nil, "a magnet link has no file list to read", nil
	}
	key := fileListKey(rel.InfoHash)
	b, err := r.pl.st.CacheGet(ctx, key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, "", err
	}
	var c cachedList
	if err == nil && json.Unmarshal(b, &c) == nil {
		return c.Files, c.Err, nil
	}
	host := rel.Source
	if u, err := url.Parse(rel.Link); err == nil {
		host += " " + u.Host
	}
	switch {
	case r.fetchDown[host]:
		return nil, whyNotRead + rel.Source + " failed earlier in the run", nil
	case r.fetches >= maxTorrentFetches:
		return nil, fmt.Sprintf(whyNotRead+"limit of %d torrent files per run reached", maxTorrentFetches), nil
	}
	r.fetches++
	d, ferr := r.pl.opts.FetchTorrent(ctx, rel.Source, rel.Link)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	ttl := fileListRetry
	switch {
	case ferr != nil:
		// The error's text is not repeated: it may quote a link with a credential.
		var se *source.StatusError
		switch {
		case errors.As(ferr, &se):
			c.Err = fmt.Sprintf("fetching the .torrent file failed (HTTP %d)", se.Code)
		case errors.Is(ferr, source.ErrBlocked):
			c.Err = "fetching the .torrent file failed (blocked by a protection page)"
		default:
			c.Err = "fetching the .torrent file failed"
		}
		if se == nil || (se.Code != http.StatusNotFound && se.Code != http.StatusGone) {
			r.fetchDown[host] = true
		}
	case len(d.Torrent) == 0:
		c.Err = "the link gives no .torrent file, so there is no file list"
	default:
		c.Files, err = torrentFiles(d.Torrent, rel.InfoHash)
		if err != nil {
			c.Err = "the .torrent file is not usable: " + err.Error()
		} else {
			ttl = fileListTTL
		}
	}
	if b, err = json.Marshal(c); err != nil {
		return nil, "", err
	}
	if err := r.pl.st.CacheSet(ctx, key, b, ttl); err != nil {
		return nil, "", err
	}
	return c.Files, c.Err, nil
}

// torrentFiles is the file list of a .torrent file that must have the info hash infoHash.
func torrentFiles(b []byte, infoHash string) ([]torrentfile.File, error) {
	h, err := torrentfile.InfoHash(b)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(h, infoHash) {
		return nil, errors.New("its info hash is not the release's")
	}
	return torrentfile.Files(b)
}

// fileEpisodes is one video file of a torrent and the episodes it holds in the series'
// numbering.
type fileEpisodes struct {
	Index    int // position in the torrent's file list
	Episodes release.Episodes
}

// mapFiles maps the video files of a torrent to episodes of the series; samples, extras and
// other files are left out. Every remaining file must be identified as the series and hold
// whole episodes, and together they must form one gap-free range, which is returned.
func mapFiles(ident *recognition.Engine, files []torrentfile.File, seriesID int64) ([]fileEpisodes, release.Episodes, error) {
	var (
		out  []fileEpisodes
		span release.Episodes
		have = map[int]bool{}
	)
	video := config.VideoExtensions()
	for i, f := range files {
		ext := strings.TrimPrefix(path.Ext(f.Path), ".")
		if !slices.ContainsFunc(video, func(v string) bool { return strings.EqualFold(v, ext) }) {
			continue
		}
		// In a multi-file torrent the first element is the torrent's own folder, whose name
		// may well mention extras ("Show + NCOP").
		rel := f.Path
		if _, below, ok := strings.Cut(rel, "/"); ok {
			rel = below
		}
		if library.IsExtra(rel) {
			continue
		}
		name := path.Base(f.Path)
		info := release.Parse(name)
		info.IsBatch = info.Episodes != nil && !info.Episodes.Single()
		m := ident.Identify(info)
		shown := strconv.Quote(name[:min(len(name), 100)])
		switch {
		case !m.Identified || m.SeriesID != seriesID:
			return nil, span, fmt.Errorf("%s is not identified as this series", shown)
		case m.Episodes == nil:
			return nil, span, fmt.Errorf("no episode of this series in %s", shown)
		}
		first, last := m.Episodes.First, m.Episodes.Last
		if first != math.Trunc(first) || last != math.Trunc(last) || last < first || last-first > maxRange {
			return nil, span, fmt.Errorf("%s does not hold whole episodes", shown)
		}
		for n := int(first); n <= int(last); n++ {
			have[n] = true
		}
		if len(out) == 0 {
			span = *m.Episodes
		}
		span.First, span.Last = min(span.First, first), max(span.Last, last)
		out = append(out, fileEpisodes{Index: i, Episodes: *m.Episodes})
	}
	switch {
	case len(out) == 0:
		return nil, span, errors.New("no video files")
	case span.Last-span.First > maxRange || len(have) != int(span.Last-span.First)+1:
		return nil, span, errors.New("the episodes are not one gap-free range")
	}
	return out, span, nil
}

// partlyWanted reports whether some of the episodes are wanted and some are not.
func partlyWanted(eps []int, want map[int]bool) bool {
	n := 0
	for _, e := range eps {
		if want[e] {
			n++
		}
	}
	return n > 0 && n < len(eps)
}

// Reasons for not knowing a part of a batch that say nothing about the batch itself. It then
// waits for a later run instead of being downloaded whole.
const (
	whyUnselectable = "the client could not select its files; tried again after a day"
	whyNotRead      = "file list not read: "
)

func waits(why string) bool { return why == whyUnselectable || strings.HasPrefix(why, whyNotRead) }

// mapBatch reads the file list of a batch that holds the episodes eps. why says why single
// files of it cannot be chosen: there is no list, the files do not map to exactly these
// episodes, or the client failed to select them lately.
func (r *run) mapBatch(ctx context.Context, rel source.Release, seriesID int64, eps []int) (m *torrentMap, why string, err error) {
	if _, err := r.pl.st.CacheGet(ctx, noSelectKey(rel.InfoHash)); err == nil {
		return nil, whyUnselectable, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, "", err
	}
	files, why, err := r.fileList(ctx, rel)
	if err != nil || why != "" {
		return nil, why, err
	}
	video, span, err := mapFiles(r.pl.ident, files, seriesID)
	if err != nil {
		return nil, err.Error(), nil //nolint:nilerr // an unusable list is an answer, not a failure
	}
	if int(span.First) != eps[0] || int(span.Last) != eps[len(eps)-1] {
		return nil, fmt.Sprintf("its files are episodes %g-%g", span.First, span.Last), nil
	}
	return &torrentMap{files: files, video: video}, "", nil
}

// subtitleExts are the files that belong to an episode without being its video.
var subtitleExts = []string{".ass", ".ssa", ".srt", ".vtt", ".sub", ".idx", ".sup", ".mks", ".mka"}

// selection is the part of the torrent that holds the wanted episodes; nil when that is all
// of it. Only a video or subtitle file that surely belongs to other episodes is left out.
func (m *torrentMap) selection(ident *recognition.Engine, seriesID int64, wanted []int) *store.FileSelection {
	holds := map[int]release.Episodes{}
	for _, v := range m.video {
		holds[v.Index] = v.Episodes
	}
	sel := &store.FileSelection{}
	for i, f := range m.files {
		if f.Pad {
			continue
		}
		eps, known := holds[i]
		if !known && slices.Contains(subtitleExts, strings.ToLower(path.Ext(f.Path))) {
			if g := ident.Identify(release.Parse(path.Base(f.Path))); g.Identified && g.SeriesID == seriesID && g.Episodes != nil {
				eps, known = *g.Episodes, true
			}
		}
		if known && !slices.ContainsFunc(wanted, func(e int) bool { return eps.First <= float64(e) && float64(e) <= eps.Last }) {
			sel.Skip = append(sel.Skip, f.Path)
			continue
		}
		sel.Keep = append(sel.Keep, f.Path)
		sel.Size += f.Size
	}
	if len(sel.Skip) == 0 {
		return nil
	}
	return sel
}

// SelectEpisodes returns the files of a hand-picked batch that hold only the episodes of the
// pick; all are the episodes the release holds. nil means the whole torrent: the pick covers
// everything, the client cannot select files, or the file list is not usable. When a later try
// may get the part, it is an error instead.
func (pl *Planner) SelectEpisodes(ctx context.Context, p Pick, all []int) (*store.FileSelection, error) {
	want := map[int]bool{}
	for _, e := range p.Episodes {
		want[e] = true
	}
	if !pl.opts.SelectFiles || pl.opts.FetchTorrent == nil || !partlyWanted(all, want) {
		return nil, nil
	}
	r := &run{pl: pl, fetchDown: map[string]bool{}}
	m, why, err := r.mapBatch(ctx, p.Release, p.SeriesID, all)
	if err != nil {
		return nil, err
	}
	if waits(why) {
		return nil, fmt.Errorf("cannot download only the chosen episodes: %s", why)
	}
	if why != "" {
		return nil, nil
	}
	return m.selection(pl.ident, p.SeriesID, p.Episodes), nil
}
