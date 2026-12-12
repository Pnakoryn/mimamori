// SPDX-License-Identifier: GPL-3.0-or-later

package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAuditArgs(t *testing.T) {
	// Unknown keys are dropped; the allowlisted ones keep allow order.
	in := map[string]any{"secret": "hunter2", "query": "frieren", "episodes": "6-12"}
	got := Args([]string{"query", "episodes"}, in)
	want := `{"query":"frieren","episodes":"6-12"}`
	if string(got) != want {
		t.Errorf("allowlist = %s, want %s", got, want)
	}
	// A multi-byte string is cut to 200 runes, not bytes.
	long := strings.Repeat("é", 300)
	cut := Args([]string{"q"}, map[string]any{"q": long})
	var back map[string]string
	if err := json.Unmarshal(cut, &back); err != nil {
		t.Fatalf("decode cut: %v", err)
	}
	if n := len([]rune(back["q"])); n != 200 {
		t.Errorf("cut length = %d runes, want 200", n)
	}
	// Nothing kept -> {}.
	empty := Args([]string{"a"}, map[string]any{"b": 1})
	if string(empty) != "{}" {
		t.Errorf("empty = %s, want {}", empty)
	}
	// A non-string value is kept as-is.
	typed := Args([]string{"confirm"}, map[string]any{"confirm": true})
	if string(typed) != `{"confirm":true}` {
		t.Errorf("typed = %s, want {\"confirm\":true}", typed)
	}
}
