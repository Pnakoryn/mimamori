// SPDX-License-Identifier: GPL-3.0-or-later

package nyaa

import (
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// Type is the adapter type (`type = "nyaa"`) and the name of its single instance.
const Type = sourceName

// Adapter declares the nyaa source: a singleton (one rate limiter for the site), without
// credentials. Its settings are those of the [nyaa] section (base_url, min_interval, filter;
// the planner reads filter).
func Adapter() source.Adapter {
	return source.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindSource,
			Type:        Type,
			DisplayName: "nyaa.si",
			APIVersion:  source.APIVersion,
			Singleton:   true,
		},
		New: func(inst provider.Instance, d provider.Deps) (source.Source, error) {
			var s config.Nyaa
			if err := inst.Decode(&s); err != nil {
				return nil, err
			}
			o := Options{BaseURL: s.BaseURL, MinInterval: s.MinInterval.Std(), HTTP: d.HTTP}
			if d.Store != nil { // a nil *store.Store in the interface would not read as "no store"
				o.Store = d.Store
			}
			return New(o)
		},
	}
}

// Capabilities implements source.Capable: nyaa's RSS has everything the planner uses.
func (c *Client) Capabilities() source.Capabilities {
	return source.Capabilities{TextSearch: true, LatestFeed: true, Uploader: true, Category: true,
		Filter: true, InfoHash: true, Seeders: true, Trusted: true}
}
