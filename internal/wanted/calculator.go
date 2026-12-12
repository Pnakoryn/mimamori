// SPDX-License-Identifier: GPL-3.0-or-later

package wanted

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Settings keys (JSON values in the settings table).
const (
	// SettingGates holds the global gate overrides: a gates.Patch over the config file's
	// [gates] section, written by the API and the settings UI.
	SettingGates = "wanted.gates"
	// SettingGrace holds the archive grace period as a Go duration string, e.g. "48h".
	SettingGrace = "wanted.grace"
)

// Reader is the part of *store.Store the calculator reads.
type Reader interface {
	ListSeries(ctx context.Context) ([]store.Series, error)
	GetSeries(ctx context.Context, id int64) (store.Series, error)
	ListLocalFiles(ctx context.Context) ([]store.LocalFile, error)
	ListLibraryFolders(ctx context.Context) ([]store.LibraryFolder, error)
	ListDownloads(ctx context.Context) ([]store.Download, error)
	ListSeriesGates(ctx context.Context) (map[int64][]byte, error)
	MaxReleaseEpisode(ctx context.Context, seriesID int64) (int, error)
	EpisodeFirstSeen(ctx context.Context, seriesID int64) (map[int]time.Time, error)
	GetSettingJSON(ctx context.Context, key string, v any) error
	ListEpisodeStates(ctx context.Context, seriesIDs ...int64) ([]store.EpisodeRecord, error)
	ListReplacements(ctx context.Context, seriesIDs ...int64) ([]store.Replacement, error)
}

// HeldReader is implemented by readers that know ID conflicts (*store.Store): a series
// that may be another series tracked twice needs attention until the user merges them or
// keeps them apart, so nothing of it is downloaded twice.
type HeldReader interface {
	HeldSeries(ctx context.Context) (map[int64][]string, error)
}

// SettingReader reads one setting.
type SettingReader interface {
	GetSettingJSON(ctx context.Context, key string, v any) error
}

// Calculator computes wanted episodes from the store and the download client.
type Calculator struct {
	st   Reader
	dl   client.DownloadClient // may be nil: only the downloads table is consulted
	now  func() time.Time
	base gates.Config
}

// New returns a Calculator. dl may be nil (in-flight is then taken from the downloads
// table alone). The gates start from gates.Default(); SetGates gives the config file's.
func New(st Reader, dl client.DownloadClient) *Calculator {
	return &Calculator{st: st, dl: dl, now: time.Now, base: gates.Default()}
}

// SetNow replaces the clock (time.Now by default).
func (c *Calculator) SetNow(now func() time.Time) { c.now = now }

// SetGates sets the baseline gate configuration (the config file's [gates]); the stored
// global and per-series overrides are laid over it.
func (c *Calculator) SetGates(base gates.Config) { c.base = base }

// Grace reads the archive grace period (DefaultGrace when unset or invalid).
func Grace(ctx context.Context, st SettingReader) (time.Duration, error) {
	var g string
	switch err := st.GetSettingJSON(ctx, SettingGrace, &g); {
	case err == nil:
		if d, perr := time.ParseDuration(g); perr == nil && d >= 0 {
			return d, nil
		}
	case !errors.Is(err, store.ErrNotFound):
		return 0, err
	}
	return DefaultGrace, nil
}

// GlobalPatch reads the stored global gate overrides (nil when there are none).
func GlobalPatch(ctx context.Context, st SettingReader) (gates.Patch, error) {
	var p gates.Patch
	switch err := st.GetSettingJSON(ctx, SettingGates, &p); {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return p, nil
}

// GlobalGates returns the global gate configuration: base with the stored overrides. A
// stored override that no longer fits is an error, not ignored: the gates decide what is
// downloaded.
func GlobalGates(ctx context.Context, st SettingReader, base gates.Config) (gates.Config, error) {
	p, err := GlobalPatch(ctx, st)
	if err != nil {
		return base, err
	}
	c, err := base.Apply(p)
	if err != nil {
		return base, fmt.Errorf("wanted: stored gate settings (%s): %w", SettingGates, err)
	}
	return c, nil
}

// SeriesGates returns the gate configuration of one series: global with the series' own
// overrides (raw JSON as stored, nil for none).
func SeriesGates(global gates.Config, raw []byte) (gates.Config, error) {
	p, err := gates.ParsePatch(raw)
	if err != nil {
		return global, err
	}
	return global.Apply(p)
}

// All computes the result of every series, ordered by series id.
func (c *Calculator) All(ctx context.Context) ([]Result, error) {
	series, err := c.st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	return c.Of(ctx, series)
}

// Of computes the result of each of series, in their order.
func (c *Calculator) Of(ctx context.Context, series []store.Series) ([]Result, error) {
	g, err := c.load(ctx, series)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(series))
	for _, s := range series {
		r, err := c.one(ctx, g, s)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Series computes the result of one series; store.ErrNotFound if it is unknown.
func (c *Calculator) Series(ctx context.Context, id int64) (Result, error) {
	s, err := c.st.GetSeries(ctx, id)
	if err != nil {
		return Result{}, err
	}
	g, err := c.load(ctx, []store.Series{s})
	if err != nil {
		return Result{}, err
	}
	return c.one(ctx, g, s)
}

// Wanted returns only the series that have wanted episodes.
func (c *Calculator) Wanted(ctx context.Context) ([]Result, error) {
	all, err := c.All(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, r := range all {
		if len(r.Wanted) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// snapshot is the shared data of one calculation.
type snapshot struct {
	gates     map[int64]gates.Config // effective, per series
	grace     time.Duration
	inv       library.Inventory
	attention library.Attention
	downloads map[int64][]store.Download
	live      map[string]client.State // client torrents by lower-case hash
	ledger    map[int64]map[int]store.EpisodeRecord
	// replace are the episodes with a replacement request whose file is still present and
	// still holds the episode, by series.
	replace map[int64][]int
	now     time.Time
}

func (c *Calculator) load(ctx context.Context, series []store.Series) (*snapshot, error) {
	g := &snapshot{now: c.now(), live: map[string]client.State{}, downloads: map[int64][]store.Download{},
		gates: map[int64]gates.Config{}}
	var err error
	if g.grace, err = Grace(ctx, c.st); err != nil {
		return nil, err
	}
	global, err := GlobalGates(ctx, c.st, c.base)
	if err != nil {
		return nil, err
	}
	overrides, err := c.st.ListSeriesGates(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range series {
		cfg, err := SeriesGates(global, overrides[s.ID])
		if err != nil {
			return nil, fmt.Errorf("wanted: gate overrides of series %d: %w", s.ID, err)
		}
		g.gates[s.ID] = cfg
	}
	files, err := c.st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	g.inv = library.BuildInventory(files)
	if g.replace, err = replacements(ctx, c.st, files); err != nil {
		return nil, err
	}
	folders, err := c.st.ListLibraryFolders(ctx)
	if err != nil {
		return nil, err
	}
	g.attention = library.FindAttention(folders, files)
	if h, ok := c.st.(HeldReader); ok {
		held, err := h.HeldSeries(ctx)
		if err != nil {
			return nil, err
		}
		for id, reasons := range held {
			g.attention[id] = append(g.attention[id], reasons...)
		}
	}
	dls, err := c.st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range dls {
		if d.SeriesID != nil {
			g.downloads[*d.SeriesID] = append(g.downloads[*d.SeriesID], d)
		}
	}
	if g.ledger, err = ledger.Load(ctx, c.st); err != nil {
		return nil, err
	}
	if c.dl != nil {
		// A failed listing aborts: guessing "nothing in flight" would queue duplicates.
		ts, err := c.dl.List(ctx, client.Tag)
		if err != nil {
			return nil, fmt.Errorf("wanted: list client torrents: %w", err)
		}
		for _, t := range ts {
			g.live[strings.ToLower(t.Hash)] = t.State
		}
	}
	return g, nil
}

// replacements reads the replacement requests whose file is still present and holds the
// episode for its series: a request whose file was renamed, deleted or re-identified has
// nothing left to replace.
func replacements(ctx context.Context, st Reader, files []store.LocalFile) (map[int64][]int, error) {
	reqs, err := st.ListReplacements(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int64][]int{}
	for _, x := range reqs {
		i := slices.IndexFunc(files, func(f store.LocalFile) bool { return f.ID == x.OldFileID })
		// WholeEpisodes is empty for a file that is not present or has no series.
		if i >= 0 && slices.Contains(files[i].WholeEpisodes(), x.Episode) && *files[i].SeriesID == x.SeriesID {
			out[x.SeriesID] = append(out[x.SeriesID], x.Episode)
		}
	}
	return out, nil
}

func (c *Calculator) one(ctx context.Context, g *snapshot, s store.Series) (Result, error) {
	cfg := g.gates[s.ID]
	maxSeen := 0
	// Only needed when the airing data cannot say how many episodes exist.
	if s.Episodes == nil || s.AiringStatus == StatusCancelled ||
		(s.AiringStatus != StatusFinished && s.NextAiringEp == nil) {
		var err error
		if maxSeen, err = c.st.MaxReleaseEpisode(ctx, s.ID); err != nil {
			return Result{}, err
		}
	}
	in := Input{
		Series: Series{
			ID: s.ID, Format: s.Format, AiringStatus: s.AiringStatus, Episodes: s.Episodes,
			NextAiringEp: s.NextAiringEp, NextAiringAt: s.NextAiringAt, ListStatus: s.ListStatus,
			Progress: s.Progress, Monitored: s.Monitored,
		},
		Gates:     cfg,
		Local:     g.inv[s.ID],
		MaxSeen:   maxSeen,
		Now:       g.now,
		Grace:     g.grace,
		Attention: g.attention[s.ID],
		Replace:   g.replace[s.ID],
	}
	if cfg.AirDate.Enabled && s.Monitored {
		var err error
		if in.FirstSeen, err = c.st.EpisodeFirstSeen(ctx, s.ID); err != nil {
			return Result{}, err
		}
	}
	if recs := g.ledger[s.ID]; len(recs) > 0 {
		in.Ledger = recs
		for ep, r := range recs {
			if ledger.IsRequest(r) {
				in.Requested = append(in.Requested, ep)
			}
		}
	}
	for _, d := range g.downloads[s.ID] {
		if d.EpFrom == nil || d.EpTo == nil {
			continue
		}
		state := downloadState(d, g.live)
		for ep := *d.EpFrom; ep <= *d.EpTo; ep++ {
			switch state {
			case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
				in.InFlight = append(in.InFlight, ep)
			case store.DownloadCompleted:
				at := d.AddedAt
				if d.FinishedAt != nil {
					at = *d.FinishedAt
				} else if d.State != store.DownloadCompleted {
					at = g.now // the client says it just finished
				}
				in.Archived = append(in.Archived, Archived{Episode: ep, At: at})
			default:
				// Failed and removed downloads hold no episode.
			}
		}
	}
	return Compute(in), nil
}

// downloadState lets the client's view of a torrent override the recorded state.
func downloadState(d store.Download, live map[string]client.State) store.DownloadState {
	switch live[strings.ToLower(d.InfoHash)] {
	case client.StateQueued:
		return store.DownloadQueued
	case client.StateDownloading:
		return store.DownloadDownloading
	case client.StateStalled:
		return store.DownloadStalled
	case client.StateCompleted:
		return store.DownloadCompleted
	case client.StateFailed:
		return store.DownloadFailed
	}
	return d.State
}
