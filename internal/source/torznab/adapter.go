// SPDX-License-Identifier: GPL-3.0-or-later

package torznab

import (
	"context"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// Type is the adapter type (`type = "torznab"`).
const Type = "torznab"

// Settings are the instance settings.
type Settings struct {
	// URL is the Torznab feed URL of an indexer in Prowlarr or Jackett.
	URL string `toml:"url"`
	// Categories restrict searches; default: the anime categories the indexer reports.
	Categories  []int           `toml:"categories"`
	MinInterval config.Duration `toml:"min_interval"`
}

// credentials is the instance's one secret. It is declared once and shared with Decode, which
// leaves the credential keys (and their _file variants) to the core.
var credentials = []provider.Credential{{
	Key: "api_key", Label: "API key", Kind: provider.CredentialAPIKey, Required: true,
	Help: "The API key shown on the Prowlarr (Settings, General) or Jackett dashboard.",
}}

// Adapter declares the Torznab source: several instances, one per Prowlarr or Jackett
// indexer (or per aggregate endpoint), each with its API key and its own rate limit.
func Adapter() source.Adapter {
	return source.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindSource,
			Type:        Type,
			DisplayName: "Torznab (Prowlarr / Jackett)",
			APIVersion:  source.APIVersion,
			Credentials: credentials,
		},
		New: func(inst provider.Instance, d provider.Deps) (source.Source, error) {
			var s Settings
			if err := inst.Decode(&s, credentials...); err != nil {
				return nil, err
			}
			o := Options{
				Name: inst.Name, URL: s.URL, Categories: s.Categories,
				MinInterval: s.MinInterval.Std(), HTTP: d.HTTP, Log: d.Log,
				// The key is read for every request, so one saved in the web UI applies at once.
				APIKey: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, "api_key") },
			}
			if d.Store != nil { // a nil *store.Store in the interface would not read as "no store"
				o.Store = d.Store
			}
			return New(o)
		},
	}
}
