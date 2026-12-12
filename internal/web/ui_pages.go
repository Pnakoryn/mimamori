// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// seriesOption is an entry of a series picker.
type seriesOption struct {
	ID    int64
	Title string
}

func seriesOptions(all []api.SeriesView) []seriesOption {
	out := make([]seriesOption, 0, len(all))
	for _, s := range all {
		out = append(out, seriesOption{s.ID, api.DisplayTitle(s)})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title) })
	return out
}

func titleMap(all []api.SeriesView) map[int64]string {
	m := make(map[int64]string, len(all))
	for _, s := range all {
		m[s.ID] = api.DisplayTitle(s)
	}
	return m
}

// --- dashboard ---

type folderRow struct {
	Path            string
	Suggestion      int64
	SuggestionTitle string
	Confidence      float64
	Notes           string
	Candidates      []int64
}

// unmappedFolders lists the library folders no series is mapped to. A folder that was
// mapped by hand since the last scan no longer counts, nor does an ignored folder.
func (s *Server) unmappedFolders(ctx context.Context, all []api.SeriesView) ([]folderRow, error) {
	return cachedView(ctx, s, "unmapped", func(ctx context.Context) ([]folderRow, error) {
		return s.computeUnmappedFolders(ctx, all)
	})
}

// fileRow is a library file the scan could not place.
type fileRow struct {
	Path   string
	Reason string
	// Suggestion is the scan's best guess: a series id, negative for an entry not in the catalog.
	Suggestion int64
	// SuggestionTitle is empty when the guess is not a library series.
	SuggestionTitle string
	InLibrary       bool
	// Episode is the episode or range parsed from the file name ("3", "3-4"), empty when none.
	Episode string
}

// parsedEpisode reads the episodes of a file's ParsedJSON: "3", "3-4" or "".
func parsedEpisode(parsedJSON string) string {
	var p struct {
		Episodes []string `json:"episodes"`
	}
	if json.Unmarshal([]byte(parsedJSON), &p) != nil || len(p.Episodes) == 0 {
		return ""
	}
	first, last := p.Episodes[0], p.Episodes[len(p.Episodes)-1]
	if first == last {
		return first
	}
	return first + "-" + last
}

// unrecognisedFiles lists the unknown files outside the unmapped folders (those rows cover
// theirs), ordered by path: the same rule as the MCP tool list_unmatched.
func (s *Server) unrecognisedFiles(ctx context.Context, folders []folderRow, all []api.SeriesView) ([]fileRow, error) {
	files, err := cachedView(ctx, s, "unrecognised", func(ctx context.Context) ([]store.LocalFile, error) {
		return s.o.Store.ListLocalFiles(ctx)
	})
	if err != nil {
		return nil, err
	}
	titles := titleMap(all)
	var rows []fileRow
	for _, lf := range files {
		if lf.Status != store.FileUnknown ||
			slices.ContainsFunc(folders, func(f folderRow) bool { return strings.HasPrefix(lf.Path, f.Path+"/") }) {
			continue
		}
		row := fileRow{Path: lf.Path, Reason: lf.Reason, Episode: parsedEpisode(lf.ParsedJSON)}
		if lf.Suggestion != nil {
			row.Suggestion = *lf.Suggestion
			row.SuggestionTitle, row.InLibrary = titles[row.Suggestion]
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b fileRow) int { return strings.Compare(a.Path, b.Path) })
	return rows, nil
}

func (s *Server) computeUnmappedFolders(ctx context.Context, all []api.SeriesView) ([]folderRow, error) {
	fs, err := s.o.Store.ListLibraryFolders(ctx)
	if err != nil {
		return nil, err
	}
	ignored, err := s.ignoredFolders(ctx)
	if err != nil {
		return nil, err
	}
	fs = slices.DeleteFunc(fs, func(f store.LibraryFolder) bool { return folderIgnored(ignored, f.Path) })
	mapped := map[string]bool{}
	for _, sr := range all {
		if sr.FolderPath != nil {
			mapped[*sr.FolderPath] = true
		}
	}
	files, err := s.o.Store.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	// A show root is a folder whose sub-folders are all mapped and that holds no file of its
	// own (Jellyfin: "Show (2023)/Season 03"): the seasons are mapped, so the root is not
	// reported. Sub-folder rows are mapped once they have a series or a series claims them.
	kids := map[string]bool{} // top-level folder -> has a sub-folder row
	for _, f := range fs {
		if top, _, ok := strings.Cut(f.Path, "/"); ok && (f.SeriesID == nil && !mapped[f.Path]) {
			kids[top] = true
		} else if ok && !kids[top] {
			kids[top] = false
		}
	}
	covered := map[string]bool{} // sub-folder paths that are mapped
	for _, f := range fs {
		if strings.Contains(f.Path, "/") && f.SeriesID != nil {
			covered[f.Path] = true
		}
	}
	for p := range mapped {
		covered[p] = true
	}
	for _, p := range ignored { // files in an ignored sub-folder do not keep the root reported
		covered[p] = true
	}
	for _, lf := range files {
		top, _, ok := strings.Cut(lf.Path, "/")
		if !ok {
			continue
		}
		// A file under no mapped sub-folder keeps the root reported.
		under := false
		for d := path.Dir(lf.Path); d != "." && d != top; d = path.Dir(d) {
			if covered[d] {
				under = true
				break
			}
		}
		if !under {
			kids[top] = true
		}
	}
	titles := titleMap(all)
	out := []folderRow{}
	for _, f := range fs {
		if f.SeriesID != nil || f.Method != store.FolderNone || mapped[f.Path] {
			continue
		}
		if unmappedKids, hasKids := kids[f.Path]; hasKids && !unmappedKids {
			continue
		}
		row := folderRow{Path: f.Path, Confidence: f.Confidence, Notes: f.Notes, Candidates: f.Candidates}
		if f.Suggestion != nil {
			row.Suggestion, row.SuggestionTitle = *f.Suggestion, titles[*f.Suggestion]
		}
		out = append(out, row)
	}
	return out, nil
}

type releaseRow struct {
	RunID    int64
	InfoHash string
	Title    string
	Verdict  string
	Reasons  []string
}

// unidentifiedReleases returns the releases of the latest runs that could not be tied to a series.
func (s *Server) unidentifiedReleases(r *http.Request, limit int) ([]releaseRow, error) {
	runs, err := s.o.Store.ListRuns(r.Context(), 5)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []releaseRow{}
	for _, run := range runs {
		ds, err := s.o.Store.ListDecisions(r.Context(), run.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range api.DecisionViews(r.Context(), s.o.Store, ds) {
			if d.SeriesID != nil || seen[d.InfoHash] {
				continue
			}
			seen[d.InfoHash] = true
			out = append(out, releaseRow{d.RunID, d.InfoHash, d.Title, d.Verdict, d.Reasons})
			if len(out) == limit {
				return out, nil
			}
		}
	}
	return out, nil
}

type attentionRow struct {
	Series  api.SeriesView
	Reasons []string
}

// needsAttention lists the series the owner should look at: monitored series on the
// watch list that cannot be fulfilled because no folder is mapped, or whose episode count
// is a guess.
func needsAttention(all []api.SeriesView, res map[int64]*wanted.Result) []attentionRow {
	out := []attentionRow{}
	for _, sr := range all {
		if !sr.Monitored || sr.AiringStatus == "NOT_YET_RELEASED" {
			continue
		}
		why := slices.Clone(sr.Attention)
		if sr.FolderPath == nil && (sr.ListStatus == "CURRENT" || sr.ListStatus == "REPEATING") {
			why = append(why, "no library folder is mapped")
		}
		if sr.LockedOut != "" {
			why = append(why, "locked to "+sr.LockedOut+" and nothing from it qualifies")
		}
		if r := res[sr.ID]; r != nil && r.UncertainUpperBound {
			why = append(why, "the episode count is unknown, so more episodes may exist")
		}
		if len(why) > 0 {
			out = append(out, attentionRow{sr, why})
		}
	}
	return out
}

type nextRun struct {
	Kind string
	At   time.Time
}

type liveData struct {
	Running   bool
	Downloads []activeDownload
	// Feed is the activity feed: the latest finished and failed downloads.
	Feed []feedItem
	// Torrents links the built-in client's torrent list.
	Torrents bool
}

// The intervals of the live panel's refresh: short while something downloads or a run
// is busy, long otherwise.
const (
	livePollBusy = 15
	livePollIdle = 60
)

// Poll is the number of seconds until the live panel asks again.
func (d *liveData) Poll() int {
	if d.Running || len(d.Downloads) > 0 {
		return livePollBusy
	}
	return livePollIdle
}

// liveRows is what the live panel reads from the database, as the view cache keeps it: the
// titles and small covers of the series by id, and the download archive.
type liveRows struct {
	titles, covers map[int64]string
	downloads      []store.Download
}

// liveData gathers what the live panel shows: the database part from the view cache, the
// progress and whether a run is busy from memory. No poll reads the database while nothing
// was written, nor waits on the download client.
func (s *Server) liveData(r *http.Request) (*liveData, error) {
	d := &liveData{}
	_, d.Torrents = s.builtinClient()
	if s.o.Runner != nil {
		d.Running = s.o.Runner.Busy()
	}
	rows, err := cachedView(r.Context(), s, "live", func(ctx context.Context) (liveRows, error) {
		stored, err := s.o.Store.ListSeries(ctx)
		if err != nil {
			return liveRows{}, err
		}
		l := liveRows{titles: make(map[int64]string, len(stored)), covers: make(map[int64]string, len(stored))}
		for _, sr := range stored {
			l.titles[sr.ID] = store.DisplayTitle(sr.ID, sr.TitleRomaji, sr.TitleEnglish, sr.TitleNative)
			if c := smallCoverPath(sr.ID, sr.CoverFile); c != "" {
				l.covers[sr.ID] = c
			}
		}
		l.downloads, err = s.o.Store.ListDownloads(ctx)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	s.fillDownloads(r.Context(), d, rows)
	return d, nil
}

// setupDashboard is the "Finish setup" state of the dashboard.
type setupDashboard struct {
	Missing []string
	Step    int
}

type dashboardData struct {
	// Setup is set while the instance is not set up yet; the dashboard then shows only that.
	Setup *setupDashboard
	// Status is the status block under the title.
	Status statusData
	Live   *liveData
	// Week is today and the six days after it, for the week guide.
	Week calendarData
	// Finished are the "finished watching" prompts.
	Finished  []finishedRow
	Unmapped  []folderRow
	UnmappedN int
	// UnrecognisedN counts the unknown files outside the unmapped folders (/folders#unrecognised).
	UnrecognisedN int
	Attention     []attentionRow
	// Blocked are the series whose wanted episodes wait for the owner: a group lock that
	// rejects every release, a download the built-in client refused, or a failed download
	// (api.Cause.NeedsYou).
	Blocked    []blockedRow
	LastPlanID int64
	// Approvals are the first picks waiting in the approval queue, ApprovalsN all of them.
	Approvals  []api.ApprovalView
	ApprovalsN int
	// Conflicts are the open ID conflicts that hold planning; the others are on
	// /diagnostics/conflicts and not counted in NeedsYou.
	Conflicts []api.ConflictView
	// Restart is the pending restart: what waits for it and its "Restart now"; nil when
	// nothing waits.
	Restart *restartNotice
	// Imported is the notice about the settings imported from the config file.
	Imported *importNotice
}

// NeedsYou is the number of things waiting for the owner.
func (d dashboardData) NeedsYou() int {
	n := d.ApprovalsN + len(d.Conflicts) + d.UnmappedN + d.UnrecognisedN + len(d.Attention) + len(d.Blocked)
	if d.Restart != nil {
		n++
	}
	return n
}

// blockedRow is a series on the dashboard's "Needs you" list for its cause.
type blockedRow struct {
	SeriesID int64
	Title    string
	Cause    *api.Cause
}

// blockedSeries lists the monitored series a cause that needs the owner blocks, by title.
func (s *Server) blockedSeries(ctx context.Context, all []api.SeriesView, res map[int64]*wanted.Result) ([]blockedRow, error) {
	causes, err := api.LoadCauses(ctx, s.o.Store, s.now())
	if err != nil {
		return nil, err
	}
	var out []blockedRow
	for _, sr := range all {
		r := res[sr.ID]
		// A locked-out series is already under "Series needing attention" (needsAttention).
		if r == nil || !sr.Monitored || len(r.Wanted) == 0 || sr.LockedOut != "" {
			continue
		}
		c, err := causes.Of(ctx, *r)
		if err != nil {
			return nil, err
		}
		if c.NeedsYou() {
			out = append(out, blockedRow{SeriesID: sr.ID, Title: sr.Title(), Cause: c})
		}
	}
	return out, nil
}

const dashboardRows = 8

// dashboardLists are the dashboard's computed "Needs you" lists, as the view cache keeps them.
type dashboardLists struct {
	attention []attentionRow
	blocked   []blockedRow
}

func (s *Server) dashboardPage(w http.ResponseWriter, r *http.Request) error {
	return s.renderDashboard(w, r, nil)
}

// renderDashboard shows the Overview; f is a refused "Mark completed" form (may be nil).
func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, f *completeForm) error {
	if st, err := s.setupStatus(r.Context()); err != nil {
		return err
	} else if !st.Complete {
		// Not set up: guide to the wizard instead of "0 series" and empty runs.
		d := dashboardData{Setup: &setupDashboard{Step: firstOpenStep(st)}}
		for _, m := range st.Missing {
			d.Setup.Missing = append(d.Setup.Missing, missingWords[m])
		}
		s.render(w, r, http.StatusOK, "dashboard", "Dashboard", "dashboard", d)
		return nil
	}
	all, res, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	live, err := s.liveData(r)
	if err != nil {
		return err
	}
	d := dashboardData{Live: live, Finished: s.finishedRows(r, "", f)}
	lists, err := cachedView(r.Context(), s, "dashboard", func(ctx context.Context) (dashboardLists, error) {
		blocked, err := s.blockedSeries(ctx, all, res)
		return dashboardLists{attention: needsAttention(all, res), blocked: blocked}, err
	})
	if err != nil {
		return err
	}
	d.Attention, d.Blocked = lists.attention, lists.blocked
	today := dayStart(s.now())
	if d.Week, err = cachedView(r.Context(), s, "week:"+today.Format(time.DateOnly), func(ctx context.Context) (calendarData, error) {
		return s.calendarDays(ctx, today, 7)
	}); err != nil {
		return err
	}
	if d.Imported, err = s.importNotice(r.Context()); err != nil {
		return err
	}
	csrf := ""
	if p := route.PrincipalOf(r); p != nil {
		csrf = p.CSRF
	}
	if n := s.restartNoticeFor(s.effective(r.Context()), "dashboard", csrf); n.Text != "" {
		d.Restart = n
	}
	// The cached doctor report, whatever its age: the page does not wait on the network, and
	// #status asks /ui/health for a fresh one when it loads.
	if d.Status, err = s.statusData(r.Context(), s.cachedReport()); err != nil {
		return err
	}
	if d.Unmapped, err = s.unmappedFolders(r.Context(), all); err != nil {
		return err
	}
	pending, err := s.listedApprovals(r, store.ApprovalPending)
	if err != nil {
		return err
	}
	d.ApprovalsN, d.Approvals = len(pending), pending[:min(len(pending), dashboardRows)]
	cs, err := s.conflictViews(r.Context(), store.ConflictOpen)
	if err != nil {
		return err
	}
	// The conflicts that hold planning need the owner; the others sit in a collapsed block.
	d.Conflicts = holdingConflicts(cs)
	d.UnmappedN = len(d.Unmapped)
	unrecognised, err := s.unrecognisedFiles(r.Context(), d.Unmapped, all)
	if err != nil {
		return err
	}
	d.UnrecognisedN = len(unrecognised)
	if len(d.Unmapped) > dashboardRows {
		d.Unmapped = d.Unmapped[:dashboardRows]
	}
	s.render(w, r, http.StatusOK, "dashboard", "Dashboard", "dashboard", d)
	return nil
}

// holdingConflicts returns the conflicts that hold the planning of a series: the ones a
// household has to decide, which stay in the default view.
func holdingConflicts(cs []api.ConflictView) []api.ConflictView {
	var out []api.ConflictView
	for _, c := range cs {
		if c.Hold {
			out = append(out, c)
		}
	}
	return out
}

// livePartial is the part of the dashboard htmx refreshes.
func (s *Server) livePartial(w http.ResponseWriter, r *http.Request) error {
	live, err := s.liveData(r)
	if err != nil {
		return err
	}
	s.renderBlock(w, r, http.StatusOK, "dashboard", "livepartial", "Dashboard", "dashboard", live)
	return nil
}

// --- series ---

type seriesFilter struct {
	// Status is the chip key in force (watching, planning, ..., all); StatusParam is the
	// status the request asked for, "" when it did not.
	Status, StatusParam, Monitored, Q string
	Wanted                            bool
}

// statusChip is one link above the series list.
type statusChip struct {
	Key, Label, Href string
	Count            int
	Current          bool
}

// seriesCard is a series as the card grid shows it.
type seriesCard struct {
	api.SeriesView
	Cover  string
	OnDisk int
	Bar    epBar
	// Badge is the one status badge of the card ("" for none), BadgeTone its tone and
	// BadgeTitle the tooltip.
	Badge, BadgeTone, BadgeTitle string
}

type seriesListData struct {
	Filter seriesFilter
	// Rows are every series the filters select; Cards those of this page.
	Rows  []api.SeriesView
	Cards []seriesCard
	Total int
	// Page is this page (from 1) of Pages, seriesPageSize rows each; PrevHref and NextHref
	// link the neighbours, "" at the ends.
	Page, Pages        int
	PrevHref, NextHref string
	// Specials counts the series the bulk specials action selects (SPECIAL, OVA, MOVIE).
	Specials int
	Chips    []statusChip
	// Toggles are the chips that narrow the list further (wanted, not monitored); Current is
	// on. Their Count is what the list holds with the chip on.
	Toggles []statusChip
	// Filtered is set when the request narrows the list beyond the default (the "Clear
	// filters" link); FindHref is the list URL with find=1.
	Filtered bool
	FindHref string
	// View is "table" (the default) or "cards"; TableHref and CardsHref are the switch links.
	View, TableHref, CardsHref string
	// Hits are search results not in the catalog yet (?find=1); Follow says whether they can
	// be followed.
	Hits   []catalogHit
	Follow followView
	// Searched is set when the catalog search ran for Q; SearchErr is its failure.
	Searched  bool
	Q         string
	SearchErr string
	// Found is how many shows AniList returned, before the catalog filter dropped those
	// already in the list.
	Found int
	// ListBack is this list's own URL (status, q, view), where a bulk action returns to.
	ListBack string
	// Bulk is the refused bulk form to show again.
	Bulk bulkForm
	// FollowErr is the refused follow form to show again, nil when there is none.
	FollowErr *followForm
}

// listChips are the status chips in order; Match holds the list statuses each one covers.
var listChips = []struct {
	Key, Label string
	Match      []string
}{
	{"watching", "Watching", []string{"CURRENT", "REPEATING"}},
	{"planning", "Planning", []string{"PLANNING"}},
	{"paused", "Paused", []string{"PAUSED"}},
	{"completed", "Completed", []string{"COMPLETED"}},
	{"dropped", "Dropped", []string{"DROPPED"}},
	{"all", "All", nil},
}

// listStatusLabel names a list status as the chips do; REPEATING, which the Watching chip
// shares with CURRENT, is "Rewatching" on its own.
func listStatusLabel(status string) string {
	if status == "REPEATING" {
		return "Rewatching"
	}
	for _, c := range listChips {
		if len(c.Match) > 0 && c.Match[0] == status {
			return c.Label
		}
	}
	return status
}

// chipKey resolves the status parameter to a chip key; "" when it is empty or unknown.
func chipKey(v string) string {
	k := strings.ToLower(v)
	for _, c := range listChips {
		if c.Key == k {
			return k
		}
	}
	return ""
}

const seriesViewCookie = "series_view"

// seriesPageSize is how many series one page of the list shows.
const seriesPageSize = 50

func (s *Server) seriesListPage(w http.ResponseWriter, r *http.Request) error {
	return s.renderSeriesList(w, r, nil, nil)
}

// renderSeriesList shows the series list; bulk is a refused bulk form and ff a refused follow
// (both may be nil).
func (s *Server) renderSeriesList(w http.ResponseWriter, r *http.Request, bulk *bulkForm, ff *followForm) error {
	q := r.URL.Query()
	f := seriesFilter{StatusParam: q.Get("status"), Monitored: q.Get("monitored"), Q: strings.TrimSpace(q.Get("q")),
		Wanted: q.Get("wanted") != ""}
	f.Status = chipKey(f.StatusParam)
	if f.Status == "" {
		f.Status = "watching"
		if f.StatusParam == "" && f.Q != "" {
			f.Status = "all" // a title search covers every status
		}
	}
	page, err := api.QueryInt(r, "page", 1)
	if err != nil {
		return err
	}
	// Only the series of the chosen chip are read and computed; the chips count all.
	var match []string
	counts := map[string]int{}
	n, err := s.o.Store.CountSeries(r.Context(), specialFormats...)
	if err != nil {
		return err
	}
	total := 0
	for _, c := range n.ByListStatus {
		total += c
	}
	for _, c := range listChips {
		if c.Key == f.Status {
			match = c.Match
		}
		counts[c.Key] = total
		if c.Match != nil {
			counts[c.Key] = 0
			for _, st := range c.Match {
				counts[c.Key] += n.ByListStatus[st]
			}
		}
	}
	cv, err := s.seriesListByStatus(r.Context(), match...)
	if err != nil {
		return err
	}
	stored, all, results := cv.stored, cv.views, cv.results
	byID := make(map[int64]store.Series, len(stored))
	for _, sr := range stored {
		byID[sr.ID] = sr
	}
	needle := strings.ToLower(f.Q)
	monitoredOK := func(mode string, sr api.SeriesView) bool {
		return (mode != "yes" || sr.Monitored) && (mode != "no" || !sr.Monitored)
	}
	rows := []api.SeriesView{}
	// wantedN and unmonitoredN count the list with the toggle chip on, everything else as set.
	wantedN, unmonitoredN := 0, 0
	for _, sr := range all {
		if needle != "" && !strings.Contains(strings.ToLower(sr.TitleRomaji+" "+sr.TitleEnglish+" "+sr.TitleNative), needle) {
			continue
		}
		wantedOK := sr.WantedCount > 0
		if wantedOK && monitoredOK(f.Monitored, sr) {
			wantedN++
		}
		if (!f.Wanted || wantedOK) && !sr.Monitored {
			unmonitoredN++
		}
		if (!f.Wanted || wantedOK) && monitoredOK(f.Monitored, sr) {
			rows = append(rows, sr)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		// Wanted episodes first, then by title.
		if (rows[i].WantedCount > 0) != (rows[j].WantedCount > 0) {
			return rows[i].WantedCount > 0
		}
		return strings.ToLower(api.DisplayTitle(rows[i])) < strings.ToLower(api.DisplayTitle(rows[j]))
	})
	view := "table"
	if v := q.Get("view"); v == "cards" || v == "table" {
		view = v
		http.SetCookie(w, &http.Cookie{Name: seriesViewCookie, Value: v, Path: "/", MaxAge: 365 * 24 * 3600, //nolint:gosec // G124: HttpOnly and SameSite set; Secure follows the connection
			SameSite: http.SameSiteLaxMode, HttpOnly: true, Secure: s.cookieSecure(r)})
	} else if c, err := r.Cookie(seriesViewCookie); err == nil && c.Value == "cards" {
		view = "cards"
	}
	d := seriesListData{Filter: f, Rows: rows, Total: total, Specials: n.OfFormats, View: view, ListBack: listURL(r, f)}
	d.Pages = max(1, (len(rows)+seriesPageSize-1)/seriesPageSize)
	d.Page = min(max(page, 1), d.Pages) // a page past the end shows the last
	pageRows := rows[(d.Page-1)*seriesPageSize : min(d.Page*seriesPageSize, len(rows))]
	if bulk != nil {
		d.Bulk = *bulk
	}
	status := http.StatusOK
	if ff != nil {
		d.FollowErr, status = ff, ff.Status
	}
	// href is this list's URL with the parameter key set to value, or removed when value is "".
	href := func(key, value string) string {
		v := url.Values{}
		for k, vs := range q {
			v[k] = vs
		}
		if f.StatusParam != "" {
			v.Set("status", f.Status)
		}
		v.Del("find")
		v.Del("msg")
		v.Del("err")
		v.Del("at")
		v.Del("page") // another filter starts on its first page
		if value != "" {
			v.Set(key, value)
		} else {
			v.Del(key)
		}
		return "/series?" + v.Encode()
	}
	if d.Page > 1 {
		d.PrevHref = href("page", strconv.Itoa(d.Page-1))
		if d.Page == 2 {
			d.PrevHref = href("page", "")
		}
	}
	if d.Page < d.Pages {
		d.NextHref = href("page", strconv.Itoa(d.Page+1))
	}
	for _, c := range listChips {
		d.Chips = append(d.Chips, statusChip{Key: c.Key, Label: c.Label, Count: counts[c.Key], Current: c.Key == f.Status,
			Href: href("status", c.Key)})
	}
	toggle := func(key, on string, current bool, label string, n int) statusChip {
		if current {
			on = ""
		}
		return statusChip{Key: key, Label: label, Count: n, Current: current, Href: href(key, on)}
	}
	if f.Monitored == "yes" {
		d.Toggles = append(d.Toggles, toggle("monitored", "", true, "Monitored", len(rows)))
	}
	d.Toggles = append(d.Toggles,
		toggle("wanted", "1", f.Wanted, "Has wanted episodes", wantedN),
		toggle("monitored", "no", f.Monitored == "no", "Not monitored", unmonitoredN))
	d.Filtered = f.Q != "" || f.Wanted || f.Monitored != "" || f.Status != "watching"
	d.FindHref = href("find", "1")
	d.TableHref, d.CardsHref = href("view", "table"), href("view", "cards")
	for _, sr := range pageRows {
		st := byID[sr.ID]
		c := seriesCard{SeriesView: sr, Cover: coverPath(sr.ID, st.CoverFile)}
		if res := results[sr.ID]; res != nil {
			c.OnDisk = len(res.ExcludedBy(wanted.ReasonLocal))
		}
		c.Bar = newEpBar(sr, c.OnDisk)
		switch {
		case len(sr.Attention) > 0:
			c.Badge, c.BadgeTone, c.BadgeTitle = "needs attention", toneWarn, strings.Join(sr.Attention, "; ")
		case sr.WantedCount > 0:
			c.Badge, c.BadgeTone, c.BadgeTitle = fmt.Sprintf("missing %d", sr.WantedCount), toneWanted, sr.WantedRanges
		case st.ArchivedAt != nil:
			c.Badge, c.BadgeTone = "archived", toneNeutral
		case sr.AiringStatus == "RELEASING":
			c.Badge, c.BadgeTone = "airing", toneInfo
		case !sr.Monitored:
			c.Badge, c.BadgeTone = "not monitored", toneNeutral
		}
		d.Cards = append(d.Cards, c)
	}
	// Searching for shows to follow asks a metadata site, so only on request (the button).
	find, err := api.QueryBool(r, "find")
	if err != nil {
		return err
	}
	if find {
		if d.Follow, err = s.followState(r.Context()); err != nil {
			return err
		}
		// An empty search box searches nothing, as on the folder-mapping page.
		if d.Q = strings.TrimSpace(f.Q); d.Q != "" {
			d.Searched = true
			if d.Hits, d.Found, err = s.catalogHits(r.Context(), d.Q, d.Follow.NS); err != nil {
				s.log.Warn("catalog search failed", "err", err)
				d.SearchErr = "Search failed: " + err.Error()
			}
		}
	}
	s.render(w, r, status, "series_list", "Series", "series", d)
	return nil
}

type seriesPageData struct {
	S *api.SeriesDetail
	// Tab is the shown tab (one of seriesTabs); Cover the cover URL, "" without one.
	Tab   string
	Cover string
	// Airing is the airing status in words, OnDisk the number of episodes on disk.
	Airing string
	// NextAir is the header clause for the next airing episode: "next episode N in 2d", or
	// "episode N aired 7d ago, not found yet" when it has aired and is not on disk; empty otherwise.
	NextAir  string
	OnDisk   int
	Bar      epBar
	Unmapped []folderRow
	// Search is the decision search, pre-filled with the series; it loads nothing.
	Search decisionSearch
	// Downloads are the series' download attempts, newest first (Details tab only).
	Downloads downloadTable
	Counts    map[string]int
	// LeftOut groups the episodes that are neither wanted nor present, by reason.
	LeftOut []api.LeftOutView
	// Fetch is the "download the missing episodes" button; nil when nothing is fetchable.
	Fetch *fetchView
	// The download gates: the chain in force, the series' own values for the form, and the
	// choices of the list fields.
	GateRows []gateRow
	// Download is the simple "Download for this series" choice.
	Download     seriesDownloadView
	GateForm     map[string]string
	ListStatuses []string
	// IDs are the series' external IDs, Conflicts the open ID conflicts it is part of that
	// hold planning, OtherConflicts the rest (a collapsed block).
	IDs            []api.ExternalIDView
	Conflicts      []api.ConflictView
	OtherConflicts []api.ConflictView
	// Next says in a sentence what happens to the series at the next check.
	Next string
	// Episode is the explanation of the episode ?episode= names, on the Overview tab.
	Episode *episodeDetail
	// Follow is the state of the Follow button.
	Follow followView
	// Lock is the series' release group lock.
	Lock groupLockView
	// OwnMedia is true when the series has a language and format preference of its own.
	OwnMedia bool
	// Finished is the "finished watching" prompt of this series, nil when it has none; Sync
	// the progress sync line, nil when there is nothing to say.
	Finished *finishedRow
	Sync     *syncLine
	// Ignore, Mapping and Folder are the forms of the Settings tab; refused ones come back
	// with the typed values and their errors.
	Ignore  ignoreView
	Mapping mappingView
	Folder  folderForm
	// Running: a run is in progress, so "Scan this series' folder" is disabled.
	Running bool
	// Blocked are the releases blocked for this series (rejected in the approval queue).
	Blocked []api.BlockedView
	// FollowErr is a refused follow or unfollow, nil when there is none.
	FollowErr *followForm
	// List is the "Your list" panel, nil when the series has no entry on the follow target.
	List *listPanel
}

// episodeDetail is one episode of the grid with its explanation.
type episodeDetail struct {
	api.EpisodeView
	Explain *ledger.Explanation
	// Search is the series' search state, nil when it was never searched.
	Search *store.SearchState
	// NextSearch is when the next search runs; zero when that is not in the future.
	NextSearch time.Time
}

// episodeDetailOf explains the episode of the grid the request names; nil when it names none.
func (s *Server) episodeDetailOf(r *http.Request, d *api.SeriesDetail) (*episodeDetail, error) {
	n, _ := strconv.Atoi(r.URL.Query().Get("episode")) // not a number: 0, no episode
	if n <= 0 {
		return nil, nil
	}
	i := slices.IndexFunc(d.Grid, func(e api.EpisodeView) bool { return e.Episode == n })
	if i < 0 {
		return nil, nil
	}
	ex, err := s.restAPI().ExplainState(r.Context(), d.ID, n)
	if err != nil {
		return nil, err
	}
	out := &episodeDetail{EpisodeView: d.Grid[i], Explain: ex}
	if d.Grid[i].State == "present" {
		return out, nil
	}
	states, err := s.o.Store.ListSearchStates(r.Context())
	if err != nil {
		return nil, err
	}
	if st, ok := states[d.ID]; ok {
		out.Search = &st
		if st.NextSearchAt.After(s.now()) {
			out.NextSearch = st.NextSearchAt
		}
	}
	return out, nil
}

// groupLockView is the "Release group" row of the series page.
type groupLockView struct {
	Locked bool
	Group  string
	Origin string
}

// OriginText says where the lock comes from.
func (g groupLockView) OriginText() string {
	switch g.Origin {
	case store.LockOriginSchedule:
		return "from SubsPlease's schedule"
	case store.LockOriginDownload:
		return "from the first download"
	case store.LockOriginInferred:
		return "inferred from earlier downloads"
	case store.LockOriginManual:
		return "set by hand"
	}
	return ""
}

func (s *Server) groupLockOf(ctx context.Context, id int64) (groupLockView, error) {
	l, err := s.o.Store.GroupLock(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return groupLockView{}, nil
	}
	if err != nil {
		return groupLockView{}, err
	}
	return groupLockView{Locked: l.Origin != store.LockOriginUnlocked && l.Group != "", Group: l.Group, Origin: l.Origin}, nil
}

func (s *Server) formGroupLock(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "release-group")
	g, err := api.CleanGroup(r.PostFormValue("group"))
	if err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, back, "", he.Msg)
			return nil
		}
		return err
	}
	if err := s.o.Store.SetGroupLock(r.Context(), id, g, s.now()); err != nil {
		return err
	}
	redirect(w, r, back, "Series locked to "+g+".", "")
	return nil
}

func (s *Server) formGroupUnlock(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	if err := s.o.Store.UnlockGroup(r.Context(), id, s.now()); err != nil {
		return err
	}
	redirect(w, r, seriesBack(id, "settings", "release-group"), "Group lock removed.", "")
	return nil
}

// formShowMapping sets the Jellyfin show mapping of a series by hand. An empty
// season means a movie.
func (s *Server) formShowMapping(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "show-mapping")
	m, errs := parseShowMapping(r)
	if errs != nil {
		return s.renderSeries(w, r, id, nil, &seriesRefusal{Mapping: &mappingView{Title: r.PostFormValue("title"),
			Season: r.PostFormValue("season"), Offset: r.PostFormValue("offset"), Errs: errs}})
	}
	if err := s.o.Store.SetShowMapping(r.Context(), id, m); err != nil {
		return err
	}
	redirect(w, r, back, "Jellyfin show saved.", "")
	return nil
}

// parseShowMapping reads the show mapping form; errs are the problems to show by field, nil
// when the form is fine.
func parseShowMapping(r *http.Request) (m store.ShowMapping, errs formErrs) {
	errs = formErrs{}
	m = store.ShowMapping{Title: layout.SanitizeName(r.PostFormValue("title")), Source: store.ShowSourceManual}
	if m.Title == "" {
		errs.add("title", "The show title is empty.")
	}
	if v := strings.TrimSpace(r.PostFormValue("season")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 99 {
			errs.add("season", "The season is a number; leave it empty for a movie.")
		}
		m.Season = &n
	}
	if v := strings.TrimSpace(r.PostFormValue("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < -9999 || n > 9999 {
			errs.add("offset", "The episode offset must be a whole number.")
		}
		m.EpOffset = n
	}
	return m, errs.finish()
}

// formShowMappingReset clears the show mapping so the next derivation fills it.
func (s *Server) formShowMappingReset(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	if err := s.o.Store.SetShowMapping(r.Context(), id, store.ShowMapping{Source: store.ShowSourceNone}); err != nil {
		return err
	}
	redirect(w, r, seriesBack(id, "settings", "show-mapping"), "Jellyfin show reset; it is derived again at the next sync.", "")
	return nil
}

// nextStep is the "what happens next" sentence of the series page.
func nextStep(d *api.SeriesDetail, counts map[string]int, mode string) string {
	switch {
	case !d.Monitored:
		return "Not monitored: nothing is downloaded for this series."
	case len(d.Attention) > 0:
		return "Nothing is planned until the match is fixed."
	}
	var parts []string
	if n := counts[epInFlight]; n > 0 {
		parts = append(parts, plural(n, "episode is", "episodes are")+" downloading.")
	}
	if d.Cause != nil {
		// What blocks the series, and what resolves it, instead of the promise of the next check.
		return strings.Join(append(parts, d.Cause.Text), " ")
	}
	if n := counts[epWanted]; n > 0 {
		what := fmt.Sprintf("The next check looks for %s (%s)", plural(n, "missing episode", "missing episodes"), d.WantedRanges)
		switch mode {
		case config.ModeDryRun:
			what += "; dry run is on, so nothing is downloaded."
		case config.ModeApprove:
			what += " and asks you before downloading."
		default:
			what += " and downloads what it finds."
		}
		parts = append(parts, what)
	}
	if len(parts) == 0 {
		var left []string
		for _, l := range api.LeftOut(d.Grid) {
			if l.Why == api.WhyNotAired {
				continue // not a hole: the episode has not aired yet
			}
			left = append(left, l.Ranges+" "+l.Words())
		}
		if d.MoreFrom > 0 {
			if len(left) == 0 {
				left = append(left, "every expected episode is downloaded")
			}
			left = append(left, api.MoreWords(d.ExpectedRanges))
		}
		if len(left) == 0 {
			return "Nothing to do: every episode that has aired is downloaded."
		}
		return "Nothing to do: " + strings.Join(left, "; ") + "."
	}
	return strings.Join(parts, " ")
}

func (s *Server) seriesPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	return s.renderSeries(w, r, id, nil, nil)
}

// renderSeries shows the series page; f is a refused "Mark completed" form and x a refused
// form of the Settings tab (both may be nil).
func (s *Server) renderSeries(w http.ResponseWriter, r *http.Request, id int64, f *completeForm, x *seriesRefusal) error {
	d, err := s.seriesDetail(r, id)
	if err != nil {
		return err
	}
	all, _, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	sr, err := s.o.Store.GetSeries(r.Context(), id)
	if err != nil {
		return err
	}
	tab := r.URL.Query().Get("tab")
	if !slices.Contains(seriesTabs, tab) {
		tab = seriesTabs[0]
	}
	if tab == "details" && r.URL.Query().Get("episode") != "" { // an old tape link: the panel is on Overview now
		tab = seriesTabs[0]
	}
	if x != nil && x.List == nil {
		tab = "settings"
	}
	data := seriesPageData{S: d, Tab: tab, Cover: coverPath(id, sr.CoverFile), Airing: airingWords(d.AiringStatus), Counts: map[string]int{}, GateRows: gateRows(d.Gates, d.GateOverrides),
		GateForm: seriesGatesForm(d.GateOverrides), ListStatuses: listStatusChoices,
		Running: s.o.Runner != nil && s.o.Runner.Busy()}
	if data.Download, err = s.seriesDownload(r.Context(), d.GateOverrides); err != nil {
		return err
	}
	for _, e := range d.Grid {
		data.Counts[e.State]++
		if e.Requested {
			data.Counts["requested"]++
		}
	}
	data.OnDisk = data.Counts["present"]
	data.Bar = newEpBar(d.SeriesView, data.OnDisk)
	if data.Follow, err = s.followState(r.Context()); err != nil {
		return err
	}
	if data.Lock, err = s.groupLockOf(r.Context(), id); err != nil {
		return err
	}
	mc, err := s.mediaConfig(r.Context())
	if err != nil {
		return err
	}
	data.OwnMedia = !mc.Series[id].IsZero()
	if data.Blocked, err = api.BlockedOf(r.Context(), s.o.Store, id); err != nil {
		return err
	}
	for _, fr := range s.finishedRows(r, "series", f) {
		if fr.SeriesID == id {
			data.Finished = &fr
		}
	}
	var lf *listForm
	if x != nil {
		lf = x.List
	}
	if data.List, err = s.listPanelOf(r, id, sr.Episodes, lf); err != nil {
		return err
	}
	data.Mapping = mappingView{Title: d.ShowTitle, Offset: strconv.Itoa(d.ShowEpOffset)}
	if d.ShowSeason != nil {
		data.Mapping.Season = strconv.Itoa(*d.ShowSeason)
	}
	if x != nil && x.Ignore != nil {
		data.Ignore = *x.Ignore
	}
	if x != nil && x.Mapping != nil {
		data.Mapping = *x.Mapping
	}
	status := http.StatusOK
	if x != nil && x.Follow != nil {
		data.FollowErr, status = x.Follow, x.Follow.Status
	}
	data.NextAir = nextAirClause(d, s.now())
	data.Sync = s.syncLine(r)
	data.Next = d.Next
	if data.Episode, err = s.episodeDetailOf(r, d); err != nil {
		return err
	}
	data.LeftOut = api.LeftOut(d.Grid)
	if !d.Gates.DownloadsNothing() { // "Nothing" wins over the button's request
		data.Fetch = fetchButton(d.Grid, d.Attention)
	}
	if data.Unmapped, err = s.unmappedFolders(r.Context(), all); err != nil {
		return err
	}
	data.Search = decisionSearch{SeriesID: id}
	if tab == "details" { // only this tab shows them: no client call for progress elsewhere
		rows, err := s.seriesDownloads(r.Context(), id)
		if err != nil {
			return err
		}
		data.Downloads = downloadTable{Rows: rows, Back: seriesBack(id, "details", "downloads")}
	}
	ids, err := s.o.Store.ExternalIDsOf(r.Context(), id)
	if err != nil {
		return err
	}
	data.IDs = api.ExternalIDViews(ids)
	cs, err := s.conflictViews(r.Context(), store.ConflictOpen)
	if err != nil {
		return err
	}
	for _, c := range cs {
		switch {
		case c.SeriesID != id && c.OtherSeriesID != id:
		case c.Hold:
			data.Conflicts = append(data.Conflicts, c)
		default:
			data.OtherConflicts = append(data.OtherConflicts, c)
		}
	}
	s.render(w, r, status, "series", api.DisplayTitle(d.SeriesView), "series", data)
	return nil
}

func (s *Server) formMonitor(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	on := r.PostFormValue("monitored") == "1"
	if err := s.o.Store.SetSeriesMonitored(r.Context(), id, on); err != nil {
		return err
	}
	msg := "Series is no longer monitored."
	if on {
		msg = "Series is monitored."
	}
	redirect(w, r, seriesBack(id, "settings", ""), msg, "")
	return nil
}

func (s *Server) formAddAlias(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "aliases")
	title := strings.TrimSpace(r.PostFormValue("title"))
	if err := s.ed.AddAlias(r.Context(), id, title); err != nil {
		redirect(w, r, back, "", err.Error())
		return nil
	}
	if err := s.reload(r.Context()); err != nil {
		return err
	}
	redirect(w, r, back, "Alias added.", "")
	return nil
}

func (s *Server) formDeleteAlias(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "aliases")
	if err := s.ed.RemoveAlias(r.Context(), id, r.PostFormValue("title")); err != nil {
		redirect(w, r, back, "", err.Error())
		return nil
	}
	if err := s.reload(r.Context()); err != nil {
		return err
	}
	redirect(w, r, back, "Alias removed.", "")
	return nil
}

func (s *Server) addPinFor(r *http.Request, id int64, kind, key string) error {
	return s.pinFor(r.Context(), id, kind, key)
}

func (s *Server) pinFor(ctx context.Context, id int64, kind, key string) error {
	k, err := api.ParsePinKind(kind)
	if err != nil {
		return err
	}
	if err := s.ed.AddPin(ctx, k, key, id); err != nil {
		return badRequest("%v", err)
	}
	return s.reload(ctx)
}

func (s *Server) formAddPin(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "details", "pins")
	if err := s.addPinFor(r, id, r.PostFormValue("kind"), r.PostFormValue("key")); err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, back, "", he.Msg)
			return nil
		}
		return err
	}
	redirect(w, r, back, "Pin added.", "")
	return nil
}

func (s *Server) formDeletePin(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "details", "pins")
	kind, err := api.ParsePinKind(r.PostFormValue("kind"))
	if err != nil {
		return err
	}
	key, err := api.NormalizePin(kind, r.PostFormValue("key"))
	if err != nil {
		redirect(w, r, back, "", err.Error())
		return nil
	}
	pins, err := api.PinsOf(r.Context(), s.o.Store, id)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(pins, func(p api.PinView) bool { return p.Kind == string(kind) && p.Key == key }) {
		redirect(w, r, back, "", "That pin does not belong to this series.")
		return nil
	}
	if err := s.ed.RemovePin(r.Context(), kind, key); err != nil {
		return err
	}
	if err := s.reload(r.Context()); err != nil {
		return err
	}
	redirect(w, r, back, "Pin removed.", "")
	return nil
}

func (s *Server) formUnblock(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "blocked")
	if err := s.o.Store.UnblockRelease(r.Context(), id, r.PostFormValue("infohash")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			redirect(w, r, back, "", "That release is not blocked for this series.")
			return nil
		}
		return err
	}
	redirect(w, r, back, "Release unblocked: the next check may propose it again.", "")
	return nil
}

func (s *Server) formClearBlocked(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	n, err := s.o.Store.ClearBlockedReleases(r.Context(), id)
	if err != nil {
		return err
	}
	redirect(w, r, seriesBack(id, "settings", "blocked"), fmt.Sprintf("Unblocked %d.", n), "")
	return nil
}

// formFolder maps or unmaps the library folder of a series (action=map|clear). The folder
// comes from the list of unmapped folders (folder) or is typed (custom).
func (s *Server) formFolder(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "folder")
	if r.PostFormValue("action") == "clear" {
		if err := library.MapFolder(r.Context(), s.o.Store, s.effective(r.Context()).LibraryRoot, id, ""); err != nil {
			return err
		}
		redirectAt(w, r, back, "Folder mapping removed; the next scan maps the series again.", "")
		return nil
	}
	dir := strings.TrimSpace(r.PostFormValue("custom"))
	if dir == "" {
		dir = r.PostFormValue("folder")
	}
	return s.mapFolder(w, r, id, dir, back)
}

func (s *Server) mapFolder(w http.ResponseWriter, r *http.Request, id int64, dir, back string) error {
	return s.mapFolderTo(w, r, id, dir, back, back)
}

// mapFolderTo is mapFolder with a different page for a refusal than for success.
func (s *Server) mapFolderTo(w http.ResponseWriter, r *http.Request, id int64, dir, back, errBack string) error {
	return s.mapFolderFlash(w, r, id, dir, back, errBack, "")
}

// mapFolderFlash is mapFolderTo with the success flash given ("" keeps the default).
func (s *Server) mapFolderFlash(w http.ResponseWriter, r *http.Request, id int64, dir, back, errBack, flash string) error {
	if dir == "" {
		redirect(w, r, errBack, "", "Choose a folder or type a path relative to the library root.")
		return nil
	}
	if s.effective(r.Context()).LibraryRoot == "" {
		redirect(w, r, errBack, "", "No library folder is set: set it in Settings, Library.")
		return nil
	}
	clean, err := cleanFolder(dir)
	if err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, errBack, "", he.Msg)
			return nil
		}
		return err
	}
	if err := library.MapFolder(r.Context(), s.o.Store, s.effective(r.Context()).LibraryRoot, id, clean); err != nil {
		redirect(w, r, errBack, "", err.Error())
		return nil
	}
	if flash == "" {
		flash = "Folder " + clean + " is locked to this series. The next scan picks it up."
	}
	redirectAt(w, r, back, flash, "")
	return nil
}

// --- folders and releases: pick a series ---

type pickData struct {
	Kind     string // "folder" or "release"
	Path     string
	Hash     string
	Title    string
	Selected int64
	Options  []seriesOption
	// GuessTitle and Confidence are the scanner's best guess for the folder (Selected).
	GuessTitle string
	Confidence float64
	// Back and BackLabel are the crumb of the page.
	Back, BackLabel string
	// Search state of the folder page (AniList search for a show not in the catalog).
	Q       string
	Hits    []catalogHit
	Follow  followView
	NS      provider.Namespace
	Err     string
	HasSync bool
	// Searched is set when the catalog search ran for Q.
	Searched bool
	// Found is how many shows AniList returned, before the catalog filter.
	Found int
}

// foldersData is the folders page: Scanned is false while no folder row is stored.
type foldersData struct {
	Rows []folderRow
	// Files are the unknown files outside the unmapped folders.
	Files   []fileRow
	Scanned bool
	// Unreadable are the last scan's messages about folders and files it could not read.
	Unreadable []string
	// Ignored are the folders marked as not anime (library-relative).
	Ignored []string
	// Running: a run is in progress, so the scan button is disabled.
	Running bool
}

func (s *Server) foldersPage(w http.ResponseWriter, r *http.Request) error {
	all, _, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	rows, err := s.unmappedFolders(r.Context(), all)
	if err != nil {
		return err
	}
	if p := r.URL.Query().Get("path"); p != "" {
		d := pickData{Kind: "folder", Path: p, Options: seriesOptions(all), Back: "/folders", BackLabel: "Unmapped folders"}
		for _, f := range rows {
			if f.Path == p {
				d.Selected, d.GuessTitle, d.Confidence = f.Suggestion, f.SuggestionTitle, f.Confidence
			}
		}
		d.NS = provider.NSAniList
		d.HasSync = s.o.Syncer != nil
		if !d.HasSync {
			if d.Follow, err = s.followState(r.Context()); err != nil {
				return err
			}
		}
		q, hasQ := r.URL.Query().Get("q"), r.URL.Query().Has("q")
		if !hasQ {
			q = path.Base(p)
		}
		d.Q = q
		if d.HasSync && hasQ && strings.TrimSpace(q) != "" {
			var err error
			d.Hits, d.Found, err = s.catalogHits(r.Context(), strings.TrimSpace(q), provider.NSAniList)
			d.Searched = true
			if err != nil {
				d.Err = "Search failed: " + err.Error()
			}
		}
		s.render(w, r, http.StatusOK, "pick", "Use a folder for a series", "series", d)
		return nil
	}
	scanned := len(rows) > 0
	if !scanned {
		fs, err := s.o.Store.ListLibraryFolders(r.Context())
		if err != nil {
			return err
		}
		scanned = len(fs) > 0
	}
	ignored, err := s.ignoredFolders(r.Context())
	if err != nil {
		return err
	}
	unreadable, err := library.UnreadableProblems(r.Context(), s.o.Store)
	if err != nil {
		return err
	}
	files, err := s.unrecognisedFiles(r.Context(), rows, all)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "folders", "Unmapped folders", "series",
		foldersData{Rows: rows, Files: files, Scanned: scanned, Ignored: ignored, Unreadable: unreadable,
			Running: s.o.Runner != nil && s.o.Runner.Busy()})
	return nil
}

func (s *Server) formMapFolder(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PostFormValue("series"), 10, 64)
	if err != nil || id <= 0 {
		return badRequest("choose a series")
	}
	if _, err := s.o.Store.GetSeries(r.Context(), id); err != nil {
		return err
	}
	return s.mapFolder(w, r, id, r.PostFormValue("folder"), seriesBack(id, "settings", "folder"))
}

// formAddLibraryFolder is POST /folders/add-library: add an AniList show as library-only
// and lock the folder to it. The two steps are not one transaction.
func (s *Server) formAddLibraryFolder(w http.ResponseWriter, r *http.Request) error {
	folder := strings.TrimSpace(r.PostFormValue("folder"))
	if folder == "" {
		return badRequest("choose a folder")
	}
	aid, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("anilist_id")), 10, 64)
	if err != nil || aid <= 0 {
		return badRequest("choose a show")
	}
	errBack := "/folders?path=" + url.QueryEscape(folder)
	res, err := s.follows().AddLibrary(r.Context(), aid)
	if err != nil {
		return backWithErr(w, r, errBack, err)
	}
	flash := "Added " + res.SeriesTitle + " as library-only and locked the folder to it."
	return s.mapFolderFlash(w, r, res.SeriesID, folder, seriesBack(res.SeriesID, "settings", "folder"), errBack, flash)
}

func (s *Server) pinReleasePage(w http.ResponseWriter, r *http.Request) error {
	all, _, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	hash := r.URL.Query().Get("infohash")
	d := pickData{Kind: "release", Hash: hash, Options: seriesOptions(all), Back: "/runs", BackLabel: "Runs"}
	// The crumb leads back to the page the pin was opened from.
	if run, err := strconv.ParseInt(r.URL.Query().Get("run"), 10, 64); err == nil && run > 0 {
		d.Back, d.BackLabel = fmt.Sprintf("/runs/%d", run), fmt.Sprintf("Run #%d", run)
	} else if r.URL.Query().Get("from") == "unidentified" {
		d.Back, d.BackLabel = "/diagnostics/unidentified", "Unidentified releases"
	}
	if rel, err := s.o.Store.GetRelease(r.Context(), hash); err == nil {
		d.Title = rel.Title
	}
	s.render(w, r, http.StatusOK, "pick", "Pin release", "series", d)
	return nil
}

func (s *Server) formPinRelease(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID2(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "details", "pins")
	if err := s.addPinFor(r, id, string(store.PinInfoHash), r.PostFormValue("infohash")); err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, back, "", he.Msg)
			return nil
		}
		return err
	}
	redirect(w, r, back, "Release pinned to this series; the next run identifies it as such.", "")
	return nil
}

// seriesID2 reads the series field of a form and checks that the series exists.
func (s *Server) seriesID2(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PostFormValue("series"), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("choose a series")
	}
	if _, err := s.o.Store.GetSeries(r.Context(), id); err != nil {
		return 0, err
	}
	return id, nil
}

// --- runs ---

type runsData struct {
	Runs   []api.RunView
	Charts []chart
}

func (s *Server) runsPage(w http.ResponseWriter, r *http.Request) error {
	runs, err := s.o.Store.ListRuns(r.Context(), 50)
	if err != nil {
		return err
	}
	d := runsData{Runs: []api.RunView{}}
	for _, run := range runs {
		d.Runs = append(d.Runs, api.NewRunView(run))
	}
	if all, err := s.o.Store.ListRuns(r.Context(), chartHistoryRows); err == nil {
		d.Charts = runCharts(all)
	}
	s.render(w, r, http.StatusOK, "runs", "Runs", "runs", d)
	return nil
}

type runPageData struct {
	Run      api.RunView
	Steps    []orchestrator.Step
	Counters []counter
	// Picks are the releases the run picked; NoDecisions is set when it has no decisions and
	// started more than DecisionRetention ago (pruned).
	Picks       []runPickRow
	NoDecisions bool
	// Search is the decision search, pre-filled with the run; it loads nothing.
	Search decisionSearch
}

type runPickRow struct {
	InfoHash    string
	Title       string
	SeriesID    int64
	SeriesTitle string
	Episodes    string
}

type counter struct {
	Name  string
	Value int
}

func (s *Server) runPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	runs, err := s.o.Store.ListRuns(r.Context(), 0)
	if err != nil {
		return err
	}
	var run *store.Run
	for i := range runs {
		if runs[i].ID == id {
			run = &runs[i]
		}
	}
	if run == nil {
		return store.ErrNotFound
	}
	d := runPageData{Run: api.NewRunView(*run), Search: decisionSearch{RunID: id}}
	var st orchestrator.Stats
	if err := json.Unmarshal([]byte(run.StatsJSON), &st); err == nil {
		d.Steps = st.Steps
		for _, c := range []counter{{"series wanted", st.SeriesWanted}, {"episodes wanted", st.EpisodesWanted},
			{"queries", st.Queries}, {"releases seen", st.ReleasesSeen}, {"candidates", st.Candidates},
			{"picks", st.Picks}, {"unresolved", st.Unresolved}, {"added", st.Added}, {"would add", st.WouldAdd},
			{"dispatch failed", st.DispatchFailed}} {
			if c.Value != 0 {
				d.Counters = append(d.Counters, c)
			}
		}
	}
	ctx := r.Context()
	picks, err := s.o.Store.ListRunPicks(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range picks {
		row := runPickRow{InfoHash: p.InfoHash, Title: p.Title}
		if p.SeriesID != nil {
			row.SeriesID = *p.SeriesID
			if sr, err := s.o.Store.GetSeries(ctx, *p.SeriesID); err == nil {
				row.SeriesTitle = api.DisplayTitle(api.SeriesView{TitleRomaji: sr.TitleRomaji, TitleEnglish: sr.TitleEnglish, TitleNative: sr.TitleNative})
			}
		}
		switch {
		case p.EpFrom == nil || p.EpTo == nil:
		case *p.EpFrom == *p.EpTo:
			row.Episodes = "episode " + strconv.Itoa(*p.EpFrom)
		default:
			row.Episodes = fmt.Sprintf("episodes %d–%d", *p.EpFrom, *p.EpTo)
		}
		d.Picks = append(d.Picks, row)
	}
	if len(picks) == 0 {
		others, err := s.o.Store.SearchDecisions(ctx, store.DecisionQuery{RunID: id}, 1, 0)
		if err != nil {
			return err
		}
		d.NoDecisions = len(others) == 0 && run.StartedAt.Before(s.now().Add(-orchestrator.DecisionRetention))
	}
	s.render(w, r, http.StatusOK, "run", fmt.Sprintf("Run %d", id), "runs", d)
	return nil
}

// --- plan and doctor ---

type planPageData struct {
	Job     planJob
	Sync    bool
	CanRun  bool
	Running bool
	DryRun  bool
	// Setup: the panel is shown in setup step 6, whose page reloads once the preview ended.
	Setup bool
}

// previewPassed reports whether the latest preview finished without an error: setup step 6
// offers "Finish setup" only then.
func (j planJob) previewPassed() bool {
	return j.State == planDone && j.Error == "" && (j.Plan == nil || j.Plan.Error == "")
}

func (s *Server) planPageData(ctx context.Context) planPageData {
	d := planPageData{CanRun: s.o.Runner != nil, DryRun: s.dryRun(ctx), Job: s.planStatus()}
	d.Sync = d.Job.Sync
	if s.o.Runner != nil {
		d.Running = s.o.Runner.Busy()
	}
	return d
}

func (s *Server) planPage(w http.ResponseWriter, r *http.Request) error {
	s.render(w, r, http.StatusOK, "plan", "Preview", "plan", s.planPageData(r.Context()))
	return nil
}

// planPanel is the htmx fragment of the preview that the page polls while it runs. When the
// job has ended, the answer replaces the page's whole state (#plan-state: the buttons, the
// warning and the panel) instead of the panel, drops the "Preview started" message and its
// URL, and says how the preview ended in the live region #preview-say, which stays in the
// page; a full reload would have dropped that announcement.
func (s *Server) planPanel(w http.ResponseWriter, r *http.Request) error {
	d := s.planPageData(r.Context())
	d.Setup = r.URL.Query().Has("setup")
	if d.Job.State == planRunning {
		s.renderBlock(w, r, http.StatusOK, "plan", "planpanelpartial", "Plan", "plan", d)
		return nil
	}
	if d.Setup {
		// Setup step 6: its Finish depends on how the preview ended, so the step is loaded again.
		w.Header().Set("HX-Refresh", "true")
		s.renderBlock(w, r, http.StatusOK, "plan", "planpanelpartial", "Plan", "plan", d)
		return nil
	}
	if r.Header.Get("HX-Request") != "" {
		h := w.Header()
		h.Set("HX-Retarget", "#plan-state")
		h.Set("HX-Reswap", "outerHTML")
		h.Set("HX-Replace-Url", "/plan")
	}
	s.renderBlock(w, r, http.StatusOK, "plan", "planended", "Plan", "plan", d)
	return nil
}

// planPreview starts the preview in the background and shows the page, which follows it.
// With return set to a setup step (step 6's "Run a first preview") the answer goes back there,
// a refusal as its message.
func (s *Server) planPreview(w http.ResponseWriter, r *http.Request) error {
	back := "/plan"
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		back = rt
	}
	if _, err := s.startPlan(r.PostFormValue("sync") != ""); err != nil {
		var he *route.HTTPError
		if back != "/plan" && errors.As(err, &he) && he.Status < 500 {
			redirect(w, r, back, "", "The preview did not start: "+he.Msg+".")
			return nil
		}
		return err
	}
	redirect(w, r, back, "Preview started. It keeps running if you close this page.", "")
	return nil
}

func (s *Server) planRun(w http.ResponseWriter, r *http.Request) error {
	dry, err := s.startBackground(r.Context(), orchestrator.KindRun, false)
	if err != nil {
		return err
	}
	msg := "Check started."
	if dry {
		msg = "Check started (dry run: nothing is added to the download client)."
	}
	redirect(w, r, "/", msg, "")
	return nil
}

// doctorRow is a result as the dashboard's status line shows it: the hint is dropped when it
// only repeats the detail, and Link points to the Settings page the hint names.
type doctorRow struct {
	doctor.Result
}

// Label is the text of the row's link: "Fix it in Settings" for a Settings page, else the
// name of the page.
func (r doctorRow) Label() string {
	if strings.HasPrefix(r.Link, "/settings") {
		return "Fix it in Settings"
	}
	return linkLabel(r.Link)
}

// doctorRows orders fail and warn results first (stable otherwise), drops hints that repeat
// the detail and links each hint to the result's Link, or, without one, a hint that names a
// Settings page to Connections.
func doctorRows(results []doctor.Result) []doctorRow {
	rank := func(st doctor.Status) int {
		switch st {
		case doctor.Fail:
			return 0
		case doctor.Warn:
			return 1
		case doctor.Pass, doctor.Skip:
		}
		return 2
	}
	rows := make([]doctorRow, 0, len(results))
	for _, r := range results {
		h, d := strings.ToLower(strings.TrimSpace(r.Hint)), strings.ToLower(strings.TrimSpace(r.Detail))
		if h != "" && d != "" && (strings.Contains(d, h) || strings.Contains(h, d)) {
			r.Hint = ""
		}
		row := doctorRow{Result: r}
		if r.Link == "" && r.Hint != "" && (r.Status == doctor.Fail || r.Status == doctor.Warn) &&
			(strings.Contains(r.Hint, "Settings, ") || strings.Contains(r.Hint, "under Settings")) {
			row.Link = overviewPath
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b doctorRow) int { return rank(a.Status) - rank(b.Status) })
	return rows
}

// doctorPage is GET /doctor: the shared doctor report while it is younger than healthTTL and
// nothing was written since (a fixed setting is checked again at once); ?run=1 ("Run the checks
// again") always runs the doctor.
func (s *Server) doctorPage(w http.ResponseWriter, r *http.Request) error {
	gen, run := s.o.Store.Generation(), r.URL.Query().Has("run")
	rep := s.doctorReportIf(r.Context(), func(c *healthCache) bool { return !run && c.gen == gen })
	if rep == nil { // the request was cancelled before any report existed: nobody reads the answer
		return nil
	}
	s.render(w, r, http.StatusOK, "doctor", "Doctor", "doctor", checksOf(rep.Results, "All checks passed.", true))
	return nil
}

// seriesTabs are the tabs of the series page; the first is the default.
var seriesTabs = []string{"overview", "settings", "details"}

// seriesBack is the URL of a series page: the tab (overview is the default and has no
// parameter) and an optional #anchor.
func seriesBack(id int64, tab, anchor string) string {
	u := fmt.Sprintf("/series/%d", id)
	if tab != "" && tab != seriesTabs[0] && slices.Contains(seriesTabs, tab) {
		u += "?tab=" + tab
	}
	if anchor != "" {
		u += "#" + anchor
	}
	return u
}

// seriesBackOf is seriesBack for a form that may carry a hidden tab field; def is the tab of
// the form without one.
func seriesBackOf(r *http.Request, id int64, def, anchor string) string {
	if t := r.PostFormValue("tab"); slices.Contains(seriesTabs, t) {
		def = t
	}
	return seriesBack(id, def, anchor)
}

// airingWords says an AniList airing status in words.
func airingWords(status string) string {
	switch status {
	case "RELEASING":
		return "airing"
	case "FINISHED":
		return "finished"
	case "NOT_YET_RELEASED":
		return "not yet aired"
	case "CANCELLED":
		return "cancelled"
	case "HIATUS":
		return "on hiatus"
	}
	return strings.ToLower(strings.ReplaceAll(status, "_", " "))
}

// unidentifiedPage is GET /diagnostics/unidentified: the releases of the latest runs that
// matched no series.
func (s *Server) unidentifiedPage(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.unidentifiedReleases(r, 50)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "unidentified", "Unidentified releases", "diagnostics", rows)
	return nil
}

// conflictsPage is GET /diagnostics/conflicts: the open ID conflicts that do not hold planning.
func (s *Server) conflictsPage(w http.ResponseWriter, r *http.Request) error {
	cs, err := s.conflictViews(r.Context(), store.ConflictOpen)
	if err != nil {
		return err
	}
	cs = slices.DeleteFunc(cs, func(c api.ConflictView) bool { return c.Hold })
	s.render(w, r, http.StatusOK, "conflicts", "Other ID conflicts", "diagnostics", cs)
	return nil
}

// listURL is the series list URL of the request without its flash and find parameters.
func listURL(r *http.Request, f seriesFilter) string {
	v := r.URL.Query()
	if f.StatusParam != "" {
		v.Set("status", f.Status) // the chip key, whatever the case of the parameter
	}
	v.Del("msg")
	v.Del("err")
	v.Del("at")
	v.Del("find")
	if len(v) == 0 {
		return "/series"
	}
	return "/series?" + v.Encode()
}

// nextAirClause words the series header's next-airing clause.
func nextAirClause(d *api.SeriesDetail, now time.Time) string {
	if d.NextAiringAt == nil || d.NextAiringEp == nil {
		return ""
	}
	ep, when := *d.NextAiringEp, untilString(now, d.NextAiringAt.UTC())
	if d.NextAiringAt.After(now) {
		return fmt.Sprintf("next episode %d %s", ep, when)
	}
	for _, e := range d.Grid {
		if e.Episode == ep && (e.State == "present" || e.State == "in_flight") {
			return ""
		}
	}
	return fmt.Sprintf("episode %d aired %s, not found yet", ep, when)
}
