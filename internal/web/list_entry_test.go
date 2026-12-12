// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestListEntryAPI(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeAuto)
	read := header("Authorization", "Bearer "+a.mcpToken("read", store.ScopeRead))
	act := header("Authorization", "Bearer "+a.mcpToken("act", store.ScopeAct))
	a.want(a.do("POST", "/api/series/2/list", `{"status": "PAUSED", "progress": 6}`, read), 403)
	rec := a.do("POST", "/api/series/2/list", `{"status": "WATCHING"}`, act)
	a.want(rec, 400)
	if !strings.Contains(rec.Body.String(), `unknown list status \"WATCHING\"`) {
		t.Errorf("bad status: %s", rec.Body.String())
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("refused requests wrote %d updates", n)
	}
	a.want(a.do("POST", "/api/series/2/list", `{"status": "PAUSED", "progress": 6, "score": 7}`, act), 200)
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusPaused || *us[0].Progress != 6 || *us[0].Score != 7 {
		t.Fatalf("updates %+v", us)
	}
	audit, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "anilist.edit"})
	if err != nil || len(audit) != 1 || audit[0].Actor != "token:act" || audit[0].Via != "api" {
		t.Errorf("audit %+v, %v", audit, err)
	}
}

func TestListEntryAPIDryRun(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeDryRun)
	act := header("Authorization", "Bearer "+a.mcpToken("act", store.ScopeAct))
	rec := a.do("POST", "/api/series/2/list", `{"status": "PAUSED"}`, act)
	a.want(rec, 409)
	if !strings.Contains(rec.Body.String(), "dry run") {
		t.Errorf("dry run: %s", rec.Body.String())
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("dry run wrote %d updates", n)
	}
}

func TestUpdateListEntryTool(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeAuto)
	ts := httptest.NewServer(a.srv.Handler())
	defer ts.Close()

	reader, err := httpClientSession(t, ts.URL, a.mcpToken("reader", store.ScopeRead))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if slices.Contains(toolNames(t, reader), "update_list_entry") {
		t.Error("a read token sees update_list_entry")
	}

	cs, err := httpClientSession(t, ts.URL, a.mcpToken("agent", store.ScopeAct))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if !slices.Contains(toolNames(t, cs), "update_list_entry") {
		t.Fatal("update_list_entry is not listed for an act token")
	}
	res := call(t, cs, "update_list_entry", map[string]any{"series_id": 2, "status": "COMPLETED"}, nil)
	if res.IsError || !strings.Contains(text(res), "Set “Half Show” to COMPLETED, progress 12 on AniList.") {
		t.Fatalf("update: %s", text(res))
	}
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusCompleted || *us[0].Progress != 12 || us[0].Score != nil || us[0].CompletedAt == nil {
		t.Fatalf("updates %+v", us)
	}
	audit, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "anilist.edit"})
	if err != nil || len(audit) != 1 || audit[0].Actor != "token:agent" || audit[0].Via != "mcp" {
		t.Errorf("audit %+v, %v", audit, err)
	}
}
