// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

// AniList is the reference adapter of the provider architecture (docs/adr/0002-provider-adapters.md):
// one service that is both a list (animelist.Provider: what the user watches) and a
// metadata source (metadata.Provider: titles, episode counts, airing data, relations by
// ID). The two adapters share the wire client, so a new adapter can be read as a recipe:
//
//   - adapter.go: the declarations (Descriptor, credentials), the factories and what they
//     share (settings, the token read per request, the rate limiter per endpoint)
//   - listprovider.go, metadataprovider.go: the two interfaces, each over the same Client
//   - convert.go: the mapping from the service's types to the shared vocabulary
//   - client.go, auth.go, oauth.go, flow.go: the service itself (GraphQL, rate limits, the
//     token and its OAuth flows), which the adapters leave untouched

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "anilist"`) of both adapters and, for the instance the
// single [anilist] section stands for, its name.
const Type = "anilist"

// CredentialToken and CredentialClientSecret are the keys of the list adapter's credentials.
// The default instance stores them as "anilist.token" and "anilist.client_secret"
// (provider.DefaultSecretNames).
const (
	CredentialToken        = "token"
	CredentialClientSecret = "client_secret"
)

// settings are the keys of an AniList list instance. The metadata adapter takes only url.
type settings struct {
	// URL is the GraphQL endpoint; empty is AniList's. Tests and proxies set it.
	URL string `toml:"url"`
	// ClientID is the API client registered at anilist.co/settings/developer, which the
	// OAuth flows use (the pin flow needs nothing else).
	ClientID string `toml:"client_id"`
	// Statuses are the list statuses whose series the core monitors (it syncs every
	// status); the core reads them.
	Statuses []string `toml:"statuses"`
}

// Option adjusts the clients the adapters build; tests use it to replace the clock.
type Option func(*Options)

// WithSleep replaces the function that waits for the rate limit and between retries.
func WithSleep(sleep func(ctx context.Context, d time.Duration) error) Option {
	return func(o *Options) { o.Sleep = sleep }
}

// Adapter declares the AniList list: an OAuth token (pasted from the pin flow, or obtained
// by the authorization-code flow with the client secret) and the client secret of that
// flow. Instances are not singletons: two accounts are two instances, which share the
// rate limiter of the endpoint.
func Adapter(opts ...Option) animelist.Adapter {
	d := provider.Descriptor{
		Kind:        provider.KindList,
		Type:        Type,
		DisplayName: "AniList",
		APIVersion:  animelist.APIVersion,
		Credentials: []provider.Credential{
			{Key: CredentialToken, Label: "Access token", Kind: provider.CredentialOAuth, Required: true,
				OAuth: []string{"pin", "authorization_code"},
				Help:  "Connect through the pin flow or the authorization-code flow."},
			{Key: CredentialClientSecret, Label: "Client secret", Kind: provider.CredentialPassword,
				Help: "Only for the authorization-code flow; the pin flow needs just the client ID."},
		},
		Fields: []provider.Field{
			{Key: "client_id", Label: "Client ID", Kind: provider.FieldText,
				Help: "The ID of the API client you registered at anilist.co/settings/developer."},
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
			return &listProvider{name: inst.Name, c: newClient(s.URL, deps, tokenFrom(deps), opts)}, nil
		},
	}
}

// MetadataAdapter declares AniList as a metadata provider. Looking media up is public, so
// it has no credentials; it resolves AniList IDs and, through idMal, MyAnimeList IDs.
func MetadataAdapter(opts ...Option) metadata.Adapter {
	return metadata.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindMetadata,
			Type:        Type,
			DisplayName: "AniList",
			APIVersion:  metadata.APIVersion,
		},
		New: func(inst provider.Instance, deps provider.Deps) (metadata.Provider, error) {
			var s struct {
				URL string `toml:"url"`
			}
			if err := inst.Decode(&s); err != nil {
				return nil, err
			}
			return &metaProvider{name: inst.Name, c: newClient(s.URL, deps, nil, opts)}, nil
		},
	}
}

// newClient builds the wire client of an instance. Nothing is contacted.
func newClient(url string, d provider.Deps, token TokenFunc, opts []Option) *Client {
	o := Options{URL: url, HTTPClient: d.HTTP, Token: token, Now: d.Now}
	for _, opt := range opts {
		opt(&o)
	}
	o.lim = limiterFor(url, d.Now)
	return New(o)
}

// tokenFrom reads the token through the instance's credentials on every request, so a
// token saved in the web UI applies without a restart.
func tokenFrom(d provider.Deps) TokenFunc {
	return func(ctx context.Context) (string, error) {
		tok, err := d.SecretValue(ctx, CredentialToken)
		if err != nil {
			return "", fmt.Errorf("anilist: token: %w", err)
		}
		if tok = strings.TrimSpace(tok); tok == "" {
			return "", ErrNoToken
		}
		if strings.HasPrefix(tok, "{") {
			// A second account stores its OAuth credential as the JSON record.
			t, err := oauth.Parse(tok)
			if err != nil || t.AccessToken == "" {
				return "", fmt.Errorf("anilist: token: stored OAuth record is unreadable: %w", ErrNoToken)
			}
			return t.AccessToken, nil
		}
		return tok, nil
	}
}
