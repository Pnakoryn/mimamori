// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// SeriesView is a series as GET /api/series lists it.
type SeriesView struct {
	// ID is the internal series ID. For series from AniList it is usually the AniList ID,
	// but only AniListID says so.
	ID int64 `json:"id"`
	// AniListID and MalID are the series' IDs at AniList and MyAnimeList, nil when unknown;
	// ExternalIDs are all of them ("anilist": "154587", ...).
	AniListID    *int64            `json:"anilist_id"`
	MalID        *int64            `json:"mal_id"`
	ExternalIDs  map[string]string `json:"external_ids"`
	TitleRomaji  string            `json:"title_romaji"`
	TitleEnglish string            `json:"title_english"`
	TitleNative  string            `json:"title_native"`
	Format       string            `json:"format"`
	AiringStatus string            `json:"airing_status"`
	Episodes     *int              `json:"episodes"`
	NextAiringEp *int              `json:"next_airing_ep"`
	NextAiringAt *time.Time        `json:"next_airing_at"`
	SeasonYear   *int              `json:"season_year"`
	ListStatus   string            `json:"list_status"`
	Progress     int               `json:"progress"`
	FolderPath   *string           `json:"folder_path"`
	FolderLocked bool              `json:"folder_locked"`
	Monitored    bool              `json:"monitored"`
	// Policy is the preset of the series' own list-progress setting (gates), empty when
	// it follows the global configuration; EffectivePolicy is the one in force ("custom"
	// for a list-progress gate with an offset).
	Policy          string `json:"policy"`
	EffectivePolicy string `json:"effective_policy"`
	WantedCount     int    `json:"wanted_count"`
	WantedRanges    string `json:"wanted_ranges"`
	// Attention are the reasons nothing of the series is planned: the library may hold
	// its episodes in files the scan could not place. Empty when it needs nothing.
	Attention []string `json:"attention"`
	// LockedOut is the release group the series is locked to when a wanted episode has
	// releases but none from that group qualifies (§2.2: no fallback to another group).
	LockedOut string    `json:"locked_out,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NewSeriesView is the view of s with its own list-progress preset policy and, when res
// is not nil, its wanted episodes.
func NewSeriesView(s store.Series, policy string, res *wanted.Result) SeriesView {
	v := SeriesView{ID: s.ID, ExternalIDs: map[string]string{}, TitleRomaji: s.TitleRomaji, TitleEnglish: s.TitleEnglish,
		TitleNative: s.TitleNative, Format: s.Format, AiringStatus: s.AiringStatus, Episodes: s.Episodes,
		NextAiringEp: s.NextAiringEp, NextAiringAt: s.NextAiringAt, SeasonYear: s.SeasonYear,
		ListStatus: s.ListStatus, Progress: s.Progress, FolderPath: s.FolderPath, FolderLocked: s.FolderLocked,
		Monitored: s.Monitored, Policy: policy, UpdatedAt: s.UpdatedAt}
	if res != nil {
		v.WantedCount, v.WantedRanges, v.EffectivePolicy = len(res.Wanted), res.WantedRanges(), string(res.Policy)
		v.Attention = res.Attention
	}
	if v.Attention == nil {
		v.Attention = []string{}
	}
	return v
}

// SetIDs fills in the series' external IDs (one per namespace: the first listed).
func (v *SeriesView) SetIDs(ids []store.ExternalID) {
	for _, e := range ids {
		if _, ok := v.ExternalIDs[e.Namespace]; ok {
			continue
		}
		v.ExternalIDs[e.Namespace] = e.ID
		n, err := strconv.ParseInt(e.ID, 10, 64)
		if err != nil {
			continue
		}
		switch e.Namespace {
		case "anilist":
			v.AniListID = &n
		case "mal":
			v.MalID = &n
		}
	}
}

// DisplayTitle is the title shown for a series.
func DisplayTitle(v SeriesView) string {
	return store.DisplayTitle(v.ID, v.TitleRomaji, v.TitleEnglish, v.TitleNative)
}

// SeriesTitles maps every series ID to its display title.
func SeriesTitles(ctx context.Context, st *store.Store) (map[int64]string, error) {
	return st.SeriesTitles(ctx)
}

// Title lets templates print a SeriesView.
func (v SeriesView) Title() string { return DisplayTitle(v) }

// EpisodeView is one episode of a series' grid.
type EpisodeView struct {
	Episode int    `json:"episode"`
	State   string `json:"state"`
	// Gate and Reason say which gate keeps a skipped episode out, and why.
	Gate string `json:"gate,omitempty"`
	// Why is the code of the reason a missing episode is not wanted (a wanted.Reason, or
	// not_aired / count_unknown / airing_unknown / cancelled beyond the expected episodes);
	// Reason says it in words.
	// Wanted episodes have no Why.
	Why    string `json:"why,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Requested marks a wanted episode the user asked for explicitly ("download again" of a
	// missing or removed episode): it is wanted whatever the gates say, unless the series is
	// set to "Nothing".
	Requested bool `json:"requested,omitempty"`
	// Files are the library-relative paths of a present episode's files (also of one being
	// replaced: in_flight with Why "replacing").
	Files []string `json:"files,omitempty"`
}

// Reasons only the grid knows: the episode is beyond the expected ones.
const (
	WhyNotAired     = "not_aired"     // has not aired yet
	WhyCountUnknown = "count_unknown" // the episode count is unknown, so it is not expected yet
	// WhyAiringUnknown: AniList gives no next airing episode, so only episodes seen in
	// releases are expected.
	WhyAiringUnknown = wanted.UpperBoundAiringUnknown
	// WhyCancelled: the series was cancelled, so only episodes seen in releases are expected.
	WhyCancelled = wanted.UpperBoundCancelled
)

// LeftOutView is a group of episodes that are neither wanted nor present, for the same reason.
type LeftOutView struct {
	Episodes []int  `json:"-"`
	Ranges   string `json:"ranges"`
	Why      string `json:"why"`
	Reason   string `json:"reason"`
	// Gate is set when a gate holds the episodes back.
	Gate string `json:"-"`
}

// LeftOut groups the grid's episodes that are not wanted, not present and not downloading
// by why and reason, in episode order.
func LeftOut(grid []EpisodeView) []LeftOutView {
	out := []LeftOutView{}
	at := map[string]int{}
	for _, e := range grid {
		if e.Why == "" || e.State == "present" || e.State == "in_flight" {
			continue
		}
		k := e.Why + "\x00" + e.Reason
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, LeftOutView{Why: e.Why, Reason: e.Reason, Gate: e.Gate})
		}
		out[i].Episodes = append(out[i].Episodes, e.Episode)
	}
	for i := range out {
		out[i].Ranges = library.FormatRanges(out[i].Episodes)
	}
	return out
}

// MoreWords says that episodes past the expected ones (ranges, e.g. "1-5") may exist
// because the episode count is unknown.
func MoreWords(ranges string) string {
	return "the episode count is unknown, so only " + ranges + " are expected; more may exist"
}

// Plural is true when the group holds more than one episode.
func (l LeftOutView) Plural() bool { return len(l.Episodes) > 1 }

// Words says what the group is for the "nothing to do" sentence.
func (l LeftOutView) Words() string {
	switch l.Gate {
	case "":
		return l.Reason
	case string(gates.Ledger):
		return l.Reason // "skipped (user: not canon)"
	default:
		return "held back by " + l.Gate + " (" + l.Reason + ")"
	}
}

// TitleView is one title of a series.
type TitleView struct {
	Title string `json:"title"`
	Kind  string `json:"kind"`
}

// ListEntryView is one list account's state of a series.
type ListEntryView struct {
	Instance string `json:"instance"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
}

// SeriesDetail is a series as GET /api/series/{id} shows it.
type SeriesDetail struct {
	SeriesView
	// Lists is what each list account says about the series; ListStatus and
	// Progress above are their merge.
	Lists   []ListEntryView `json:"lists"`
	Titles  []TitleView     `json:"titles"`
	Aliases []string        `json:"aliases"`
	Pins    []PinView       `json:"pins"`
	Groups  []string        `json:"groups"` // the series' own group priority, empty = the global list
	Grid    []EpisodeView   `json:"episode_grid"`
	Notes   []string        `json:"notes"`
	// Next says what happens next, as the series page says it.
	Next string `json:"next"`
	// Cause is what keeps the wanted episodes from downloading and what resolves it; null
	// when nothing does.
	Cause     *Cause `json:"cause"`
	Uncertain bool   `json:"episode_count_uncertain"`
	// MoreFrom is the first episode past the grid that may exist because the episode
	// count is unknown (0: none); ExpectedRanges are the expected episodes then. MCP
	// get_series shows them as an open range "N-" in left_out.
	MoreFrom       int    `json:"-"`
	ExpectedRanges string `json:"-"`
	// Gates is the series' gate configuration in force, GateOverrides its own overrides
	// ({} when it follows the global configuration).
	Gates         gates.Config `json:"gates"`
	GateOverrides gates.Patch  `json:"gate_overrides"`
	// Held groups the episodes the gates keep out by gate and reason.
	Held []HeldView `json:"held"`
	// Removed are the episodes the user deleted from the library; they are not downloaded
	// again unless requested (POST /api/series/{id}/redownload).
	Removed []RemovedView `json:"removed"`
	// LibraryProblems are removals the scan held back because they look like a missing mount.
	LibraryProblems []string `json:"library_problems"`
	// Kept are the episodes whose file is never upgraded; Upgrades the quality upgrades of
	// the series, newest first (§4.2.13).
	Kept     []int         `json:"kept"`
	Upgrades []UpgradeView `json:"upgrades"`
	// The Jellyfin show mapping: ShowSeason null is a movie, 0 Specials; ShowSource
	// is "", "auto" or "manual".
	ShowTitle    string `json:"show_title"`
	ShowSeason   *int   `json:"show_season"`
	ShowEpOffset int    `json:"show_ep_offset"`
	ShowSource   string `json:"show_source"`
	// The archive: when and where the series folder was moved to archive_root (null:
	// not archived), and why archiving was last skipped (only while archive_root is set).
	ArchivedAt  *time.Time `json:"archived_at"`
	ArchivePath *string    `json:"archive_path"`
	ArchiveNote string     `json:"archive_note"`
}

// ShowSeasonText names the season of the show mapping: "Season 02", "Specials", "Movie".
func (d SeriesDetail) ShowSeasonText() string {
	switch {
	case d.ShowSource == "" && d.ShowSeason == nil:
		return "not mapped yet"
	case d.ShowSeason == nil:
		return "Movie"
	case *d.ShowSeason == 0:
		return "Specials"
	}
	return fmt.Sprintf("Season %02d", *d.ShowSeason)
}

// RemovedView is an episode the user deleted from the library (ledger state acquired_removed).
type RemovedView struct {
	Episode int       `json:"episode"`
	Path    string    `json:"path,omitempty"`
	Reason  string    `json:"reason"`
	Since   time.Time `json:"since"`
}

// UpgradeView is one upgrade of the series' history.
type UpgradeView struct {
	Episode    int        `json:"episode"`
	Release    string     `json:"release"`
	OldPath    string     `json:"old_path"`
	OldQuality string     `json:"old_quality"`
	NewQuality string     `json:"new_quality"`
	Reason     string     `json:"reason"`
	State      string     `json:"state"`
	Note       string     `json:"note,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// HeldView is a group of episodes one gate keeps out for the same reason.
type HeldView struct {
	Gate     gates.Name `json:"gate"`
	Reason   string     `json:"reason"`
	Episodes []int      `json:"episodes"`
	Ranges   string     `json:"ranges"`
}

// HeldViews groups the gate exclusions of a result by gate and reason, in episode order.
func HeldViews(res wanted.Result) []HeldView {
	out := []HeldView{}
	at := map[string]int{}
	for _, e := range res.Gated() {
		k := string(e.Gate) + "\x00" + e.Detail
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, HeldView{Gate: e.Gate, Reason: e.Detail})
		}
		out[i].Episodes = append(out[i].Episodes, e.Episode)
	}
	for i := range out {
		out[i].Ranges = library.FormatRanges(out[i].Episodes)
	}
	return out
}

// SeriesPatch holds the fields a PATCH may change; absent fields stay as they are.
type SeriesPatch struct {
	Monitored    *bool   `json:"monitored"`
	FolderPath   *string `json:"folder_path"` // library-relative; "" clears the mapping
	FolderLocked *bool   `json:"folder_locked"`
	// Download is the simple per-series choice: follow, all_missing, new_only or nothing.
	Download *string   `json:"download"`
	Policy   *string   `json:"policy"` // all_missing or after_progress; "" follows the global gates
	Groups   *[]string `json:"groups"` // the series' group priority; [] follows the global list
	// Gates is a merge patch over the series' own gate overrides; null clears them.
	Gates RawPatch `json:"gates"`
}

// RawPatch is a JSON body field holding a merge patch; it tells "absent" from null.
type RawPatch struct {
	// Set says whether the field was in the body.
	Set bool
	raw json.RawMessage
}

// UnmarshalJSON keeps the field's JSON as it is.
func (p *RawPatch) UnmarshalJSON(b []byte) error {
	p.Set, p.raw = true, append(json.RawMessage(nil), b...)
	return nil
}

// Parse reads the patch; null is reported by null = true. field names it in an error.
func (p RawPatch) Parse(field string) (gates.Patch, bool, error) {
	patch, null, err := ParsePatchJSON(p.raw)
	if err != nil {
		return nil, false, badRequest("%s: %v", field, err)
	}
	return patch, null, nil
}

// ListSeries is GET /api/series.
func (a *API) ListSeries(w http.ResponseWriter, r *http.Request) error {
	out, err := a.Backend.SeriesList(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// GetSeries is GET /api/series/{id}; the act routes on a series answer with it too.
func (a *API) GetSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	d, err := a.Backend.SeriesDetail(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "series not found"}
	}
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, d)
	return nil
}

// PatchSeries is PATCH /api/series/{id}.
func (a *API) PatchSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	var p SeriesPatch
	if err := Decode(r, &p); err != nil {
		return err
	}
	if err := a.Backend.PatchSeries(r.Context(), id, p); err != nil {
		return err
	}
	return a.GetSeries(w, r)
}
