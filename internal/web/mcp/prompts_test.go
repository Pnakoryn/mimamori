// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// TestMCPPromptsByScope: each scope sees the prompts whose tools it has, and a prompt
// carries its arguments into the text.
func TestMCPPromptsByScope(t *testing.T) {
	e := newTestEnv(t)

	for scope, want := range map[store.Scope][]string{
		store.ScopeRead:  {"why_not_downloaded"},
		store.ScopeAct:   {"catch_up", "match_library", "match_releases", "normalize_library", "why_not_downloaded"},
		store.ScopeAdmin: {"catch_up", "match_library", "match_releases", "normalize_library", "setup", "why_not_downloaded"},
	} {
		cs := e.session("p-"+string(scope), scope)
		res, err := cs.ListPrompts(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range res.Prompts {
			got = append(got, p.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s lists prompts %v, want %v", scope, got, want)
		}
		if scope == store.ScopeRead {
			if _, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "catch_up",
				Arguments: map[string]string{"series": "x"}}); err == nil {
				t.Error("a read token got the catch_up prompt")
			}
			pr, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "why_not_downloaded",
				Arguments: map[string]string{"series": "Frieren", "episode": "3"}})
			if err != nil {
				t.Fatal(err)
			}
			txt := pr.Messages[0].Content.(*mcp.TextContent).Text
			if !strings.Contains(txt, "episode “3” of the series “Frieren”") || !strings.Contains(txt, "explain") {
				t.Errorf("why_not_downloaded text: %s", txt)
			}
		}
		if scope == store.ScopeAct {
			pr, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "match_library",
				Arguments: map[string]string{"limit": "3"}})
			if err != nil {
				t.Fatal(err)
			}
			if txt := pr.Messages[0].Content.(*mcp.TextContent).Text; !strings.Contains(txt, "at most 3 items") {
				t.Errorf("match_library text: %s", txt)
			}
		}
		if scope == store.ScopeAct {
			pr, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "normalize_library"})
			if err != nil {
				t.Fatal(err)
			}
			txt := pr.Messages[0].Content.(*mcp.TextContent).Text
			for _, w := range []string{"at most 5 franchises", "show_layout", "set_show_mapping", "reorganise"} {
				if !strings.Contains(txt, w) {
					t.Errorf("normalize_library text lacks %q: %s", w, txt)
				}
			}
		}
		if scope == store.ScopeRead {
			if _, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "normalize_library"}); err == nil {
				t.Error("a read token got the normalize_library prompt")
			}
			if _, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "match_library"}); err == nil {
				t.Error("a read token got the match_library prompt")
			}
		}
	}
}

// TestMatchLibraryPromptAndDescriptions: the prompt names the tools of the matching flow
// and says to skip when unsure; the tool descriptions point to each other.
func TestMatchLibraryPromptAndDescriptions(t *testing.T) {
	var mp *mcpPrompt
	for i := range mcpPrompts {
		if mcpPrompts[i].p.Name == "match_library" {
			mp = &mcpPrompts[i]
		}
	}
	if mp == nil {
		t.Fatal("no match_library prompt")
	}
	txt := mp.text(nil)
	for _, w := range []string{"list_unmatched", "search_catalog", "get_series", "add_library_series",
		"fix_match", "run_now", "scan_only", "skip the item and report", "at most 10 items"} {
		if !strings.Contains(txt, w) {
			t.Errorf("match_library text lacks %q", w)
		}
	}
	if !strings.Contains(mp.text(map[string]string{"limit": "3"}), "at most 3 items") {
		t.Error("limit argument is ignored")
	}
	for tool, word := range map[string]string{"fix_match": "list_unmatched", "follow_series": "add_library_series",
		"list_unmatched": "match_library"} {
		found := false
		for _, mt := range mcpTools {
			if mt.name == tool {
				found = true
				if !strings.Contains(mt.description, word) {
					t.Errorf("%s description lacks %q", tool, word)
				}
			}
		}
		if !found {
			t.Errorf("no tool %s", tool)
		}
	}
}

// TestMatchReleasesPrompt: the prompt names tools that exist and says to skip when unsure.
func TestMatchReleasesPrompt(t *testing.T) {
	i := slices.IndexFunc(mcpPrompts, func(p mcpPrompt) bool { return p.p.Name == "match_releases" })
	if i < 0 {
		t.Fatal("no match_releases prompt")
	}
	txt := mcpPrompts[i].text(nil)
	for _, w := range []string{"list_wanted", "list_unidentified", "get_series", "search_catalog", "fix_match"} {
		if !strings.Contains(txt, w) {
			t.Errorf("match_releases text lacks %q", w)
		}
		if !slices.ContainsFunc(mcpTools, func(tl mcpTool) bool { return tl.name == w }) {
			t.Errorf("no tool %s", w)
		}
	}
	if !strings.Contains(txt, "at most 20 names") || !strings.Contains(txt, "never guess") {
		t.Errorf("match_releases text: %s", txt)
	}
	if !strings.Contains(mcpPrompts[i].text(map[string]string{"limit": "3"}), "at most 3 names") {
		t.Error("limit argument is ignored")
	}
}
