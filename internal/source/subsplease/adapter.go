// SPDX-License-Identifier: GPL-3.0-or-later

package subsplease

import (
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// Type is the adapter type (`type = "subsplease"`) and the name of its single instance.
const Type = sourceName

// Settings are the instance settings.
type Settings struct {
	BaseURL     string          `toml:"base_url"`
	Resolution  string          `toml:"resolution"`
	MinInterval config.Duration `toml:"min_interval"`
}

// Adapter declares the SubsPlease source: a singleton (one rate limiter for the site),
// without credentials.
func Adapter() source.Adapter {
	return source.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindSource,
			Type:        Type,
			DisplayName: "SubsPlease",
			APIVersion:  source.APIVersion,
			Singleton:   true,
		},
		New: func(inst provider.Instance, d provider.Deps) (source.Source, error) {
			var s Settings
			if err := inst.Decode(&s); err != nil {
				return nil, err
			}
			o := Options{BaseURL: s.BaseURL, Resolution: s.Resolution, MinInterval: s.MinInterval.Std(), HTTP: d.HTTP}
			if d.Store != nil { // a nil *store.Store in the interface would not read as "no store"
				o.Store = d.Store
			}
			return New(o)
		},
	}
}

// Capabilities implements source.Capable: the latest feed with info hashes, nothing else.
func (c *Client) Capabilities() source.Capabilities {
	return source.Capabilities{LatestFeed: true, InfoHash: true}
}
