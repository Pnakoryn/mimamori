// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Writing the list (ADR 0005 §7.2). AniList tokens have no scopes: a token of the pin flow or
// the code flow may edit the list, so existing connections can write. Every request goes
// through Client.Do, so writes share the rate limiter of the endpoint with the sync.

const saveEntryMutation = `mutation ($mediaId: Int, $status: MediaListStatus, $progress: Int, $score: Float, $startedAt: FuzzyDateInput, $completedAt: FuzzyDateInput) {
  SaveMediaListEntry(mediaId: $mediaId, status: $status, progress: $progress, score: $score, startedAt: $startedAt, completedAt: $completedAt) {
    id
    status
    progress
    media {
      ` + mediaFields + `
    }
  }
}`

const entryIDQuery = `query ($userId: Int, $mediaId: Int) {
  MediaList(userId: $userId, mediaId: $mediaId, type: ANIME) { id }
}`

const deleteEntryMutation = `mutation ($id: Int) {
  DeleteMediaListEntry(id: $id) { deleted }
}`

var (
	_ animelist.ListWriter     = (*listProvider)(nil)
	_ animelist.ProgressWriter = (*listProvider)(nil)
)

// ErrInvalidID means an AniList id that is not in canonical decimal form (leading zeros, a
// sign, whitespace); nothing is sent.
var ErrInvalidID = errors.New("not a valid AniList id")

// mediaID is the AniList media ID of id; an ID of another namespace, or one that is not an
// AniList ID, matches provider.ErrNotFound.
func mediaID(id provider.ExternalID) (int64, error) {
	n, err := strconv.ParseInt(id.ID, 10, 64)
	if id.Namespace != provider.NSAniList || (err == nil && n <= 0) {
		return 0, fmt.Errorf("anilist: %s is not an AniList anime: %w", id, provider.ErrNotFound)
	}
	if err != nil || strconv.FormatInt(n, 10) != id.ID {
		return 0, fmt.Errorf("anilist: %q: %w", id.ID, ErrInvalidID)
	}
	return n, nil
}

// notFound reports whether AniList answered "Not Found." (a media, or a list entry, that does
// not exist).
func notFound(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Status == http.StatusNotFound || slices.ContainsFunc(apiErr.Errors, func(g GraphQLError) bool {
		return g.Status == http.StatusNotFound || g.Message == "Not Found."
	})
}

// fuzzyDate is AniList's FuzzyDateInput for the date of t in local time: Jellyfin's played
// times arrive in UTC, and the owner's calendar day is the local one.
func fuzzyDate(t time.Time) map[string]int {
	y, m, d := t.Local().Date()
	return map[string]int{"year": y, "month": int(m), "day": d}
}

// SaveEntry adds the anime to the token's list or updates its entry: one request. An
// unknown anime matches provider.ErrNotFound; any other refusal (a validation error) is an
// error with AniList's message.
func (p *listProvider) SaveEntry(ctx context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	mid, err := mediaID(id)
	if err != nil {
		return animelist.Entry{}, err
	}
	if !slices.Contains(animelist.Statuses, u.Status) {
		return animelist.Entry{}, fmt.Errorf("anilist: unknown list status %q", u.Status)
	}
	vars := map[string]any{"mediaId": mid, "status": string(u.Status)}
	if u.Progress != nil {
		if *u.Progress < 0 {
			return animelist.Entry{}, fmt.Errorf("anilist: progress %d", *u.Progress)
		}
		vars["progress"] = *u.Progress
	}
	if u.Score != nil && *u.Score > 0 { // 0 is no score: sending it would clear the entry's
		vars["score"] = *u.Score
	}
	if u.StartedAt != nil {
		vars["startedAt"] = fuzzyDate(*u.StartedAt)
	}
	if u.CompletedAt != nil {
		vars["completedAt"] = fuzzyDate(*u.CompletedAt)
	}
	var out struct {
		Saved *struct {
			Status   string `json:"status"`
			Progress int    `json:"progress"`
			Media    Media  `json:"media"`
		} `json:"SaveMediaListEntry"`
	}
	if err := p.c.Do(ctx, saveEntryMutation, vars, &out); err != nil {
		if notFound(err) {
			return animelist.Entry{}, fmt.Errorf("anilist: anime %d: %w", mid, provider.ErrNotFound)
		}
		return animelist.Entry{}, err
	}
	if out.Saved == nil {
		return animelist.Entry{}, fmt.Errorf("anilist: saving anime %d returned no entry", mid)
	}
	m := toMedia(out.Saved.Media)
	if err := m.Check(); err != nil {
		return animelist.Entry{}, fmt.Errorf("anilist: saved entry: %w", err)
	}
	if m.ID != id {
		return animelist.Entry{}, fmt.Errorf("anilist: saving %s returned the entry of %s", id, m.ID)
	}
	return animelist.Entry{ID: m.ID, IDs: m.IDs, Status: animelist.Status(out.Saved.Status),
		Progress: out.Saved.Progress, Media: &m}, nil
}

// DeleteEntry removes the anime from the token's list. AniList deletes by the entry's ID, so
// it reads that first: three requests (Viewer, MediaList, DeleteMediaListEntry), two when the
// anime is not on the list.
func (p *listProvider) DeleteEntry(ctx context.Context, id provider.ExternalID) error {
	mid, err := mediaID(id)
	if err != nil {
		return err
	}
	u, err := p.c.Viewer(ctx)
	if err != nil {
		return err
	}
	var entry struct {
		MediaList *struct {
			ID int64 `json:"id"`
		} `json:"MediaList"`
	}
	if err := p.c.Do(ctx, entryIDQuery, map[string]any{"userId": u.ID, "mediaId": mid}, &entry); err != nil {
		if notFound(err) {
			return nil // not on the list
		}
		return err
	}
	if entry.MediaList == nil || entry.MediaList.ID == 0 {
		return nil
	}
	var out struct {
		Deleted *struct {
			Deleted bool `json:"deleted"`
		} `json:"DeleteMediaListEntry"`
	}
	if err := p.c.Do(ctx, deleteEntryMutation, map[string]any{"id": entry.MediaList.ID}, &out); err != nil {
		if notFound(err) {
			return nil // removed meanwhile
		}
		return err
	}
	if out.Deleted == nil || !out.Deleted.Deleted {
		return fmt.Errorf("anilist: anime %d was not removed from the list", mid)
	}
	return nil
}

// SetProgress implements animelist.ProgressWriter: SaveEntry with a progress.
func (p *listProvider) SetProgress(ctx context.Context, id provider.ExternalID, progress int, status animelist.Status) error {
	_, err := p.SaveEntry(ctx, id, animelist.EntryUpdate{Status: status, Progress: &progress})
	return err
}
