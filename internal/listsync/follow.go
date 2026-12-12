// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Following a show means adding it to a list account; there is no local follow list (ADR 0005
// §7). Follow and Unfollow write the one entry to the list and then straight into the
// catalog, so the series is wanted without waiting for a sync.

// FollowTargetSetting is the settings key of the follow target: the list instance a follow
// goes to when several accounts can write (ADR 0005 §7.3).
const FollowTargetSetting = "lists.follow_target"

// ErrRefused is matched by every error of Follow, Unfollow, WriteTarget and SetFollowTarget
// that turns the request down before anything is written: an account that cannot write,
// several accounts and no choice, a status or method that is not allowed, a missing
// confirmation. Other errors are the list's or the catalog's.
var ErrRefused = errors.New("refused")

// ErrListSite is matched by the errors of Follow and Unfollow that come from the list site
// (a failed or timed out write), so a caller can tell them from the catalog's own.
var ErrListSite = errors.New("list site failed")

type siteError struct {
	name string
	err  error
}

func (e *siteError) Error() string        { return "list " + e.name + ": " + e.err.Error() }
func (e *siteError) Unwrap() error        { return e.err }
func (e *siteError) Is(target error) bool { return target == ErrListSite }

type refusal struct{ msg string }

func (r *refusal) Error() string        { return r.msg }
func (r *refusal) Is(target error) bool { return target == ErrRefused }

func refuse(format string, a ...any) error { return &refusal{fmt.Sprintf(format, a...)} }

// ErrNoWritableList means no list account can add shows. It matches ErrRefused.
var ErrNoWritableList = refuse("no list connection can add shows. Connect AniList, MyAnimeList or Kitsu under Settings, Lists")

// ErrSeveralAccounts means several accounts can add shows and neither the request nor the
// follow target picks one (the API answers 409 naming them). It matches ErrRefused.
var ErrSeveralAccounts = refuse("several accounts can add shows")

// Writable returns the lists that can be written (the WriteList capability), in order.
func (s *Syncer) Writable() []List {
	var out []List
	for _, l := range s.Lists {
		if _, ok := animelist.Writer(l.Provider); ok {
			out = append(out, l)
		}
	}
	return out
}

// FollowTarget returns the stored follow target, "" when none is set.
func FollowTarget(ctx context.Context, st *store.Store) (string, error) {
	var name string
	if err := st.GetSettingJSON(ctx, FollowTargetSetting, &name); err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return name, nil
}

// SetFollowTarget stores the follow target, which must be a list that can be written; ""
// clears it.
func (s *Syncer) SetFollowTarget(ctx context.Context, st *store.Store, name string) error {
	if name == "" {
		if err := st.DeleteSetting(ctx, FollowTargetSetting); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}
	if _, err := s.writable(name); err != nil {
		return err
	}
	return st.SetSettingJSON(ctx, FollowTargetSetting, name)
}

// writable returns the list named name if it can be written.
func (s *Syncer) writable(name string) (List, error) {
	i := slices.IndexFunc(s.Lists, func(l List) bool { return l.Provider.Name() == name })
	if i < 0 {
		return List{}, refuse("no list account %q", name)
	}
	if _, ok := animelist.Writer(s.Lists[i].Provider); !ok {
		return List{}, refuse("the list account %s cannot add shows", name)
	}
	return s.Lists[i], nil
}

// WriteTarget returns the list a follow or unfollow writes to (ADR 0005 §7.3): the account
// named, which must be writable; else the stored follow target; else the only writable
// account. Several writable accounts and no choice are refused with their names, so a
// household never gets a show on the wrong person's list. A follow target that is set but
// no longer writable is refused too, rather than passed over.
func (s *Syncer) WriteTarget(ctx context.Context, st *store.Store, account string) (List, animelist.ListWriter, error) {
	pick := func(name string) (List, animelist.ListWriter, error) {
		l, err := s.writable(name)
		if err != nil {
			return List{}, nil, err
		}
		w, _ := animelist.Writer(l.Provider)
		return l, w, nil
	}
	if account != "" {
		return pick(account)
	}
	ws := s.Writable()
	if len(ws) == 0 {
		return List{}, nil, ErrNoWritableList
	}
	target, err := FollowTarget(ctx, st)
	if err != nil {
		return List{}, nil, err
	}
	if target != "" {
		l, w, err := pick(target)
		if err != nil {
			return List{}, nil, refuse("the follow target %s cannot add shows (%v); choose an account with `account` or change the follow target under Settings, Lists", target, err)
		}
		return l, w, nil
	}
	if len(ws) == 1 {
		return pick(ws[0].Provider.Name())
	}
	names := make([]string, len(ws))
	for i, l := range ws {
		names[i] = l.Provider.Name()
	}
	return List{}, nil, fmt.Errorf("%w (%s); choose one with `account` or set the follow target under Settings, Lists", ErrSeveralAccounts, strings.Join(names, ", "))
}

// FollowRequest is a show to follow.
type FollowRequest struct {
	// ID is the anime in the namespace of the target list (an AniList ID from the catalog
	// search, for AniList). Give it or SeriesID.
	ID provider.ExternalID
	// SeriesID is a series of the catalog, followed by its ID in the target list's namespace.
	SeriesID int64
	// Status is CURRENT or PLANNING; "" is CURRENT.
	Status animelist.Status
	// Account is the list instance to write to; "" resolves it (WriteTarget).
	Account string
}

// FollowResult is what Follow did.
type FollowResult struct {
	// Account is the list instance written to.
	Account string
	// Entry is the entry as the list now has it.
	Entry    animelist.Entry
	SeriesID int64
	// Added: the series is new to the catalog.
	Added bool
}

// Follow adds the show to the target account's list (its progress stays as it was, 0 for a
// new entry) and then into the catalog at once, the same way a sync stores one entry: the
// series with its media (looked up through the metadata providers when the list gives
// none) and its IDs, that account's list entry, and the merged list state. The series is
// monitored, also one the user had unmonitored, because a follow is an explicit wish.
// Follow never unmonitors anything and starts no sync or run; the next sync reconciles.
//
// A status the target account does not monitor is refused, since the next sync would
// unmonitor the series again. Nothing is written when the request is refused (ErrRefused).
func (s *Syncer) Follow(ctx context.Context, st *store.Store, req FollowRequest) (FollowResult, error) {
	status := req.Status
	if status == "" {
		status = animelist.StatusCurrent
	}
	if status != animelist.StatusCurrent && status != animelist.StatusPlanning {
		return FollowResult{}, refuse("a show is followed as CURRENT or PLANNING, not %q", status)
	}
	l, w, err := s.WriteTarget(ctx, st, req.Account)
	if err != nil {
		return FollowResult{}, err
	}
	name := l.Provider.Name()
	if !slices.Contains(l.Statuses, status) {
		return FollowResult{}, refuse("%s monitors %v only: a %s entry would be unmonitored with the next sync", name, l.Statuses, status)
	}
	id, err := idIn(ctx, st, l, req.ID, req.SeriesID)
	if err != nil {
		return FollowResult{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := w.SaveEntry(ctx, id, animelist.EntryUpdate{Status: status})
	if err != nil {
		return FollowResult{}, &siteError{name, err}
	}
	batches := []Batch{{Instance: name, Entries: []animelist.Entry{e}}}
	if err := s.lookupMedia(ctx, st, batches); err != nil {
		return FollowResult{}, fmt.Errorf("%s is on %s's list; the catalog has it after the next sync: %w", id, name, err)
	}
	res := FollowResult{Account: name, Entry: e}
	offline, rel := s.Mapping.dbs()
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		m, err := idmap.NewMapper(ctx, tx, offline, rel)
		if err != nil {
			return err
		}
		out, ok, err := place(ctx, m, batches[0], 0)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no metadata provider knows %s", id)
		}
		res.SeriesID, res.Added = out.SeriesID, out.Created
		if err := storeEntry(ctx, tx, out.SeriesID, batches[0], 0); err != nil {
			return err
		}
		if err := tx.SetListEntry(ctx, store.ListEntry{SeriesID: out.SeriesID, Instance: name,
			Status: string(e.Status), Progress: e.Progress}); err != nil {
			return err
		}
		if _, err := s.mergeEntries(ctx, tx, out.SeriesID); err != nil {
			return err
		}
		return tx.SetSeriesMonitored(ctx, out.SeriesID, true)
	})
	if err != nil {
		return FollowResult{}, fmt.Errorf("%s is on %s's list; the catalog has it after the next sync: %w", id, name, err)
	}
	return res, nil
}

// AddResult is what AddToCatalog did.
type AddResult struct {
	SeriesID int64
	// Added: the series is new to the catalog (and stored unmonitored).
	Added bool
}

// AddToCatalog stores a show in the catalog the way Follow does (metadata lookup, titles,
// IDs, relations) without touching any list: no list provider is called, no list entry is
// written and the list state stays empty. A new series is unmonitored (a library-only
// series: the library scan matches it, the sync never deletes or re-monitors it). A series
// that is already stored is left as it is (Added is false).
func (s *Syncer) AddToCatalog(ctx context.Context, st *store.Store, id provider.ExternalID) (AddResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batches := []Batch{{Entries: []animelist.Entry{{ID: id}}}}
	if err := s.lookupMedia(ctx, st, batches); err != nil {
		return AddResult{}, err
	}
	var res AddResult
	offline, rel := s.Mapping.dbs()
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		m, err := idmap.NewMapper(ctx, tx, offline, rel)
		if err != nil {
			return err
		}
		out, ok, err := place(ctx, m, batches[0], 0)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no metadata provider knows %s", id)
		}
		res.SeriesID, res.Added = out.SeriesID, out.Created
		if !out.Created {
			return nil
		}
		if err := storeEntry(ctx, tx, out.SeriesID, batches[0], 0); err != nil {
			return err
		}
		return tx.SetSeriesMonitored(ctx, out.SeriesID, false)
	})
	if err != nil {
		return AddResult{}, err
	}
	return res, nil
}

// UnfollowHow is what Unfollow does to the list entry.
type UnfollowHow string

// Ways to unfollow.
const (
	// UnfollowPause sets the entry to PAUSED. The default.
	UnfollowPause UnfollowHow = "pause"
	// UnfollowDrop sets the entry to DROPPED.
	UnfollowDrop UnfollowHow = "drop"
	// UnfollowRemove deletes the entry, with its history on the list site; it needs Confirm.
	UnfollowRemove UnfollowHow = "remove"
)

// UnfollowRequest is a series to unfollow.
type UnfollowRequest struct {
	SeriesID int64
	// How is pause, drop or remove; "" is pause.
	How UnfollowHow
	// Account is the list instance to write to; "" resolves it (WriteTarget).
	Account string
	// Confirm must be set for UnfollowRemove.
	Confirm bool
}

// UnfollowResult is what Unfollow did.
type UnfollowResult struct {
	// Account is the list instance written to.
	Account string
	// Status is the entry's status now; "" when it was removed.
	Status animelist.Status
	// WantedBy are the other accounts that still have the series in a status they monitor, in
	// order; the series stays monitored for them.
	WantedBy []string
	// Monitored: the series is still monitored.
	Monitored bool
}

// Unfollow pauses, drops or removes the series' entry on the target account's list and then
// applies the change to the catalog as the next sync would: that account's list entry
// takes the new status (it goes when removed), the series takes the accounts' merged state,
// and it is unmonitored when no account has it in a status it monitors any more. Pausing or dropping needs the series on that account's list in
// the catalog, so Unfollow never adds an entry. Nothing is written when the request is
// refused (ErrRefused).
func (s *Syncer) Unfollow(ctx context.Context, st *store.Store, req UnfollowRequest) (UnfollowResult, error) {
	how := req.How
	if how == "" {
		how = UnfollowPause
	}
	var status animelist.Status
	switch how {
	case UnfollowPause:
		status = animelist.StatusPaused
	case UnfollowDrop:
		status = animelist.StatusDropped
	case UnfollowRemove:
		if !req.Confirm {
			return UnfollowResult{}, refuse("removing a show deletes its entry and history on the list site; confirm it, or pause or drop it instead")
		}
	default:
		return UnfollowResult{}, refuse("unknown way to unfollow %q: pause, drop or remove", how)
	}
	l, w, err := s.WriteTarget(ctx, st, req.Account)
	if err != nil {
		return UnfollowResult{}, err
	}
	name := l.Provider.Name()
	id, err := idIn(ctx, st, l, provider.ExternalID{}, req.SeriesID)
	if err != nil {
		return UnfollowResult{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := st.ListEntriesOf(ctx, req.SeriesID)
	if err != nil {
		return UnfollowResult{}, err
	}
	if how != UnfollowRemove && !slices.ContainsFunc(entries, func(e store.ListEntry) bool { return e.Instance == name }) {
		return UnfollowResult{}, refuse("series %d is not on %s's list", req.SeriesID, name)
	}
	res := UnfollowResult{Account: name}
	progress := 0
	if how == UnfollowRemove {
		err = w.DeleteEntry(ctx, id)
	} else {
		var e animelist.Entry
		e, err = w.SaveEntry(ctx, id, animelist.EntryUpdate{Status: status})
		res.Status, progress = e.Status, e.Progress
	}
	if err != nil {
		return UnfollowResult{}, &siteError{name, err}
	}
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		if res.Status != "" {
			err = tx.SetListEntry(ctx, store.ListEntry{SeriesID: req.SeriesID, Instance: name,
				Status: string(res.Status), Progress: progress})
		} else {
			err = tx.DeleteListEntry(ctx, req.SeriesID, name)
		}
		if err != nil {
			return err
		}
		wanted, err := s.mergeEntries(ctx, tx, req.SeriesID)
		if err != nil {
			return err
		}
		for _, w := range wanted {
			if w != name {
				res.WantedBy = append(res.WantedBy, w)
			}
		}
		if len(wanted) == 0 {
			return tx.SetSeriesMonitored(ctx, req.SeriesID, false)
		}
		sr, err := tx.GetSeries(ctx, req.SeriesID)
		res.Monitored = sr.Monitored
		return err
	})
	if err != nil {
		return UnfollowResult{}, fmt.Errorf("%s's list is changed; the catalog follows with the next sync: %w", name, err)
	}
	return res, nil
}

// RecordEntry stores what one list instance now says about a series after a write to that
// list outside Follow and Unfollow (the progress sync; completing, watchdone), and
// merges the series' list state as a sync would, so the UI shows it before the next sync
// confirms it: the series is unmonitored when no account has it in a status it monitors
// (a COMPLETED entry).
func (s *Syncer) RecordEntry(ctx context.Context, st *store.Store, e store.ListEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return st.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.SetListEntry(ctx, e); err != nil {
			return err
		}
		wanted, err := s.mergeEntries(ctx, tx, e.SeriesID)
		if err != nil || len(wanted) > 0 {
			return err
		}
		return tx.SetSeriesMonitored(ctx, e.SeriesID, false)
	})
}

// mergeEntries sets the series' list state to the merge of the entries of s's accounts
// (MergeStates), whatever their status, as a sync would; with none the series is on no
// list (status "", progress 0). It returns the accounts that have the series in a status
// they monitor, in the order of s.Lists.
func (s *Syncer) mergeEntries(ctx context.Context, tx *store.Tx, sid int64) ([]string, error) {
	entries, err := tx.ListEntriesOf(ctx, sid)
	if err != nil {
		return nil, err
	}
	var states []State
	var wanted []string
	for _, l := range s.Lists {
		name := l.Provider.Name()
		i := slices.IndexFunc(entries, func(e store.ListEntry) bool { return e.Instance == name })
		if i < 0 {
			continue
		}
		status := animelist.Status(entries[i].Status)
		states = append(states, State{Instance: name, Status: status, Progress: entries[i].Progress})
		if slices.Contains(l.Statuses, status) {
			wanted = append(wanted, name)
		}
	}
	if len(states) == 0 {
		return nil, tx.SetSeriesListState(ctx, sid, "", 0)
	}
	status, progress := MergeStates(states, s.Progress)
	return wanted, tx.SetSeriesListState(ctx, sid, string(status), progress)
}

// idIn returns the anime to write to list l: id, which must be of l's namespace, or the ID of
// the series sid in that namespace. Exactly one of them is given.
func idIn(ctx context.Context, st *store.Store, l List, id provider.ExternalID, sid int64) (provider.ExternalID, error) {
	ns := l.Provider.Namespace()
	switch {
	case (id == provider.ExternalID{}) == (sid == 0):
		return provider.ExternalID{}, refuse("give the anime's %s ID or a series", ns)
	case sid == 0:
		if id.Namespace != ns || id.ID == "" {
			return provider.ExternalID{}, refuse("%s takes %s IDs, not %s", l.Provider.Name(), ns, id)
		}
		if ns == provider.NSAniList {
			if n, err := strconv.ParseInt(id.ID, 10, 64); err != nil || n <= 0 || strconv.FormatInt(n, 10) != id.ID {
				return provider.ExternalID{}, refuse("%q is not a valid AniList id", id.ID)
			}
		}
		return id, nil
	}
	if _, err := st.GetSeries(ctx, sid); errors.Is(err, store.ErrNotFound) {
		return provider.ExternalID{}, refuse("no series %d", sid)
	} else if err != nil {
		return provider.ExternalID{}, err
	}
	ids, err := st.ExternalIDsOf(ctx, sid)
	if err != nil {
		return provider.ExternalID{}, err
	}
	if e, ok := store.PickID(ids, string(ns)); ok {
		return provider.ExternalID{Namespace: ns, ID: e.ID}, nil
	}
	return provider.ExternalID{}, refuse("series %d has no %s ID, so %s cannot list it", sid, ns, l.Provider.Name())
}
