// SPDX-License-Identifier: GPL-3.0-or-later

// Package mal is the MyAnimeList list adapter (API v2): the user's anime list with its
// statuses and progress, read through OAuth 2.0 with PKCE. It follows the layout of the
// reference adapter, internal/anilist:
//
//   - adapter.go: the declaration (Descriptor, credentials), the factory, the token source
//   - listprovider.go: animelist.Provider over Client; the status mapping
//   - client.go: the HTTP client (paging, rate limit, retries, 401 handling)
//
// MyAnimeList's list call does not return what the catalog needs from a Media (no
// relations, no airing data), so the adapter has no Media capability: the sync looks the
// entries up through the metadata providers by their MAL IDs.
package mal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "myanimelist"`).
const Type = "myanimelist"

// Production endpoints.
const (
	// APIURL is the base of the API v2.
	APIURL = "https://api.myanimelist.net/v2"
	// AuthorizeEndpoint and TokenEndpoint are MyAnimeList's OAuth 2.0 endpoints.
	AuthorizeEndpoint = "https://myanimelist.net/v1/oauth2/authorize"
	TokenEndpoint     = "https://myanimelist.net/v1/oauth2/token" //nolint:gosec // G101: OAuth endpoint URL, not a credential
)

// The keys of the adapter's credentials; the secret names are lists.<instance>.<key>.
const (
	CredentialClientID     = "client_id"
	CredentialClientSecret = "client_secret"
	CredentialToken        = "token"
)

// settings are the keys of a MyAnimeList list instance.
type settings struct {
	// URL is the API base; empty is MyAnimeList's. Tests and proxies set it.
	URL string `toml:"url"`
	// Statuses are the list statuses whose series the core monitors (it syncs every
	// status); the core reads them.
	Statuses []string `toml:"statuses"`
}

// Option adjusts the clients the adapter builds; tests use it to replace the waits and the
// token endpoint.
type Option func(*Options)

// WithSleep replaces the function that waits for the rate limit and between retries.
func WithSleep(sleep func(ctx context.Context, d time.Duration) error) Option {
	return func(o *Options) { o.Sleep = sleep }
}

// WithTokenURL replaces the token endpoint that refreshing uses.
func WithTokenURL(u string) Option { return func(o *Options) { o.TokenURL = u } }

// Adapter declares the MyAnimeList list. The API client (registered at
// myanimelist.net/apiconfig) is the credential client_id, and client_secret when the client
// has one (app type web); the token is obtained by the PKCE flow in Settings, Lists,
// and refreshed automatically. Instances are not singletons: two accounts are two instances,
// which share the request pacing of the endpoint.
func Adapter(opts ...Option) animelist.Adapter {
	d := provider.Descriptor{
		Kind:        provider.KindList,
		Type:        Type,
		DisplayName: "MyAnimeList",
		APIVersion:  animelist.APIVersion,
		Frozen:      true,
		Credentials: []provider.Credential{
			{Key: CredentialClientID, Label: "Client ID", Kind: provider.CredentialAPIKey, Required: true,
				Help: "The client ID of the API client you registered at myanimelist.net/apiconfig."},
			{Key: CredentialClientSecret, Label: "Client secret", Kind: provider.CredentialPassword,
				Help: "Only if your API client has one (app type web); app type other has none."},
			{Key: CredentialToken, Label: "Access token", Kind: provider.CredentialOAuth, Required: true,
				OAuth: []string{provider.FlowPKCE},
				OAuthSpec: &provider.OAuthSpec{
					AuthURL: AuthorizeEndpoint, TokenURL: TokenEndpoint,
					ClientIDKey: CredentialClientID, ClientSecretKey: CredentialClientSecret,
					PKCEPlain: true, // MyAnimeList supports only the plain challenge method
				},
				Help: "Connect with the button; the token is renewed automatically."},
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
			o := Options{URL: s.URL, HTTPClient: deps.HTTP, Now: deps.Now}
			for _, opt := range opts {
				opt(&o)
			}
			o.Token = tokenSource(deps, o).Token
			return &listProvider{name: inst.Name, c: newClient(o)}, nil
		},
	}
}

// tokenSource reads the stored token set on every request and refreshes it shortly before
// it expires, storing the new set where it came from, so a token connected or renewed in the
// web UI applies without a restart and a refresh survives one.
func tokenSource(d provider.Deps, o Options) *oauth.Source {
	tokenURL := o.TokenURL
	if tokenURL == "" {
		tokenURL = TokenEndpoint
	}
	src := &oauth.Source{
		Get: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, CredentialToken) },
		Client: func(ctx context.Context) (*oauth.Client, error) {
			id, err := d.SecretValue(ctx, CredentialClientID)
			if err != nil {
				return nil, err
			}
			secret, err := d.SecretValue(ctx, CredentialClientSecret)
			if err != nil {
				return nil, err
			}
			return &oauth.Client{ClientID: id, ClientSecret: secret, TokenURL: tokenURL, HTTP: d.HTTP, Now: d.Now}, nil
		},
		Now: d.Now,
	}
	if d.SetSecret != nil {
		src.Put = func(ctx context.Context, v string) error { return d.SetSecret(ctx, CredentialToken, v) }
	}
	return src
}

// unauthorized makes the token source's "connect again" errors match
// provider.ErrUnauthorized, keeping their wording (which never holds a token).
func unauthorized(err error) error {
	if errors.Is(err, oauth.ErrNotConnected) || errors.Is(err, oauth.ErrExpired) {
		return fmt.Errorf("myanimelist: %w", errors.Join(provider.ErrUnauthorized, err))
	}
	return err
}
