// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
)

// Backend is what internal/web answers for the tools: the operations and views the UI and
// the API use too, so the tools apply the same rules. A mistake the caller can correct is a
// *route.HTTPError, whose message the agent reads; the errors of the domain packages are
// mapped to those as the API maps them.
type Backend interface {
	// --- read ---

	Setup(ctx context.Context) (setup.Status, error)
	// Running says whether a check is running; false without a pipeline.
	Running() bool
	Doctor(ctx context.Context) *doctor.Report
	FollowState(ctx context.Context) (can bool, reason string, err error)
	// Approvals expires what is overdue and lists the queue entries in the statuses of
	// status: pending (also ""), approved, rejected, expired, all or a comma-separated list.
	Approvals(ctx context.Context, status string) ([]Approval, error)
	// Attention is what needs the owner besides approvals: series, unmapped folders and ID
	// conflicts, in that order, each only when there is one.
	Attention(ctx context.Context) ([]Attention, error)
	// Unmapped are the library folders no series is mapped to, as the UI lists them.
	Unmapped(ctx context.Context) ([]UnmappedFolder, error)
	// Unidentified are the names of recent releases that matched no series, the best guess
	// first, as the UI lists them.
	Unidentified(ctx context.Context) ([]UnidentifiedName, error)
	SearchCatalog(ctx context.Context, q string) ([]follow.CatalogResult, error)
	Series(ctx context.Context, id int64) (*Series, error)
	Wanted(ctx context.Context, seriesID int64) ([]wanted.Item, error)
	// SeriesTitles are the display titles of all series by ID.
	SeriesTitles(ctx context.Context) (map[int64]string, error)
	// Progress is the percentage of the unfinished torrents by lower-case info hash, for
	// those the download client reports progress of.
	Progress(ctx context.Context) map[string]int
	Calendar(ctx context.Context, from, to string) ([]ledger.CalendarItem, error)
	Explain(ctx context.Context, seriesID int64, episode int, infohash string, limit int, cursor string) (*ledger.Explanation, error)
	GlobalGates(ctx context.Context) (gates.Config, error)
	Quality(ctx context.Context) (rules.Ranking, rules.Preset, error)
	Connections(ctx context.Context) ([]ConnectionCard, error)

	// --- act ---

	Follow(ctx context.Context, in follow.Request) (*follow.Followed, error)
	Unfollow(ctx context.Context, id int64, in follow.UnfollowRequest) (*follow.Unfollowed, error)
	// CompleteSeries marks a finished series COMPLETED on the AniList follow target with a
	// score in the account's format (0: none), audited as actor (watchdone.Complete).
	CompleteSeries(ctx context.Context, id int64, score float64, actor string) error
	// EditListEntry sets the status, progress and score of a series' entry on the AniList
	// follow target, audited as actor (watchdone.Save).
	EditListEntry(ctx context.Context, id int64, e watchdone.Edit, actor string) error
	SetSeriesChoice(ctx context.Context, id int64, choice string) error
	SearchReleases(ctx context.Context, id int64, query string) (*ReleaseSearch, error)
	Plan(ctx context.Context, owner, queueBy string, id int64, in PlanInput) (*manual.PlanBody, error)
	Grab(ctx context.Context, owner, queueBy string, in GrabInput) (*manual.GrabBody, error)
	// Decide expires what is overdue, then approves or rejects one entry.
	Decide(ctx context.Context, id int64, approve bool, actor string, mode approval.RejectMode) (*approval.Outcome, error)
	DecideAll(ctx context.Context, approve bool, actor string, mode approval.RejectMode) (*approval.Batch, error)
	Ignore(ctx context.Context, how string, id int64, sel Selector) (Ignored, error)
	// Fix carries out one fix of a wrong match and says in a sentence what happened.
	Fix(ctx context.Context, id int64, in Fix) (string, error)
	// RemoveDownload removes a download that has not completed from the download client,
	// with the data it downloaded so far, and marks it removed (POST /api/downloads/{id}/remove).
	// It returns the series of the download, nil without one.
	RemoveDownload(ctx context.Context, id int64) (seriesID *int64, err error)
	// RunCheck starts a check; started is false when one is running already.
	RunCheck(ctx context.Context, dryRun bool) (started, dry bool, err error)

	// ApplyLayout carries out moves of layout.Plan with the download client, so seeding
	// torrents are moved by the client. It returns the files moved and the moves skipped.
	ApplyLayout(ctx context.Context, moves []layout.Move) (done int, skipped []layout.Move, err error)

	// AddLibrary stores a show as a library-only series.
	AddLibrary(ctx context.Context, anilistID int64) (*follow.AddedLibrary, error)
	// RunScan starts a library scan only; started is false when a run is running already.
	RunScan(ctx context.Context, dryRun bool) (started, dry bool, err error)

	// --- admin ---

	ChangeDownloadPreset(ctx context.Context, preset string, perDay *int) (settings.DownloadPresetResult, error)
	ApplyQualityPreset(ctx context.Context, p rules.Preset, confirm bool) (needsConfirm bool, err error)
	ApplyLanguage(ctx context.Context, l rules.Language, hardsub rules.Policy) error
	ChangeMode(ctx context.Context, mode string, confirm bool) (settings.ModeResult, error)
	CredentialStatuses(ctx context.Context) ([]secrets.CredentialStatus, error)
	CredentialStatus(ctx context.Context, key string) (secrets.CredentialStatus, error)
	SetSecret(ctx context.Context, key, value string) error
	ClearSecret(ctx context.Context, key string) error
	TestCredentials(ctx context.Context, group string) (*doctor.Report, error)
	// Connection is the plain connection settings of qbittorrent and anilist.
	Connection(ctx context.Context) Connection
	SaveConnection(ctx context.Context, url, user, clientID *string) error
	// Groups are the built-in connection groups, which can always be tested.
	Groups() []Group
	// Testable says whether the configured integration of group has checks.
	Testable(ctx context.Context, group string) bool
	Instances(ctx context.Context) []provider.Instance
	GroupInstance(ctx context.Context, group string) (provider.Instance, bool)
	// AddMenu are the integrations that can be added: the types that are not configured, and
	// one more instance of those that may have several.
	AddMenu(ctx context.Context) []AddItem
	// IntegrationFields are the declared fields of a configured instance; false when its
	// settings are not set through the generic form.
	IntegrationFields(inst provider.Instance) ([]provider.Field, bool)
	// SaveIntegration stores an integration through the generic form's save: an add of
	// kind and typ when group is empty, else an edit of the configured integration group. vals
	// are the name and the declared fields as the form sends them. It returns the group; a
	// refused value is a route.BadRequest naming the field.
	SaveIntegration(ctx context.Context, kind provider.Kind, typ, group string, vals map[string][]string) (string, error)
	// SetFollowTarget sets the list account follow_series writes to and returns it.
	SetFollowTarget(ctx context.Context, account string) (string, error)
}

// Approval is a queue entry.
type Approval struct {
	ID          int64
	SeriesID    int64
	SeriesTitle string
	Release     string
	Group       string
	Size        int64
	Episodes    []int
	// ReleaseEpisodes is all the release holds when that is more than Episodes.
	ReleaseEpisodes string
	Reasons         []string
	Status          string
	CreatedAt       time.Time
	ExpiresAt       time.Time
}

// Series is a series as get_series reads it.
type Series struct {
	ID           int64
	Title        string // the display title
	TitleEnglish string
	Format       string
	AiringStatus string
	Episodes     *int
	NextAiringEp *int
	NextAiringAt *time.Time
	Monitored    bool
	// Download is the series' download choice (gates.SeriesChoiceOf).
	Download string
	// Grid is the state of each episode.
	Grid []Cell
	Held []wanted.Held
	// Lists is what each list account says.
	Lists     []ListEntry
	Attention []string
	// Next says what happens next, as the series page says it, but without the name of the
	// locked group (LockedOut) or the file in the way of a refused download (InTheWay).
	Next      string
	LockedOut string
	InTheWay  string
	// MoreFrom is the first episode past the grid that may exist because the episode
	// count is unknown (0: none); ExpectedRanges are the expected episodes then.
	MoreFrom       int
	ExpectedRanges string
}

// Cell is one episode of the grid.
type Cell struct {
	Episode int
	State   string
	// Why and Reason say why a missing episode is not wanted; empty for wanted ones.
	Why, Reason string
	// Gate is the gate that holds the episode back, if any.
	Gate string
}

// ListEntry is a list account's entry of a series.
type ListEntry struct {
	Account  string
	Status   string
	Progress int
}

// ConnectionCard is a card of the Connections page.
type ConnectionCard struct {
	Group, Title string
	Kind         provider.Kind
	KindLabel    string
	Status       string
	// Missing are the required credentials that are not set.
	Missing  []string
	Writable bool
}

// ReleaseSearch is a search of the sources, judged like the planner.
type ReleaseSearch struct {
	SeriesID    int64
	SeriesTitle string
	Hits        []Hit
	Errors      []string
}

// Hit is one release of a search.
type Hit struct {
	InfoHash   string
	Title      string
	Group      string
	Resolution int
	Size       int64
	Seeders    int
	Episodes   []int
	Verdict    string
	Reasons    []string
	Grabbable  bool
	Have       []int
}

// PlanInput is what plan_download asks for.
type PlanInput struct {
	Episodes []int
	Range    string
	InfoHash string
}

// GrabInput is what grab asks for.
type GrabInput struct {
	PreviewID string
	Confirm   bool
	Only      []string
}

// Selector names episodes: a list, a range, and the reason of the change.
type Selector struct {
	Episodes []int
	Range    string
	Reason   string
	// Replace replaces episodes on disk with another release (redownload only).
	Replace bool
}

// Ignored is the effect of an ignore.
type Ignored struct {
	SeriesID int64
	Title    string
	Count    int
	Ranges   string
	// Replaced are the episodes on disk that will be replaced, as ranges.
	Replaced string
	// Notes say what else the action did, such as a replacement it cancelled.
	Notes []string
	// Problems are what went wrong cleaning up a cancelled replacement; they name downloads
	// by title, so they stay out of the text.
	Problems []string
}

// Fix is one fix of a wrong match.
type Fix struct {
	Problem string
	Folder  string
	Clear   bool
	Title   string
	PinKind string
	Key     string
	Other   int64
}

// Connection is the plain connection settings.
type Connection struct {
	QBitURL, QBitUsername, AniListClientID string
}

// Group is a built-in connection group.
type Group struct {
	Key, Title string
}

// AddItem is an integration that can be added.
type AddItem struct {
	Kind              provider.Kind
	Type, Title, Note string
	// Form: add_connection adds it (the generic form); otherwise it is added on its Settings
	// page, Page (PageTitle).
	Form            bool
	Fields          []provider.Field
	Page, PageTitle string
}

// Attention is something that needs the owner.
type Attention struct {
	Kind    string `json:"kind"`
	Count   int    `json:"count"`
	Example string `json:"example"`
}

// UnmappedFolder is a library folder no series is mapped to.
type UnmappedFolder struct {
	Path       string
	Confidence float64
	Notes      string
	// Suggestion is a series ID, 0 for none.
	Suggestion int64
	Candidates []int64
}

// UnidentifiedName is the show name of recent releases that matched no series.
type UnidentifiedName struct {
	// Name, Season and Part are what the release names say; Season and Part are 0 when they
	// say nothing.
	Name         string
	Season, Part int
	// Count is how many releases use the name; Releases are the newest of them.
	Count    int
	Releases []UnidentifiedRelease
	// Candidates are the closest known shows, best first. Notes say why the best one was not
	// taken.
	Candidates []UnidentifiedCandidate
	Notes      []string
}

// UnidentifiedRelease is one release of an UnidentifiedName.
type UnidentifiedRelease struct {
	InfoHash string `json:"infohash"`
	Title    string `json:"title"`
}

// UnidentifiedCandidate is a known show whose titles resemble an UnidentifiedName.
type UnidentifiedCandidate struct {
	SeriesID   int64   `json:"series_id"`
	Title      string  `json:"title"`
	Confidence float64 `json:"confidence"`
}
