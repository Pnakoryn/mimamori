// SPDX-License-Identifier: GPL-3.0-or-later

// Package follow follows and unfollows a series (docs/adr/0005-agent-access.md §7.4) for
// the API, the UI and the MCP tools alike. The list Syncer writes the one entry to the list
// and straight into the catalog, so the series is wanted without waiting for a sync.
//
// Refusals of listsync (several writable accounts, no account can write, remove without
// confirm) are returned as they are, so the caller can tell them apart with errors.Is.
package follow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// ErrNoLists is returned when the process has no list Syncer to write through.
var ErrNoLists = errors.New("no list instances are configured in this process")

// InvalidError is a request the caller can correct; nothing was written.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// Service follows and unfollows.
type Service struct {
	Store *store.Store
	// Lists writes the list entries; nil: every call fails with ErrNoLists.
	Lists *listsync.Syncer
	// Settings saves the series' download choice and gives the gates the next check uses.
	Settings *settings.Writer
	// CheckNow starts a check and says what happened (Request.CheckNow); may be nil.
	CheckNow func(ctx context.Context) string
	// Next returns the due times of the scheduled jobs; may be nil.
	Next func() map[orchestrator.Kind]time.Time
}

// Request is a follow: the show by its AniList ID, by an ID in another namespace, or a
// series of the catalog.
type Request struct {
	AnilistID  int64
	ExternalID provider.ExternalID
	SeriesID   int64
	Status     string
	Account    string
	// Download is the series' own choice of what to download (gates.SeriesChoices); empty
	// leaves it as it is.
	Download string
	CheckNow bool
}

// Followed is what a follow did.
type Followed struct {
	SeriesID    int64
	SeriesTitle string
	Account     string
	Status      animelist.Status
	Added       bool
	Monitored   bool
	// WantedCount and Wanted are the episodes the next check would look for, after the gates.
	WantedCount int
	Wanted      string
	// Check is what CheckNow did ("" when not asked).
	Check string
	Next  map[orchestrator.Kind]time.Time
}

// Follow follows a show and sets the series' download choice.
func (f *Service) Follow(ctx context.Context, in Request) (*Followed, error) {
	if f.Lists == nil {
		return nil, ErrNoLists
	}
	var id provider.ExternalID
	switch {
	case in.AnilistID != 0:
		id = provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.FormatInt(in.AnilistID, 10)}
	case in.ExternalID.ID != "":
		id = in.ExternalID
	case in.SeriesID != 0:
	default:
		return nil, &InvalidError{Msg: "give anilist_id or series_id"}
	}
	if in.Download != "" { // checked before anything is written
		if _, err := gates.SeriesChoicePatch(in.Download); err != nil {
			return nil, &InvalidError{Msg: fmt.Sprintf("download: %v", err)}
		}
	}
	req := listsync.FollowRequest{ID: id, SeriesID: in.SeriesID, Status: animelist.Status(in.Status), Account: in.Account}
	res, err := f.Lists.Follow(ctx, f.Store, req)
	if err != nil {
		return nil, err
	}
	if in.Download != "" {
		if err := f.Settings.SetSeriesChoice(ctx, res.SeriesID, in.Download); err != nil {
			return nil, err
		}
	}
	b := &Followed{SeriesID: res.SeriesID, Account: res.Account, Status: res.Entry.Status,
		Added: res.Added, Monitored: true}
	if sr, err := f.Store.GetSeries(ctx, res.SeriesID); err == nil {
		b.SeriesTitle = sr.Title()
	}
	c := wanted.New(f.Store, nil)
	c.SetGates(f.Settings.Effective(ctx).Gates)
	if wr, err := c.Series(ctx, res.SeriesID); err == nil {
		b.WantedCount, b.Wanted = len(wr.Wanted), wr.WantedRanges()
	}
	if in.CheckNow && f.CheckNow != nil {
		b.Check = f.CheckNow(ctx)
	}
	if f.Next != nil {
		b.Next = f.Next()
	}
	return b, nil
}

// AddedLibrary is what AddLibrary did.
type AddedLibrary struct {
	SeriesID    int64
	SeriesTitle string
	// Added: the series is new to the catalog; false: it was stored already and is unchanged.
	Added bool
}

// AddLibrary stores an AniList show in the catalog as a library-only series (unmonitored,
// on no list), so a library folder can be matched to it. It writes to no list and needs no
// list account; an existing series, followed or not, is left as it is.
func (f *Service) AddLibrary(ctx context.Context, anilistID int64) (*AddedLibrary, error) {
	if f.Lists == nil {
		return nil, ErrNoLists
	}
	if anilistID <= 0 {
		return nil, &InvalidError{Msg: "give anilist_id"}
	}
	id := provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.FormatInt(anilistID, 10)}
	res, err := f.Lists.AddToCatalog(ctx, f.Store, id)
	if err != nil {
		return nil, err
	}
	b := &AddedLibrary{SeriesID: res.SeriesID, Added: res.Added}
	if sr, err := f.Store.GetSeries(ctx, res.SeriesID); err == nil {
		b.SeriesTitle = sr.Title()
	}
	return b, nil
}

// UnfollowRequest is an unfollow of a series: how is pause, drop or remove (remove needs
// confirm).
type UnfollowRequest struct {
	How     string
	Account string
	Confirm bool
}

// Unfollowed is what an unfollow did: the account it wrote to, the entry's status now, the
// other accounts that still want the series and whether it stays monitored.
type Unfollowed struct {
	SeriesID    int64
	SeriesTitle string
	Account     string
	Status      animelist.Status
	WantedBy    []string
	Monitored   bool
}

// Unfollow pauses, drops or removes a series' entry.
func (f *Service) Unfollow(ctx context.Context, id int64, in UnfollowRequest) (*Unfollowed, error) {
	if f.Lists == nil {
		return nil, ErrNoLists
	}
	req := listsync.UnfollowRequest{SeriesID: id, How: listsync.UnfollowHow(in.How),
		Account: in.Account, Confirm: in.Confirm}
	res, err := f.Lists.Unfollow(ctx, f.Store, req)
	if err != nil {
		return nil, err
	}
	b := &Unfollowed{SeriesID: id, Account: res.Account, Status: res.Status,
		WantedBy: res.WantedBy, Monitored: res.Monitored}
	if sr, err := f.Store.GetSeries(ctx, id); err == nil {
		b.SeriesTitle = sr.Title()
	}
	return b, nil
}
