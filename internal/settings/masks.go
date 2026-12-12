// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// Some settings of the file are not what the service uses once the web UI saved its own
// state: the download preset (a stored gate patch) lays over [gates], and the ranking and the
// group priority, seeded once from [preferences], are the stored ones afterwards.

// overrideReader is what overriddenBy reads; *store.Store satisfies it.
type overrideReader interface {
	GetSettingJSON(ctx context.Context, key string, v any) error
	ListGroupPriority(ctx context.Context) ([]store.GroupPriority, error)
}

const (
	byPreset  = "overridden by the download preset; change it under Settings, What to download"
	byRanking = "overridden by the quality settings saved in the web UI; change it under Settings, Quality"
)

// overriddenBy says what masks the value of key in eff ("" when nothing does) and returns the
// value in force then, in the text form of the setting.
func overriddenBy(ctx context.Context, st overrideReader, eff *config.Config, key string) (by, text string, err error) {
	switch {
	case strings.HasPrefix(key, "gates."):
		p, err := wanted.GlobalPatch(ctx, st)
		if err != nil || !patchSets(p, strings.Split(strings.TrimPrefix(key, "gates."), ".")) {
			return "", "", err
		}
		g, err := eff.Gates.Apply(p)
		if err != nil {
			return "", "", err
		}
		c := *eff
		c.Gates = g
		return byPreset, c.FormatSetting(key), nil
	case key == "preferences.resolution" || key == "preferences.groups":
		var rk rules.Ranking
		if err := st.GetSettingJSON(ctx, rules.SettingRanking, &rk); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", nil
			}
			return "", "", err
		}
		if key == "preferences.resolution" {
			return byRanking, strings.Join(rk.Resolutions, ","), nil
		}
		all, err := st.ListGroupPriority(ctx)
		if err != nil {
			return "", "", err
		}
		var groups []string
		for _, g := range all {
			if g.SeriesID == 0 {
				groups = append(groups, g.Group)
			}
		}
		return byRanking, strings.Join(groups, ","), nil
	}
	return "", "", nil
}

// patchSets reports whether the gate patch sets the field at path.
func patchSets(p map[string]any, path []string) bool {
	v, ok := p[path[0]]
	if !ok {
		return false
	}
	if len(path) == 1 {
		return true
	}
	m, ok := v.(map[string]any)
	return ok && patchSets(m, path[1:])
}

// IntegrationProblems returns, for each stored setting that holds adapter instances (client,
// sources, metadata, lists, media_servers), why cfg's value cannot be used: an unknown type, a
// repeated name, a missing address, a setting its adapter does not know. A valid setting is not
// in the result. Instances are built without contacting anything (Registries.Build is offline).
func IntegrationProblems(cfg *config.Config) map[string]error {
	reg := adapters.Builtin()
	deps := provider.Deps{HTTP: &http.Client{}, Log: slog.New(slog.DiscardHandler), Now: time.Now, DataDir: cfg.DataDir}
	out := map[string]error{}
	add := func(key string, insts []provider.Instance, err error) {
		for _, inst := range insts {
			if err != nil {
				break
			}
			_, err = reg.Build(inst, deps)
		}
		if err != nil {
			out[key] = err
		}
	}
	client, ok, err := adapters.ConfiguredClientChecked(cfg, reg.Clients)
	if !ok {
		add("client", nil, err)
	} else {
		add("client", []provider.Instance{client}, err)
	}
	insts, err := adapters.ConfiguredSources(cfg, reg.Sources)
	add("sources", insts, err)
	insts, err = adapters.ConfiguredMetadata(cfg, reg.Metadata)
	add("metadata", insts, err)
	insts, err = adapters.ConfiguredLists(cfg, reg.Lists)
	add("lists", insts, err)
	insts, err = adapters.ConfiguredMediaServers(cfg, reg.MediaServers)
	add("media_servers", insts, err)
	return out
}

// WithoutInvalid returns a copy of cfg with each setting that IntegrationProblems names reset
// to nothing (that integration is off), and the problems. The copy keeps cfg's base, so the
// stored settings read through it are still the stored ones.
func WithoutInvalid(cfg *config.Config) (*config.Config, map[string]error) {
	bad := IntegrationProblems(cfg)
	if len(bad) == 0 {
		return cfg, nil
	}
	cp := *cfg
	for k := range bad {
		_ = cp.SetSettingJSON(k, []byte("null"))
	}
	return &cp, bad
}

// OffNote says what the service does without the unusable setting key: the other integrations
// are off, but with no `client` the download client is qBittorrent from [qbittorrent].
func OffNote(key string) string {
	if key == "client" {
		return "the download client is qBittorrent from the qbittorrent settings"
	}
	return "that integration is off"
}

// SortedKeys returns the keys of m in order.
func SortedKeys(m map[string]error) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
