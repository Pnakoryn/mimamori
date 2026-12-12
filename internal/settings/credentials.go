// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// tableKinds are the settings that hold adapter instances, by the kind of their adapters.
// `client` is one table; the others are lists of tables.
var tableKinds = map[string]provider.Kind{
	"client":        provider.KindClient,
	"sources":       provider.KindSource,
	"metadata":      provider.KindMetadata,
	"lists":         provider.KindList,
	"media_servers": provider.KindMediaServer,
}

// stripCredentials removes the credentials an adapter declares from the instance tables of
// the setting key (one of tableKinds; any other key is returned unchanged) and names each
// one it removed ("sources[prowlarr].api_key"). Adapters read their credentials from the
// environment or the secret store only, never from their table, so an inline one was
// never used; stored, it would put a secret in a plain settings row.
func stripCredentials(key string, raw json.RawMessage) (json.RawMessage, []string, error) {
	kind, ok := tableKinds[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return raw, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tables []map[string]any
	single := kind == provider.KindClient
	if single {
		var t map[string]any
		if err := dec.Decode(&t); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", key, err)
		}
		tables = []map[string]any{t}
	} else if err := dec.Decode(&tables); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", key, err)
	}
	reg := adapters.Builtin()
	var removed []string
	for i, t := range tables {
		typ, _ := t["type"].(string)
		d, ok := reg.Describe(provider.Instance{Kind: kind, Type: typ})
		if !ok {
			continue // an unknown type is reported by validation
		}
		name, _ := t["name"].(string)
		if name == "" {
			name = fmt.Sprint(i)
		}
		for _, c := range d.Credentials {
			if _, has := t[c.Key]; has {
				delete(t, c.Key)
				removed = append(removed, fmt.Sprintf("%s[%s].%s", key, name, c.Key))
			}
		}
	}
	if len(removed) == 0 {
		return raw, nil, nil
	}
	var v any = tables
	if single {
		v = tables[0]
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", key, err)
	}
	return out, removed, nil
}
