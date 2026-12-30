// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// The MCP prompts of docs/adr/0005-agent-access.md §8.5. A prompt is offered only to a
// token whose scope has the tools it names.

// mcpPrompt is one prompt: text builds the instructions from the arguments.
type mcpPrompt struct {
	scope store.Scope
	p     *mcp.Prompt
	text  func(args map[string]string) string
}

var mcpPrompts = []mcpPrompt{
	{
		scope: store.ScopeAdmin,
		p: &mcp.Prompt{Name: "setup", Title: "Finish the setup",
			Description: "Walk the setup steps that are still missing, with the admin tools."},
		text: func(map[string]string) string {
			return "Help me finish setting up mimamori. Call get_status and read setup.missing, then " +
				"list_connections. Walk the missing steps in the setup wizard's order: admin password and " +
				"address, list, download client, library folder, what to download, mode. Use the admin tools " +
				"for each step and say what you changed. Ask me before calling set_mode with auto. Tell me " +
				"plainly what you cannot do from here and needs the config file or the admin password."
		},
	},
	{
		scope: store.ScopeRead,
		p: &mcp.Prompt{Name: "why_not_downloaded", Title: "Why was it not downloaded?",
			Description: "Explain why a series, or one of its episodes, was not downloaded.",
			Arguments: []*mcp.PromptArgument{
				{Name: "series", Description: "Title or series ID", Required: true},
				{Name: "episode", Description: "Episode number (optional)"},
			}},
		text: func(a map[string]string) string {
			what := "the series " + quoteArg(a["series"])
			if ep := strings.TrimSpace(a["episode"]); ep != "" {
				what = "episode " + quoteArg(ep) + " of the series " + quoteArg(a["series"])
			}
			return "Find out why " + what + " was not downloaded. Find the series with get_series if you " +
				"have its ID, else with search_catalog (it says which shows are in the library). Then call " +
				"explain. Answer in two or three sentences and name the one action that would fix it."
		},
	},
	{
		scope: store.ScopeAct,
		p: &mcp.Prompt{Name: "catch_up", Title: "Catch up on a series",
			Description: "Get the missing episodes of a series, after the user agrees to the preview.",
			Arguments: []*mcp.PromptArgument{
				{Name: "series", Description: "Title or series ID", Required: true},
			}},
		text: func(a map[string]string) string {
			return "Help me catch up on the series " + quoteArg(a["series"]) + ". Follow it with " +
				"follow_series if it is not in the library yet. Then call plan_download for the missing " +
				"episodes and show me the preview: releases, episodes and what grab would do in the current " +
				"mode. Call grab with the preview ID only after I agree."
		},
	},
	{
		scope: store.ScopeAct,
		p: &mcp.Prompt{Name: "match_library", Title: "Match the unmatched library",
			Description: "Match unmatched library folders and files to series, skipping and reporting what is unclear.",
			Arguments: []*mcp.PromptArgument{
				{Name: "limit", Description: "How many items to work through (default 10)"},
			}},
		text: func(a map[string]string) string {
			limit := "10"
			if n, err := strconv.Atoi(strings.TrimSpace(a["limit"])); err == nil && n > 0 {
				limit = strconv.Itoa(n)
			}
			return "Help me match the unmatched library. Call list_unmatched and work through at most " + limit +
				" items. For each item, call search_catalog with several titles: the folder name without release " +
				"tags ([Group], resolution, S01, a year in brackets), its romaji title and its English guess. " +
				"Compare the candidates with the file names, using get_series (or the episode count of the " +
				"search result): the number of episodes, the numbering and the season. When exactly one show " +
				"fits: if it is not in the catalog yet, add it with add_library_series (follow_series only if I " +
				"say I want it downloaded), then call fix_match with problem folder. For an unknown file of a " +
				"series that uses another title, call fix_match with problem name. When you are unsure (two " +
				"shows fit, or the numbering matches no entry, for example a season numbered 13-24 that " +
				"relations do not explain), skip the item and report it with the reason; never guess. Files are " +
				"never moved or renamed. add_library_series never touches my list. Ask me before using " +
				"follow_series. At the end call run_now with scan_only true, then list_unmatched again, and " +
				"report what was fixed, what was skipped and why."
		},
	},
	{
		scope: store.ScopeAct,
		p: &mcp.Prompt{Name: "match_releases", Title: "Match unidentified releases",
			Description: "Match releases mimamori did not recognise to the shows with missing episodes, skipping and reporting what is unclear.",
			Arguments: []*mcp.PromptArgument{
				{Name: "limit", Description: "How many names to work through (default 20)"},
			}},
		text: func(a map[string]string) string {
			limit := "20"
			if n, err := strconv.Atoi(strings.TrimSpace(a["limit"])); err == nil && n > 0 {
				limit = strconv.Itoa(n)
			}
			return "Help me match releases mimamori did not recognise. Call list_wanted to see which shows " +
				"miss episodes, then list_unidentified and work through at most " + limit + " names. Most names " +
				"belong to shows I do not follow: pass over those without a lookup. A name matters when it can " +
				"be another title of a show with missing episodes (a translation, a romaji spelling, an " +
				"abbreviation). Check it with get_series, and with search_catalog when the titles do not settle " +
				"it: the season, the episode numbers and the year must fit too. The candidates are guesses from " +
				"similar spelling, not answers. When exactly one show fits, call fix_match on the entry of that " +
				"season with problem name and the name as title; it is remembered for later releases. When the " +
				"name alone is ambiguous but one release is clear, use problem unidentified with its infohash " +
				"instead. Do not use prefix. When you are unsure, skip the name and report it with the reason; " +
				"never guess, because a wrong match downloads the wrong show. Do not follow shows or grab " +
				"releases unless I ask. At the end call list_unidentified again and report what was matched, " +
				"what was skipped and why."
		},
	},
	{
		scope: store.ScopeAct,
		p: &mcp.Prompt{Name: "normalize_library", Title: "Normalise the library layout",
			Description: "Put the library into the Jellyfin layout: fix show mappings the rules got wrong, preview the moves and apply them after the user agrees.",
			Arguments: []*mcp.PromptArgument{
				{Name: "limit", Description: "How many franchises to work through (default 5)"},
			}},
		text: func(a map[string]string) string {
			limit := "5"
			if n, err := strconv.Atoi(strings.TrimSpace(a["limit"])); err == nil && n > 0 {
				limit = strconv.Itoa(n)
			}
			return "Help me normalise the library layout for Jellyfin. Work through at most " + limit +
				" franchises with layout problems: call show_layout for a series of each (files with a skip " +
				"reason, files whose target is not where they are, a series without a mapping). Where the " +
				"rules got the mapping wrong (a split cour, a recap, absolute numbering such as a second " +
				"season numbered 13-24), fix it with set_show_mapping (show_title, season, episode_offset), " +
				"or reset: true to go back to the automatic one, then check show_layout again. Then call " +
				"reorganise with the series_ids to get a preview, and show me the preview: the moves and the " +
				"skips with their reasons. Call reorganise with the preview_id only after I agree; if it " +
				"says the library changed, preview again. If reorganise says organise.layout is off, tell me " +
				"instead of changing settings. Skip what is unclear (two files for one episode you cannot " +
				"tell apart, a mapping you cannot work out) and report it with the reason; never guess. " +
				"At the end report what was fixed, moved and skipped."
		},
	},
}

// quoteArg quotes an argument for the prompt text, so it reads as data.
func quoteArg(v string) string {
	return "“" + strings.ReplaceAll(strings.TrimSpace(v), "”", "\"") + "”"
}

// addMCPPrompts adds the prompts the scope may use to its server.
func addMCPPrompts(srv *mcp.Server, scope store.Scope) {
	for _, mp := range mcpPrompts {
		if !scope.Includes(mp.scope) {
			continue
		}
		srv.AddPrompt(mp.p, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			var args map[string]string
			if req.Params != nil {
				args = req.Params.Arguments
			}
			return &mcp.GetPromptResult{Description: mp.p.Description, Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: mp.text(args)}},
			}}, nil
		})
	}
}
