// SPDX-License-Identifier: GPL-3.0-or-later

package mal

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// listProvider is the MyAnimeList list of one account: animelist.Provider over a Client.
type listProvider struct {
	name string
	c    *Client
}

var (
	_ animelist.Provider       = (*listProvider)(nil)
	_ animelist.ListWriter     = (*listProvider)(nil)
	_ animelist.ProgressWriter = (*listProvider)(nil)
	_ provider.Checker         = (*listProvider)(nil)
)

func (p *listProvider) Name() string                  { return p.name }
func (p *listProvider) Namespace() provider.Namespace { return provider.NSMAL }

// Capabilities: the list call has no relations or airing data, so the catalog still gets
// its media from the metadata providers (no Media capability); the API v2 can write the
// list (PATCH/DELETE my_list_status), so both WriteProgress and WriteList are on.
func (p *listProvider) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{WriteProgress: true, WriteList: true}
}

// Viewer returns the account the token belongs to.
func (p *listProvider) Viewer(ctx context.Context) (animelist.Account, error) {
	u, err := p.c.Viewer(ctx)
	if err != nil {
		return animelist.Account{}, err
	}
	return animelist.Account{ID: strconv.FormatInt(u.ID, 10), Name: u.Name}, nil
}

// Check implements provider.Checker: the token is accepted.
func (p *listProvider) Check(ctx context.Context) error {
	_, err := p.Viewer(ctx)
	return err
}

// List fetches the whole list of the token's user, page after page. The API filters by one
// status at most, and a rewatch is a "watching" entry here (REPEATING), so the adapter
// always fetches everything and filters itself. A page that fails fails the call.
func (p *listProvider) List(ctx context.Context, statuses []animelist.Status) ([]animelist.Entry, error) {
	items, err := p.c.FetchList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]animelist.Entry, 0, len(items))
	seen := make(map[int64]bool, len(items))
	for _, it := range items {
		if it.Node.ID <= 0 {
			return nil, errors.New("myanimelist: a list entry has no ID") // skipping it would unmonitor a series
		}
		if seen[it.Node.ID] {
			continue
		}
		seen[it.Node.ID] = true
		st, err := toStatus(it.ListStatus)
		if err != nil {
			return nil, fmt.Errorf("myanimelist: entry %d: %w", it.Node.ID, err)
		}
		if len(statuses) > 0 && !slices.Contains(statuses, st) {
			continue
		}
		id := provider.ExternalID{Namespace: provider.NSMAL, ID: strconv.FormatInt(it.Node.ID, 10)}
		e := animelist.Entry{ID: id, IDs: provider.IDs{id}, Status: st, Progress: max(it.ListStatus.NumEpisodesWatched, 0)}
		if t, err := time.Parse(time.RFC3339, it.ListStatus.UpdatedAt); err == nil {
			e.UpdatedAt = t.UTC()
		}
		out = append(out, e)
	}
	return out, nil
}

// toStatus maps MyAnimeList's list status onto the shared (AniList) vocabulary. A rewatch
// (is_rewatching: MyAnimeList lists the entry as watching) is REPEATING. An unknown status
// is an error: skipping the entry would unmonitor its series.
func toStatus(s ListStatus) (animelist.Status, error) {
	switch s.Status {
	case "watching", "completed":
		if s.IsRewatching {
			return animelist.StatusRepeating, nil
		}
		if s.Status == "completed" {
			return animelist.StatusCompleted, nil
		}
		return animelist.StatusCurrent, nil
	case "plan_to_watch":
		return animelist.StatusPlanning, nil
	case "on_hold":
		return animelist.StatusPaused, nil
	case "dropped":
		return animelist.StatusDropped, nil
	}
	return "", fmt.Errorf("unknown list status %q", s.Status)
}

// malID is the MyAnimeList anime ID of id; an ID of another namespace, or one that is not a
// MyAnimeList ID, matches provider.ErrNotFound.
func malID(id provider.ExternalID) (int64, error) {
	n, err := strconv.ParseInt(id.ID, 10, 64)
	if id.Namespace != provider.NSMAL || err != nil || n <= 0 {
		return 0, fmt.Errorf("myanimelist: %s is not a MyAnimeList anime: %w", id, provider.ErrNotFound)
	}
	return n, nil
}

// toForm is the inverse of toStatus: the form body for my_list_status that the API reads back
// as the shared status. An unknown status is an error, so no request is sent. num_watched_episodes
// (the request's name; the answer calls it num_episodes_watched)
// is sent only when progress is not nil (nil keeps the entry's; a new entry starts at 0).
func toForm(status animelist.Status, progress *int) (url.Values, error) {
	var st, re string
	switch status {
	case animelist.StatusCurrent:
		st, re = "watching", "false"
	case animelist.StatusRepeating:
		st, re = "watching", "true"
	case animelist.StatusCompleted:
		st, re = "completed", "false"
	case animelist.StatusPlanning:
		st = "plan_to_watch"
	case animelist.StatusPaused:
		st = "on_hold"
	case animelist.StatusDropped:
		st = "dropped"
	default:
		return nil, fmt.Errorf("myanimelist: unknown list status %q", status)
	}
	form := url.Values{"status": {st}}
	if re != "" {
		form["is_rewatching"] = []string{re}
	}
	if progress != nil {
		if *progress < 0 {
			return nil, fmt.Errorf("myanimelist: progress %d", *progress)
		}
		form["num_watched_episodes"] = []string{strconv.Itoa(*progress)}
	}
	return form, nil
}

// entryFrom builds the entry the list now has from the list status the API answered, the same
// way List builds it.
func entryFrom(aid int64, ls ListStatus) (animelist.Entry, error) {
	st, err := toStatus(ls)
	if err != nil {
		return animelist.Entry{}, fmt.Errorf("myanimelist: saved entry: %w", err)
	}
	id := provider.ExternalID{Namespace: provider.NSMAL, ID: strconv.FormatInt(aid, 10)}
	e := animelist.Entry{ID: id, IDs: provider.IDs{id}, Status: st, Progress: max(ls.NumEpisodesWatched, 0)}
	if t, err := time.Parse(time.RFC3339, ls.UpdatedAt); err == nil {
		e.UpdatedAt = t.UTC()
	}
	return e, nil
}

// SaveEntry adds the anime to the token's list or updates its entry: one PATCH. An unknown
// anime matches provider.ErrNotFound; rejected credentials match provider.ErrUnauthorized.
func (p *listProvider) SaveEntry(ctx context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	if f := u.AniListOnly(); f != "" {
		return animelist.Entry{}, fmt.Errorf("mal: writing the %s is not supported", f)
	}
	aid, err := malID(id)
	if err != nil {
		return animelist.Entry{}, err
	}
	form, err := toForm(u.Status, u.Progress)
	if err != nil {
		return animelist.Entry{}, err
	}
	var ls ListStatus
	if err := p.c.UpdateListStatus(ctx, aid, form, &ls); err != nil {
		return animelist.Entry{}, err
	}
	return entryFrom(aid, ls)
}

// DeleteEntry removes the anime from the token's list; no entry is not an error.
func (p *listProvider) DeleteEntry(ctx context.Context, id provider.ExternalID) error {
	aid, err := malID(id)
	if err != nil {
		return err
	}
	if err := p.c.DeleteListStatus(ctx, aid); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil // not on the list
		}
		return err
	}
	return nil
}

// SetProgress implements animelist.ProgressWriter: SaveEntry with a progress.
func (p *listProvider) SetProgress(ctx context.Context, id provider.ExternalID, progress int, status animelist.Status) error {
	_, err := p.SaveEntry(ctx, id, animelist.EntryUpdate{Status: status, Progress: &progress})
	return err
}
