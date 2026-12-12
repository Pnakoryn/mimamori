// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"time"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// restAPI returns the /api handlers (internal/web/api) over s. It reads s.o and s.log when
// it is built; a zero Server is enough to take the handlers as method values.
func (s *Server) restAPI() *api.API {
	d := api.Deps{
		Version:       s.o.Version,
		Store:         s.o.Store,
		Log:           s.log,
		Now:           func() time.Time { return s.now() },
		Base:          s.o.Config,
		Config:        s.effective,
		Wanted:        s.calculator,
		Client:        s.o.Client,
		Manual:        s.o.Manual,
		Syncer:        s.o.Syncer,
		Next:          s.o.Next,
		Doctor:        s.runDoctor,
		Restart:       s.o.Restart,
		StoredListen:  s.o.StoredListen,
		GenerateToken: GenerateToken,
		Ops:           openAPIOps,
		Backend:       restBackend{s},
	}
	if s.o.Runner != nil {
		d.Runner = s.o.Runner
	}
	return api.New(d)
}

// runDoctor runs the setup checks of GET /api/doctor (uncached, unlike the dashboard's).
func (s *Server) runDoctor(ctx context.Context) *doctor.Report {
	if s.o.Doctor != nil {
		return s.o.Doctor(ctx)
	}
	return doctor.Run(ctx, doctor.Options{Config: s.o.Config, Store: s.o.Store, AniListURL: s.o.AniListURL, HTTP: s.o.HTTP})
}

// restBackend is the api.Backend of a Server.
type restBackend struct{ s *Server }

var _ api.Backend = restBackend{}

func (b restBackend) Setup(ctx context.Context) (setup.Status, error) { return b.s.setupStatus(ctx) }

func (b restBackend) StartRun(ctx context.Context, kind orchestrator.Kind, dryRun bool) (bool, error) {
	return b.s.startBackground(ctx, kind, dryRun)
}

func (b restBackend) Calendar(ctx context.Context, from, to time.Time) ([]ledger.CalendarItem, error) {
	entries, _, err := b.s.calendarEntries(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]ledger.CalendarItem, 0, len(entries))
	for _, e := range entries {
		out = append(out, ledger.CalendarItem{Date: e.At.Format(time.DateOnly), At: e.At, SeriesID: e.SeriesID, Series: e.Title,
			Episode: e.Episode, State: e.State, Source: e.Basis})
	}
	return out, nil
}

// --- series ---

func (b restBackend) SeriesList(ctx context.Context) ([]api.SeriesView, error) {
	out, _, err := b.s.seriesList(ctx)
	return out, err
}

func (b restBackend) SeriesDetail(ctx context.Context, id int64) (*api.SeriesDetail, error) {
	return b.s.seriesDetail(request(ctx), id)
}

func (b restBackend) PatchSeries(ctx context.Context, id int64, p api.SeriesPatch) error {
	return b.s.patchSeries(ctx, id, p)
}

func (b restBackend) Ignore(ctx context.Context, action string, id int64, sel api.Selector) error {
	_, err := b.s.ignoreOne(ctx, action, id, sel)
	return err
}

func (b restBackend) IgnoreBulk(ctx context.Context, action string, body api.BulkBody) (*api.BulkResult, error) {
	return b.s.ignoreBulk(ctx, action, body)
}

func (b restBackend) UnmappedFolders(ctx context.Context, all []api.SeriesView) ([]string, error) {
	rows, err := b.s.unmappedFolders(ctx, all)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, f := range rows {
		out = append(out, f.Path)
	}
	return out, nil
}

func (b restBackend) Conflicts(ctx context.Context, status store.ConflictStatus) ([]api.ConflictView, error) {
	return b.s.conflictViews(ctx, status)
}

func (b restBackend) Detach(ctx context.Context, id int64, ns, ext string) error {
	return b.s.detach(ctx, id, ns, ext)
}

func (b restBackend) Merge(ctx context.Context, into, from int64) error {
	return b.s.merge(ctx, into, from)
}

func (b restBackend) Follow(ctx context.Context, in api.FollowInput) (*api.FollowBody, error) {
	return b.s.followSeries(ctx, in)
}

func (b restBackend) Unfollow(ctx context.Context, id int64, in api.UnfollowInput) (*api.UnfollowBody, error) {
	return b.s.unfollowSeries(ctx, id, in)
}

func (b restBackend) Instances(ctx context.Context) []provider.Instance { return b.s.instances(ctx) }

func (b restBackend) Plan(ctx context.Context, owner, queueBy string, id int64, in api.PlanInput) (*manual.PlanBody, error) {
	return b.s.planDownload(ctx, owner, queueBy, id, in)
}

func (b restBackend) Grab(ctx context.Context, owner, queueBy string, in api.GrabInput) (*manual.GrabBody, error) {
	return b.s.grabPreview(ctx, owner, queueBy, in)
}

// --- settings ---

func (b restBackend) SetMode(ctx context.Context, mode string) error { return b.s.setMode(ctx, mode) }

func (b restBackend) ApplyDownloads(ctx context.Context, preset, perDay string) error {
	return b.s.applyDownloads(ctx, preset, perDay)
}

func (b restBackend) CountFor(ctx context.Context, cfg gates.Config) (episodes, series int, err error) {
	n, err := b.s.countFor(ctx, cfg)
	return n.Episodes, n.Series, err
}

func (b restBackend) ApplyQualityPreset(ctx context.Context, p rules.Preset, confirm bool) (bool, error) {
	return b.s.applyQualityPreset(ctx, p, confirm)
}

func (b restBackend) SetMedia(ctx context.Context, series int64, p rules.MediaPrefs) error {
	return b.s.setMedia(ctx, series, p)
}

// --- credentials ---

func (b restBackend) CredentialStatuses(ctx context.Context) ([]secrets.CredentialStatus, error) {
	return b.s.statuses(ctx)
}

func (b restBackend) CredentialStatus(ctx context.Context, key string) (secrets.CredentialStatus, error) {
	return b.s.statusOf(ctx, key)
}

func (b restBackend) Connection(ctx context.Context) api.Connection { return b.s.connection(ctx) }

func (b restBackend) SaveConnection(ctx context.Context, url, user, clientID *string) error {
	return b.s.saveConnection(ctx, url, user, clientID)
}

func (b restBackend) SetSecret(ctx context.Context, key, value string) error {
	return b.s.setSecret(ctx, key, value)
}

func (b restBackend) ClearSecret(ctx context.Context, key string) error {
	return b.s.clearSecret(ctx, key)
}

func (b restBackend) TestCredentials(ctx context.Context, group string) (*doctor.Report, error) {
	return b.s.testCredentials(ctx, group)
}
