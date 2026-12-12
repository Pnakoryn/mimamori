// SPDX-License-Identifier: GPL-3.0-or-later

// Package metadata defines the lookup library: providers of titles, synonyms, episode
// counts, airing data and relations by ID (the AniList API, an offline anime database).
// Recognition and the wanted calculator read this data; which list the user keeps is a
// separate concern (internal/animelist), although one service can be both. metadatatest is
// the contract suite; docs/adr/0002-provider-adapters.md explains the model.
//
// The vocabulary (formats, airing statuses, relation types) is AniList's, which is what the
// catalog stores; adapters of other services map onto it.
package metadata

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// APIVersion is the version of the Provider interface (and of Media). It changes when a
// method or the meaning of a field changes incompatibly; new optional interfaces,
// capabilities and fields that may stay zero keep it.
const APIVersion = 1

// TitleKind says which title of an entry a Title is.
type TitleKind string

// Title kinds, matching the catalog's main titles and synonyms.
const (
	TitleRomaji  TitleKind = "romaji"
	TitleEnglish TitleKind = "english"
	TitleNative  TitleKind = "native"
	TitleSynonym TitleKind = "synonym"
)

// Title is one name of an entry.
type Title struct {
	Text string
	Kind TitleKind
}

// Format is the kind of release (AniList's MediaFormat).
type Format string

// Formats.
const (
	FormatTV      Format = "TV"
	FormatTVShort Format = "TV_SHORT"
	FormatMovie   Format = "MOVIE"
	FormatSpecial Format = "SPECIAL"
	FormatOVA     Format = "OVA"
	FormatONA     Format = "ONA"
	FormatMusic   Format = "MUSIC"
)

// Formats lists the valid formats; "" means unknown.
var Formats = []Format{FormatTV, FormatTVShort, FormatMovie, FormatSpecial, FormatOVA, FormatONA, FormatMusic}

// AiringStatus is AniList's MediaStatus.
type AiringStatus string

// Airing statuses.
const (
	StatusFinished       AiringStatus = "FINISHED"
	StatusReleasing      AiringStatus = "RELEASING"
	StatusNotYetReleased AiringStatus = "NOT_YET_RELEASED"
	StatusCancelled      AiringStatus = "CANCELLED"
	StatusHiatus         AiringStatus = "HIATUS"
)

// AiringStatuses lists the valid statuses; "" means unknown.
var AiringStatuses = []AiringStatus{StatusFinished, StatusReleasing, StatusNotYetReleased, StatusCancelled, StatusHiatus}

// RelationType is AniList's MediaRelation (SEQUEL, PREQUEL, PARENT, SIDE_STORY, ...). The
// sequel chain drives episode renumbering, so SEQUEL and PREQUEL must be right; other
// types are informational.
type RelationType string

// The relation types the core acts on.
const (
	RelationSequel  RelationType = "SEQUEL"
	RelationPrequel RelationType = "PREQUEL"
	RelationParent  RelationType = "PARENT"
)

// Relation links an entry to another one.
type Relation struct {
	Type   RelationType
	Target provider.ExternalID
}

// Airing is the next episode to air.
type Airing struct {
	Episode int
	At      time.Time
}

// Media is what a metadata provider knows about one entry (one season or cour; that is how
// every supported database numbers anime).
type Media struct {
	// ID is the entry's ID in the provider's namespace.
	ID provider.ExternalID
	// IDs are every ID the provider knows for the entry, ID included (AniList's idMal, an
	// offline database's cross references). They feed the cross-provider mapping.
	IDs provider.IDs
	// Titles has at least one title; main titles first, then synonyms.
	Titles []Title
	Format Format       // "" when unknown
	Status AiringStatus // "" when unknown
	// Episodes is the planned episode count, 0 when unknown (airing, cancelled).
	Episodes int
	// NextAiring is the next episode to air, nil when none is scheduled or unknown.
	NextAiring *Airing
	// Year is the season year, else the start year; 0 when unknown.
	Year      int
	Relations []Relation
	// Cover is the URL of the cover image, "" when the provider has none.
	Cover string
}

// Check reports what makes m unusable: no ID, IDs that do not contain ID, no title, an
// unknown format or status, negative counts.
func (m Media) Check() error {
	var errs []error
	if m.ID.Namespace == "" || m.ID.ID == "" {
		errs = append(errs, errors.New("no ID"))
	}
	if err := m.IDs.Check(); err != nil {
		errs = append(errs, err)
	}
	if id, ok := m.IDs.Get(m.ID.Namespace); !ok || id != m.ID.ID {
		errs = append(errs, fmt.Errorf("IDs %v do not contain the ID %s", m.IDs, m.ID))
	}
	if len(m.Titles) == 0 {
		errs = append(errs, errors.New("no title"))
	}
	for _, t := range m.Titles {
		if strings.TrimSpace(t.Text) == "" {
			errs = append(errs, fmt.Errorf("an empty %s title", t.Kind))
		}
		if !slices.Contains([]TitleKind{TitleRomaji, TitleEnglish, TitleNative, TitleSynonym}, t.Kind) {
			errs = append(errs, fmt.Errorf("title %q has kind %q", t.Text, t.Kind))
		}
	}
	if m.Format != "" && !slices.Contains(Formats, m.Format) {
		errs = append(errs, fmt.Errorf("unknown format %q", m.Format))
	}
	if m.Status != "" && !slices.Contains(AiringStatuses, m.Status) {
		errs = append(errs, fmt.Errorf("unknown airing status %q", m.Status))
	}
	if m.Episodes < 0 || m.Year < 0 {
		errs = append(errs, errors.New("negative episode count or year"))
	}
	if m.NextAiring != nil && (m.NextAiring.Episode <= 0 || m.NextAiring.At.IsZero()) {
		errs = append(errs, errors.New("incomplete next airing episode"))
	}
	for _, r := range m.Relations {
		if r.Type == "" || r.Target.Namespace == "" || r.Target.ID == "" {
			errs = append(errs, fmt.Errorf("incomplete relation %+v", r))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("media %s: %w", m.ID, err)
	}
	return nil
}

// Capabilities says what a metadata provider offers.
type Capabilities struct {
	// Search: the provider implements Searcher.
	Search bool `json:"search"`
	// Relations: Media.Relations are filled (at least SEQUEL/PREQUEL).
	Relations bool `json:"relations"`
	// Airing: Media.NextAiring is filled for airing entries.
	Airing bool `json:"airing"`
	// Synonyms: Media.Titles includes synonyms, not only the main titles.
	Synonyms bool `json:"synonyms"`
	// Namespaces are the namespaces Lookup resolves; the provider's own comes first. An
	// offline database that maps AniList, MAL and Kitsu IDs lists all three.
	Namespaces []provider.Namespace `json:"namespaces"`
}

// Provider looks entries up by ID.
//
// The contract (checked by metadatatest):
//   - Name is the instance name; Namespace is the namespace of Media.ID.
//   - Lookup returns one Media per ID it knows, in any order; IDs it does not know are left
//     out without an error, as are IDs of namespaces it does not resolve. Any number of IDs
//     may be asked for at once: the provider batches and keeps its rate limits itself.
//   - Every Media passes Media.Check.
//   - A failure of the service is an error (never a partial answer presented as complete);
//     rejected credentials match provider.ErrUnauthorized; a cancelled ctx ends the call.
//   - Safe for concurrent use; errors and the formatted provider never contain a credential.
type Provider interface {
	Name() string
	Namespace() provider.Namespace
	Capabilities() Capabilities
	Lookup(ctx context.Context, ids []provider.ExternalID) ([]Media, error)
}

// Searcher is implemented by providers with the Search capability: entries whose titles
// match a free-text query, best match first (manual mapping, aliases).
type Searcher interface {
	Search(ctx context.Context, query string) ([]Media, error)
}

// SeasonEntry is one entry of an airing season.
type SeasonEntry struct {
	Media Media
	// Start is the first air date, zero when unknown or incomplete.
	Start time.Time
}

// SeasonLister is implemented by providers that can list a season (WINTER, SPRING, SUMMER
// or FALL of a year), most popular first.
type SeasonLister interface {
	Season(ctx context.Context, season string, year int) ([]SeasonEntry, error)
}

// Registry holds the metadata adapters.
type Registry = provider.Registry[Provider]

// Adapter is a registered metadata adapter.
type Adapter = provider.Adapter[Provider]

// NewRegistry returns an empty metadata registry.
func NewRegistry() *Registry {
	return provider.NewRegistry[Provider](provider.KindMetadata, APIVersion)
}
