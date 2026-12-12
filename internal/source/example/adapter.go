// SPDX-License-Identifier: GPL-3.0-or-later

// Package example is a complete, tested skeleton of a release source adapter, the one
// docs/ADAPTERS.md walks through. It is deliberately not registered in internal/adapters,
// so no user ever sees it. To add a source, copy this package to internal/source/<service>,
// rename it, and replace the service-specific parts. The service here is made up: GET
// {base_url}/search?q=... answers a JSON feed of torrents.
package example

import (
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// Type is the adapter type (`type = "examplesite"`). A singleton adapter's one instance is
// named after its type, so it is also the Name of the source.
const Type = "examplesite"

// DefaultBaseURL is used when base_url is not set. The .example domain is reserved, so a
// copy of this package cannot reach a real site by accident.
const DefaultBaseURL = "https://examplesite.example"

// settings are the keys of an instance: the other keys of its `[[sources]]` table. Decode
// refuses keys that are not listed here, so a typo is an error.
type settings struct {
	BaseURL     string `toml:"base_url"`
	MinInterval string `toml:"min_interval"` // a time.Duration, e.g. "3s"
}

// Adapter declares the source. It is a singleton: the rate limit is per site, and two
// instances would double the request rate. It has no credentials; a site with a key would
// list it in Descriptor.Credentials and read it with deps.Secret (see docs/ADAPTERS.md).
func Adapter() source.Adapter {
	return source.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindSource,
			Type:        Type,
			DisplayName: "Example Site",
			APIVersion:  source.APIVersion,
			Singleton:   true,
		},
		New: func(inst provider.Instance, d provider.Deps) (source.Source, error) {
			var s settings
			if err := inst.Decode(&s); err != nil {
				return nil, err
			}
			if s.BaseURL == "" {
				s.BaseURL = DefaultBaseURL
			}
			interval := 3 * time.Second
			if s.MinInterval != "" {
				var err error
				if interval, err = time.ParseDuration(s.MinInterval); err != nil {
					return nil, err
				}
			}
			// Build the client without contacting the site: factories must stay offline.
			return New(Options{BaseURL: s.BaseURL, MinInterval: interval, HTTP: d.HTTP})
		},
	}
}

// Capabilities implements source.Capable. The site searches by text and reports info
// hashes and seeders, but has no latest feed (an empty query is an error) and no uploader
// or category filters, so the planner never asks it for those.
func (c *Client) Capabilities() source.Capabilities {
	return source.Capabilities{TextSearch: true, InfoHash: true, Seeders: true}
}

// Compile-time checks that the client implements what the core relies on.
var (
	_ source.Source  = (*Client)(nil)
	_ source.Capable = (*Client)(nil)
)
