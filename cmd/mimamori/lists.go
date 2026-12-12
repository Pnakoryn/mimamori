// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/idmap"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// offlineURL is where the offline mapping database is downloaded from; "" keeps the embedded
// snapshot (tests set it so).
var offlineURL = idmap.DefaultOfflineURL

// newList builds the lists the sync reads: the instance the [anilist] section stands for
// and the `[[lists]]` instances after it, through the list registry. Nothing is contacted. The token is asked for on every request
// (configuration first, then the secret store), so one saved in the web UI applies at once.
// Entries are put on series through the cross-provider mapping: the provider's own
// IDs, anime-relations' cross references (rel) and the offline mapping database.
func newList(cfg *config.Config, st *store.Store, v *secrets.Vault, log *slog.Logger, rel *relations.Manager) (*listsync.Syncer, error) {
	insts := adapters.DefaultLists(cfg)
	if anilistURL != anilist.Endpoint { // tests point the commands at a fake
		insts[0].Settings["url"] = anilistURL
	}
	reg := adapters.Builtin().Lists
	if err := reg.Validate(insts); err != nil {
		return nil, err
	}
	more, err := adapters.ConfiguredLists(cfg, reg)
	if err != nil {
		return nil, err
	}
	deps := provider.Deps{Store: st, Log: log, Now: clock,
		Secrets: func(ctx context.Context, name string) (string, error) { return secrets.Value(ctx, v, cfg, name) }}
	p, err := reg.Build(insts[0], deps)
	if err != nil {
		return nil, err
	}
	s := listsync.New(p, listsync.StatusesOf(insts[0]))
	s.Progress = listsync.ProgressRule(cfg.Household.Progress)
	for _, inst := range more {
		lp, err := reg.Build(inst, deps)
		if err != nil {
			return nil, err
		}
		statuses := listsync.StatusesOf(inst)
		if len(statuses) == 0 {
			statuses = listsync.StatusesOf(insts[0])
		}
		s.Add(lp, statuses)
	}
	// The `[[metadata]]` instances look up entries a list gives without media and give
	// recognition their titles; the offline database keeps its file in the data dir.
	mdeps := deps
	mdeps.DataDir = cfg.DataDir
	configured, err := adapters.ConfiguredMetadata(cfg, adapters.Builtin().Metadata)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(configured, func(i provider.Instance) bool { return i.Type == anilist.Type }) {
		// AniList always searches the catalog (follow page, API, agent tool). It also
		// supplies what entries of other lists lack, titles and episode counts, by any ID
		// the mapping knows (asked first).
		mi := provider.Instance{Kind: provider.KindMetadata, Name: anilist.Type, Type: anilist.Type, Settings: map[string]any{}}
		if anilistURL != anilist.Endpoint {
			mi.Settings["url"] = anilistURL
		}
		meta, err := adapters.Builtin().Metadata.Build(mi, mdeps)
		if err != nil {
			return nil, err
		}
		s.Metadata = append(s.Metadata, meta)
	}
	mps, err := adapters.MetadataProviders(cfg, adapters.Builtin().Metadata, mdeps)
	if err != nil {
		return nil, err
	}
	s.Metadata = append(s.Metadata, mps...)
	off := idmap.NewOffline(st)
	off.URL, off.Now = offlineURL, clock
	s.Mapping = listsync.Mapping{Offline: off, Relations: func() *idmap.DB { return idmap.RelationsDB(rel.Table()) }}
	return s, nil
}

// tokenExpiryOf returns the function that tells when the first list token to expire does,
// for the reminder after a sync (every account has its own token); nil when no list has one.
func tokenExpiryOf(s *listsync.Syncer) func(context.Context) (time.Time, bool) {
	type expirer interface {
		TokenExpiry(context.Context) (time.Time, bool)
	}
	var es []expirer
	for _, l := range s.Lists {
		if e, ok := l.Provider.(expirer); ok {
			es = append(es, e)
		}
	}
	if len(es) == 0 {
		return nil
	}
	return func(ctx context.Context) (time.Time, bool) {
		var first time.Time
		var found bool
		for _, e := range es {
			if t, ok := e.TokenExpiry(ctx); ok && (!found || t.Before(first)) {
				first, found = t, true
			}
		}
		return first, found
	}
}
