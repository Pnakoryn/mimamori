// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The Jellyfin layout tools: show_layout reads a franchise, set_show_mapping
// corrects a series' mapping, reorganise previews and applies the moves of layout.Plan.

// --- show_layout ---

type mcpShowLayoutIn struct {
	SeriesID int64 `json:"series_id" jsonschema:"any series of the franchise"`
}

type mcpShowMapping struct {
	ShowTitle     string `json:"show_title"`
	Season        *int   `json:"season"`
	EpisodeOffset int    `json:"episode_offset"`
	Source        string `json:"source"`
}

type mcpLayoutFile struct {
	Path         string `json:"path"`
	ParsedSeason int    `json:"parsed_season,omitempty"`
	Episode      string `json:"episode,omitempty"`
	Group        string `json:"group,omitempty"`
	Resolution   string `json:"resolution,omitempty"`
	Target       string `json:"target,omitempty"`
	InPlace      bool   `json:"in_place,omitempty"`
	SkipReason   string `json:"skip_reason,omitempty"`
}

type mcpLayoutSeries struct {
	mcpSeries
	Format  string          `json:"format"`
	Mapping *mcpShowMapping `json:"mapping"`
	Files   []mcpLayoutFile `json:"files"`
}

type mcpShowLayoutOut struct {
	Series []mcpLayoutSeries `json:"series"`
	// LayoutOn says whether organise.layout is jellyfin; reorganise needs it.
	LayoutOn bool `json:"layout_on"`
}

func (s *server) mcpShowLayout(ctx context.Context, _ *mcp.CallToolRequest, in mcpShowLayoutIn) (mcpShowLayoutOut, string, error) {
	var zero mcpShowLayoutOut
	members, err := layout.Franchise(ctx, s.Store, in.SeriesID)
	if err != nil {
		return zero, "", err
	}
	ids := make([]int64, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	cfg := s.Config(ctx)
	moves, err := layout.Plan(ctx, s.Store, cfg.LibraryRoot, ids)
	if err != nil {
		return zero, "", err
	}
	byFrom := make(map[string]layout.Move, len(moves))
	for _, m := range moves {
		byFrom[m.From] = m
	}
	out := mcpShowLayoutOut{LayoutOn: cfg.Organise.Layout == config.LayoutJellyfin}
	nFiles, nSkipped, nMove := 0, 0, 0
	for _, sr := range members {
		ls := mcpLayoutSeries{mcpSeries: mcpSeries{SeriesID: sr.ID, Title: sr.Title()}, Format: sr.Format, Files: []mcpLayoutFile{}}
		if sm := sr.ShowMapping; sm.Source != store.ShowSourceNone {
			ls.Mapping = &mcpShowMapping{ShowTitle: sm.Title, Season: sm.Season, EpisodeOffset: sm.EpOffset, Source: sm.Source}
		}
		files, err := s.Store.ListLocalFilesBySeries(ctx, sr.ID)
		if err != nil {
			return zero, "", err
		}
		for _, f := range files {
			if f.Status != store.FilePresent {
				continue
			}
			lf := mcpLayoutFile{Path: f.Path, Group: f.Group, Resolution: f.Resolution}
			var p struct {
				Season int `json:"season"`
			}
			_ = json.Unmarshal([]byte(f.ParsedJSON), &p)
			lf.ParsedSeason = p.Season
			if f.EpFrom != nil {
				lf.Episode = fmtEpisode(*f.EpFrom)
				if f.EpTo != nil && *f.EpTo != *f.EpFrom {
					lf.Episode += "-" + fmtEpisode(*f.EpTo)
				}
			}
			switch m, ok := byFrom[f.Path]; {
			case !ok:
				lf.InPlace, lf.Target = true, f.Path
			case m.Reason != "":
				lf.SkipReason = m.Reason
				nSkipped++
			default:
				lf.Target = m.To
				nMove++
			}
			nFiles++
			ls.Files = append(ls.Files, lf)
		}
		out.Series = append(out.Series, ls)
	}
	text := fmt.Sprintf("%s in the franchise, %s: %d to move, %d skipped, %d in place.",
		plural(len(members), "series", "series"), plural(nFiles, "file", "files"), nMove, nSkipped, nFiles-nMove-nSkipped)
	if !out.LayoutOn {
		text += ` organise.layout is off; reorganise needs it set to "jellyfin".`
	}
	return out, text, nil
}

func fmtEpisode(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// --- set_show_mapping ---

type mcpShowMappingIn struct {
	SeriesID      int64  `json:"series_id"`
	ShowTitle     string `json:"show_title,omitempty" jsonschema:"the Jellyfin show the series belongs to"`
	Season        *int   `json:"season,omitempty" jsonschema:"0 = specials, 1..99; omit for a movie"`
	EpisodeOffset int    `json:"episode_offset,omitempty" jsonschema:"added to each file's episode number"`
	Reset         bool   `json:"reset,omitempty" jsonschema:"drop the manual mapping and derive it again"`
}

type mcpShowMappingOut struct {
	SeriesID int64           `json:"series_id"`
	Mapping  *mcpShowMapping `json:"mapping"`
}

func (s *server) mcpSetShowMapping() actFn[mcpShowMappingIn, mcpShowMappingOut] {
	return func(ctx context.Context, _ string, in mcpShowMappingIn) (mcpShowMappingOut, string, error) {
		var zero mcpShowMappingOut
		if in.Reset {
			if err := s.Store.SetShowMapping(ctx, in.SeriesID, store.ShowMapping{Source: store.ShowSourceNone}); err != nil {
				return zero, "", err
			}
			if _, err := layout.Derive(ctx, s.Store); err != nil {
				return zero, "", err
			}
			sr, err := s.Store.GetSeries(ctx, in.SeriesID)
			if err != nil {
				return zero, "", err
			}
			out := mcpShowMappingOut{SeriesID: in.SeriesID}
			if m := sr.ShowMapping; m.Source != store.ShowSourceNone {
				out.Mapping = &mcpShowMapping{ShowTitle: m.Title, Season: m.Season, EpisodeOffset: m.EpOffset, Source: m.Source}
				return out, fmt.Sprintf("Reset; derived again as %s.", describeMapping(m)), nil
			}
			return out, "Reset; the rules give this series no mapping.", nil
		}
		title := layout.SanitizeName(in.ShowTitle)
		switch {
		case title == "":
			return zero, "", route.BadRequest("show_title is required")
		case in.Season != nil && (*in.Season < 0 || *in.Season > 99):
			return zero, "", route.BadRequest("season must be 0 (specials) to 99, or omitted for a movie, got %d", *in.Season)
		case in.EpisodeOffset < -9999 || in.EpisodeOffset > 9999:
			return zero, "", route.BadRequest("episode_offset must be between -9999 and 9999, got %d", in.EpisodeOffset)
		}
		m := store.ShowMapping{Title: title, Season: in.Season, EpOffset: in.EpisodeOffset, Source: store.ShowSourceManual}
		if err := s.Store.SetShowMapping(ctx, in.SeriesID, m); err != nil {
			return zero, "", err
		}
		return mcpShowMappingOut{SeriesID: in.SeriesID, Mapping: &mcpShowMapping{ShowTitle: title, Season: in.Season,
				EpisodeOffset: in.EpisodeOffset, Source: m.Source}},
			"Set (manual): " + describeMapping(m) + ". Files move only through reorganise.", nil
	}
}

func describeMapping(m store.ShowMapping) string {
	switch {
	case m.Season == nil:
		return fmt.Sprintf("“%s” (movie)", m.Title)
	case m.Season != nil && *m.Season == 0:
		return fmt.Sprintf("“%s”, specials, offset %d", m.Title, m.EpOffset)
	}
	return fmt.Sprintf("“%s”, season %d, offset %d", m.Title, *m.Season, m.EpOffset)
}

// --- reorganise ---

const (
	layoutPreviewTTL      = 15 * time.Minute
	layoutPreviewsPerUser = 20
)

type layoutPreview struct {
	owner     string
	libRoot   string
	seriesIDs []int64
	moves     []layout.Move
	// files is what each moved file was on disk at the preview.
	files     []fileStamp
	expires   time.Time
	createdAt time.Time
}

// layoutPreviews keeps the previews of reorganise, in memory; the zero value is ready.
type layoutPreviews struct {
	mu sync.Mutex
	m  map[string]*layoutPreview
}

func (ps *layoutPreviews) put(p *layoutPreview, now time.Time) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.m == nil {
		ps.m = map[string]*layoutPreview{}
	}
	var mine []string
	for k, q := range ps.m {
		switch {
		case !q.expires.After(now):
			delete(ps.m, k)
		case q.owner == p.owner:
			mine = append(mine, k)
		}
	}
	slices.SortFunc(mine, func(a, b string) int { return ps.m[a].createdAt.Compare(ps.m[b].createdAt) })
	for len(mine) >= layoutPreviewsPerUser {
		delete(ps.m, mine[0])
		mine = mine[1:]
	}
	p.createdAt, p.expires = now, now.Add(layoutPreviewTTL)
	ps.m[id] = p
	return id, nil
}

// take removes and returns the preview; a foreign or expired one stays and is not returned.
func (ps *layoutPreviews) take(id, owner string, now time.Time) (*layoutPreview, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p, ok := ps.m[id]
	if !ok || p.owner != owner || !p.expires.After(now) {
		return nil, false
	}
	delete(ps.m, id)
	return p, true
}

type mcpReorganiseIn struct {
	SeriesIDs []int64 `json:"series_ids,omitempty" jsonschema:"step one: the series to preview the moves of (a franchise's series from show_layout)"`
	PreviewID string  `json:"preview_id,omitempty" jsonschema:"step two: carry out this preview"`
}

type mcpLayoutMove struct {
	SeriesID int64  `json:"series_id"`
	From     string `json:"from"`
	To       string `json:"to,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type mcpReorganiseOut struct {
	PreviewID string          `json:"preview_id,omitempty"`
	ExpiresAt string          `json:"expires_at,omitempty"`
	Moves     []mcpLayoutMove `json:"moves"`
	Skipped   []mcpLayoutMove `json:"skipped"`
	Applied   bool            `json:"applied"`
	Done      int             `json:"done,omitempty"`
}

// fileStamp is a file's size and modification time on disk; zero when it is not there.
type fileStamp struct {
	size  int64
	mtime time.Time
}

// stamps are the disk stamps of the files the moves would move, so an apply notices a file
// that changed on disk since the preview even when the plan reads the same.
func stamps(libRoot string, moves []layout.Move) []fileStamp {
	var out []fileStamp
	for _, m := range moves {
		if m.Reason != "" {
			continue
		}
		var st fileStamp
		if fi, err := os.Lstat(filepath.Join(libRoot, filepath.FromSlash(m.From))); err == nil {
			st = fileStamp{size: fi.Size(), mtime: fi.ModTime()}
		}
		out = append(out, st)
	}
	return out
}

func joinIDs(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(s, ",")
}

func layoutMoves(moves []layout.Move) (todo, skipped []mcpLayoutMove) {
	todo, skipped = []mcpLayoutMove{}, []mcpLayoutMove{}
	for _, m := range moves {
		if m.Reason != "" {
			skipped = append(skipped, mcpLayoutMove{SeriesID: m.SeriesID, From: m.From, To: m.To, Reason: m.Reason})
		} else {
			todo = append(todo, mcpLayoutMove{SeriesID: m.SeriesID, From: m.From, To: m.To})
		}
	}
	return todo, skipped
}

func (s *server) mcpReorganise() actFn[mcpReorganiseIn, mcpReorganiseOut] {
	return func(ctx context.Context, actor string, in mcpReorganiseIn) (mcpReorganiseOut, string, error) {
		var zero mcpReorganiseOut
		cfg := s.Config(ctx)
		if cfg.Organise.Layout != config.LayoutJellyfin {
			return zero, "", route.Conflict(`organise.layout is off; set it to "jellyfin" first`)
		}
		switch {
		case in.PreviewID != "" && len(in.SeriesIDs) > 0:
			return zero, "", route.BadRequest("give series_ids or preview_id, not both")
		case in.PreviewID == "" && len(in.SeriesIDs) == 0:
			return zero, "", route.BadRequest("series_ids (preview) or preview_id (apply) is required")
		}
		now := s.Now()
		if in.PreviewID == "" {
			ids := slices.Clone(in.SeriesIDs)
			slices.Sort(ids)
			ids = slices.Compact(ids)
			moves, err := layout.Plan(ctx, s.Store, cfg.LibraryRoot, ids)
			if err != nil {
				return zero, "", err
			}
			out := mcpReorganiseOut{}
			out.Moves, out.Skipped = layoutMoves(moves)
			if len(out.Moves) == 0 {
				return out, fmt.Sprintf("Nothing to move; %s skipped. No preview was made.", plural(len(out.Skipped), "file is", "files are")), nil
			}
			id, err := s.layoutPreviews.put(&layoutPreview{owner: actor, libRoot: cfg.LibraryRoot, seriesIDs: ids,
				moves: moves, files: stamps(cfg.LibraryRoot, moves)}, now)
			if err != nil {
				return zero, "", err
			}
			out.PreviewID, out.ExpiresAt = id, now.Add(layoutPreviewTTL).Format(time.RFC3339)
			return out, fmt.Sprintf("Preview %s: %s would move, %d skipped. Show it to the user, then call reorganise with the preview_id (valid 15 minutes).",
				id, plural(len(out.Moves), "file", "files"), len(out.Skipped)), nil
		}
		if cfg.DryRun() {
			// Dry run never contacts the download client and changes nothing; the preview
			// stays usable once the mode changes.
			return zero, "", route.Conflict("dry run: reorganise only previews; switch the mode off dry_run to apply")
		}
		p, ok := s.layoutPreviews.take(in.PreviewID, actor, now)
		if !ok {
			return zero, "", route.Conflict("no such preview (it may have expired, been used or belong to another token); preview again")
		}
		moves, err := layout.Plan(ctx, s.Store, cfg.LibraryRoot, p.seriesIDs)
		if err != nil {
			return zero, "", err
		}
		if cfg.LibraryRoot != p.libRoot || !slices.Equal(moves, p.moves) ||
			!slices.EqualFunc(stamps(cfg.LibraryRoot, moves), p.files, func(a, b fileStamp) bool {
				return a.size == b.size && a.mtime.Equal(b.mtime)
			}) {
			return zero, "", route.Conflict("the library changed since the preview; preview again")
		}
		done, skipped, err := s.Backend.ApplyLayout(ctx, p.moves)
		if err != nil {
			return zero, "", err
		}
		out := mcpReorganiseOut{Applied: true, Done: done}
		moved := slices.DeleteFunc(slices.Clone(p.moves), func(m layout.Move) bool {
			return m.Reason != "" || slices.ContainsFunc(skipped, func(k layout.Move) bool { return k.From == m.From })
		})
		out.Moves, _ = layoutMoves(moved)
		_, out.Skipped = layoutMoves(skipped)
		return out, fmt.Sprintf("Moved %s, %d skipped. Run run_now with scan_only to refresh the library.",
			plural(done, "file", "files"), len(out.Skipped)), nil
	}
}
