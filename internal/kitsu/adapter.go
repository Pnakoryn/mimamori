// SPDX-License-Identifier: GPL-3.0-or-later

// Package kitsu is the Kitsu list adapter (animelist.Provider, type = "kitsu"): the
// library entries of the account, read through Kitsu's JSON:API, with the entry's own
// Kitsu ID and the cross references of its mappings (MyAnimeList, AniList, AniDB) so the
// same show on another list is one series. It follows the layout of the reference adapter
// (internal/anilist): adapter.go declares and builds, list.go is the interface, client.go
// the wire.
//
// Kitsu's OAuth is the password grant (the user's email and password are exchanged once
// for a token; the password is not kept) with a refresh token, against Kitsu's public
// client, so there is no client to register. A token can also be pasted.
package kitsu

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "kitsu"`).
const Type = "kitsu"

// CredentialToken is the key of the OAuth token set.
const CredentialToken = "token"

// settings are the keys of a Kitsu list instance.
type settings struct {
	// URL is the API root; empty is Kitsu's. Tests and proxies set it.
	URL string `toml:"url"`
	// TokenURL is the OAuth token endpoint used to refresh; empty is Kitsu's.
	TokenURL string `toml:"token_url"`
	// Statuses are the list statuses whose series the core monitors (it syncs every
	// status); the core reads them.
	Statuses []string `toml:"statuses"`
}

// Option adjusts the clients the adapter builds; tests use it to replace the clock.
type Option func(*options)

type options struct {
	sleep func(ctx context.Context, d time.Duration) error
}

// WithSleep replaces the function that waits for the rate limit and between retries.
func WithSleep(sleep func(ctx context.Context, d time.Duration) error) Option {
	return func(o *options) { o.sleep = sleep }
}

// Adapter declares the Kitsu list: one OAuth credential, obtained by the password grant
// (email and password, exchanged once) or pasted, and refreshed when it nears its expiry.
func Adapter(opts ...Option) animelist.Adapter {
	d := provider.Descriptor{
		Kind:        provider.KindList,
		Type:        Type,
		DisplayName: "Kitsu",
		APIVersion:  animelist.APIVersion,
		Frozen:      true,
		Credentials: []provider.Credential{
			{Key: CredentialToken, Label: "Kitsu account", Kind: provider.CredentialOAuth, Required: true,
				OAuth:     []string{provider.FlowPassword, provider.FlowPin},
				OAuthSpec: &provider.OAuthSpec{TokenURL: TokenEndpoint},
				Help: "Sign in with your Kitsu email and password; only the token Kitsu returns is kept, " +
					"and it is refreshed automatically."},
		},
	}
	return animelist.Adapter{
		Descriptor: d,
		New: func(inst provider.Instance, deps provider.Deps) (animelist.Provider, error) {
			var s settings
			if err := inst.Decode(&s, d.Credentials...); err != nil {
				return nil, err
			}
			for _, st := range s.Statuses {
				if !slices.Contains(animelist.Statuses, animelist.Status(st)) {
					return nil, fmt.Errorf("%s: unknown status %q", inst, st)
				}
			}
			var o options
			for _, opt := range opts {
				opt(&o)
			}
			now := deps.Now
			if now == nil {
				now = time.Now
			}
			base := s.URL
			if base == "" {
				base = APIEndpoint
			}
			gap := defaultInterval
			src := tokenSource(deps, s.TokenURL, now)
			c := newClient(base, deps.HTTP, tokenFrom(src), limiterFor(base, gap, now), o.sleep)
			return &listProvider{name: inst.Name, c: c, deps: deps}, nil
		},
	}
}

// tokenSource reads the stored token on every request and refreshes it shortly before it
// expires, storing the new token set back (when the credential is not set by the
// configuration, which cannot be written).
func tokenSource(d provider.Deps, tokenURL string, now func() time.Time) *oauth.Source {
	if tokenURL == "" {
		tokenURL = TokenEndpoint
	}
	src := &oauth.Source{
		Get: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, CredentialToken) },
		Client: func(context.Context) (*oauth.Client, error) {
			return &oauth.Client{TokenURL: tokenURL, HTTP: d.HTTP, Now: now}, nil
		},
		Now: now,
	}
	if d.SetSecret != nil {
		src.Put = func(ctx context.Context, v string) error { return d.SetSecret(ctx, CredentialToken, v) }
	}
	return src
}

// tokenFrom adapts the source to a request's token; a missing or unrefreshable token
// matches provider.ErrUnauthorized.
func tokenFrom(src *oauth.Source) TokenFunc {
	return func(ctx context.Context) (string, error) {
		tok, err := src.Token(ctx)
		switch {
		case err == nil:
			return strings.TrimSpace(tok), nil
		case errors.Is(err, oauth.ErrNotConnected), errors.Is(err, oauth.ErrExpired):
			return "", fmt.Errorf("%w: %w", ErrUnauthorized, err)
		}
		return "", fmt.Errorf("kitsu: token: %w", err)
	}
}
