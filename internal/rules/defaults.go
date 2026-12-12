// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Settings keys.
const (
	// SettingRanking holds the Ranking as JSON.
	SettingRanking = "rules.ranking"
	// settingSeeded marks that the defaults were written once; deleting every rule
	// afterwards is respected and does not bring them back.
	settingSeeded = "rules.seeded"
)

// Default size limits per episode: below is a broken or fake upload, above is a
// mislabelled batch or a remux nobody asked for.
const (
	defaultMinEpisodeSize = "50MiB"
	defaultMaxEpisodeSize = "16GiB"
)

// DefaultRules is the rule set seeded on first start.
func DefaultRules() []store.Rule {
	cond := func(f string, op Op, v string) store.RuleCondition {
		return store.RuleCondition{Field: f, Op: string(op), Value: v}
	}
	rule := func(prio int, name string, m MatchMode, cs ...store.RuleCondition) store.Rule {
		return store.Rule{Name: name, Enabled: true, Priority: prio, Action: string(ActionDiscard),
			Match: string(m), Conditions: cs}
	}
	return []store.Rule{
		rule(100, "remake", MatchAll, cond("release.remake", OpEq, "true")),
		rule(90, "bad keyword", MatchAny,
			cond("release.title", OpRegex, `(?i)\b(avi|divx|rmvb|wmv|xvid)\b`),
			// LQ and SD only inside brackets: "SD Gundam" is a title.
			cond("release.title", OpRegex, `(?i)[\[(][^\])]*\b(lq|sd)\b[^\])]*[\])]`)),
		rule(80, "unidentified or low confidence", MatchAll, cond("match.identified", OpEq, "false")),
		rule(70, "below min seeders", MatchAll, cond("release.seeders", OpLt, strconv.Itoa(config.MinSeeders))),
		rule(60, "episode too small", MatchAll,
			cond("release.size_per_episode", OpGt, "0"),
			cond("release.size_per_episode", OpLt, defaultMinEpisodeSize)),
		rule(60, "episode too large", MatchAll, cond("release.size_per_episode", OpGt, defaultMaxEpisodeSize)),
	}
}

// Seed writes the default rules, the global group list from prefs.Groups and the ranking
// from prefs.Resolution, once per database. From then on the database is authoritative
// (the UI edits it); later changes to [preferences] do not touch it. It reports whether it
// seeded.
func Seed(ctx context.Context, st *store.Store, prefs config.Preferences) (bool, error) {
	seeded := false
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		var done bool
		err := tx.GetSettingJSON(ctx, settingSeeded, &done)
		if err == nil && done {
			return nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		for _, r := range DefaultRules() {
			if _, err := tx.CreateRule(ctx, r); err != nil {
				return err
			}
		}
		if err := tx.ReplaceGroupPriority(ctx, 0, prefs.Groups); err != nil {
			return err
		}
		if err := tx.SetSettingJSON(ctx, SettingRanking, DefaultRanking(prefs.Resolution)); err != nil {
			return err
		}
		seeded = true
		return tx.SetSettingJSON(ctx, settingSeeded, true)
	})
	if err != nil {
		return false, fmt.Errorf("rules: seed defaults: %w", err)
	}
	return seeded, nil
}

// Reader is the part of the store Load needs; *store.Store and *store.Tx satisfy it.
type Reader interface {
	ListRules(ctx context.Context) ([]store.Rule, error)
	ListGroupPriority(ctx context.Context) ([]store.GroupPriority, error)
	GetSettingJSON(ctx context.Context, key string, v any) error
	GroupLocks(ctx context.Context) (map[int64]store.GroupLock, error)
	BlockedReleases(ctx context.Context) (map[int64]map[string]store.BlockedRelease, error)
}

// Load builds an engine from the stored rules, group priority and ranking. Without a
// stored ranking it uses DefaultRanking(prefs.Resolution).
func Load(ctx context.Context, st Reader, prefs config.Preferences) (*Engine, error) {
	rs, err := st.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	gs, err := st.ListGroupPriority(ctx)
	if err != nil {
		return nil, err
	}
	var rk Ranking
	switch err := st.GetSettingJSON(ctx, SettingRanking, &rk); {
	case errors.Is(err, store.ErrNotFound):
		rk = DefaultRanking(prefs.Resolution)
	case err != nil:
		return nil, err
	}
	locks, err := st.GroupLocks(ctx)
	if err != nil {
		return nil, err
	}
	blocked, err := st.BlockedReleases(ctx)
	if err != nil {
		return nil, err
	}
	e, err := New(rs, gs, rk)
	if err != nil {
		return nil, err
	}
	return e.WithGroupLocks(locks).WithBlocked(blocked), nil
}
