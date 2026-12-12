// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"fmt"
)

// Namespace is a database whose IDs identify anime entries.
type Namespace string

// Known namespaces. List and metadata sites number entries per season or cour (AniList,
// MyAnimeList, Kitsu, AniDB); TVDB, TMDB and IMDb number whole shows and are what media
// servers usually know.
const (
	NSAniList Namespace = "anilist"
	NSMAL     Namespace = "mal"
	NSKitsu   Namespace = "kitsu"
	NSAniDB   Namespace = "anidb"
	NSTVDB    Namespace = "tvdb"
	NSTMDB    Namespace = "tmdb"
	NSIMDb    Namespace = "imdb"
)

// ExternalID is an entry's ID in one namespace. IDs are strings because not every namespace
// uses numbers (IMDb "tt0123456"). Adapters return every ID they know for an entry; the core
// maps them onto its own series ID and never hands that internal ID to an adapter.
type ExternalID struct {
	Namespace Namespace
	ID        string
}

// String is the "namespace:id" form, e.g. "anilist:154587".
func (e ExternalID) String() string { return string(e.Namespace) + ":" + e.ID }

// IsZero reports an unset ID.
func (e ExternalID) IsZero() bool { return e.Namespace == "" && e.ID == "" }

// IDs is the set of IDs an entry has across namespaces, at most one per namespace.
type IDs []ExternalID

// Get returns the ID in a namespace.
func (ids IDs) Get(ns Namespace) (string, bool) {
	for _, e := range ids {
		if e.Namespace == ns {
			return e.ID, true
		}
	}
	return "", false
}

// With returns ids with the ID set, replacing an existing one of the same namespace. An
// empty id leaves ids unchanged.
func (ids IDs) With(ns Namespace, id string) IDs {
	if id == "" {
		return ids
	}
	out := make(IDs, 0, len(ids)+1)
	for _, e := range ids {
		if e.Namespace != ns {
			out = append(out, e)
		}
	}
	return append(out, ExternalID{Namespace: ns, ID: id})
}

// Check reports an empty namespace or ID and duplicate namespaces.
func (ids IDs) Check() error {
	seen := map[Namespace]bool{}
	for _, e := range ids {
		switch {
		case !ValidName(string(e.Namespace)) || e.ID == "":
			return fmt.Errorf("external ID %q is incomplete", e)
		case seen[e.Namespace]:
			return fmt.Errorf("two %s IDs", e.Namespace)
		}
		seen[e.Namespace] = true
	}
	return nil
}
