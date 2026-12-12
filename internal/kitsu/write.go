// SPDX-License-Identifier: GPL-3.0-or-later

package kitsu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Writing the list (ADR 0005 §7.2). Kitsu's JSON:API needs a lookup before a write and a
// POST that must not be retried on 5xx.

var (
	_ animelist.ListWriter     = (*listProvider)(nil)
	_ animelist.ProgressWriter = (*listProvider)(nil)
)

// kitsuAnimeID parses the anime ID from an entry ID of the Kitsu namespace. An ID of another
// namespace, or one that is not a positive integer, matches provider.ErrNotFound.
func kitsuAnimeID(id provider.ExternalID) (int64, error) {
	if id.Namespace != provider.NSKitsu {
		return 0, fmt.Errorf("kitsu: %s is not a Kitsu anime: %w", id, provider.ErrNotFound)
	}
	n, err := strconv.ParseInt(id.ID, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("kitsu: %s is not a Kitsu anime: %w", id, provider.ErrNotFound)
	}
	return n, nil
}

// statusAttr maps an animelist status onto Kitsu's status and reconsuming flags.
func statusAttr(s animelist.Status) (string, bool) {
	switch s {
	case animelist.StatusCurrent:
		return "current", false
	case animelist.StatusRepeating:
		return "current", true
	case animelist.StatusPlanning:
		return "planned", false
	case animelist.StatusCompleted:
		return "completed", false
	case animelist.StatusPaused:
		return "on_hold", false
	case animelist.StatusDropped:
		return "dropped", false
	}
	return "", false
}

// viewerID returns the viewer account ID; the caller caches it.
func (p *listProvider) viewerID(ctx context.Context) (string, error) {
	acc, err := p.viewer(ctx)
	if err != nil {
		return "", err
	}
	return acc.ID, nil
}

// findEntry looks up the library entry for the viewer and anime ID; nil when not found.
func (p *listProvider) findEntry(ctx context.Context, userID string, animeID int64) (*resource, error) {
	q := url.Values{
		"filter[user_id]":  {userID},
		"filter[anime_id]": {strconv.FormatInt(animeID, 10)},
		"filter[kind]":     {"anime"},
		"page[limit]":      {"1"},
	}
	var doc document
	if err := p.c.get(ctx, "/library-entries", q, &doc); err != nil {
		return nil, err
	}
	if len(doc.Data) == 0 {
		return nil, nil
	}
	return &doc.Data[0], nil
}

// SaveEntry adds the anime to the list, or updates its entry: the status, and the progress
// when it is not nil (a new entry starts at 0). It returns the entry as the list now has it.
func (p *listProvider) SaveEntry(ctx context.Context, id provider.ExternalID, u animelist.EntryUpdate) (animelist.Entry, error) {
	if f := u.AniListOnly(); f != "" {
		return animelist.Entry{}, fmt.Errorf("kitsu: writing the %s is not supported", f)
	}
	animeID, err := kitsuAnimeID(id)
	if err != nil {
		return animelist.Entry{}, err
	}
	status, reconsuming := statusAttr(u.Status)
	if status == "" {
		return animelist.Entry{}, fmt.Errorf("kitsu: unknown status %q", u.Status)
	}
	userID, err := p.viewerID(ctx)
	if err != nil {
		return animelist.Entry{}, err
	}

	// Find existing entry.
	existing, err := p.findEntry(ctx, userID, animeID)
	if err != nil {
		return animelist.Entry{}, err
	}

	if existing != nil {
		// Update: PATCH /library-entries/<id>.
		body := map[string]any{
			"data": map[string]any{
				"type": "libraryEntries",
				"id":   existing.ID,
				"attributes": map[string]any{
					"status":      status,
					"reconsuming": reconsuming,
				},
			},
		}
		if u.Progress != nil {
			body["data"].(map[string]any)["attributes"].(map[string]any)["progress"] = *u.Progress
		}
		var resp libraryEntryResponse
		if err := p.c.send(ctx, http.MethodPatch, "/library-entries/"+existing.ID, body, &resp); err != nil {
			return animelist.Entry{}, err
		}
		return parseEntry(resp.Data, animeID)
	}

	// Create: POST /library-entries.
	progress := 0
	if u.Progress != nil {
		progress = *u.Progress
	}
	body := map[string]any{
		"data": map[string]any{
			"type": "libraryEntries",
			"attributes": map[string]any{
				"status":      status,
				"reconsuming": reconsuming,
				"progress":    progress,
			},
			"relationships": map[string]any{
				"user": map[string]any{
					"data": map[string]any{
						"type": "users",
						"id":   userID,
					},
				},
				"anime": map[string]any{
					"data": map[string]any{
						"type": "anime",
						"id":   strconv.FormatInt(animeID, 10),
					},
				},
			},
		},
	}
	var resp libraryEntryResponse
	if err := p.c.send(ctx, http.MethodPost, "/library-entries", body, &resp); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusUnprocessableEntity) {
			return animelist.Entry{}, fmt.Errorf("kitsu: anime %d: %w", animeID, provider.ErrNotFound)
		}
		return animelist.Entry{}, err
	}
	return parseEntry(resp.Data, animeID)
}

// DeleteEntry removes the anime from the list; no entry is not an error.
func (p *listProvider) DeleteEntry(ctx context.Context, id provider.ExternalID) error {
	animeID, err := kitsuAnimeID(id)
	if err != nil {
		return err
	}
	userID, err := p.viewerID(ctx)
	if err != nil {
		return err
	}
	existing, err := p.findEntry(ctx, userID, animeID)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil
	}
	var resp document
	err = p.c.send(ctx, http.MethodDelete, "/library-entries/"+existing.ID, nil, &resp)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil // already gone
	}
	return err
}

// SetProgress implements animelist.ProgressWriter: SaveEntry with a progress.
func (p *listProvider) SetProgress(ctx context.Context, id provider.ExternalID, progress int, status animelist.Status) error {
	_, err := p.SaveEntry(ctx, id, animelist.EntryUpdate{Status: status, Progress: &progress})
	return err
}

// parseEntry converts the answer to a write into an animelist.Entry for the anime that was
// written. Kitsu answers a write without relationship data (only links, unless the request
// asks for an include), so the anime ID comes from the request, not from the answer.
func parseEntry(r resource, animeID int64) (animelist.Entry, error) {
	var a struct {
		Status      string `json:"status"`
		Progress    int    `json:"progress"`
		Reconsuming bool   `json:"reconsuming"`
		UpdatedAt   string `json:"updatedAt"`
	}
	if err := json.Unmarshal(r.Attributes, &a); err != nil {
		return animelist.Entry{}, errors.New("kitsu: a library entry has unreadable attributes")
	}
	status, ok := statusOf(a.Status, a.Reconsuming)
	if !ok {
		return animelist.Entry{}, fmt.Errorf("kitsu: library entry has unknown status %q", a.Status)
	}
	e := animelist.Entry{
		ID:       provider.ExternalID{Namespace: provider.NSKitsu, ID: strconv.FormatInt(animeID, 10)},
		Status:   status,
		Progress: max(a.Progress, 0),
	}
	if t, err := time.Parse(time.RFC3339, a.UpdatedAt); err == nil {
		e.UpdatedAt = t
	}
	e.IDs = provider.IDs{e.ID}
	return e, nil
}

// libraryEntryResponse is the JSON:API document returned by a single-entry request.
type libraryEntryResponse struct {
	Data resource `json:"data"`
}
