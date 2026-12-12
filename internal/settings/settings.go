// SPDX-License-Identifier: GPL-3.0-or-later

// Package settings is the store of every setting that is not a bootstrap key or a secret
// (docs/adr/0006-simple-to-run.md §3.3): one row per key in the settings table, holding the
// key's JSON value; a key without a row has its built-in default. The keys, their types and
// their validation are those of config.Config (config.SettingKeys), so the web forms, the
// settings command and the import share one parser per key. Runs and the scheduler call
// Effective at the start of each job, so a change applies to the next one.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// reader is what reads the stored settings: a *store.Store or a *store.Tx.
type reader interface {
	ListSettings(ctx context.Context, keys []string) (map[string]json.RawMessage, error)
}

// Effective returns base's bootstrap keys and secrets with the stored settings laid over the
// configuration base was built from (config.Config.Base). A stored value that does not decode
// is skipped and named in the error, so one broken row never stops a run. st may be nil.
func Effective(ctx context.Context, st *store.Store, base *config.Config) (*config.Config, error) {
	if st == nil {
		return base, nil
	}
	return effective(ctx, st, base)
}

// UndecodableError names the stored settings whose rows do not decode. Effective returns it
// with the usable configuration; only a failing listing of the rows is a real failure.
type UndecodableError struct {
	Keys []string
	Errs []error
}

func (e *UndecodableError) Error() string {
	msgs := make([]string, len(e.Errs))
	for i, err := range e.Errs {
		msgs[i] = "stored setting " + err.Error()
	}
	return strings.Join(msgs, "\n")
}

// Unwrap returns the decode errors.
func (e *UndecodableError) Unwrap() []error { return e.Errs }

// undecodable returns the keys of err when it only names undecodable rows.
func undecodable(err error) (*UndecodableError, bool) {
	var ue *UndecodableError
	return ue, errors.As(err, &ue)
}

func effective(ctx context.Context, r reader, base *config.Config) (*config.Config, error) {
	start := base.Base()
	rows, err := r.ListSettings(ctx, config.SettingKeys())
	if err != nil {
		return base, err
	}
	out := *start
	var bad *UndecodableError
	for _, k := range config.SettingKeys() {
		if raw, ok := rows[k]; ok {
			if err := out.SetSettingJSON(k, raw); err != nil {
				if bad == nil {
					bad = &UndecodableError{}
				}
				bad.Keys = append(bad.Keys, k)
				bad.Errs = append(bad.Errs, err)
			}
		}
	}
	if bad != nil {
		return out.WithBase(start), bad
	}
	return out.WithBase(start), nil
}

// Value sources.
const (
	SourceStored  = "stored"  // set in the UI, the settings command or by the import
	SourceDefault = "default" // the built-in default
)

// Value is a setting as read by name.
type Value struct {
	Key   string
	Value string // the text form (config.ParseSetting)
	// Source is SourceStored or SourceDefault.
	Source string
	// Restart is set for a setting that applies only after a restart.
	Restart bool
	// Overridden says what masks the stored or file value, when something does ("overridden
	// by the download preset; change it under ..."); Value is then the value in force.
	Overridden string
	// Unreadable is why the stored row does not decode ("" when it does); Value is the
	// default then, which `settings set` replaces.
	Unreadable string
}

// Get returns the setting in force: the stored settings and the presets laid over the file.
// An undecodable row of another key does not matter; one of key itself is reported in
// Unreadable.
func Get(ctx context.Context, st *store.Store, base *config.Config, key string) (Value, error) {
	if !config.IsSettingKey(key) {
		return Value{}, unknownKey(key)
	}
	eff, err := Effective(ctx, st, base)
	bad, isBad := undecodable(err)
	if err != nil && !isBad {
		return Value{}, err
	}
	rows, err := st.ListSettings(ctx, []string{key})
	if err != nil {
		return Value{}, err
	}
	v := Value{Key: key, Value: eff.FormatSetting(key), Source: SourceDefault, Restart: config.SettingNeedsRestart(key)}
	if _, ok := rows[key]; ok {
		v.Source = SourceStored
	}
	if isBad {
		if i := slices.Index(bad.Keys, key); i >= 0 {
			v.Unreadable = bad.Errs[i].Error()
		}
	}
	by, text, err := overriddenBy(ctx, st, eff, key)
	if err != nil {
		return Value{}, err
	}
	if by != "" {
		v.Value, v.Overridden = text, by
	}
	return v, nil
}

func unknownKey(key string) error {
	return fmt.Errorf("no setting named %q (`settings get` lists them)", key)
}

// ErrModeChange is returned for mode unless the caller allowed changing it.
var ErrModeChange = errors.New("changes what runs do with their picks; pass --allow-mode-change to change it")

// SetOptions control Set.
type SetOptions struct {
	// IfMissing leaves a setting alone that is stored or, for a text, not empty.
	IfMissing bool
	// AllowModeChange permits mode.
	AllowModeChange bool
}

// Set changes the setting key to the text value, validated as Load validates the file.
// changed is false when it already had the value (or IfMissing found one); the Value is the
// one in force afterwards.
func Set(ctx context.Context, st *store.Store, base *config.Config, key, text string, opt SetOptions) (Value, bool, error) {
	if key == "mode" && !opt.AllowModeChange {
		return Value{}, false, fmt.Errorf("%s: %w", key, ErrModeChange)
	}
	cur, err := Get(ctx, st, base, key)
	if err != nil {
		return Value{}, false, err
	}
	if opt.IfMissing && (cur.Source == SourceStored || cur.Overridden != "" || cur.Value != "" && isText(key)) {
		return cur, false, nil
	}
	if cur.Overridden != "" {
		return Value{}, false, fmt.Errorf("%s: not set: it is %s", key, cur.Overridden)
	}
	if key == "client" {
		if err := requireClientAddress(text); err != nil {
			return Value{}, false, err
		}
	}
	changed, err := SetMany(ctx, st, base, map[string]string{key: text})
	if err != nil {
		return Value{}, false, err
	}
	v, err := Get(ctx, st, base, key)
	return v, changed, err
}

// requireClientAddress rejects an external download client entry without an address: the
// web UI stores one while it is set up on its card, but a command that answers "set" for a
// client that cannot connect tells less than the truth.
func requireClientAddress(text string) error {
	var m map[string]any
	err := json.Unmarshal([]byte(text), &m)
	if err != nil || m == nil {
		return nil //nolint:nilerr // not a table: SetMany reports it
	}
	typ, _ := m["type"].(string)
	if url, _ := m["url"].(string); typ != "" && typ != embedded.Type && strings.TrimSpace(url) == "" {
		return fmt.Errorf("client: type %q needs a url, e.g. {\"type\":%q,\"url\":\"http://host:9091\"}", typ, typ)
	}
	return nil
}

func isText(key string) bool {
	var c config.Config
	raw, err := c.SettingJSON(key)
	return err == nil && strings.HasPrefix(string(raw), `"`)
}

// Normalize trims the text form of a setting; base_url also loses its trailing slashes.
func Normalize(key, text string) string {
	text = strings.TrimSpace(text)
	if key == "base_url" {
		text = strings.TrimRight(text, "/")
	}
	return text
}

// SetMany parses and stores several settings at once: all of them or, when one is invalid,
// none. A setting is validated with the others in force, and only the problems the change
// brings in reject it (a library folder that went missing does not block changing the mode).
// changed reports whether a stored value changed. Every value that does not parse is reported,
// one line each in key order, so a form can mark all its wrong fields.
func SetMany(ctx context.Context, st *store.Store, base *config.Config, texts map[string]string) (bool, error) {
	vals := make(map[string]json.RawMessage, len(texts))
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(texts)) {
		if !config.IsSettingKey(k) {
			return false, unknownKey(k)
		}
		raw, err := config.ParseSetting(k, Normalize(k, texts[k]))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		vals[k] = raw
	}
	if len(errs) > 0 {
		return false, errors.Join(errs...)
	}
	return Store(ctx, st, base, vals)
}

// Store stores settings in their stored form (config.Config.SettingJSON), validated as SetMany
// validates them.
func Store(ctx context.Context, st *store.Store, base *config.Config, vals map[string]json.RawMessage) (bool, error) {
	changed := false
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		// An undecodable row of another setting does not stop a write; one of the keys written
		// here is replaced, so it is stored even when the value in force is the same.
		cur, err := effective(ctx, tx, base)
		bad, isBad := undecodable(err)
		if err != nil && !isBad {
			return err
		}
		next := *cur
		keys := make([]string, 0, len(vals))
		for k, raw := range vals {
			if _, removed, err := stripCredentials(k, raw); err != nil {
				return err
			} else if len(removed) > 0 {
				return fmt.Errorf("%s: a credential is not stored in the table; set it on its Settings page", strings.Join(removed, ", "))
			}
			if err := next.SetSettingJSON(k, raw); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		if _, ok := vals["client"]; ok {
			if err := checkClientSwitch(ctx, tx, cur, &next); err != nil {
				return err
			}
		}
		if err := newProblems(ctx, tx, cur, &next); err != nil {
			return err
		}
		if err := newIntegrationProblems(cur, &next, keys); err != nil {
			return err
		}
		slices.Sort(keys)
		for _, k := range keys {
			old, _ := cur.SettingJSON(k)
			now, _ := next.SettingJSON(k)
			if string(old) == string(now) && (!isBad || !slices.Contains(bad.Keys, k)) {
				continue // the value in force already
			}
			if err := tx.SetSettingJSON(ctx, k, now); err != nil {
				return err
			}
			changed = true
		}
		return nil
	})
	return changed, err
}

// SaveProblems is c.SettingProblems plus the problems that only reject a save (a stored value
// with one must still load and import): the upgrade cutoff must be a resolution of the
// effective ranking the engine uses (the stored rules.SettingRanking, which presets rewrite;
// the default for preferences.resolution when none is stored).
func SaveProblems(ctx context.Context, st SettingReader, c *config.Config) ([]string, error) {
	out := c.SettingProblems()
	rk, err := LoadRanking(ctx, st, c.Preferences.Resolution)
	if err != nil {
		return nil, err
	}
	if p := c.CutoffProblem(rk.Resolutions); p != "" {
		out = append(out, p)
	}
	return out, nil
}

// newProblems returns the validation problems next has and cur did not have.
func newProblems(ctx context.Context, st SettingReader, cur, next *config.Config) error {
	before, err := SaveProblems(ctx, st, cur)
	if err != nil {
		return err
	}
	now, err := SaveProblems(ctx, st, next)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range now {
		if !slices.Contains(before, p) {
			errs = append(errs, errors.New(p))
		}
	}
	return errors.Join(errs...)
}

// newIntegrationProblems returns the problems of the integration settings among keys that next
// has and cur did not have (a stored entry that was already unusable does not block writing
// the others).
func newIntegrationProblems(cur, next *config.Config, keys []string) error {
	before := IntegrationProblems(cur)
	var errs []error
	for k, err := range IntegrationProblems(next) {
		if slices.Contains(keys, k) && (before[k] == nil || before[k].Error() != err.Error()) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Reset removes the stored values of keys, so they go back to their built-in defaults.
func Reset(ctx context.Context, st *store.Store, keys ...string) error {
	return st.WithTx(ctx, func(tx *store.Tx) error {
		for _, k := range keys {
			if !config.IsSettingKey(k) {
				return unknownKey(k)
			}
			if err := tx.DeleteSetting(ctx, k); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return nil
	})
}

// Stored reports which of keys are stored.
func Stored(ctx context.Context, st *store.Store, keys ...string) ([]string, error) {
	rows, err := st.ListSettings(ctx, keys)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		if _, ok := rows[k]; ok {
			out = append(out, k)
		}
	}
	return out, nil
}
