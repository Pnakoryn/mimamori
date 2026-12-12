// SPDX-License-Identifier: GPL-3.0-or-later

// Package animelist defines list providers: the services where a user keeps their anime
// list (AniList, MyAnimeList, Kitsu). A list provider says what the user watches, plans
// and has seen; titles and episode data come from metadata providers (internal/metadata),
// although a list may hand them out with its entries (the Media capability). animelisttest
// is the contract suite; docs/adr/0002-provider-adapters.md explains the model.
package animelist

import (
	"context"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// APIVersion is the version of the Provider interface (and of Entry). It changes when a
// method or the meaning of a field changes incompatibly; new optional interfaces,
// capabilities and fields that may stay zero keep it.
const APIVersion = 1

// Status is a list status. The vocabulary is AniList's, which is what the catalog and the
// configuration (`statuses`) use; adapters map their own onto it (MyAnimeList "watching" is
// StatusCurrent, "on_hold" StatusPaused, a rewatch StatusRepeating).
type Status string

// List statuses.
const (
	StatusCurrent   Status = "CURRENT"
	StatusPlanning  Status = "PLANNING"
	StatusCompleted Status = "COMPLETED"
	StatusDropped   Status = "DROPPED"
	StatusPaused    Status = "PAUSED"
	StatusRepeating Status = "REPEATING"
)

// Statuses lists every status.
var Statuses = []Status{StatusCurrent, StatusPlanning, StatusCompleted, StatusDropped, StatusPaused, StatusRepeating}

// Entry is one anime on the user's list.
type Entry struct {
	// ID is the entry's ID in the provider's namespace.
	ID provider.ExternalID
	// IDs are every ID the provider knows for the entry, ID included.
	IDs      provider.IDs
	Status   Status
	Progress int // episodes watched, in the provider's numbering of the entry
	// UpdatedAt is when the user last changed the entry; zero when unknown.
	UpdatedAt time.Time
	// Media is the entry's metadata when the provider returns it with the list (the Media
	// capability), so the catalog needs no extra lookups; nil otherwise.
	Media *metadata.Media
}

// Account is the user the credentials belong to.
type Account struct {
	ID   string
	Name string
	// Expires is when the credentials stop working (a token's expiry); zero when unknown.
	Expires time.Time
	// ScoreFormat is AniList's ScoreFormat enum value of the account; empty for other providers.
	ScoreFormat string
}

// Capabilities says what a list provider offers.
type Capabilities struct {
	// Media: entries carry Media.
	Media bool `json:"media"`
	// WriteProgress: the provider implements ProgressWriter.
	WriteProgress bool `json:"write_progress"`
	// WriteList: the provider implements ListWriter.
	WriteList bool `json:"write_list"`
}

// Provider reads one account's list.
//
// The contract (checked by animelisttest):
//   - Name is the instance name; Namespace is the namespace of Entry.ID.
//   - Viewer returns the account the credentials belong to, or an error matching
//     provider.ErrUnauthorized when they are missing or rejected.
//   - List returns every entry with one of the statuses (all statuses when none are
//     given), each entry once, fetched completely or not at all: a failure part-way is an
//     error, never a shorter list (the sync would unmonitor the missing series).
//   - Entries have an ID of the provider's namespace, contained in IDs, a known status and
//     a progress ≥ 0; with the Media capability a Media that passes Media.Check and
//     shares the entry's ID.
//   - A cancelled ctx ends a call; the provider keeps its rate limits itself and is safe
//     for concurrent use; errors and the formatted provider never contain a credential.
type Provider interface {
	Name() string
	Namespace() provider.Namespace
	Capabilities() Capabilities
	Viewer(ctx context.Context) (Account, error)
	List(ctx context.Context, statuses []Status) ([]Entry, error)
}

// ProgressWriter is implemented by providers with the WriteProgress capability. It sets the
// progress (and status) of an entry already on the list; afterwards List shows it.
type ProgressWriter interface {
	SetProgress(ctx context.Context, id provider.ExternalID, progress int, status Status) error
}

// ListWriter is implemented by providers with the WriteList capability: it adds, changes and
// removes entries of the account's list. Afterwards List shows the change. A provider with
// WriteList implements ProgressWriter too.
//
// The contract (checked by animelisttest): an ID of another namespace, or an anime the
// service does not know, is an error matching provider.ErrNotFound; rejected credentials
// match provider.ErrUnauthorized.
type ListWriter interface {
	// SaveEntry adds the anime to the list, or updates its entry: the status, and the progress
	// when it is not nil (a new entry starts at 0). It returns the entry as the list now has
	// it.
	SaveEntry(ctx context.Context, id provider.ExternalID, u EntryUpdate) (Entry, error)
	// DeleteEntry removes the anime from the list; no entry is not an error.
	DeleteEntry(ctx context.Context, id provider.ExternalID) error
}

// EntryUpdate is what SaveEntry writes.
type EntryUpdate struct {
	Status   Status // required
	Progress *int   // nil keeps it
	// Score is in the account's score format; nil keeps it, 0 clears it.
	Score *float64
	// StartedAt and CompletedAt: only the date part (local time) is sent; nil keeps them.
	StartedAt, CompletedAt *time.Time
}

// AniListOnly names the first of Score, StartedAt and CompletedAt that is set, or "" when
// none is. Providers that cannot write them return an error naming it rather than dropping
// the field.
func (u EntryUpdate) AniListOnly() string {
	switch {
	case u.Score != nil:
		return "score"
	case u.StartedAt != nil:
		return "start date"
	case u.CompletedAt != nil:
		return "finish date"
	}
	return ""
}

// Writer returns the provider's ListWriter when it has the WriteList capability; ok is false
// otherwise, also for a provider that implements the interface without declaring it.
func Writer(p Provider) (w ListWriter, ok bool) {
	w, ok = p.(ListWriter)
	return w, ok && p.Capabilities().WriteList
}

// Registry holds the list adapters.
type Registry = provider.Registry[Provider]

// Adapter is a registered list adapter.
type Adapter = provider.Adapter[Provider]

// NewRegistry returns an empty list registry.
func NewRegistry() *Registry { return provider.NewRegistry[Provider](provider.KindList, APIVersion) }
