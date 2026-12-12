// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// envSetter is implemented by field types that parse themselves from an
// environment value.
type envSetter interface {
	SetEnv(string) error
}

// applyEnv overrides fields of cfg from MIMAMORI_<SECTION>_<KEY> variables and
// returns the set of dotted TOML keys that were overridden.
func applyEnv(cfg *Config, lookup LookupFunc) (map[string]bool, error) {
	touched := map[string]bool{}
	var errs []string
	walk(reflect.ValueOf(cfg).Elem(), nil, func(f reflect.Value, path []string) {
		name := EnvPrefix + "_" + strings.ToUpper(strings.Join(path, "_"))
		raw, ok := lookup(name)
		if !ok {
			return
		}
		if err := setFromString(f, raw); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			return
		}
		touched[strings.Join(path, ".")] = true
	})
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid environment overrides:\n  %s", strings.Join(errs, "\n  "))
	}
	return touched, nil
}

// walk calls fn for every leaf field, descending into nested structs
// (other than types that parse themselves).
func walk(v reflect.Value, path []string, fn func(reflect.Value, []string)) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		key := t.Field(i).Tag.Get("toml")
		if key == "" || key == "-" {
			continue
		}
		f := v.Field(i)
		p := append(append([]string(nil), path...), key)
		if f.Kind() == reflect.Struct {
			walk(f, p, fn)
			continue
		}
		fn(f, p)
	}
}

func setFromString(f reflect.Value, s string) error {
	if f.CanAddr() {
		if es, ok := f.Addr().Interface().(envSetter); ok {
			return es.SetEnv(s)
		}
		if f.Type() == reflect.TypeOf(ByteSize(0)) {
			return f.Addr().Interface().(*ByteSize).UnmarshalText([]byte(s))
		}
		if f.Type() == reflect.TypeOf(Duration(0)) {
			return f.Addr().Interface().(*Duration).UnmarshalText([]byte(s))
		}
	}
	switch f.Kind() {
	case reflect.String:
		f.SetString(s)
	case reflect.Bool:
		b, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return fmt.Errorf("invalid boolean %q", s)
		}
		f.SetBool(b)
	case reflect.Int:
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return fmt.Errorf("invalid integer %q", s)
		}
		f.SetInt(int64(n))
	case reflect.Float64:
		n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return fmt.Errorf("invalid number %q", s)
		}
		f.SetFloat(n)
	case reflect.Slice:
		if f.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("unsupported field type %s", f.Type())
		}
		parts := splitList(s)
		f.Set(reflect.ValueOf(parts).Convert(f.Type()))
	default:
		return fmt.Errorf("unsupported field type %s", f.Type())
	}
	return nil
}

// splitList splits a comma-separated list, trimming blanks and empty items.
func splitList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
