// SPDX-License-Identifier: GPL-3.0-or-later

// Package listsync writes list providers' entries into the catalog: the first step of
// every run (docs/DESIGN.md §4.2). It depends on the animelist vocabulary only, so any
// list adapter feeds it the same way, and it puts entries on series through the
// cross-provider ID mapping (internal/idmap), so the same show on two lists is one series.
package listsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Result summarises a list sync.
type Result struct {
	Added       int
	Updated     int
	Unmonitored int
	// Merged counts entries of a later list that are a series an earlier list has (the
	// same show on two lists: one series).
	Merged int
	// Unresolved counts entries without metadata that map to no series: they are left out
	// until a metadata provider or the mapping knows them.
	Unresolved int
	// Conflicts counts the ID conflicts the sync met (store.IDConflict; open ones need the
	// user).
	Conflicts int
	// MappingWarning is why the offline mapping database could not be refreshed (the
	// cached or embedded copy was used); empty when it was fine.
	MappingWarning string
	// Titles is what merging the metadata providers' titles did (MergeTitles).
	Titles TitleStats
}

func (r Result) String() string {
	s := fmt.Sprintf("added %d, updated %d, unmonitored %d", r.Added, r.Updated, r.Unmonitored)
	if r.Merged > 0 {
		s += fmt.Sprintf(", %d on several lists", r.Merged)
	}
	if r.Unresolved > 0 {
		s += fmt.Sprintf(", %d without metadata", r.Unresolved)
	}
	if r.Conflicts > 0 {
		s += fmt.Sprintf(", %d ID conflicts", r.Conflicts)
	}
	if r.Titles.Titles > 0 {
		s += fmt.Sprintf(", %d titles of %d series from metadata providers", r.Titles.Titles, r.Titles.Series)
	}
	return s
}

// StatusesOf returns the `statuses` setting of a list instance: the list statuses whose
// series are monitored (every status is synced).
func StatusesOf(inst provider.Instance) []string {
	switch v := inst.Settings["statuses"].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, s := range v {
			if str, ok := s.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

// List is one list instance to sync. Every entry of it is synced, whatever its status;
// Statuses are the statuses that keep a series monitored (the `statuses` setting).
type List struct {
	Provider animelist.Provider
	Statuses []animelist.Status
}

// Mapping holds the mapping databases that widen an entry's IDs (internal/idmap): the
// offline database (loaded, and refreshed when stale, at the start of every Sync) and
// anime-relations' cross references. Either may be nil.
type Mapping struct {
	Offline   *idmap.Offline
	Relations func() *idmap.DB
}

func (m Mapping) dbs() (offline, rel *idmap.DB) {
	offline = m.Offline.DB()
	if m.Relations != nil {
		rel = m.Relations()
	}
	return offline, rel
}

// Syncer syncs list instances into the catalog. An entry of several lists (the same show,
// by the cross-provider mapping) is one series; its list status and progress are the
// accounts' states merged (MergeStates), and each account's own state is kept
// (store.ListEntry).
type Syncer struct {
	Lists []List
	// Progress combines the progress of several accounts; empty is ProgressMin.
	Progress ProgressRule
	// Metadata looks up the media of entries a list hands out without it (no Media
	// capability), in order.
	Metadata []metadata.Provider
	Mapping  Mapping

	// mu serialises Sync with Follow and Unfollow, so a sync never applies a list it fetched
	// before a write over the write's catalog change.
	mu sync.Mutex

	// fmtMu guards formats, apart from mu so a page render never waits for a sync.
	fmtMu   sync.Mutex
	formats map[string]scoreFormat
	// now is the clock of the score format cache; nil is time.Now.
	now func() time.Time
}

// scoreFormatTTL is how long ScoreFormat keeps an account's score format.
const scoreFormatTTL = time.Hour

type scoreFormat struct {
	format  string
	expires time.Time
}

// ScoreFormat returns the account's score format (Viewer), cached in memory per list
// instance for an hour: page renders use it, writes read Viewer live. An error is not cached.
func (s *Syncer) ScoreFormat(ctx context.Context, l List) (string, error) {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	name := l.Provider.Name()
	s.fmtMu.Lock()
	defer s.fmtMu.Unlock()
	if c, ok := s.formats[name]; ok && now().Before(c.expires) {
		return c.format, nil
	}
	acc, err := l.Provider.Viewer(ctx)
	if err != nil {
		return "", err
	}
	if s.formats == nil {
		s.formats = map[string]scoreFormat{}
	}
	s.formats[name] = scoreFormat{acc.ScoreFormat, now().Add(scoreFormatTTL)}
	return acc.ScoreFormat, nil
}

// New returns a Syncer of one list for the given statuses (as configured: "CURRENT", ...).
func New(p animelist.Provider, statuses []string) *Syncer {
	s := &Syncer{}
	s.Add(p, statuses)
	return s
}

// Add adds a list to sync after the ones already there.
func (s *Syncer) Add(p animelist.Provider, statuses []string) {
	l := List{Provider: p}
	for _, st := range statuses {
		l.Statuses = append(l.Statuses, animelist.Status(st))
	}
	s.Lists = append(s.Lists, l)
}

// Batch is the entries of one list instance.
type Batch struct {
	// Instance is the list's instance name (the mapping's provenance).
	Instance string
	Entries  []animelist.Entry
	// Looked names, by entry index, the metadata instance that looked up an entry's media
	// (the list gave none); its IDs then count as that provider's, not the list's.
	Looked map[int]string
	// Monitored are the statuses whose entries keep their series monitored; an entry in
	// any other status is stored but wants nothing.
	Monitored []animelist.Status
}

// Sync fetches every entry of every list, whatever its status, and writes them into the
// catalog, so each series shows its real list status. A series that no list has in
// one of that list's monitored statuses (List.Statuses) is set to monitored=false, and one
// on no list at all also loses its list status; nothing is deleted, so folder mappings
// survive. The database is only touched after every list was fetched, in one transaction,
// so a failed fetch changes nothing. Sync never re-enables monitoring on a series that is
// already stored: monitored is user-owned after the first insert.
func (s *Syncer) Sync(ctx context.Context, st *store.Store) (Result, error) {
	if len(s.Lists) == 0 {
		return Result{}, errors.New("no list to sync")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var batches []Batch
	for _, l := range s.Lists {
		if len(l.Statuses) == 0 {
			return Result{}, errors.New("no monitored list statuses")
		}
		entries, err := l.Provider.List(ctx, animelist.Statuses)
		if err != nil {
			if len(s.Lists) > 1 {
				return Result{}, fmt.Errorf("list %s: %w", l.Provider.Name(), err)
			}
			return Result{}, err
		}
		batches = append(batches, Batch{Instance: l.Provider.Name(), Entries: entries, Monitored: l.Statuses})
	}
	var warning string
	if s.Mapping.Offline != nil {
		if err := s.Mapping.Offline.Load(ctx); err != nil {
			warning = err.Error() // Load installed the cached or embedded copy
		}
	}
	if err := s.lookupMedia(ctx, st, batches); err != nil {
		return Result{}, err
	}
	res, err := Apply(ctx, st, s.Mapping, s.Progress, batches...)
	res.MappingWarning = warning
	if err != nil {
		return res, err
	}
	res.Titles, err = s.MergeTitles(ctx, st)
	return res, err
}

// Completed returns the catalog series that are COMPLETED on any list, each once. It
// fetches every list's COMPLETED entries and maps them to series by their external IDs;
// it writes nothing and creates no series, so an entry that maps to none is left out.
func (s *Syncer) Completed(ctx context.Context, st *store.Store) ([]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	offline, rel := s.Mapping.dbs()
	m, err := idmap.NewMapper(ctx, st, offline, rel)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, l := range s.Lists {
		entries, err := l.Provider.List(ctx, []animelist.Status{animelist.StatusCompleted})
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", l.Provider.Name(), err)
		}
		for _, e := range entries {
			own := e.IDs
			if e.Media != nil {
				for _, id := range e.Media.IDs {
					if _, ok := own.Get(id.Namespace); !ok {
						own = append(own, id)
					}
				}
			}
			sid, err := m.Find(ctx, e.ID, own, idmap.ListSource(l.Provider.Name()))
			if err != nil {
				return nil, fmt.Errorf("list entry %s: %w", e.ID, err)
			}
			if sid != 0 && !slices.Contains(out, sid) {
				out = append(out, sid)
			}
		}
	}
	return out, nil
}

// lookupMedia fills in the media of entries without it from the metadata providers, by
// any ID of the entry (widened by the mapping and by the series it already maps to) in a
// namespace the provider resolves. A failed lookup fails the sync, like a failed list.
func (s *Syncer) lookupMedia(ctx context.Context, st *store.Store, batches []Batch) error {
	if len(s.Metadata) == 0 {
		return nil
	}
	offline, rel := s.Mapping.dbs()
	m, err := idmap.NewMapper(ctx, st, offline, rel)
	if err != nil {
		return err
	}
	type pending struct {
		e     *animelist.Entry
		ids   provider.IDs
		batch *Batch
		index int
	}
	var todo []pending
	for bi := range batches {
		for ei := range batches[bi].Entries {
			e := &batches[bi].Entries[ei]
			if e.Media != nil {
				continue
			}
			ids := m.Expand(e.ID, e.IDs)
			sid, err := m.Find(ctx, e.ID, e.IDs, "")
			if err != nil {
				return err
			}
			if sid != 0 {
				known, err := st.ExternalIDsOf(ctx, sid)
				if err != nil {
					return err
				}
				for _, k := range known {
					if _, ok := ids.Get(provider.Namespace(k.Namespace)); !ok {
						ids = append(ids, provider.ExternalID{Namespace: provider.Namespace(k.Namespace), ID: k.ID})
					}
				}
			}
			todo = append(todo, pending{e, ids, &batches[bi], ei})
		}
	}
	for _, mp := range s.Metadata {
		ns := mp.Capabilities().Namespaces
		var ask []provider.ExternalID
		seen := map[provider.ExternalID]bool{}
		for _, p := range todo {
			if p.e.Media != nil {
				continue
			}
			for _, id := range p.ids {
				if slices.Contains(ns, id.Namespace) && !seen[id] {
					seen[id] = true
					ask = append(ask, id)
				}
			}
		}
		if len(ask) == 0 {
			continue
		}
		ms, err := mp.Lookup(ctx, ask)
		if err != nil {
			return fmt.Errorf("metadata %s: %w", mp.Name(), err)
		}
		byID := map[provider.ExternalID]*metadata.Media{}
		for i := range ms {
			for _, id := range ms[i].IDs {
				byID[id] = &ms[i]
			}
		}
		for _, p := range todo {
			if p.e.Media != nil {
				continue
			}
			for _, id := range p.ids {
				if md := byID[id]; md != nil {
					p.e.Media = md
					if p.batch.Looked == nil {
						p.batch.Looked = map[int]string{}
					}
					p.batch.Looked[p.index] = mp.Name()
					break
				}
			}
		}
	}
	return nil
}

// ErrEmptyList is returned by Apply for an answer without any entry while a stored series is
// on a list: an outage or API change, which would unmonitor the whole library for good.
var ErrEmptyList = errors.New("empty list answer")

// Apply writes the lists' entries into the catalog in one transaction and unmonitors the
// series that no list has in one of its monitored statuses (Batch.Monitored); a series on
// none of them also gets list status "" and progress 0. Each entry is put on its series by
// the cross-provider mapping (idmap.Mapper.Resolve); an entry of a later list that lands on a series an
// earlier list has adds its IDs only, and the first list's media is the catalog's. Every
// account's status and progress of the series is stored (store.ListEntry) and the series
// takes the merge of them (MergeStates). An entry without media is left out
// (Result.Unresolved) while no series is known for it.
func Apply(ctx context.Context, st *store.Store, mapping Mapping, rule ProgressRule, batches ...Batch) (Result, error) {
	for _, b := range batches {
		for _, e := range b.Entries {
			if e.ID.Namespace == "" || e.ID.ID == "" {
				return Result{}, fmt.Errorf("list %s: an entry without an ID", b.Instance)
			}
		}
	}
	offline, rel := mapping.dbs()
	var res Result
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		res = Result{}
		existing, err := tx.ListSeries(ctx)
		if err != nil {
			return err
		}
		total := 0
		for _, b := range batches {
			total += len(b.Entries)
		}
		if total == 0 {
			n := 0
			for _, s := range existing {
				if s.ListStatus != "" {
					n++
				}
			}
			if n > 0 {
				return fmt.Errorf("%w: the list answer has no entries while %d series are on your list; nothing was changed", ErrEmptyList, n)
			}
		}
		known := make(map[int64]bool, len(existing))
		for _, s := range existing {
			known[s.ID] = true
		}
		m, err := idmap.NewMapper(ctx, tx, offline, rel)
		if err != nil {
			return err
		}
		onList := map[int64]bool{}
		wanted := map[int64]bool{} // on a list in one of its monitored statuses
		var order []int64          // series in the order the lists first had them
		states := map[int64][]State{}
		conflicts := map[int64]bool{}
		noMedia := map[int64]animelist.Entry{} // series stored from an entry without media
		for _, b := range batches {
			for i, e := range b.Entries {
				out, ok, err := place(ctx, m, b, i)
				if err != nil {
					return err
				}
				if !ok {
					res.Unresolved++
					continue
				}
				for _, c := range out.Conflicts {
					conflicts[c.ID] = true
				}
				sid := out.SeriesID
				if slices.Contains(b.Monitored, e.Status) {
					wanted[sid] = true
				}
				if !slices.ContainsFunc(states[sid], func(s State) bool { return s.Instance == b.Instance }) {
					states[sid] = append(states[sid], State{Instance: b.Instance, Status: e.Status, Progress: e.Progress})
				}
				if onList[sid] {
					res.Merged++
					// The stored entry has no media: take it from this later list, keeping
					// the status and progress of the list that owns them.
					if owner, bare := noMedia[sid]; bare && e.Media != nil {
						delete(noMedia, sid)
						e.Status, e.Progress = owner.Status, owner.Progress
						prov := b.Instance
						if looked := b.Looked[i]; looked != "" {
							prov = looked
						}
						if err := upsertEntry(ctx, tx, sid, e, prov); err != nil {
							return err
						}
					}
					continue
				}
				onList[sid] = true
				order = append(order, sid)
				if e.Media == nil {
					noMedia[sid] = e
				}
				if err := storeEntry(ctx, tx, sid, b, i); err != nil {
					return err
				}
				if known[sid] {
					res.Updated++
				} else {
					res.Added++
				}
			}
		}
		res.Conflicts = len(conflicts)
		var entries []store.ListEntry
		for _, sid := range order {
			for _, s := range states[sid] {
				entries = append(entries, store.ListEntry{SeriesID: sid, Instance: s.Instance, Status: string(s.Status), Progress: s.Progress})
			}
			if len(states[sid]) < 2 {
				continue // one account: the series already has its state
			}
			status, progress := MergeStates(states[sid], rule)
			if err := tx.SetSeriesListState(ctx, sid, string(status), progress); err != nil {
				return err
			}
		}
		if err := tx.ReplaceListEntries(ctx, entries); err != nil {
			return err
		}
		for _, sid := range order {
			if !known[sid] && !wanted[sid] { // new in a status that is not monitored
				if err := tx.SetSeriesMonitored(ctx, sid, false); err != nil {
					return err
				}
			}
		}
		for _, s := range existing {
			if !onList[s.ID] && (s.ListStatus != "" || s.Progress != 0) {
				// Deleted from every list: not on the list, rather than its last state.
				if err := tx.SetSeriesListState(ctx, s.ID, "", 0); err != nil {
					return err
				}
			}
			if wanted[s.ID] || !s.Monitored {
				continue
			}
			if err := tx.SetSeriesMonitored(ctx, s.ID, false); err != nil {
				return err
			}
			res.Unmonitored++
		}
		return nil
	})
	return res, err
}

// place puts entry i of batch b on its series by the cross-provider mapping, with the IDs of
// the media the list gave (or a metadata provider looked up). ok is false for an entry
// without media that maps to no series.
func place(ctx context.Context, m *idmap.Mapper, b Batch, i int) (out idmap.Outcome, ok bool, err error) {
	e := b.Entries[i]
	source := idmap.ListSource(b.Instance)
	own := e.IDs
	looked := b.Looked[i]
	if e.Media != nil && looked == "" {
		for _, id := range e.Media.IDs {
			if _, ok := own.Get(id.Namespace); !ok {
				own = append(own, id)
			}
		}
	} else if e.Media == nil {
		sid, err := m.Find(ctx, e.ID, own, source)
		if err != nil || sid == 0 {
			return out, false, err
		}
	}
	if looked != "" {
		out, err = m.ResolveLooked(ctx, e.ID, own, source, e.Media.ID, e.Media.IDs, idmap.MetadataSource(looked))
	} else {
		out, err = m.Resolve(ctx, e.ID, own, source)
	}
	if err != nil {
		return out, false, fmt.Errorf("list entry %s: %w", e.ID, err)
	}
	return out, true, nil
}

// storeEntry writes entry i of batch b to its series sid: its media and list state, or only
// the list state when there is no media.
func storeEntry(ctx context.Context, tx *store.Tx, sid int64, b Batch, i int) error {
	e := b.Entries[i]
	if e.Media == nil {
		return tx.SetSeriesListState(ctx, sid, string(e.Status), e.Progress)
	}
	prov := b.Instance
	if looked := b.Looked[i]; looked != "" {
		prov = looked
	}
	return upsertEntry(ctx, tx, sid, e, prov)
}

// upsertEntry stores the entry's media; prov names the instance the titles came from.
func upsertEntry(ctx context.Context, tx *store.Tx, sid int64, e animelist.Entry, prov string) error {
	m := *e.Media
	s := store.Series{
		ID: sid, Format: string(m.Format), AiringStatus: string(m.Status),
		ListStatus: string(e.Status), Progress: e.Progress, Monitored: true,
	}
	if m.Episodes > 0 {
		s.Episodes = &m.Episodes
	}
	if m.Year > 0 {
		s.SeasonYear = &m.Year
	}
	s.CoverURL = m.Cover
	if n := m.NextAiring; n != nil {
		ep, at := n.Episode, n.At
		s.NextAiringEp, s.NextAiringAt = &ep, &at
	}
	byKind := map[metadata.TitleKind][]string{}
	for _, t := range m.Titles {
		byKind[t.Kind] = append(byKind[t.Kind], t.Text)
	}
	first := func(k metadata.TitleKind) string {
		if ts := byKind[k]; len(ts) > 0 {
			return ts[0]
		}
		return ""
	}
	s.TitleRomaji, s.TitleEnglish, s.TitleNative = first(metadata.TitleRomaji), first(metadata.TitleEnglish), first(metadata.TitleNative)
	if err := tx.UpsertSeries(ctx, s); err != nil {
		return err
	}

	main := titles(store.TitleMain, s.TitleRomaji, s.TitleEnglish, s.TitleNative)
	for i := range main {
		main[i].Provider = prov
	}
	if err := tx.ReplaceTitles(ctx, sid, store.TitleMain, main); err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, t := range main {
		taken[t.Title] = true
	}
	var syn []store.SeriesTitle
	for _, t := range titles(store.TitleSynonym, byKind[metadata.TitleSynonym]...) {
		if !taken[t.Title] {
			syn = append(syn, t)
		}
	}
	if err := tx.ReplaceSynonymsOf(ctx, sid, prov, syn); err != nil {
		return err
	}

	rels := make([]store.Relation, 0, len(m.Relations))
	for _, r := range m.Relations {
		if r.Target.Namespace == "" || r.Target.ID == "" {
			continue
		}
		rels = append(rels, store.Relation{SeriesID: sid, Namespace: string(r.Target.Namespace),
			RelatedID: r.Target.ID, RelationType: string(r.Type)})
	}
	return tx.ReplaceRelations(ctx, sid, rels)
}

// titles builds de-duplicated, non-empty series titles of one kind.
func titles(kind store.TitleKind, names ...string) []store.SeriesTitle {
	var out []store.SeriesTitle
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, store.SeriesTitle{
			Title: n, Kind: kind, Normalized: recognition.Normalize(n, recognition.LevelFull),
		})
	}
	return out
}
