// SPDX-License-Identifier: GPL-3.0-or-later

package idmap

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Sources of a mapping (store.ExternalID.Source), from the most to the least trusted.
const (
	// SourceUser: the user put the ID there (a merge, an edit).
	SourceUser = "user"
	// SourceRelations: a rule side of anime-relations names both IDs.
	SourceRelations = "anime-relations"
	// SourceOffline: the offline mapping database.
	SourceOffline = "offline-db"
)

// ListSource is the source of the IDs a list instance gives its entries.
func ListSource(instance string) string { return "list:" + instance }

// MetadataSource is the source of the IDs a metadata instance gives an entry.
func MetadataSource(instance string) string { return "metadata:" + instance }

// Ranks of the sources. A claim may replace a stored mapping only with a higher rank.
const (
	rankOffline   = 10
	rankRelations = 20
	rankMetadata  = 40
	rankList      = 50 // the cross references a list gives its entries
	rankPrimary   = 60 // an entry's own ID at its list
	rankUser      = 100
)

// Rank orders sources: user, then list and metadata providers, then anime-relations, then
// the offline database.
func Rank(source string) int {
	switch {
	case source == SourceUser:
		return rankUser
	case strings.HasPrefix(source, "list:"):
		return rankList
	case strings.HasPrefix(source, "metadata:"):
		return rankMetadata
	case source == SourceRelations:
		return rankRelations
	}
	return rankOffline
}

// RelationsDB turns anime-relations' rule sides into a mapping database.
func RelationsDB(t *relations.Table) *DB {
	var entries []provider.IDs
	for _, r := range t.Refs() {
		var ids provider.IDs
		for _, p := range []struct {
			ns provider.Namespace
			v  int
		}{{provider.NSAniList, r.AniList}, {provider.NSMAL, r.MAL}, {provider.NSKitsu, r.Kitsu}} {
			if p.v > 0 {
				ids = append(ids, provider.ExternalID{Namespace: p.ns, ID: strconv.Itoa(p.v)})
			}
		}
		entries = append(entries, ids)
	}
	return newDB("", entries)
}

// Store is what the Mapper reads and writes: a *store.Tx.
type Store interface {
	GetExternalID(ctx context.Context, namespace, id string) (store.ExternalID, error)
	ExternalIDsOf(ctx context.Context, seriesID int64) ([]store.ExternalID, error)
	PutExternalID(ctx context.Context, e store.ExternalID) error
	DeleteExternalID(ctx context.Context, namespace, id string) error
	RecordIDConflict(ctx context.Context, c store.IDConflict) (store.IDConflict, error)
	NewSeriesID(ctx context.Context, anilistID int64) (int64, error)
	GetSeries(ctx context.Context, id int64) (store.Series, error)
	UpsertSeries(ctx context.Context, s store.Series) error
	ListRejections(ctx context.Context) ([]store.Rejection, error)
}

// Mapper puts entries onto series, one store transaction at a time.
type Mapper struct {
	st Store
	// Offline and Relations widen an entry's IDs; either may be nil.
	offline, relations *DB
	rejected           map[rejection]bool
}

type rejection struct {
	id     provider.ExternalID
	series int64
}

// NewMapper returns a Mapper over st (a transaction) with the given mapping databases.
func NewMapper(ctx context.Context, st Store, offline, rel *DB) (*Mapper, error) {
	rs, err := st.ListRejections(ctx)
	if err != nil {
		return nil, err
	}
	m := &Mapper{st: st, offline: offline, relations: rel, rejected: map[rejection]bool{}}
	for _, r := range rs {
		m.rejected[rejection{provider.ExternalID{Namespace: provider.Namespace(r.Namespace), ID: r.ID}, r.SeriesID}] = true
	}
	return m, nil
}

// claim is one ID an entry is said to have, by whom.
type claim struct {
	id     provider.ExternalID
	source string
	rank   int
	own    bool // given by the provider itself, not added from a mapping database
	entry  bool // the entry's own ID at its list (the primary)
}

// claims are the entry's own IDs (the primary first), then what the mapping databases add
// for namespaces the entry did not give. A database that names another ID of a namespace
// the entry gave is overruled by the provider.
func (m *Mapper) claims(primary provider.ExternalID, own provider.IDs, source string, looked ...lookedUp) []claim {
	out := []claim{{id: primary, source: source, rank: rankPrimary, own: true, entry: true}}
	have := map[provider.Namespace]bool{primary.Namespace: true}
	rank := Rank(source)
	for _, id := range own {
		if have[id.Namespace] || id.ID == "" {
			continue
		}
		have[id.Namespace] = true
		out = append(out, claim{id: id, source: source, rank: rank, own: true})
	}
	// IDs of media a metadata provider gave for the entry: provider data, but found by a
	// mapping. The media's own ID counts like the entry's (two series with the same media
	// are one show tracked twice); its cross references only fill gaps.
	for _, l := range looked {
		for _, id := range l.ids {
			if have[id.Namespace] || id.ID == "" {
				continue
			}
			have[id.Namespace] = true
			out = append(out, claim{id: id, source: l.source, rank: Rank(l.source), own: id == l.media})
		}
	}
	for _, db := range []struct {
		db     *DB
		source string
	}{{m.relations, SourceRelations}, {m.offline, SourceOffline}} {
		if db.db == nil {
			continue
		}
		for _, c := range append([]claim(nil), out...) {
			ids, ok := db.db.Lookup(c.id)
			if !ok {
				continue
			}
			for _, id := range ids {
				if !have[id.Namespace] {
					have[id.Namespace] = true
					out = append(out, claim{id: id, source: db.source, rank: Rank(db.source)})
				}
			}
		}
	}
	return out
}

// Outcome is where an entry went.
type Outcome struct {
	SeriesID int64
	// Created is set when the entry made a new series.
	Created bool
	// Conflicts are the claims that did not fit (recorded in the store).
	Conflicts []store.IDConflict
}

// Resolve finds the series of an entry, or creates one, and records its IDs:
//
//  1. The series its own ID (primary) is mapped to.
//  2. Else the series another of its IDs is mapped to, own IDs before those the mapping
//     databases add, unless that series is another entry of the same site (it has an
//     entry ID, or one the user set, in the primary's namespace: a different season or
//     cour). A cross reference of that namespace from a mapping database is overruled.
//  3. Else a new series (its AniList ID when that is free, see store.NewSeriesID).
//
// Then every ID is put with the series unless it does not fit: an ID mapped to another
// series is a ConflictTaken, another ID of a namespace the series has a ConflictDiffers.
// Only the provider's own IDs are reported so; an ID a mapping database adds that does not
// fit is left out (those databases lag behind the sites and must not flood the user).
// A claim of a higher rank replaces a stored cross reference instead (never an entry ID or
// one the user set). A conflict holds both series (store.IDConflict.Hold) when one show
// may be tracked twice: the entry itself says it is another series' entry at a list. The
// rest are only reported: two AniList entries that share a MyAnimeList ID are two series.
// IDs the user detached from a series (store.RejectExternalID) are never put back there.
func (m *Mapper) Resolve(ctx context.Context, primary provider.ExternalID, own provider.IDs, source string) (Outcome, error) {
	return m.resolve(ctx, m.claims(primary, own, source))
}

// lookedUp are the IDs of media a metadata provider (source) gave for an entry.
type lookedUp struct {
	media  provider.ExternalID // the media's ID in the provider's namespace
	ids    provider.IDs
	source string
}

// ResolveLooked is Resolve for an entry whose media a metadata provider looked up (by an
// ID the mapping gave it): the media's IDs (ids, media's own first among them) are claims
// of that provider (source, see MetadataSource), below the entry's own. Its cross
// references fill gaps without being reported; the media's own ID is reported and holds
// like an ID the entry gave, since a second series with the same media would be planned
// twice.
func (m *Mapper) ResolveLooked(ctx context.Context, primary provider.ExternalID, own provider.IDs, source string,
	media provider.ExternalID, ids provider.IDs, lookedSource string) (Outcome, error) {
	return m.resolve(ctx, m.claims(primary, own, source, lookedUp{media, ids, lookedSource}))
}

func (m *Mapper) resolve(ctx context.Context, cs []claim) (Outcome, error) {
	primary := cs[0].id
	if primary.Namespace == "" || primary.ID == "" {
		return Outcome{}, errors.New("idmap: entry without an ID")
	}
	var out Outcome
	sid, _, err := m.lookup(ctx, primary)
	if err != nil {
		return out, err
	}
	if sid == 0 {
		for _, c := range cs[1:] {
			t, _, err := m.lookup(ctx, c.id)
			if err != nil {
				return out, err
			}
			if t == 0 || m.rejected[rejection{primary, t}] {
				continue
			}
			other, err := m.firmIDIn(ctx, t, primary.Namespace)
			if err != nil {
				return out, err
			}
			if other != "" {
				continue // attach reports it
			}
			sid = t
			break
		}
	}
	if sid == 0 {
		if sid, err = m.st.NewSeriesID(ctx, anilistOf(cs)); err != nil {
			return out, err
		}
		if err := m.st.UpsertSeries(ctx, store.Series{ID: sid, Monitored: true}); err != nil {
			return out, err
		}
		out.Created = true
	}
	out.SeriesID = sid

	for _, c := range cs {
		cf, err := m.attach(ctx, sid, c, primary)
		if err != nil {
			return out, err
		}
		if cf != nil {
			out.Conflicts = append(out.Conflicts, *cf)
		}
	}
	return out, nil
}

// Find returns the series Resolve would put an entry on, without changing anything; 0 when
// it would create one.
func (m *Mapper) Find(ctx context.Context, primary provider.ExternalID, own provider.IDs, source string) (int64, error) {
	cs := m.claims(primary, own, source)
	for i, c := range cs {
		t, _, err := m.lookup(ctx, c.id)
		if err != nil || t == 0 {
			if err != nil {
				return 0, err
			}
			continue
		}
		if i == 0 {
			return t, nil
		}
		if m.rejected[rejection{primary, t}] {
			continue
		}
		other, err := m.firmIDIn(ctx, t, primary.Namespace)
		if err != nil {
			return 0, err
		}
		if other == "" {
			return t, nil
		}
	}
	return 0, nil
}

// anilistOf returns the AniList ID among the claims, 0 when there is none.
func anilistOf(cs []claim) int64 {
	for _, c := range cs {
		if c.id.Namespace == provider.NSAniList {
			n, _ := strconv.ParseInt(c.id.ID, 10, 64)
			return n
		}
	}
	return 0
}

// Expand returns the entry's IDs with what the mapping databases add.
func (m *Mapper) Expand(primary provider.ExternalID, own provider.IDs) provider.IDs {
	var out provider.IDs
	for _, c := range m.claims(primary, own, "") {
		out = append(out, c.id)
	}
	return out
}

// attach puts one claimed ID with series sid, or records why it does not fit.
func (m *Mapper) attach(ctx context.Context, sid int64, c claim, primary provider.ExternalID) (*store.IDConflict, error) {
	if m.rejected[rejection{c.id, sid}] {
		return nil, nil
	}
	cur, err := m.st.GetExternalID(ctx, string(c.id.Namespace), c.id.ID)
	switch {
	case err == nil && cur.SeriesID == sid:
		return nil, m.upgrade(ctx, cur, c)
	case err == nil && !c.own:
		return nil, nil // a mapping database never contradicts the stored mapping
	case err == nil:
		detail := fmt.Sprintf("%s says %s (series %d) is %s, which is series %d", sourceName(c.source), primary, sid,
			c.id, cur.SeriesID)
		if other, err := m.firmIDIn(ctx, cur.SeriesID, primary.Namespace); err != nil {
			return nil, err
		} else if other != "" && other != primary.ID {
			detail += fmt.Sprintf(" (%s:%s)", primary.Namespace, other)
		}
		rec, err := m.st.RecordIDConflict(ctx, store.IDConflict{
			Kind: store.ConflictTaken, Namespace: string(c.id.Namespace), ExternalID: c.id.ID,
			SeriesID: sid, OtherSeriesID: cur.SeriesID, Source: c.source, Hold: c.own && cur.Entry, Detail: detail,
		})
		return &rec, err
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	ids, err := m.st.ExternalIDsOf(ctx, sid)
	if err != nil {
		return nil, err
	}
	for _, e := range ids {
		if e.Namespace != string(c.id.Namespace) {
			continue
		}
		if !firm(e) && c.rank > storedRank(e) {
			// A provider overrules a mapping database.
			if err := m.st.DeleteExternalID(ctx, e.Namespace, e.ID); err != nil {
				return nil, err
			}
			continue
		}
		if !c.own {
			return nil, nil
		}
		rec, err := m.st.RecordIDConflict(ctx, store.IDConflict{
			Kind: store.ConflictDiffers, Namespace: string(c.id.Namespace), ExternalID: c.id.ID,
			SeriesID: sid, OtherID: e.ID, Source: c.source,
			Detail: fmt.Sprintf("%s says series %d is %s, but it is %s (%s)", sourceName(c.source), sid, c.id, e, sourceName(e.Source)),
		})
		return &rec, err
	}
	return nil, m.st.PutExternalID(ctx, store.ExternalID{Namespace: string(c.id.Namespace), ID: c.id.ID,
		SeriesID: sid, Source: c.source, Entry: c.entry})
}

// firm reports a mapping no claim replaces: a list's entry ID, or one the user set.
func firm(e store.ExternalID) bool { return e.Entry || e.Source == SourceUser }

// upgrade records a better source for a mapping that is already right, and marks an
// entry ID as one.
func (m *Mapper) upgrade(ctx context.Context, cur store.ExternalID, c claim) error {
	if cur.Source == SourceUser {
		return nil
	}
	better := c.rank > storedRank(cur)
	if !better && (cur.Entry || !c.entry) {
		return nil
	}
	if better {
		cur.Source = c.source
	}
	cur.Entry = cur.Entry || c.entry
	return m.st.PutExternalID(ctx, cur)
}

// storedRank is the rank of a stored mapping: its source's, an entry ID as a primary.
func storedRank(e store.ExternalID) int {
	if e.Entry && e.Source != SourceUser {
		return max(Rank(e.Source), rankPrimary)
	}
	return Rank(e.Source)
}

// lookup returns the series an ID is mapped to (0 when none) and the mapping.
func (m *Mapper) lookup(ctx context.Context, id provider.ExternalID) (int64, store.ExternalID, error) {
	e, err := m.st.GetExternalID(ctx, string(id.Namespace), id.ID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, e, nil
	}
	return e.SeriesID, e, err
}

// firmIDIn returns the series' firm ID in a namespace (see firm), "" when it has none.
func (m *Mapper) firmIDIn(ctx context.Context, sid int64, ns provider.Namespace) (string, error) {
	ids, err := m.st.ExternalIDsOf(ctx, sid)
	if err != nil {
		return "", err
	}
	for _, e := range ids {
		if e.Namespace == string(ns) && firm(e) {
			return e.ID, nil
		}
	}
	return "", nil
}

// sourceName says a source in words.
func sourceName(source string) string {
	switch {
	case strings.HasPrefix(source, "list:"):
		return "the list " + strings.TrimPrefix(source, "list:")
	case strings.HasPrefix(source, "metadata:"):
		return "the metadata provider " + strings.TrimPrefix(source, "metadata:")
	case source == SourceRelations:
		return "anime-relations"
	case source == SourceOffline:
		return "the offline database"
	}
	return source
}
