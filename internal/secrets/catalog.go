// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// builtin is the catalog of the credentials that do not belong to an adapter instance.
var builtin = &Catalog{fields: fields}

// Catalog is the set of credentials the UI, the API and the CLI manage: the built-in ones
// plus the ones that configured adapter instances declare (provider.Descriptor.Credentials).
// A new adapter therefore gets its settings form without any UI code.
type Catalog struct {
	fields []Field
}

// NewCatalog returns the built-in credentials plus extra. An extra field with the key of a
// built-in one (qbittorrent.password) replaces its declaration but keeps its group and
// position, so its anchor and stored secret stay the same.
func NewCatalog(extra []Field) *Catalog {
	c := &Catalog{fields: append([]Field(nil), fields...)}
	for _, f := range extra {
		if i := slices.IndexFunc(c.fields, func(o Field) bool { return o.Key == f.Key }); i >= 0 {
			f.Group, f.Title = c.fields[i].Group, c.fields[i].Title
			c.fields[i] = f
			continue
		}
		c.fields = append(c.fields, f)
	}
	return c
}

// Describer finds the declaration of an instance's adapter.
type Describer func(provider.Instance) (provider.Descriptor, bool)

// FieldsFor generates the credential fields of the instances: for each instance and each
// credential its adapter declares, the key is provider.SecretName and the group the
// instance (`sources.prowlarr`). Instances of unknown adapters are skipped.
func FieldsFor(insts []provider.Instance, describe Describer) []Field {
	var out []Field
	for _, inst := range insts {
		d, ok := describe(inst)
		if !ok {
			continue
		}
		group := provider.ConfigSection(inst.Kind) + "." + inst.Name
		title := d.DisplayName
		if inst.Name != inst.Type {
			title = inst.Name + " (" + d.DisplayName + ")"
		}
		for _, c := range d.Credentials {
			out = append(out, Field{
				Key: provider.SecretName(inst, c.Key), Group: group, Title: title, Instance: inst.Name,
				Label: c.Label, Kind: Kind(c.Kind), Help: c.Help, Required: c.Required,
				OAuth: slices.Clone(c.OAuth), Spec: c.OAuthSpec,
			})
		}
	}
	return out
}

// Fields returns the credentials in display order.
func (c *Catalog) Fields() []Field { return append([]Field(nil), c.fields...) }

// Lookup returns the credential with the key.
func (c *Catalog) Lookup(key string) (Field, bool) {
	for _, f := range c.fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// Statuses reports every credential: set or not, and where from. v may be nil (no store).
func (c *Catalog) Statuses(ctx context.Context, v *Vault, cfg *config.Config) ([]Status, error) {
	var stored map[string]Meta
	if v != nil {
		var err error
		if stored, err = v.List(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]Status, 0, len(c.fields))
	for _, f := range c.fields {
		s := Status{Field: f}
		if val, o := configValue(cfg, f.Key); val != "" && o.Kind != config.OriginStore {
			s.Set, s.Source, s.ReadOnly = true, o.Kind, true
			if o.Kind == SourceEnv || o.Kind == SourceFile {
				s.Ref = o.Ref
			}
		}
		if m, ok := stored[f.Key]; ok {
			s.Stored, s.UpdatedBy, s.Unreadable = true, m.UpdatedBy, !m.Readable
			at := m.UpdatedAt
			s.UpdatedAt = &at
			if !s.Set && m.Readable {
				s.Set, s.Source = true, SourceStore
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Resolver returns the provider.SecretResolver of the core: the configuration's value (for
// a credential an adapter declares: the environment variable MIMAMORI_<SECTION>_<NAME>_<KEY>
// or its _FILE variant), else the stored one. cfg is read on every call.
func Resolver(v *Vault, cfg func() *config.Config) provider.SecretResolver {
	return func(ctx context.Context, name string) (string, error) { return Value(ctx, v, cfg(), name) }
}

// Writer returns the provider.SecretWriter of the core: it stores into the vault as by, and
// refuses a credential the configuration sets (the configuration wins).
func Writer(v *Vault, cfg func() *config.Config, by string) provider.SecretWriter {
	return func(ctx context.Context, name, value string) error {
		if val, o := configValue(cfg(), name); val != "" && o.Kind != config.OriginStore {
			return &ReadOnlyError{Name: name, Origin: o}
		}
		if v == nil {
			return ErrNoVault
		}
		return v.Set(ctx, name, value, by)
	}
}

// ReadOnlyError means the configuration sets a credential, so it cannot be changed.
type ReadOnlyError struct {
	Name   string
	Origin config.Origin
}

func (e *ReadOnlyError) Error() string {
	return "secrets: " + e.Name + " is set by the configuration (" + e.Origin.Kind + ") and cannot be changed"
}

// ErrNoVault means there is no secret store.
var ErrNoVault = &noVaultError{}

type noVaultError struct{}

func (*noVaultError) Error() string { return "secrets: the secret store is not available" }

// configValue is the credential as the configuration sets it. The built-in credentials are
// fields of the configuration; those of adapter instances come from the environment only
// (MIMAMORI_<SECTION>_<NAME>_<KEY>, or the same with _FILE naming a file).
func configValue(cfg *config.Config, key string) (config.Secret, config.Origin) {
	if cfg == nil {
		return "", config.Origin{}
	}
	if slices.Contains(config.SecretKeys(), key) {
		return cfg.SecretValue(key)
	}
	env := config.EnvName(key)
	if v := strings.TrimRight(os.Getenv(env), "\r\n"); v != "" {
		return config.Secret(v), config.Origin{Kind: config.OriginEnv, Ref: env}
	}
	if path := os.Getenv(env + "_FILE"); path != "" {
		if b, err := os.ReadFile(path); err == nil { //nolint:gosec // the operator names the file
			if v := strings.TrimRight(string(b), "\r\n"); v != "" {
				return config.Secret(v), config.Origin{Kind: config.OriginFile, Ref: path}
			}
		}
	}
	return "", config.Origin{}
}

// ConfigValue exposes configValue for the code that shows where a credential comes from.
func ConfigValue(cfg *config.Config, key string) (config.Secret, config.Origin) {
	return configValue(cfg, key)
}
