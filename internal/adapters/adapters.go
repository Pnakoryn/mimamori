// SPDX-License-Identifier: GPL-3.0-or-later

// Package adapters is the list of compiled-in adapters: one registry per kind, filled
// explicitly. Adding an adapter is one MustRegister line here plus its package (see
// docs/adr/0002-provider-adapters.md). It also maps the single configuration sections
// ([anilist], [nyaa], [animetosho], [qbittorrent]) onto the default instances, so a small
// configuration needs no instance tables.
package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/BurntSushi/toml"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/deluge"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/client/transmission"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/kitsu"
	"github.com/Pnakoryn/mimamori/internal/mal"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/mediaserver/jellyfin"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/offline"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/source/torznab"
)

// Registries holds one registry per adapter kind.
type Registries struct {
	Lists        *animelist.Registry
	Metadata     *metadata.Registry
	Sources      *source.Registry
	Clients      *client.Registry
	MediaServers *mediaserver.Registry
}

// Builtin returns the registries with every compiled-in adapter.
func Builtin() Registries {
	r := Registries{
		Lists:        animelist.NewRegistry(),
		Metadata:     metadata.NewRegistry(),
		Sources:      source.NewRegistry(),
		Clients:      client.NewRegistry(),
		MediaServers: mediaserver.NewRegistry(),
	}
	r.Lists.MustRegister(anilist.Adapter())
	r.Lists.MustRegister(kitsu.Adapter())
	r.Lists.MustRegister(mal.Adapter())
	r.Metadata.MustRegister(anilist.MetadataAdapter())
	r.Metadata.MustRegister(offline.Adapter())
	r.Sources.MustRegister(nyaa.Adapter())
	r.Sources.MustRegister(animetosho.Adapter())
	r.Sources.MustRegister(subsplease.Adapter())
	r.Sources.MustRegister(torznab.Adapter())
	r.Clients.MustRegister(qbittorrent.Adapter())
	r.Clients.MustRegister(deluge.Adapter())
	r.Clients.MustRegister(embedded.Adapter())
	r.Clients.MustRegister(transmission.Adapter())
	r.MediaServers.MustRegister(jellyfin.Adapter())
	return r
}

// Descriptors lists every registered adapter, by kind and then type.
func (r Registries) Descriptors() []provider.Descriptor {
	var out []provider.Descriptor
	out = append(out, r.Lists.Descriptors()...)
	out = append(out, r.Metadata.Descriptors()...)
	out = append(out, r.Sources.Descriptors()...)
	out = append(out, r.Clients.Descriptors()...)
	return append(out, r.MediaServers.Descriptors()...)
}

// ClientName is a download-client instance in words for messages and logs: "built-in client",
// else its adapter's name ("qBittorrent", "Transmission", "Deluge"), else its type.
func (r Registries) ClientName(inst provider.Instance) string {
	if inst.Type == embedded.Type {
		return "built-in client"
	}
	if d, ok := r.Describe(inst); ok {
		return d.DisplayName
	}
	return inst.Type
}

// Describe finds the declaration of an instance's adapter.
func (r Registries) Describe(inst provider.Instance) (provider.Descriptor, bool) {
	var d []provider.Descriptor
	switch inst.Kind {
	case provider.KindList:
		d = r.Lists.Descriptors()
	case provider.KindMetadata:
		d = r.Metadata.Descriptors()
	case provider.KindSource:
		d = r.Sources.Descriptors()
	case provider.KindClient:
		d = r.Clients.Descriptors()
	case provider.KindMediaServer:
		d = r.MediaServers.Descriptors()
	}
	for _, c := range d {
		if c.Type == inst.Type {
			return c, true
		}
	}
	return provider.Descriptor{}, false
}

// Build builds an instance with the registry of its kind. Building is cheap and offline.
func (r Registries) Build(inst provider.Instance, deps provider.Deps) (any, error) {
	switch inst.Kind {
	case provider.KindList:
		return r.Lists.Build(inst, deps)
	case provider.KindMetadata:
		return r.Metadata.Build(inst, deps)
	case provider.KindSource:
		return r.Sources.Build(inst, deps)
	case provider.KindClient:
		return r.Clients.Build(inst, deps)
	case provider.KindMediaServer:
		return r.MediaServers.Build(inst, deps)
	}
	return nil, fmt.Errorf("%s: unknown kind", inst)
}

// ErrNoCheck means an adapter cannot test its connection (it does not implement provider.Checker).
var ErrNoCheck = errors.New("this adapter has no connection test")

// Check builds the instance and runs its connection test (provider.Checker).
func (r Registries) Check(ctx context.Context, inst provider.Instance, deps provider.Deps) error {
	v, err := r.Build(inst, deps)
	if err != nil {
		return err
	}
	c, ok := v.(provider.Checker)
	if !ok {
		return ErrNoCheck
	}
	return c.Check(ctx)
}

// Checkable reports whether the instance's adapter has a connection test.
func (r Registries) Checkable(inst provider.Instance, deps provider.Deps) bool {
	v, err := r.Build(inst, deps)
	if err != nil {
		return false
	}
	_, ok := v.(provider.Checker)
	return ok
}

// Instances returns the configured adapter instances: the ones the single [anilist],
// [qbittorrent], [nyaa] and [animetosho] sections stand for, and the `[[sources]]` tables
// (a malformed table is left out here; building the sources reports it).
func Instances(cfg *config.Config) []provider.Instance {
	lists := DefaultLists(cfg)
	extra, _ := configuredLists(cfg) // a malformed table is reported where the lists are built
	lists = append(lists, extra...)
	meta, _ := ConfiguredMetadata(cfg, Builtin().Metadata) // likewise
	srcs, _ := parseSources(cfg)
	servers, _ := parseMediaServers(cfg) // likewise
	out := append(append(append(lists, meta...), DefaultSources(cfg)...), srcs...)
	return append(append(out, ConfiguredClient(cfg)), servers...)
}

// DefaultSources returns the source instances the [nyaa] and [animetosho] sections stand
// for: nyaa always (the primary source), AnimeTosho when enabled (the fallback).
func DefaultSources(cfg *config.Config) []provider.Instance {
	out := []provider.Instance{{Kind: provider.KindSource, Name: nyaa.Type, Type: nyaa.Type, Settings: map[string]any{
		"base_url":     cfg.Nyaa.BaseURL,
		"min_interval": cfg.Nyaa.MinInterval,
		"filter":       cfg.Nyaa.Filter,
	}}}
	if cfg.AnimeTosho.Enabled {
		out = append(out, provider.Instance{Kind: provider.KindSource, Name: animetosho.Type, Type: animetosho.Type,
			Settings: map[string]any{
				"base_url":     cfg.AnimeTosho.BaseURL,
				"min_interval": cfg.AnimeTosho.MinInterval,
			}})
	}
	return out
}

// DefaultClient returns the client instance the [qbittorrent] section stands for. Its
// password is the credential "password", stored under the section name
// "qbittorrent.password" (provider.DefaultSecretNames).
func DefaultClient(cfg *config.Config) provider.Instance {
	q := cfg.QBittorrent
	return provider.Instance{Kind: provider.KindClient, Name: qbittorrent.Type, Type: qbittorrent.Type, Settings: map[string]any{
		"url":      q.URL,
		"username": q.Username,
		"category": q.Category,
		"path_map": q.PathMap,
	}}
}

// ConfiguredClient returns the download-client instance: the `[client]` table when there is
// one, else the one the [qbittorrent] section stands for. A malformed table is left out here
// (the default instance stands in); ParseClient reports it.
func ConfiguredClient(cfg *config.Config) provider.Instance {
	if inst, ok, err := ParseClient(cfg); ok && err == nil {
		return inst
	}
	return DefaultClient(cfg)
}

// ParseClient reads the `[client]` table. ok is false when there is none (the [qbittorrent]
// section is the client). qBittorrent is configured by its own section, not by `[client]`.
func ParseClient(cfg *config.Config) (inst provider.Instance, ok bool, err error) {
	if cfg.Client == nil {
		return provider.Instance{}, false, nil
	}
	inst = provider.Instance{Kind: provider.KindClient, Settings: map[string]any{}}
	for k, v := range cfg.Client {
		switch k {
		case "type", "name":
			s, isStr := v.(string)
			if !isStr {
				return inst, true, fmt.Errorf("client.%s: must be a string", k)
			}
			if k == "type" {
				inst.Type = s
			} else {
				inst.Name = s
			}
		default:
			inst.Settings[k] = v
		}
	}
	switch inst.Type {
	case "":
		return inst, true, errors.New("client.type: required")
	case qbittorrent.Type:
		return inst, true, errors.New(`client.type: qBittorrent is configured by the [qbittorrent] section; remove [client]`)
	}
	if inst.Name == "" {
		inst.Name = inst.Type
	}
	return inst, true, nil
}

// ClientPathMap returns the path mappings of the download client: the `[client]` table's
// path_map when there is one, else [qbittorrent]'s.
func ClientPathMap(cfg *config.Config) []config.PathMapping {
	inst, ok, err := ParseClient(cfg)
	if !ok || err != nil {
		return cfg.QBittorrent.PathMap
	}
	var s struct {
		PathMap config.PathMappings `toml:"path_map"`
	}
	if raw, has := inst.Settings["path_map"]; has {
		var buf bytes.Buffer
		if toml.NewEncoder(&buf).Encode(map[string]any{"path_map": raw}) == nil {
			_, _ = toml.NewDecoder(&buf).Decode(&s) // a malformed entry is reported when the client is built
		}
	}
	return s.PathMap
}

// ConfiguredClientChecked is ParseClient checked against the registry: an unknown type or a
// bad name is an error.
func ConfiguredClientChecked(cfg *config.Config, reg *client.Registry) (provider.Instance, bool, error) {
	inst, ok, err := ParseClient(cfg)
	if !ok || err != nil {
		return inst, ok, err
	}
	return inst, true, reg.Validate([]provider.Instance{inst})
}

// ConfiguredSources returns the enabled `[[sources]]` instances of the configuration, in
// order. nyaa and animetosho are configured by their own sections ([nyaa], [animetosho]);
// an unknown type or a repeated name is an error. `enabled = false` leaves an instance out.
func ConfiguredSources(cfg *config.Config, reg *source.Registry) ([]provider.Instance, error) {
	out, err := parseSources(cfg)
	if err != nil {
		return nil, err
	}
	if err := reg.Validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

// parseSources reads the `[[sources]]` tables without checking them against a registry.
func parseSources(cfg *config.Config) ([]provider.Instance, error) {
	var out []provider.Instance
	for i, tbl := range cfg.Sources {
		inst := provider.Instance{Kind: provider.KindSource, Settings: map[string]any{}}
		enabled := true
		for k, v := range tbl {
			switch k {
			case "type", "name":
				s, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("sources[%d].%s: must be a string", i, k)
				}
				if k == "type" {
					inst.Type = s
				} else {
					inst.Name = s
				}
			case "enabled":
				b, ok := v.(bool)
				if !ok {
					return nil, fmt.Errorf("sources[%d].enabled: must be true or false", i)
				}
				enabled = b
			default:
				inst.Settings[k] = v
			}
		}
		if inst.Name == "" {
			inst.Name = inst.Type
		}
		if inst.Type == nyaa.Type || inst.Type == animetosho.Type {
			return nil, fmt.Errorf("sources[%d]: %s has its own [%s] section", i, inst.Type, inst.Type)
		}
		if enabled {
			out = append(out, inst)
		}
	}
	return out, nil
}

// Configured are the `[[sources]]` instances, built and sorted by what the planner does with
// them.
type Configured struct {
	// Airing poll a latest feed of one group (SubsPlease): the planner asks them in airing mode.
	Airing []source.Source
	// Indexers search (Torznab): the planner asks them for backfill queries after the primary
	// and fallback sources, each within its own query share.
	Indexers []source.Source
}

// BuildConfigured builds the `[[sources]]` instances. A source that neither searches nor
// lists a latest feed with info hashes cannot be used yet and is an error. Sources that
// resolve their own download links are registered for that (source.RegisterLinkResolver).
func BuildConfigured(cfg *config.Config, reg *source.Registry, d provider.Deps) (Configured, error) {
	insts, err := ConfiguredSources(cfg, reg)
	if err != nil {
		return Configured{}, err
	}
	var out Configured
	for _, inst := range insts {
		s, err := reg.Build(inst, d)
		if err != nil {
			return Configured{}, err
		}
		c, ok := source.CapabilitiesOf(s)
		switch {
		case !ok || !c.InfoHash:
			return Configured{}, fmt.Errorf("%s: sources without info hashes cannot be configured under [[sources]] yet", inst)
		case c.TextSearch:
			out.Indexers = append(out.Indexers, s)
		case c.LatestFeed:
			out.Airing = append(out.Airing, s)
		default:
			return Configured{}, fmt.Errorf("%s: the source can neither search nor list its latest releases", inst)
		}
		source.RegisterLinkResolver(s)
	}
	return out, nil
}

// ConfiguredLists returns the `[[lists]]` instances of the configuration, in order: the lists
// besides the AniList one, which keeps its [anilist] section. An unknown type, a repeated
// name or a table that sets `enabled = false` aside, every table is an instance; the sync
// reads them after AniList's. A second AniList account is `type = "anilist"` with a `name`
// of its own; its credentials are stored under that name.
func ConfiguredLists(cfg *config.Config, reg *animelist.Registry) ([]provider.Instance, error) {
	out, err := configuredLists(cfg)
	if err != nil {
		return nil, err
	}
	if err := reg.Validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

func configuredLists(cfg *config.Config) ([]provider.Instance, error) {
	var out []provider.Instance
	for i, tbl := range cfg.Lists {
		inst := provider.Instance{Kind: provider.KindList, Settings: map[string]any{}}
		enabled := true
		for k, v := range tbl {
			switch k {
			case "type", "name":
				s, ok := v.(string)
				if !ok {
					return out, fmt.Errorf("lists[%d].%s: must be a string", i, k)
				}
				if k == "type" {
					inst.Type = s
				} else {
					inst.Name = s
				}
			case "enabled":
				b, ok := v.(bool)
				if !ok {
					return out, fmt.Errorf("lists[%d].enabled: must be true or false", i)
				}
				enabled = b
			default:
				inst.Settings[k] = v
			}
		}
		if inst.Name == "" {
			inst.Name = inst.Type
		}
		if inst.Type == anilist.Type && inst.Name == anilist.Type {
			return out, fmt.Errorf("lists[%d]: the account of the [anilist] section is named %q; give another AniList account a `name`", i, anilist.Type)
		}
		if enabled {
			out = append(out, inst)
		}
	}
	return out, nil
}

// DefaultLists returns the list instance the [anilist] section stands for. Its credentials
// are "token" and "client_secret", stored under the section names "anilist.token" and
// "anilist.client_secret" (provider.DefaultSecretNames); `client_id` and `statuses` are
// settings.
func DefaultLists(cfg *config.Config) []provider.Instance {
	return []provider.Instance{{Kind: provider.KindList, Name: anilist.Type, Type: anilist.Type, Settings: map[string]any{
		"client_id": cfg.AniList.ClientID,
		"statuses":  cfg.AniList.Statuses,
	}}}
}

// ConfiguredMetadata returns the `[[metadata]]` instances of the configuration, in order,
// without the ones that have `enabled = false`. An unknown type, a repeated name or an
// unknown setting is an error, also for disabled instances.
func ConfiguredMetadata(cfg *config.Config, reg *metadata.Registry) ([]provider.Instance, error) {
	var all, out []provider.Instance
	for i, tbl := range cfg.Metadata {
		inst := provider.Instance{Kind: provider.KindMetadata, Settings: map[string]any{}}
		enabled := true
		for k, v := range tbl {
			switch k {
			case "type", "name":
				s, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("metadata[%d].%s: must be a string", i, k)
				}
				if k == "type" {
					inst.Type = s
				} else {
					inst.Name = s
				}
			case "enabled":
				b, ok := v.(bool)
				if !ok {
					return nil, fmt.Errorf("metadata[%d].enabled: must be true or false", i)
				}
				enabled = b
			default:
				inst.Settings[k] = v
			}
		}
		if inst.Name == "" {
			inst.Name = inst.Type
		}
		all = append(all, inst)
		if enabled {
			out = append(out, inst)
		}
	}
	if err := reg.Validate(all); err != nil {
		return nil, err
	}
	return out, nil
}

// MetadataProviders builds the enabled `[[metadata]]` instances. Nothing is contacted.
func MetadataProviders(cfg *config.Config, reg *metadata.Registry, d provider.Deps) ([]metadata.Provider, error) {
	insts, err := ConfiguredMetadata(cfg, reg)
	if err != nil {
		return nil, err
	}
	out := make([]metadata.Provider, 0, len(insts))
	for _, inst := range insts {
		p, err := reg.Build(inst, d)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// ConfiguredMediaServers returns the enabled `[[media_servers]]` instances of the
// configuration, in order. An unknown type, a repeated name or an unknown setting is an
// error, also for disabled instances.
func ConfiguredMediaServers(cfg *config.Config, reg *mediaserver.Registry) ([]provider.Instance, error) {
	all, err := parseMediaServers(cfg)
	if err != nil {
		return nil, err
	}
	if err := reg.Validate(all); err != nil {
		return nil, err
	}
	var out []provider.Instance
	for i, inst := range all {
		if enabled, set := cfg.MediaServers[i]["enabled"].(bool); !set || enabled {
			out = append(out, inst)
		}
	}
	return out, nil
}

// parseMediaServers reads the `[[media_servers]]` tables, disabled ones included, without
// checking them against a registry.
func parseMediaServers(cfg *config.Config) ([]provider.Instance, error) {
	var out []provider.Instance
	for i, tbl := range cfg.MediaServers {
		inst := provider.Instance{Kind: provider.KindMediaServer, Settings: map[string]any{}}
		for k, v := range tbl {
			switch k {
			case "type", "name":
				s, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("media_servers[%d].%s: must be a string", i, k)
				}
				if k == "type" {
					inst.Type = s
				} else {
					inst.Name = s
				}
			case "enabled":
				if _, ok := v.(bool); !ok {
					return nil, fmt.Errorf("media_servers[%d].enabled: must be true or false", i)
				}
			default:
				inst.Settings[k] = v
			}
		}
		if inst.Name == "" {
			inst.Name = inst.Type
		}
		out = append(out, inst)
	}
	return out, nil
}
