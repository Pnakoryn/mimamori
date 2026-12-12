// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestAgentsGuideNamesTools keeps the list in docs/AGENTS.md §4 in step with the MCP
// server: each scope's line names exactly the tools of that scope, and the resources and
// prompts lines name exactly the ones the server offers, with each prompt's scope.
func TestAgentsGuideNamesTools(t *testing.T) {
	b, err := os.ReadFile("../../../docs/AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n## 4. ")
	if !ok {
		t.Fatal("docs/AGENTS.md has no section 4")
	}
	sec, _, _ = strings.Cut(sec, "\n## ")
	// Bullets wrap onto indented lines: join them so each bullet is one line.
	sec = strings.ReplaceAll(sec, "\n  ", " ")
	code := regexp.MustCompile("`([^`]+)`")
	line := func(prefix string) string {
		for l := range strings.SplitSeq(sec, "\n") {
			if rest, ok := strings.CutPrefix(l, prefix); ok {
				return rest
			}
		}
		t.Fatalf("docs/AGENTS.md §4 has no line %q", prefix)
		return ""
	}
	names := func(s string) []string {
		var out []string
		for _, m := range code.FindAllStringSubmatch(s, -1) {
			out = append(out, m[1])
		}
		slices.Sort(out)
		return out
	}

	for _, scope := range []string{"read", "act", "admin"} {
		var want []string
		for _, tool := range mcpTools {
			if string(tool.scope) == scope {
				want = append(want, tool.name)
			}
		}
		slices.Sort(want)
		if got := names(line("- `" + scope + "`:")); !slices.Equal(got, want) {
			t.Errorf("tools of scope %s: guide names %v, the server has %v", scope, got, want)
		}
	}

	want := []string{resourceActivity, resourceOptions, resourceSettings}
	slices.Sort(want)
	if got := names(line("- Resources:")); !slices.Equal(got, want) {
		t.Errorf("resources: guide names %v, the server has %v", got, want)
	}

	prompts := line("- Prompts:")
	var wantPrompts []string
	for _, mp := range mcpPrompts {
		wantPrompts = append(wantPrompts, mp.p.Name)
		if tag := "`" + mp.p.Name + "` (" + string(mp.scope) + ")"; !strings.Contains(prompts, tag) {
			t.Errorf("prompts: guide lacks %s", tag)
		}
	}
	slices.Sort(wantPrompts)
	if got := names(prompts); !slices.Equal(got, wantPrompts) {
		t.Errorf("prompts: guide names %v, the server has %v", got, wantPrompts)
	}
}
