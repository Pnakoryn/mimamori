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

// pending is a candidate whose episodes a file list may give.
type pending struct {
	t    *target
	idx  int // into run.cands
	rank int
}

// resolve reads the episodes of the series' candidates that have none from their torrents'
// file lists, best-ranked first: candidates the rules accept, identified, not downloaded
// before, with no episode numbers in the name. It sets Match.Episodes on the ones whose
// files give one gap-free range of the series, and notes on the target why the others stay
// unknown. Only store failures and cancellation are errors.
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
			_, downloaded := r.dl[c.Release.InfoHash]
			if !res[i].Accepted || !c.Match.Identified || downloaded || c.Match.Episodes != nil || unmatchedNumbers(c) {
				continue
			}
			if eps, _ := episodesOf(c, t.series); len(eps) == 0 {
				todo = append(todo, pending{t: t, idx: t.cands[i], rank: res[i].Rank})
			}
		}
	}
	sort.SliceStable(todo, func(i, j int) bool {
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
		files, why, err := r.fileList(ctx, c.Release)
		if err != nil {
			return err
		}
		var eps release.Episodes
		if why == "" {
			_, eps, err = mapFiles(r.pl.ident, files, p.t.series.ID)
			if err != nil {
				why = "its file list does not give them: " + err.Error()
			}
		}
		if p.t.listWhy == nil {
			p.t.listWhy, p.t.fromList = map[string]string{}, map[string]string{}
		}
		if why != "" {
			p.t.listWhy[hash] = why
			continue
		}
		c.Match.Episodes = &eps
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
		return nil, "file list not read: " + rel.Source + " failed earlier in the run", nil
	case r.fetches >= maxTorrentFetches:
		return nil, fmt.Sprintf("file list not read: limit of %d torrent files per run reached", maxTorrentFetches), nil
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
