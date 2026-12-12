// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"errors"
)

// User is the authenticated AniList user.
type User struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// MediaListOptions carries the account's score format.
	MediaListOptions struct {
		ScoreFormat string `json:"scoreFormat"`
	} `json:"mediaListOptions"`
}

const viewerQuery = `query { Viewer { id name mediaListOptions { scoreFormat } } }`

// Viewer returns the user the token belongs to.
func (c *Client) Viewer(ctx context.Context) (User, error) {
	var out struct {
		Viewer *User `json:"Viewer"`
	}
	if err := c.Do(ctx, viewerQuery, nil, &out); err != nil {
		return User{}, err
	}
	if out.Viewer == nil {
		return User{}, errors.New("anilist: Viewer returned no user (is the token valid?)")
	}
	return *out.Viewer, nil
}
