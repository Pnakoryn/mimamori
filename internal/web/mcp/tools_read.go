// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The read tools of docs/adr/0005-agent-access.md §8.2. Each answers typed structured
// content plus one or two plain sentences, and each list is paged (limit, cursor). They
// use the same operations (Backend) as the API routes, so they apply the same rules.

// readTool builds the catalogue entry of a read tool: h answers the structured output and
// the sentences for the text.
func readTool[In, Out any](name, title, description string, class route.RateClass,
	h func(s *server, ctx context.Context, req *mcp.CallToolRequest, in In) (Out, string, error)) mcpTool {
	return mcpTool{
		name: name, description: description, scope: store.ScopeRead, class: class,
		annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: title},
		register: func(s *server, srv *mcp.Server, t *mcp.Tool) {
			mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
				out, text, err := h(s, ctx, req, in)
				if err != nil {
					var zero Out
					return nil, zero, errors.New(s.mcpErrText(name, err))
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, out, nil
			})
		},
	}
}

// mcpReadTools are the tools of scope read.
var mcpReadTools = []mcpTool{
	{
		name:        "server_info",
		description: "Version of the service and the scope of the token that asks.",
		scope:       store.ScopeRead,
		class:       route.RateUnlimited,
		annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "Server info"},
		register: func(s *server, srv *mcp.Server, t *mcp.Tool) {
			mcp.AddTool(srv, t, s.mcpServerInfo)
		},
	},
	readTool("get_status", "Status", "State of the service: mode, setup, running check, next runs, what needs the owner, health and whether following works.",
		route.RateUnlimited, (*server).mcpGetStatus),
	readTool("search_catalog", "Search the catalog", "Search shows by title at the metadata provider (AniList), not only the library. Says which are in the library and who follows them. Reaches an outside service.",
		route.RateOutbound, (*server).mcpSearchCatalog),
	readTool("get_series", "Get a series", "One series: titles, airing, monitoring, the download choice, its episodes by state as ranges, what holds them back, what happens next and the list entries.",
		route.RateUnlimited, (*server).mcpGetSeries),
	readTool("list_wanted", "List wanted episodes", "Series with missing (wanted) episodes, as ranges, and the episodes the gates hold back. Paged.",
		route.RateUnlimited, (*server).mcpListWanted),
	readTool("show_layout", "Show a franchise's library layout", "The franchise of a series (series linked by sequel/prequel relations) as the Jellyfin layout sees it: per series its mapping (show title, season, episode offset, source auto or manual) and every file with parsed season, episode, group, current path, target path and why it is skipped. Fix a wrong mapping with set_show_mapping, move files with reorganise.",
		route.RateUnlimited, (*server).mcpShowLayout),
	readTool("list_unmatched", "List unmatched library items", "Library folders no series is mapped to (with the scanner's suggestion, candidates, notes and some file names) and unknown files in mapped folders. Paged. Fix with fix_match, add_library_series or follow_series, then check with run_now scan_only. The match_library prompt walks through this.",
		route.RateUnlimited, (*server).mcpListUnmatched),
	readTool("list_unidentified", "List unidentified releases", "Names of recent releases (last 2 days) that matched no known show and are never downloaded, grouped by name, with the closest known shows; the best guess first. Most belong to shows nobody here follows. Paged. Fix one with fix_match (problem name, or unidentified for a single release). The match_releases prompt walks through this.",
		route.RateUnlimited, (*server).mcpListUnidentified),
	readTool("list_downloads", "List downloads", "The torrents added, newest first, with state and progress. Paged.",
		route.RateUnlimited, (*server).mcpListDownloads),
	readTool("list_approvals", "List approvals", "The approval queue (default: pending picks), with the reasons. Paged. Pass a row's approval_id to approve or reject.",
		route.RateUnlimited, (*server).mcpListApprovals),
	readTool("get_calendar", "Get the calendar", "Episodes of monitored series by date (default: yesterday to the next 7 days, at most 6 weeks), with their state. Paged.",
		route.RateUnlimited, (*server).mcpGetCalendar),
	readTool("explain", "Explain a decision", "Why an episode is or is not downloaded, or why a release was or was not picked: the cause that blocks it and what resolves it, the gates, and the decisions of the log (kept for the last 2 days) about releases that cover the episode, the picked one first, paged.",
		route.RateUnlimited, (*server).mcpExplain),
	readTool("get_settings", "Get settings", "The settings that matter to an agent: mode, download and quality presets, language, connections and their state. No secrets, no URLs.",
		route.RateUnlimited, (*server).mcpGetSettings),
}

type mcpServerInfoOut struct {
	Version string `json:"version"`
	Scope   string `json:"scope"`
}

func (s *server) mcpServerInfo(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpServerInfoOut, error) {
	return nil, mcpServerInfoOut{Version: s.Version, Scope: mcpScope(req)}, nil
}

// listInput is the input of a paged tool.
type listInput struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"items per page, default 20, at most 100"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page"`
}

// pageText is the sentence under a page.
func pageText[T any](p route.Page[T], what string) string {
	t := fmt.Sprintf("%d of %d %s.", len(p.Items), p.Total, what)
	if p.NextCursor != "" {
		t += " More: call again with cursor " + p.NextCursor + "."
	}
	return t
}

// --- get_status ---

type mcpSetup struct {
	Complete bool     `json:"complete"`
	Missing  []string `json:"missing"`
}

type mcpHealth struct {
	Failed   []string `json:"failed"`
	Warnings int      `json:"warnings"`
}

type mcpCanFollow struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

type mcpStatusOut struct {
	Version          string               `json:"version"`
	Mode             string               `json:"mode"`
	Setup            mcpSetup             `json:"setup"`
	Running          bool                 `json:"running"`
	NextRuns         map[string]time.Time `json:"next_runs"`
	ApprovalsPending int                  `json:"approvals_pending"`
	NeedsAttention   []Attention          `json:"needs_attention"`
	Health           mcpHealth            `json:"health"`
	CanFollow        mcpCanFollow         `json:"can_follow"`
}

func (s *server) mcpGetStatus(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (mcpStatusOut, string, error) {
	out := mcpStatusOut{Version: s.Version, Mode: s.Config(ctx).EffectiveMode(), NextRuns: map[string]time.Time{},
		NeedsAttention: []Attention{}}
	st, err := s.Backend.Setup(ctx)
	if err != nil {
		return out, "", err
	}
	out.Setup = mcpSetup{Complete: st.Complete, Missing: append([]string{}, st.Missing...)}
	out.Running = s.Backend.Running()
	if s.Next != nil {
		for k, t := range s.Next() {
			out.NextRuns[string(k)] = t
		}
	}
	out.Health = mcpHealth{Failed: []string{}}
	if rep := s.Backend.Doctor(ctx); rep != nil {
		for _, res := range rep.Results {
			switch res.Status {
			case doctor.Fail:
				out.Health.Failed = append(out.Health.Failed, res.Name)
			case doctor.Warn:
				out.Health.Warnings++
			default:
				// Pass and skip are healthy.
			}
		}
	}
	can, reason, err := s.Backend.FollowState(ctx)
	if err != nil {
		return out, "", err
	}
	out.CanFollow = mcpCanFollow{OK: can, Reason: reason}
	// Pending approvals are counted with list_approvals' query, whatever the setup state.
	pending, err := s.Backend.Approvals(ctx, string(store.ApprovalPending))
	if err != nil {
		return out, "", err
	}
	out.ApprovalsPending = len(pending)
	if len(pending) > 0 {
		out.NeedsAttention = append(out.NeedsAttention, Attention{"approvals", len(pending), pending[0].Release})
	}
	if !st.Complete {
		text := fmt.Sprintf("Mode %s. Setup is not complete: missing %s.", out.Mode, strings.Join(out.Setup.Missing, ", "))
		if len(pending) > 0 {
			text += fmt.Sprintf(" %s pending.", plural(len(pending), "approval", "approvals"))
		}
		return out, text, nil
	}
	more, err := s.Backend.Attention(ctx)
	if err != nil {
		return out, "", err
	}
	out.NeedsAttention = append(out.NeedsAttention, more...)
	text := fmt.Sprintf("Mode %s, %s.", out.Mode, map[bool]string{true: "a check is running", false: "idle"}[out.Running])
	if n := len(out.NeedsAttention); n > 0 {
		text += fmt.Sprintf(" %s need the owner.", plural(n, "item", "items"))
	}
	if len(out.Health.Failed) > 0 {
		text += " Failed checks: " + strings.Join(out.Health.Failed, ", ") + "."
	}
	return out, text, nil
}

// plural is "1 item" or "3 items".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// --- search_catalog ---

type mcpCatalogSearchIn struct {
	Query string `json:"query" jsonschema:"title to search for"`
	listInput
}

func (s *server) mcpSearchCatalog(ctx context.Context, _ *mcp.CallToolRequest, in mcpCatalogSearchIn) (route.Page[follow.CatalogResult], string, error) {
	all, err := s.Backend.SearchCatalog(ctx, in.Query)
	if err != nil {
		return route.Page[follow.CatalogResult]{}, "", err
	}
	p, err := route.Paginate(all, in.Limit, in.Cursor)
	if err != nil {
		return p, "", err
	}
	return p, pageText(p, "matches for "+fmt.Sprintf("%q", in.Query)), nil
}

// --- get_series ---

type mcpSeriesIn struct {
	SeriesID int64 `json:"series_id" jsonschema:"internal series id"`
}

type mcpAiring struct {
	Episode int       `json:"episode"`
	At      time.Time `json:"at"`
}

type mcpListEntry struct {
	Account  string `json:"account"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
}

type mcpLeftOut struct {
	Ranges string `json:"ranges"`
	Why    string `json:"why"`
	Reason string `json:"reason"`
}

type mcpSeriesOut struct {
	SeriesID     int64      `json:"series_id"`
	Title        string     `json:"title"`
	TitleEnglish string     `json:"title_english,omitempty"`
	Format       string     `json:"format,omitempty"`
	AiringStatus string     `json:"airing_status,omitempty"`
	Episodes     *int       `json:"episodes"`
	NextAiring   *mcpAiring `json:"next_airing"`
	Monitored    bool       `json:"monitored"`
	// Download is the series' choice: follow (like all series), all_missing, new_only, nothing or custom.
	Download string `json:"download"`
	// EpisodesByState has the episodes of each state as ranges: present, in_flight, wanted,
	// skipped, blocked, removed, unavailable.
	EpisodesByState map[string]string `json:"episodes_by_state"`
	// LeftOut groups the missing episodes that are not wanted by the reason why.
	LeftOut   []mcpLeftOut   `json:"left_out"`
	Held      []wanted.Held  `json:"held"`
	Next      string         `json:"next"`
	Lists     []mcpListEntry `json:"lists"`
	Attention []string       `json:"attention"`
	// LockedOut is the release group the series is locked to when that lock leaves nothing
	// to take; next says so without the name.
	LockedOut string `json:"locked_out,omitempty"`
	// InTheWay is the file in the way of a download the built-in client refused; next says
	// so without the name.
	InTheWay string `json:"in_the_way,omitempty"`
}

func (s *server) mcpGetSeries(ctx context.Context, _ *mcp.CallToolRequest, in mcpSeriesIn) (mcpSeriesOut, string, error) {
	var out mcpSeriesOut
	if in.SeriesID <= 0 {
		return out, "", route.BadRequest("series_id: %d is not a valid id", in.SeriesID)
	}
	d, err := s.Backend.Series(ctx, in.SeriesID)
	if err != nil {
		return out, "", route.NotFound(err, "series")
	}
	byState := map[string][]int{}
	cells := make([]api.EpisodeView, 0, len(d.Grid))
	for _, e := range d.Grid {
		byState[e.State] = append(byState[e.State], e.Episode)
		cells = append(cells, api.EpisodeView{Episode: e.Episode, State: e.State, Gate: e.Gate, Why: e.Why, Reason: e.Reason})
	}
	out = mcpSeriesOut{SeriesID: d.ID, Title: d.Title, TitleEnglish: d.TitleEnglish, Format: d.Format,
		AiringStatus: d.AiringStatus, Episodes: d.Episodes, Monitored: d.Monitored, Download: d.Download,
		EpisodesByState: map[string]string{}, LeftOut: []mcpLeftOut{}, Held: []wanted.Held{}, Lists: []mcpListEntry{}, Attention: append([]string{}, d.Attention...)}
	for st, eps := range byState {
		out.EpisodesByState[st] = library.FormatRanges(eps)
	}
	if d.NextAiringEp != nil && d.NextAiringAt != nil {
		out.NextAiring = &mcpAiring{*d.NextAiringEp, *d.NextAiringAt}
	}
	for _, l := range api.LeftOut(cells) {
		out.LeftOut = append(out.LeftOut, mcpLeftOut{Ranges: l.Ranges, Why: l.Why, Reason: l.Reason})
	}
	if d.MoreFrom > 0 {
		// An open range: episodes that may exist past an unknown count.
		out.LeftOut = append(out.LeftOut, mcpLeftOut{Ranges: fmt.Sprintf("%d-", d.MoreFrom), Why: api.WhyCountUnknown,
			Reason: api.MoreWords(d.ExpectedRanges)})
	}
	out.Held = append(out.Held, d.Held...)
	for _, l := range d.Lists {
		out.Lists = append(out.Lists, mcpListEntry(l))
	}
	out.Next, out.LockedOut, out.InTheWay = d.Next, d.LockedOut, d.InTheWay
	return out, out.Title + ". " + out.Next, nil
}

// --- list_wanted ---

type mcpWantedIn struct {
	SeriesID int64 `json:"series_id,omitempty" jsonschema:"only this series"`
	listInput
}

func (s *server) mcpListWanted(ctx context.Context, _ *mcp.CallToolRequest, in mcpWantedIn) (route.Page[wanted.Item], string, error) {
	all, err := s.Backend.Wanted(ctx, in.SeriesID)
	if err != nil {
		return route.Page[wanted.Item]{}, "", err
	}
	p, err := route.Paginate(all, in.Limit, in.Cursor)
	if err != nil {
		return p, "", err
	}
	return p, pageText(p, "series with wanted or held episodes"), nil
}

// --- list_downloads ---

type mcpDownloadsIn struct {
	State string `json:"state,omitempty" jsonschema:"only downloads in this state, such as downloading or completed"`
	listInput
}

type mcpDownload struct {
	ID       int64  `json:"id"`
	InfoHash string `json:"infohash"`
	// Title is the release title, when the release is known.
	Title    string `json:"title,omitempty"`
	SeriesID *int64 `json:"series_id"`
	Series   string `json:"series,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	// ReleaseEpisodes is all the release holds when that is more than episodes.
	ReleaseEpisodes string     `json:"release_episodes,omitempty"`
	State           string     `json:"state"`
	Progress        *int       `json:"progress,omitempty"`
	AddedAt         time.Time  `json:"added_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	Error           string     `json:"error,omitempty"`
}

func (s *server) mcpListDownloads(ctx context.Context, _ *mcp.CallToolRequest, in mcpDownloadsIn) (route.Page[mcpDownload], string, error) {
	var zero route.Page[mcpDownload]
	if err := api.CheckDownloadState(in.State); err != nil {
		return zero, "", err
	}
	ds, err := s.Store.ListDownloads(ctx)
	if err != nil {
		return zero, "", err
	}
	titles, err := s.Backend.SeriesTitles(ctx)
	if err != nil {
		return zero, "", err
	}
	rels, err := s.Store.DownloadTitles(ctx)
	if err != nil {
		return zero, "", err
	}
	var progress map[string]int
	items := []mcpDownload{}
	for i := len(ds) - 1; i >= 0; i-- {
		d := ds[i]
		if in.State != "" && string(d.State) != in.State {
			continue
		}
		v := mcpDownload{ID: d.ID, InfoHash: d.InfoHash, Title: rels[d.ID], SeriesID: d.SeriesID, Episodes: downloadEpisodes(d.EpFrom, d.EpTo),
			ReleaseEpisodes: api.ReleaseMore(d.Episodes, d.EpFrom, d.EpTo), State: string(d.State), AddedAt: d.AddedAt, FinishedAt: d.FinishedAt, Error: d.Error}
		if v.ReleaseEpisodes != "" {
			v.Episodes = library.FormatRanges(d.Episodes) // what it was planned for
		}
		if d.SeriesID != nil {
			v.Series = titles[*d.SeriesID]
		}
		items = append(items, v)
	}
	p, err := route.Paginate(items, in.Limit, in.Cursor)
	if err != nil {
		return zero, "", err
	}
	// The download client is asked once, and only when the page shows an unfinished download.
	for i := range p.Items {
		if p.Items[i].FinishedAt != nil || p.Items[i].State == "removed" {
			continue
		}
		if progress == nil {
			progress = s.Backend.Progress(ctx)
		}
		for _, d := range ds {
			if d.ID == p.Items[i].ID {
				if pc, ok := progress[strings.ToLower(d.InfoHash)]; ok {
					p.Items[i].Progress = &pc
				}
			}
		}
	}
	return p, pageText(p, "downloads"), nil
}

// downloadEpisodes is "5" or "5-6", "" when unknown.
func downloadEpisodes(from, to *int) string {
	switch {
	case from == nil:
		return ""
	case to == nil || *to == *from:
		return fmt.Sprint(*from)
	}
	return fmt.Sprintf("%d-%d", *from, *to)
}

// --- list_approvals ---

type mcpApprovalsIn struct {
	Status string `json:"status,omitempty" jsonschema:"pending (default), approved, rejected, expired, all or a comma-separated list"`
	listInput
}

type mcpApproval struct {
	ApprovalID int64  `json:"approval_id"` // approve and reject take this name
	SeriesID   int64  `json:"series_id"`
	Series     string `json:"series,omitempty"`
	Release    string `json:"release"`
	Group      string `json:"group,omitempty"`
	Size       int64  `json:"size"`
	Episodes   string `json:"episodes"`
	// ReleaseEpisodes is all the release holds when that is more than episodes.
	ReleaseEpisodes string    `json:"release_episodes,omitempty"`
	Reasons         []string  `json:"reasons"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func (s *server) mcpListApprovals(ctx context.Context, _ *mcp.CallToolRequest, in mcpApprovalsIn) (route.Page[mcpApproval], string, error) {
	var zero route.Page[mcpApproval]
	views, err := s.Backend.Approvals(ctx, in.Status)
	if err != nil {
		return zero, "", err
	}
	items := make([]mcpApproval, 0, len(views))
	for _, v := range views {
		items = append(items, mcpApproval{ApprovalID: v.ID, SeriesID: v.SeriesID, Series: v.SeriesTitle, Release: v.Release, Group: v.Group,
			Size: v.Size, Episodes: library.FormatRanges(v.Episodes), ReleaseEpisodes: v.ReleaseEpisodes, Reasons: v.Reasons, Status: v.Status,
			CreatedAt: v.CreatedAt, ExpiresAt: v.ExpiresAt})
	}
	p, err := route.Paginate(items, in.Limit, in.Cursor)
	if err != nil {
		return zero, "", err
	}
	return p, pageText(p, "approvals"), nil
}

// --- get_calendar ---

type mcpCalendarIn struct {
	From string `json:"from,omitempty" jsonschema:"first day, YYYY-MM-DD; default yesterday"`
	To   string `json:"to,omitempty" jsonschema:"last day, YYYY-MM-DD; default in 7 days; at most 6 weeks after from"`
	listInput
}

func (s *server) mcpGetCalendar(ctx context.Context, _ *mcp.CallToolRequest, in mcpCalendarIn) (route.Page[ledger.CalendarItem], string, error) {
	all, err := s.Backend.Calendar(ctx, in.From, in.To)
	if err != nil {
		return route.Page[ledger.CalendarItem]{}, "", err
	}
	p, err := route.Paginate(all, in.Limit, in.Cursor)
	if err != nil {
		return p, "", err
	}
	return p, pageText(p, "episodes on the calendar"), nil
}

// --- explain ---

type mcpExplainIn struct {
	SeriesID int64  `json:"series_id"`
	Episode  int    `json:"episode,omitempty" jsonschema:"episode number; leave out for the series as a whole"`
	InfoHash string `json:"infohash,omitempty" jsonschema:"only the decisions about this release"`
	listInput
}

func (s *server) mcpExplain(ctx context.Context, _ *mcp.CallToolRequest, in mcpExplainIn) (ledger.Explanation, string, error) {
	if in.SeriesID <= 0 {
		return ledger.Explanation{}, "", route.BadRequest("series_id: %d is not a valid id", in.SeriesID)
	}
	if in.Episode < 0 {
		return ledger.Explanation{}, "", route.BadRequest("episode: %d is not an episode number", in.Episode)
	}
	b, err := s.Backend.Explain(ctx, in.SeriesID, in.Episode, in.InfoHash, in.Limit, in.Cursor)
	if err != nil {
		return ledger.Explanation{}, "", err
	}
	return *b, b.Summary, nil
}

// --- get_settings ---

type mcpConnection struct {
	Group          string `json:"group"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	State          string `json:"state"`
	CredentialsSet bool   `json:"credentials_set"`
	CanFollow      *bool  `json:"can_follow,omitempty"`
}

type mcpSettingsOut struct {
	Mode string `json:"mode"`
	// DownloadPreset is all_missing, new_only, keep_pace or custom; PerDay the cap on downloads
	// per 24 hours, 0 for none.
	DownloadPreset string          `json:"download_preset"`
	PerDay         int             `json:"per_day"`
	QualityPreset  string          `json:"quality_preset"`
	Language       string          `json:"language"`
	Connections    []mcpConnection `json:"connections"`
}

// mcpSettings gathers the settings summary, which is also the resource mimamori://settings.
func (s *server) mcpSettings(ctx context.Context) (mcpSettingsOut, error) {
	eff := s.Config(ctx)
	out := mcpSettingsOut{Mode: eff.EffectiveMode(), Connections: []mcpConnection{}}
	cfg, err := s.Backend.GlobalGates(ctx)
	if err != nil {
		return out, err
	}
	out.DownloadPreset = gates.DownloadPresetOf(cfg)
	if cfg.RunCaps.Enabled {
		out.PerDay = cfg.RunCaps.PerDay
	}
	rk, cur, err := s.Backend.Quality(ctx)
	if err != nil {
		return out, err
	}
	out.QualityPreset, out.Language = string(cur), string(rules.DetectLanguage(rk.Media))
	cards, err := s.Backend.Connections(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range cards {
		conn := mcpConnection{Group: c.Group, Type: c.KindLabel, Name: c.Title, State: c.Status, CredentialsSet: len(c.Missing) == 0}
		if c.Kind == provider.KindList {
			w := c.Writable
			conn.CanFollow = &w
		}
		out.Connections = append(out.Connections, conn)
	}
	slices.SortStableFunc(out.Connections, func(a, b mcpConnection) int { return strings.Compare(a.Group, b.Group) })
	return out, nil
}

func (s *server) mcpGetSettings(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (mcpSettingsOut, string, error) {
	out, err := s.mcpSettings(ctx)
	if err != nil {
		return out, "", err
	}
	return out, fmt.Sprintf("Mode %s, downloads %s, quality %s, language %s; %s.", out.Mode, out.DownloadPreset,
		out.QualityPreset, out.Language, plural(len(out.Connections), "connection", "connections")), nil
}

// --- list_unmatched ---

type mcpUnmatchedIn struct {
	Kind string `json:"kind,omitempty" jsonschema:"folder, file or empty for both"`
	listInput
}

type mcpUnmatchedItem struct {
	Kind         string      `json:"kind"`
	Path         string      `json:"path"`
	Confidence   float64     `json:"confidence,omitempty"`
	Notes        string      `json:"notes,omitempty"`
	Reason       string      `json:"reason,omitempty"`
	Suggestion   *mcpSeries  `json:"suggestion"`
	Candidates   []mcpSeries `json:"candidates,omitempty"`
	Files        []string    `json:"files,omitempty"`
	FolderSeries *mcpSeries  `json:"folder_series,omitempty"`
	Hint         string      `json:"hint,omitempty"`
}

const maxUnmatchedFiles = 5

func (s *server) mcpListUnmatched(ctx context.Context, _ *mcp.CallToolRequest, in mcpUnmatchedIn) (route.Page[mcpUnmatchedItem], string, error) {
	var zero route.Page[mcpUnmatchedItem]
	if in.Kind != "" && in.Kind != "folder" && in.Kind != "file" {
		return zero, "", route.BadRequest("kind must be folder, file or empty, got %q", in.Kind)
	}
	folders, err := s.Backend.Unmapped(ctx)
	if err != nil {
		return zero, "", err
	}
	titles, err := s.Backend.SeriesTitles(ctx)
	if err != nil {
		return zero, "", err
	}
	ref := func(id int64) *mcpSeries {
		if id == 0 {
			return nil
		}
		return &mcpSeries{SeriesID: id, Title: titles[id]}
	}
	files, err := s.Store.ListLocalFiles(ctx)
	if err != nil {
		return zero, "", err
	}
	slices.SortFunc(folders, func(a, b UnmappedFolder) int { return strings.Compare(a.Path, b.Path) })

	var folderItems, fileItems []mcpUnmatchedItem
	for _, f := range folders {
		it := mcpUnmatchedItem{Kind: "folder", Path: f.Path, Confidence: f.Confidence, Notes: f.Notes,
			Suggestion: ref(f.Suggestion)}
		for _, c := range f.Candidates {
			it.Candidates = append(it.Candidates, *ref(c))
		}
		var names []string
		for _, lf := range files {
			if strings.HasPrefix(lf.Path, f.Path+"/") {
				names = append(names, path.Base(lf.Path))
			}
		}
		slices.Sort(names)
		it.Files = names[:min(len(names), maxUnmatchedFiles)]
		if it.Suggestion == nil {
			it.Hint = "no catalog series fits: search_catalog, then add_library_series or follow_series"
		}
		folderItems = append(folderItems, it)
	}
	for _, lf := range files { // ordered by path
		if lf.Status != store.FileUnknown {
			continue
		}
		inside := slices.ContainsFunc(folders, func(f UnmappedFolder) bool { return strings.HasPrefix(lf.Path, f.Path+"/") })
		if inside {
			continue
		}
		it := mcpUnmatchedItem{Kind: "file", Path: lf.Path, Reason: lf.Reason}
		if lf.Suggestion != nil {
			it.Suggestion = ref(*lf.Suggestion)
		}
		if lf.FolderSeriesID != nil {
			it.FolderSeries = ref(*lf.FolderSeriesID)
		}
		fileItems = append(fileItems, it)
	}
	var all []mcpUnmatchedItem
	if in.Kind != "file" {
		all = append(all, folderItems...)
	}
	if in.Kind != "folder" {
		all = append(all, fileItems...)
	}
	p, err := route.Paginate(all, in.Limit, in.Cursor)
	if err != nil {
		return p, "", err
	}
	nf, nfi := len(folderItems), len(fileItems)
	if in.Kind == "file" {
		nf = 0
	}
	if in.Kind == "folder" {
		nfi = 0
	}
	return p, fmt.Sprintf("%d unmatched folders and %d unmatched files. ", nf, nfi) + pageText(p, "items"), nil
}

// --- list_unidentified ---

type mcpUnidentified struct {
	Name       string                  `json:"name"`
	Season     int                     `json:"season,omitempty"`
	Part       int                     `json:"part,omitempty"`
	Count      int                     `json:"count"`
	Releases   []UnidentifiedRelease   `json:"releases"`
	Candidates []UnidentifiedCandidate `json:"candidates"`
	Notes      []string                `json:"notes,omitempty"`
}

func (s *server) mcpListUnidentified(ctx context.Context, _ *mcp.CallToolRequest, in listInput) (route.Page[mcpUnidentified], string, error) {
	var zero route.Page[mcpUnidentified]
	names, err := s.Backend.Unidentified(ctx)
	if err != nil {
		return zero, "", err
	}
	items := make([]mcpUnidentified, 0, len(names))
	for _, n := range names {
		items = append(items, mcpUnidentified(n))
	}
	p, err := route.Paginate(items, in.Limit, in.Cursor)
	if err != nil {
		return zero, "", err
	}
	return p, pageText(p, "unidentified names"), nil
}
