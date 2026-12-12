// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/docs"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// The MCP resources of docs/adr/0005-agent-access.md §8.4. All are readable with scope
// read; the activity differs by scope.

const (
	resourceOptions  = "mimamori://docs/options"
	resourceSettings = "mimamori://settings"
	resourceActivity = "mimamori://activity"
	// activityEntries is how many audit entries the activity resource holds.
	activityEntries = 50
)

// mcpActivityEntry is an audit entry as the resource shows it.
type mcpActivityEntry struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Via    string    `json:"via"`
	Action string    `json:"action"`
	Target string    `json:"target,omitempty"`
	Result string    `json:"result"`
	Detail string    `json:"detail,omitempty"`
}

// addMCPResources adds the resources to the server of a scope.
func (s *server) addMCPResources(srv *mcp.Server, scope store.Scope) {
	srv.AddResource(&mcp.Resource{URI: resourceOptions, Name: "options", Title: "Configuration options",
		Description: "docs/OPTIONS.md: every option of the configuration file.", MIMEType: "text/markdown"},
		func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return resourceResult(resourceOptions, "text/markdown", docs.Options), nil
		})
	srv.AddResource(&mcp.Resource{URI: resourceSettings, Name: "settings", Title: "Settings summary",
		Description: "The output of get_settings: mode, presets, language and connections. No secrets, no URLs.",
		MIMEType:    "application/json"},
		func(ctx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			out, err := s.mcpSettings(ctx)
			if err != nil {
				return nil, errors.New(s.mcpErrText(resourceSettings, err))
			}
			return jsonResource(resourceSettings, out)
		})
	desc := "The latest 50 audit entries of this token."
	if scope == store.ScopeAdmin {
		desc = "The latest 50 audit entries of everyone."
	}
	srv.AddResource(&mcp.Resource{URI: resourceActivity, Name: "activity", Title: "Recent agent activity",
		Description: desc, MIMEType: "application/json"},
		func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			f := store.AuditFilter{Limit: activityEntries}
			if scope != store.ScopeAdmin {
				if req.Extra == nil || req.Extra.TokenInfo == nil || req.Extra.TokenInfo.UserID == "" {
					return nil, errors.New("the activity of a caller without a token is not available")
				}
				f.Actor = req.Extra.TokenInfo.UserID // fails closed: never "everyone"
			}
			rows, err := s.Store.ListAudit(ctx, f)
			if err != nil {
				return nil, errors.New(s.mcpErrText(resourceActivity, err))
			}
			out := struct {
				Entries []mcpActivityEntry `json:"entries"`
			}{Entries: make([]mcpActivityEntry, 0, len(rows))}
			for _, e := range rows {
				out.Entries = append(out.Entries, mcpActivityEntry{At: e.At, Actor: e.Actor, Via: e.Via, Action: e.Action,
					Target: e.Target, Result: e.Result, Detail: e.Detail})
			}
			return jsonResource(resourceActivity, out)
		})
}

func resourceResult(uri, mime, text string) *mcp.ReadResourceResult {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mime, Text: text}}}
}

func jsonResource(uri string, v any) (*mcp.ReadResourceResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return resourceResult(uri, "application/json", string(b)), nil
}
