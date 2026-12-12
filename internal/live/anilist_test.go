// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import (
	"context"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
)

// expiryWarn is how far ahead of the token's expiry the suite starts to complain.
const expiryWarn = 14 * 24 * time.Hour

func TestAniList(t *testing.T) {
	e := loadEnv(t)
	if e.AniListToken == "" {
		t.Skip("E2E_ANILIST_TOKEN (or E2E_ANILIST_TOKEN_FILE) not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cl := anilist.New(anilist.Options{Token: func(context.Context) (string, error) { return e.AniListToken, nil }})

	var user anilist.User
	t.Run("viewer", func(t *testing.T) {
		var err error
		if user, err = cl.Viewer(ctx); err != nil {
			fatalf(t, e, "Viewer: %v", err)
		}
		logf(t, e, "authenticated as %s (id %d)", user.Name, user.ID)
	})
	if user.ID == 0 {
		t.Skip("no viewer, skipping the list query")
	}
	t.Run("list", func(t *testing.T) {
		entries, err := cl.FetchList(ctx, user.ID, []string{"CURRENT"})
		if err != nil {
			fatalf(t, e, "MediaListCollection: %v", err)
		}
		for _, en := range entries {
			if en.Media.ID == 0 {
				fatalf(t, e, "list entry without a media id: %+v", en)
			}
		}
		logf(t, e, "%d entries currently watching", len(entries))
	})
	t.Run("rate-limit", func(t *testing.T) {
		rem, ok := cl.RateLimit()
		if !ok {
			fatalf(t, e, "AniList sent no X-RateLimit-Remaining header")
		}
		logf(t, e, "%d requests left in the current window", rem)
	})
	t.Run("token-expiry", func(t *testing.T) {
		exp, ok := anilist.TokenExpiry(e.AniListToken)
		if !ok {
			t.Skip("token is not a JWT, expiry unknown")
		}
		left := time.Until(exp)
		switch {
		case left <= 0:
			fatalf(t, e, "token expired on %s", exp.Format(time.DateOnly))
		case left < expiryWarn:
			logf(t, e, "WARNING: token expires in %d days (%s); renew it with `mimamori auth anilist`", int(left.Hours()/24), exp.Format(time.DateOnly))
		default:
			logf(t, e, "token valid for another %d days", int(left.Hours()/24))
		}
	})
}
