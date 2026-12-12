// SPDX-License-Identifier: GPL-3.0-or-later

package api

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
)

// Backend is what internal/web answers for the handlers: the operations and views the UI
// and the MCP tools use too, so every way in applies the same rules. A mistake the caller
// can correct is a *route.HTTPError; store.ErrNotFound is a 404.
type Backend interface {
	// Setup says whether the instance is set up.
	Setup(ctx context.Context) (setup.Status, error)
	// StartRun starts a run of kind in the background and says whether it is a dry run.
	StartRun(ctx context.Context, kind orchestrator.Kind, dryRun bool) (dry bool, err error)
	// Calendar lists the episodes of the monitored series between from and to.
	Calendar(ctx context.Context, from, to time.Time) ([]ledger.CalendarItem, error)

	// --- series ---

	SeriesList(ctx context.Context) ([]SeriesView, error)
	SeriesDetail(ctx context.Context, id int64) (*SeriesDetail, error)
	// PatchSeries checks every field p sets, then changes them.
	PatchSeries(ctx context.Context, id int64, p SeriesPatch) error
	// Ignore applies a skip, block or redownload to the episodes sel names.
	Ignore(ctx context.Context, action string, id int64, sel Selector) error
	// IgnoreBulk applies an action to whole series once it is confirmed.
	IgnoreBulk(ctx context.Context, action string, b BulkBody) (*BulkResult, error)
	// UnmappedFolders are the library folders no series maps to, relative to library_root;
	// never nil.
	UnmappedFolders(ctx context.Context, all []SeriesView) ([]string, error)
	Conflicts(ctx context.Context, status store.ConflictStatus) ([]ConflictView, error)
	// Detach removes the external ID ns:ext from series id and keeps it off.
	Detach(ctx context.Context, id int64, ns, ext string) error
	// Merge merges series from into into.
	Merge(ctx context.Context, into, from int64) error
	Follow(ctx context.Context, in FollowInput) (*FollowBody, error)
	Unfollow(ctx context.Context, id int64, in UnfollowInput) (*UnfollowBody, error)
	Instances(ctx context.Context) []provider.Instance
	Plan(ctx context.Context, owner, queueBy string, id int64, in PlanInput) (*manual.PlanBody, error)
	Grab(ctx context.Context, owner, queueBy string, in GrabInput) (*manual.GrabBody, error)

	// --- settings ---

	SetMode(ctx context.Context, mode string) error
	// ApplyDownloads stores a download preset and the per-day limit ("": unchanged).
	ApplyDownloads(ctx context.Context, preset, perDay string) error
	// CountFor counts what the library would look for under cfg.
	CountFor(ctx context.Context, cfg gates.Config) (episodes, series int, err error)
	ApplyQualityPreset(ctx context.Context, p rules.Preset, confirm bool) (needsConfirm bool, err error)
	// SetMedia stores the language and format preferences of a series (0: the global ones).
	SetMedia(ctx context.Context, series int64, p rules.MediaPrefs) error

	// --- credentials ---

	CredentialStatuses(ctx context.Context) ([]secrets.CredentialStatus, error)
	CredentialStatus(ctx context.Context, key string) (secrets.CredentialStatus, error)
	Connection(ctx context.Context) Connection
	SaveConnection(ctx context.Context, url, user, clientID *string) error
	SetSecret(ctx context.Context, key, value string) error
	ClearSecret(ctx context.Context, key string) error
	TestCredentials(ctx context.Context, group string) (*doctor.Report, error)
}
