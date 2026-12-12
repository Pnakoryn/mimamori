// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
)

// Settings (docs/adr/0006-simple-to-run.md §3). Only the bootstrap keys and the secrets come
// from the file and the environment; every other key of Config is a setting, stored in the
// database (internal/settings) and laid over the bootstrap configuration. The table of
// settings is derived from Config itself: every leaf key that is neither a bootstrap key nor
// a secret (or its *_file key). A table or a list of tables ([client], [[sources]],
// qbittorrent.path_map) is one setting.

// bootstrapKeys are the keys that are read from the file and the environment at start.
var bootstrapKeys = []string{"listen", "data_dir", "auth.mode"}

// restartKeys are the settings that are read when the service starts (the pipeline, its
// adapters and the HTTP server are built from them); a change applies after a restart.
// Every other setting is read again at the start of each run and job.
var restartKeys = []string{
	"client", "sources", "metadata", "lists", "media_servers", "nyaa", "animetosho",
	"api", "auth", "backup", "qbittorrent.path_map", "qbittorrent.category",
}

// IsBootstrapKey reports whether key is one of the bootstrap keys.
func IsBootstrapKey(key string) bool { return slices.Contains(bootstrapKeys, key) }

func isSecretKey(key string) bool {
	for _, f := range secretFields {
		if key == f.key || key == f.key+"_file" {
			return true
		}
	}
	return false
}

var settingKeys = sync.OnceValue(func() []string {
	var out []string
	d := Defaults()
	walk(reflect.ValueOf(&d).Elem(), nil, func(_ reflect.Value, path []string) {
		if k := strings.Join(path, "."); !IsBootstrapKey(k) && !isSecretKey(k) {
			out = append(out, k)
		}
	})
	return out
})

// SettingKeys returns the dotted keys of every setting, in the order of the config file.
func SettingKeys() []string { return slices.Clone(settingKeys()) }

// IsSettingKey reports whether key names a setting.
func IsSettingKey(key string) bool { return slices.Contains(settingKeys(), key) }

// SettingNeedsRestart reports whether a change of the setting applies only after a restart.
func SettingNeedsRestart(key string) bool {
	for _, r := range restartKeys {
		if key == r || strings.HasPrefix(key, r+".") {
			return true
		}
	}
	return false
}

// field returns the field of c that holds the setting key.
func (c *Config) field(key string) (reflect.Value, error) {
	if !IsSettingKey(key) {
		return reflect.Value{}, fmt.Errorf("no setting named %q", key)
	}
	v := reflect.ValueOf(c).Elem()
	for _, part := range strings.Split(key, ".") {
		t := v.Type()
		found := false
		for i := 0; i < t.NumField(); i++ {
			if t.Field(i).Tag.Get("toml") == part {
				v, found = v.Field(i), true
				break
			}
		}
		if !found {
			return reflect.Value{}, fmt.Errorf("no setting named %q", key)
		}
	}
	return v, nil
}

// SettingJSON returns the value of the setting key as stored: its JSON encoding.
func (c *Config) SettingJSON(key string) (json.RawMessage, error) {
	f, err := c.field(key)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(f.Interface())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return b, nil
}

// SetSettingJSON sets the setting key to a stored value. It replaces the field as a whole,
// so a slice or map that c shares with another Config is never written to.
func (c *Config) SetSettingJSON(key string, raw json.RawMessage) error {
	f, err := c.field(key)
	if err != nil {
		return err
	}
	p := reflect.New(f.Type())
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers in tables keep being integers (adapters decode them as TOML)
	dec.DisallowUnknownFields()
	if err := dec.Decode(p.Interface()); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	fixNumbers(p.Elem().Interface()) // tables are changed in place
	f.Set(p.Elem())
	return nil
}

// fixNumbers turns the json.Numbers of a decoded table into int64 or float64, the types a
// TOML table holds.
func fixNumbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		for k, e := range v {
			v[k] = fixNumbers(e)
		}
	case []map[string]any:
		for _, m := range v {
			fixNumbers(m)
		}
	case []any:
		for i, e := range v {
			v[i] = fixNumbers(e)
		}
	}
	return v
}

// ParseSetting parses the text form of a setting (as typed in the CLI or a form) into its
// stored form. Scalars are written as in the environment ("15m", "20GiB", "true"), lists of
// strings comma-separated, path_map as "local=remote,..."; tables and lists of tables as JSON.
func ParseSetting(key, text string) (json.RawMessage, error) {
	var c Config
	f, err := c.field(key)
	if err != nil {
		return nil, err
	}
	text = strings.TrimSpace(text)
	switch {
	case f.Kind() == reflect.Map || f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Map:
		if text == "" {
			text = "null"
		}
		if err := json.Unmarshal([]byte(text), f.Addr().Interface()); err != nil {
			return nil, fmt.Errorf("%s: %q is not valid JSON: %w", key, text, err)
		}
	default:
		if err := setFromString(f, text); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	return c.SettingJSON(key)
}

// FormatSettingHuman is FormatSetting for a settings page: a duration shows as "7d", "15m".
func (c *Config) FormatSettingHuman(key string) string {
	if f, err := c.field(key); err == nil {
		if d, ok := f.Interface().(Duration); ok {
			return d.Human()
		}
	}
	return c.FormatSetting(key)
}

// FormatSetting returns the text form of the setting key (the inverse of ParseSetting).
func (c *Config) FormatSetting(key string) string {
	f, err := c.field(key)
	if err != nil {
		return ""
	}
	switch v := f.Interface().(type) {
	case Duration:
		return v.String()
	case ByteSize:
		return strconv.FormatInt(int64(v), 10)
	case PathMappings:
		parts := make([]string, len(v))
		for i, m := range v {
			parts[i] = m.Local + "=" + m.Remote
		}
		return strings.Join(parts, ",")
	case encoding.TextMarshaler:
		b, _ := v.MarshalText()
		return string(b)
	}
	switch f.Kind() {
	case reflect.String:
		return f.String()
	case reflect.Bool:
		return strconv.FormatBool(f.Bool())
	case reflect.Int, reflect.Int64:
		return strconv.FormatInt(f.Int(), 10)
	case reflect.Float64:
		return strconv.FormatFloat(f.Float(), 'g', -1, 64)
	case reflect.Slice:
		if f.Type().Elem().Kind() == reflect.String {
			return strings.Join(f.Interface().([]string), ",")
		}
	default:
		// Other kinds: JSON below.
	}
	b, _ := json.Marshal(f.Interface())
	return string(b)
}

// explicitSettings returns the settings the file (md) or the environment (touched) sets.
func explicitSettings(md *toml.MetaData, touched map[string]bool) []string {
	var out []string
	for _, k := range settingKeys() {
		if touched[k] || md != nil && md.IsDefined(strings.Split(k, ".")...) {
			out = append(out, k)
		}
	}
	return out
}

// ExplicitSettings returns the settings that the config file or the environment sets
// (Load). They are imported into the database once and ignored afterwards (ADR 0006 §4).
func (c *Config) ExplicitSettings() []string { return slices.Clone(c.explicit) }

// SettingsSource says where the explicit settings came from: the config file, "env" when
// only the environment sets them, "" when nothing does.
func (c *Config) SettingsSource() string {
	switch {
	case len(c.explicit) == 0:
		return ""
	case c.Path != "" && slices.ContainsFunc(c.explicit, func(k string) bool { return !c.fromEnv[k] }):
		return c.Path
	}
	return "env"
}

// Bootstrap returns a copy of c with the settings the file and the environment set back at
// their built-in defaults (the others already are, after Load): the bootstrap keys, the
// secrets and what Load recorded about the file stay. It is what the stored settings are
// laid over (internal/settings). A Config built without Load is returned unchanged.
func (c *Config) Bootstrap() *Config {
	cp := *c
	d := Defaults()
	for _, k := range c.explicit {
		dst, _ := cp.field(k)
		src, _ := d.field(k)
		dst.Set(src)
		if k == "mode" {
			cp.Mode = ModeDryRun
		}
	}
	cp.base, cp.loaded = nil, c.Loaded()
	return &cp
}

// Loaded returns the configuration as Load read it, with the file's and the environment's
// values of the settings: what Bootstrap was called on, else c itself.
func (c *Config) Loaded() *Config {
	if c.loaded != nil {
		return c.loaded
	}
	return c
}

// Base returns the configuration the stored settings were laid over (WithBase); c itself
// when they were not.
func (c *Config) Base() *Config {
	if c.base != nil {
		return c.base
	}
	return c
}

// WithBase records base as the configuration c was built from.
func (c *Config) WithBase(base *Config) *Config {
	c.base = base
	return c
}

// SettingProblems checks the settings of c with the rules Load applies, without reading the
// secret files again, and returns one message per problem (none when c is valid).
func (c *Config) SettingProblems() []string {
	cp := *c
	for _, f := range secretFields {
		if _, file := f.get(&cp); file != nil {
			*file = ""
		}
	}
	var out []string
	if err := cp.validate(); err != nil {
		out = strings.Split(strings.TrimPrefix(err.Error(), "invalid configuration:\n  "), "\n  ")
	}
	return out
}
