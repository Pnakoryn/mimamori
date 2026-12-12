// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// listProvider is the AniList list of one account: animelist.Provider over a Client.
type listProvider struct {
	name string
	c    *Client
}

var (
	_ animelist.Provider = (*listProvider)(nil)
	_ provider.Checker   = (*listProvider)(nil)
)

func (p *listProvider) Name() string                  { return p.name }
func (p *listProvider) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities: entries carry their media, so the catalog needs no lookups, and the list can
// be written (write.go).
func (p *listProvider) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{Media: true, WriteProgress: true, WriteList: true}
}

// Viewer returns the account the token belongs to, with the token's expiry when it is a JWT
// (AniList's are).
func (p *listProvider) Viewer(ctx context.Context) (animelist.Account, error) {
	u, err := p.c.Viewer(ctx)
	if err != nil {
		return animelist.Account{}, err
	}
	a := animelist.Account{ID: strconv.Itoa(u.ID), Name: u.Name, ScoreFormat: u.MediaListOptions.ScoreFormat}
	a.Expires, _ = p.TokenExpiry(ctx)
	return a, nil
}

// List fetches the whole list of the token's user in chunks of 500 entries, one request
// each, preceded by the Viewer request; with no statuses it fetches every status. An entry
// on several lists (custom lists) is returned once.
func (p *listProvider) List(ctx context.Context, statuses []animelist.Status) ([]animelist.Entry, error) {
	u, err := p.c.Viewer(ctx)
	if err != nil {
		return nil, err
	}
	var want []string
	for _, s := range statuses {
		want = append(want, string(s))
	}
	es, err := p.c.FetchList(ctx, u.ID, want)
	if err != nil {
		return nil, err
	}
	out := make([]animelist.Entry, 0, len(es))
	for _, e := range es {
		m := toMedia(e.Media)
		if err := m.Check(); err != nil {
			return nil, fmt.Errorf("anilist: %w", err) // a short list would unmonitor series
		}
		out = append(out, animelist.Entry{
			ID: m.ID, IDs: m.IDs, Status: animelist.Status(e.Status), Progress: e.Progress, Media: &m,
		})
	}
	return out, nil
}

// Check implements provider.Checker: the token is accepted.
func (p *listProvider) Check(ctx context.Context) error {
	_, err := p.Viewer(ctx)
	return err
}

// RateLimit reports the requests left in AniList's current window, as the last response
// said; the doctor shows it.
func (p *listProvider) RateLimit() (remaining int, ok bool) { return p.c.RateLimit() }

// TokenExpiry is when the token expires, for the reminder that precedes it; ok is false
// when there is no token or its expiry is not known.
func (p *listProvider) TokenExpiry(ctx context.Context) (t time.Time, ok bool) {
	if p.c.token == nil {
		return time.Time{}, false
	}
	tok, err := p.c.token(ctx)
	if err != nil {
		return time.Time{}, false
	}
	return TokenExpiry(tok)
}
