// SPDX-License-Identifier: GPL-3.0-or-later

// Package manual is the manual search and grab of the series page (docs/DESIGN.md §4.2.11).
//
// A search asks every enabled source for the series' titles, aliases and extra queries and
// judges the answers with the recognition engine and the rules as the planner would. It is
// outside the pipeline: it neither takes the run lock nor spends the planner's query budget
// (it has its own cap per search), and the sources' rate limiters space its requests like
// the planner's. The releases found are kept for a while so that the page can be shown
// again, a pin can re-judge them, and a grab can find the release it was asked for.
//
// A grab goes through the dispatcher like any download: tagged in the client, recorded in
// the downloads table, the episodes in the ledger, a run row ("manual") with the decision
// and its reasons. The user's choice is the approval, so in mode approve it is added at once;
// in a dry run it only reports what would happen.
package manual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// KindRun is the kind of the run row a grab leaves in the history.
const KindRun = "manual"

// storedTTL is how long the releases of a search are kept.
const storedTTL = time.Hour

// Errors of the service.
var (
	// ErrNotFound: the series is not in the catalog.
	ErrNotFound = planner.ErrSeriesNotFound
	// ErrNoSearch: there is no recent search holding the release; search again.
	ErrNoSearch = errors.New("manual: no recent search holds this release; search again")
	// ErrNotGrabbable: the release is not identified as the series or its episodes are unknown.
	ErrNotGrabbable = errors.New("manual: the release is not identified as this series, or its episodes are unknown; pin it to the series first")
	// ErrNeedsConfirm: the release covers episodes the user skipped or blocked.
	ErrNeedsConfirm = errors.New("confirmation required: the release covers episodes you skipped or blocked")
	// ErrModeChanged: the mode changed since the preview (GrabOptions.Mode); plan again.
	ErrModeChanged = errors.New("the mode changed since the preview; plan again")
	// ErrLowSpace: free space is below min_free_space, so nothing is added (docs/DESIGN.md §4.2.10).
	ErrLowSpace = errors.New("manual: free space is below min_free_space; downloads are paused until it recovers")
	// ErrNoSource: no source is configured.
	ErrNoSource = errors.New("manual: no release source configured")
	// ErrNothingToRetry: the series' last download was not refused by the built-in client.
	ErrNothingToRetry = errors.New("manual: the last download of this series was not refused; nothing to try again")
	// ErrNoClient: there is no download client to hand the release to.
	ErrNoClient = errors.New("manual: no download client configured")
)

// Service searches and grabs. It is safe for concurrent use; searches are serialised so two
// clicks do not double the load on the sources.
type Service struct {
	Store *store.Store
	// Source is the primary source, Fallback the second one (nil: none). Both are the very
	// objects the planner uses, so their rate limits are shared.
	Source   source.Source
	Fallback source.Source
	// Indexers are the searching sources of the `[[sources]]` tables (Torznab), searched too.
	Indexers []source.Source
	// Relations redirects episode numbers (anime-relations); nil uses the embedded snapshot.
	Relations recognition.Redirector
	// Client is the download client or a client.Provider; nil: grabbing fails with ErrNoClient.
	Client client.DownloadClient
	// Config returns the effective configuration (the file with the settings stored through
	// the UI): rules, mode, folder and client options come from it.
	Config func(ctx context.Context) *config.Config
	// Rescan is passed to the dispatcher (optional).
	Rescan dispatch.Rescanner
	Log    *slog.Logger
	Now    func() time.Time

	mu sync.Mutex
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func cacheKey(seriesID int64) string { return fmt.Sprintf("manual:search:%d", seriesID) }

// Engine builds a fresh recognition engine over the catalog, so aliases and pins changed a
// moment ago apply.
func (s *Service) Engine(ctx context.Context) (*recognition.Engine, error) {
	eng := recognition.NewEngine(recognition.Options{Relations: s.Relations})
	if err := (&recognition.Editor{Store: s.Store, Engine: eng}).Reload(ctx); err != nil {
		return nil, err
	}
	return eng, nil
}

// planner builds a planner for one series' search or judgement: a fresh recognition engine
// and rules engine, so aliases, pins and rules changed a moment ago apply.
func (s *Service) planner(ctx context.Context) (*planner.Planner, *config.Config, error) {
	if s.Source == nil {
		return nil, nil, ErrNoSource
	}
	cfg := s.Config(ctx)
	eng, err := s.Engine(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := rules.Seed(ctx, s.Store, cfg.Preferences); err != nil {
		return nil, nil, err
	}
	re, err := rules.Load(ctx, s.Store, cfg.Preferences)
	if err != nil {
		return nil, nil, err
	}
	opts := planner.OptionsFrom(cfg)
	opts.Now = s.now
	if cfg.AnimeTosho.Enabled {
		opts.Fallback = s.Fallback
	}
	opts.Indexers = s.Indexers
	_, opts.SelectFiles = client.SelectorOf(s.Client)
	return planner.New(s.Store, s.Source, eng, re, opts), cfg, nil
}

// Search queries the sources for the series and keeps what they returned. text is an extra
// query to try first; empty uses the series' titles, aliases and extra queries only.
func (s *Service) Search(ctx context.Context, seriesID int64, text string) (*planner.ManualResult, error) {
	pl, _, err := s.planner(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	ss, err := pl.Search(ctx, seriesID, text)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(ss)
	if err != nil {
		return nil, err
	}
	if err := s.Store.CacheSet(ctx, cacheKey(seriesID), b, storedTTL); err != nil {
		return nil, err
	}
	s.log().Info("manual search", "series", seriesID, "queries", len(ss.Queries), "releases", len(ss.Releases))
	return pl.Judge(ctx, ss)
}

// Last returns the last search of the series, judged again with the current pins and rules;
// ErrNoSearch when there is none (or it is older than an hour).
func (s *Service) Last(ctx context.Context, seriesID int64) (*planner.ManualResult, error) {
	pl, _, err := s.planner(ctx)
	if err != nil {
		return nil, err
	}
	ss, err := s.stored(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	return pl.Judge(ctx, ss)
}

func (s *Service) stored(ctx context.Context, seriesID int64) (*planner.StoredSearch, error) {
	b, err := s.Store.CacheGet(ctx, cacheKey(seriesID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoSearch
	}
	if err != nil {
		return nil, err
	}
	var ss planner.StoredSearch
	if err := json.Unmarshal(b, &ss); err != nil {
		return nil, ErrNoSearch //nolint:nilerr // a garbled entry is as good as none
	}
	return &ss, nil
}

// Outcome is the result of a grab.
type Outcome struct {
	// Entry is what the dispatcher did (or, in a dry run, would do).
	Entry dispatch.Entry
	// Hit is the release as it was judged.
	Hit planner.Hit
	// RunID is the run row of the grab; zero in a dry run.
	RunID  int64
	DryRun bool
	// Requested are the episodes that were held back (skipped, blocked, removed, ...) and
	// became wanted again because the user grabbed them.
	Requested []int
}

// Grab adds the release of the series' last search with this info hash. The release must be
// identified as the series with known episodes (ErrNotGrabbable otherwise: pin it first); the
// rules' verdict does not matter, the user chose it. A release that covers skipped or blocked
// episodes needs confirm (ErrNeedsConfirm); those episodes, and removed ones, are asked for
// again with ledger.Request so the download is not at odds with the ledger.
func (s *Service) Grab(ctx context.Context, seriesID int64, infoHash string, confirm bool) (*Outcome, error) {
	return s.GrabWith(ctx, seriesID, infoHash, GrabOptions{Confirm: confirm})
}

// GrabOptions are the options of GrabWith.
type GrabOptions struct {
	// Confirm accepts a release that covers skipped or blocked episodes.
	Confirm bool
	// Queue is who asks when the grab is not approved by the asker yet (a token, ADR 0005
	// §5.1): in mode "approve" the release is queued for approval, created by Queue,
	// instead of being added. Empty: the asker's choice is the approval (a person). The
	// mode decides, so "auto" adds and a dry run only reports.
	Queue string
	// Mode is the mode the preview was made in. When it differs from the effective mode of
	// the config GrabWith reads, nothing is added or queued (ErrModeChanged). Empty: no
	// preview, no check.
	Mode string
	// Episodes are the episodes the grab is planned for (a preview's pick); the approval
	// and the download record those of the release among them. Empty: all it covers.
	Episodes []int
}

// modeChangedError is ErrModeChanged with the two modes.
type modeChangedError struct{ was, now string }

func (e *modeChangedError) Error() string {
	return fmt.Sprintf("the mode changed since the preview (was %s, now %s); plan again", e.was, e.now)
}

func (e *modeChangedError) Is(target error) bool { return target == ErrModeChanged }

// GrabWith is Grab with options.
func (s *Service) GrabWith(ctx context.Context, seriesID int64, infoHash string, o GrabOptions) (*Outcome, error) {
	confirm := o.Confirm
	pl, cfg, err := s.planner(ctx)
	if err != nil {
		return nil, err
	}
	if now := cfg.EffectiveMode(); o.Mode != "" && o.Mode != now {
		return nil, &modeChangedError{was: o.Mode, now: now}
	}
	ss, err := s.stored(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	infoHash = strings.ToLower(strings.TrimSpace(infoHash))
	res, err := pl.Judge(ctx, ss)
	if err != nil {
		return nil, err
	}
	var hit *planner.Hit
	for i := range res.Hits {
		if res.Hits[i].Release.InfoHash == infoHash {
			hit = &res.Hits[i]
		}
	}
	if hit == nil {
		return nil, ErrNoSearch
	}
	if !hit.Grabbable() {
		return nil, ErrNotGrabbable
	}
	if len(hit.Held) > 0 && !confirm {
		return nil, ErrNeedsConfirm
	}
	pick := planner.ManualPick(res.SeriesTitle, seriesID, hit)
	if planned := plannedOf(hit.Episodes, o.Episodes); len(planned) > 0 {
		pick.Episodes = planned
		if !cfg.DryRun() {
			if pick.Files, err = pl.SelectEpisodes(ctx, pick, hit.Episodes); err != nil {
				return nil, err
			}
		}
	}
	return s.grab(ctx, cfg, pick, o.Queue, &Outcome{Hit: *hit, DryRun: cfg.DryRun()})
}

// grab hands pick to the dispatcher in a run row of its own: queued for approval by queueBy in
// mode approve (queueBy "": added), only reported in a dry run.
func (s *Service) grab(ctx context.Context, cfg *config.Config, pick planner.Pick, queueBy string, out *Outcome) (*Outcome, error) {
	var err error
	infoHash := strings.ToLower(pick.Release.InfoHash)
	seriesID := pick.SeriesID
	opts := dispatch.OptionsFrom(cfg)
	opts.Queue, opts.Log, opts.Now = false, s.log(), s.now
	opts.Space = diskguard.New(cfg, s.Store, nil)
	if cfg.DryRun() {
		entry, err := dispatch.New(s.Store, nil, nil, opts).Grab(ctx, 0, pick)
		out.Entry = entry
		return out, err
	}
	if st := opts.Space.Status(); st.Low {
		return nil, fmt.Errorf("%w (%s)", ErrLowSpace, st.Reason())
	}
	queue := queueBy != "" && cfg.EffectiveMode() == config.ModeApprove
	var cl client.DownloadClient
	if !queue {
		if cl, err = s.client(ctx); err != nil {
			return nil, err
		}
	}
	now := s.now()
	if out.RunID, err = s.Store.StartRun(ctx, KindRun, false, now); err != nil {
		return nil, err
	}
	if err := s.Store.WithTx(ctx, func(tx *store.Tx) error {
		return tx.SaveDecisions(ctx, []store.Decision{{RunID: out.RunID, InfoHash: infoHash, SeriesID: &seriesID,
			Verdict: store.VerdictPicked, Reasons: pick.Reasons}})
	}); err != nil {
		return nil, s.finish(ctx, out.RunID, nil, err)
	}
	d := dispatch.New(s.Store, cl, s.Rescan, opts)
	var entry dispatch.Entry
	if queue {
		entry, err = d.GrabQueued(ctx, out.RunID, pick, queueBy)
	} else {
		entry, err = d.Grab(ctx, out.RunID, pick)
	}
	out.Entry = entry
	if err != nil {
		return nil, s.finish(ctx, out.RunID, &entry, err)
	}
	if entry.Action != dispatch.ActionSkipped && entry.Action != dispatch.ActionQueued {
		out.Requested, err = s.askAgain(ctx, seriesID, pick)
		if err != nil {
			return nil, s.finish(ctx, out.RunID, &entry, err)
		}
	}
	s.log().Info("manual grab", "series", seriesID, "title", pick.Release.Title, "action", entry.Action)
	return out, s.finish(ctx, out.RunID, &entry, nil)
}

// Retry starts the series' last download afresh after the built-in client refused it because a
// file was in its way: the grab path of a failed download (dispatch.Grab), which removes
// the refused entry and adds the release anew. While the file is still there nothing is added
// and the error is a *client.InTheWayError naming it; a release that the client refuses again
// at once (a .torrent) answers the same. ErrNothingToRetry: the last download was not refused.
// Scheduled runs never retry a refused download; this is the owner's.
func (s *Service) Retry(ctx context.Context, seriesID int64) (*Outcome, error) {
	rows, err := s.Store.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	var last *store.Download
	for i := range rows { // oldest first: the last one stays
		if rows[i].SeriesID != nil && *rows[i].SeriesID == seriesID {
			last = &rows[i]
		}
	}
	if last == nil || last.State != store.DownloadFailed {
		return nil, ErrNothingToRetry
	}
	path := client.FileInTheWay(last.Error)
	if path == "" {
		return nil, ErrNothingToRetry
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil, &client.InTheWayError{Path: path}
	}
	rel, err := s.Store.GetRelease(ctx, last.InfoHash)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	// Without the release on record the dispatcher adds a magnet of the info hash.
	pick := planner.Pick{SeriesID: seriesID, Episodes: slices.Clone(last.Episodes),
		Release: source.Release{InfoHash: last.InfoHash, Source: rel.Source, Title: rel.Title, Link: rel.Link},
		Reasons: []string{"tried again after the download client refused it: " + path + " was in its way"}}
	if last.EpFrom != nil && last.EpTo != nil {
		// The row's range stays; the episodes it was planned for too (all of them when it records none).
		pick.Batch, pick.Match.Episodes = true, &release.Episodes{First: float64(*last.EpFrom), Last: float64(*last.EpTo)}
		if len(pick.Episodes) == 0 {
			for ep := *last.EpFrom; ep <= *last.EpTo; ep++ {
				pick.Episodes = append(pick.Episodes, ep)
			}
		}
	}
	cfg := s.Config(ctx)
	return s.grab(ctx, cfg, pick, "", &Outcome{DryRun: cfg.DryRun(), Hit: planner.Hit{Release: pick.Release, Episodes: pick.Episodes}})
}

func (s *Service) client(ctx context.Context) (client.DownloadClient, error) {
	if s.Client == nil {
		return nil, ErrNoClient
	}
	if p, ok := s.Client.(client.Provider); ok {
		c, err := p.Current(ctx)
		if errors.Is(err, client.ErrNotConfigured) {
			return nil, fmt.Errorf("%w (%w)", ErrNoClient, err)
		}
		if err != nil {
			return nil, fmt.Errorf("download client: %w", err)
		}
		return c, nil
	}
	return s.Client, nil
}

// askAgain makes the grabbed episodes that the ledger holds back wanted again and lets the
// dispatcher's facts (the download just added) move them on to downloading.
func (s *Service) askAgain(ctx context.Context, seriesID int64, p planner.Pick) ([]int, error) {
	recs, err := ledger.Load(ctx, s.Store, seriesID)
	if err != nil {
		return nil, err
	}
	var held []int
	for _, e := range p.Episodes {
		if rec, ok := recs[seriesID][e]; ok && ledger.Excludes(rec.State) {
			held = append(held, e)
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	reason := "grabbed manually: " + p.Release.Title
	if _, err := ledger.Request(ctx, s.Store, seriesID, held, reason, s.now()); err != nil {
		return nil, fmt.Errorf("episode ledger: %w", err)
	}
	if _, err := ledger.Reconcile(ctx, s.Store, s.now()); err != nil {
		return nil, fmt.Errorf("episode ledger: %w", err)
	}
	return held, nil
}

// manualStats is the stats_json of a grab's run row, shaped like the pipeline's (steps first).
type manualStats struct {
	Steps    []manualStep `json:"steps"`
	Added    int          `json:"added"`
	Adopted  int          `json:"adopted"`
	Failed   int          `json:"dispatch_failed"`
	Errors   []string     `json:"errors,omitempty"`
	Releases int          `json:"releases_seen"`
}

type manualStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Error   string `json:"error,omitempty"`
}

// finish closes the run row of a grab and returns err (joined with a failure to close it).
func (s *Service) finish(ctx context.Context, runID int64, e *dispatch.Entry, err error) error {
	st := manualStats{Steps: []manualStep{{Name: "grab", Status: "ok"}}}
	msg := ""
	if e != nil {
		st.Steps[0].Summary = fmt.Sprintf("%s: %s", e.Action, e.Pick.Release.Title)
		st.Added, st.Adopted = b2i(e.Action == dispatch.ActionAdded), b2i(e.Action == dispatch.ActionAdopted)
	}
	if err != nil {
		msg = err.Error()
		st.Steps[0].Status, st.Steps[0].Error = "failed", msg
		st.Failed = 1
		st.Errors = []string{msg}
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if ferr := s.Store.FinishRun(fctx, runID, s.now(), st, msg); ferr != nil {
		return errors.Join(err, ferr)
	}
	return err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
