// SPDX-License-Identifier: GPL-3.0-or-later

// Package audit redacts the arguments of an action before they reach the audit log.
// Redaction is an allowlist, not a filter: only the named fields are kept, so a new
// secret field can never leak into the log by default.
package audit

import (
	"encoding/json"
	"strings"
)

// maxArgLen is how long a recorded free-text value is kept, in runes.
const maxArgLen = 200

// Args keeps only the allowlisted keys, in allow order, cutting string values to 200
// characters (runes, not bytes). It returns "{}" when nothing is kept. It never logs.
func Args(allow []string, in map[string]any) json.RawMessage {
	parts := make([]string, 0, len(allow))
	for _, k := range allow {
		v, ok := in[k]
		if !ok {
			continue
		}
		enc, err := encodeValue(v)
		if err != nil {
			continue
		}
		key, err := json.Marshal(k)
		if err != nil {
			continue
		}
		parts = append(parts, string(key)+":"+string(enc))
	}
	if len(parts) == 0 {
		return json.RawMessage("{}")
	}
	return json.RawMessage("{" + strings.Join(parts, ",") + "}")
}

// encodeValue JSON-encodes one argument value, cutting strings to maxArgLen runes.
func encodeValue(v any) ([]byte, error) {
	if s, ok := v.(string); ok {
		return json.Marshal(cut(s))
	}
	return json.Marshal(v)
}

// cut keeps the first maxArgLen runes of s.
func cut(s string) string {
	chars := []rune(s)
	if len(chars) <= maxArgLen {
		return s
	}
	return string(chars[:maxArgLen])
}
