// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const adminSecret = "SEKRET-value-0123456789"

// adminMCP is an admin token's MCP session on a server with a secret store.
type adminMCP struct {
	t  *testing.T
	a  *authEnv
	cs *mcp.ClientSession
}

func newAdminMCP(t *testing.T) *adminMCP {
	t.Helper()
	a := newAuthEnv(t, nil)
	v, err := secrets.New(a.st, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a.srv = New(Options{Config: a.cfg, Store: a.st, Secrets: v, Now: func() time.Time { return a.now }})
	t.Cleanup(a.srv.Wait)
	ts := httptest.NewServer(a.srv.Handler())
	t.Cleanup(ts.Close)
	cs, err := httpClientSession(t, ts.URL, a.mcpToken("agent", store.ScopeAdmin))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &adminMCP{t: t, a: a, cs: cs}
}

// call returns the JSON text of the result and whether it was an error.
func (m *adminMCP) call(name string, args map[string]any) (string, bool) {
	m.t.Helper()
	res, err := m.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	b, _ := json.Marshal(res)
	return string(b), res.IsError
}

func (m *adminMCP) ok(name string, args map[string]any) string {
	m.t.Helper()
	out, isErr := m.call(name, args)
	if isErr {
		m.t.Fatalf("%s: %s", name, out)
	}
	return out
}

func TestAdminToolsListed(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	got := toolNames(t, m.cs)
	for _, n := range []string{"set_download_preset", "set_quality_preset", "set_language", "set_mode", "list_connections",
		"test_connection", "set_credential", "clear_credential", "add_connection", "set_follow_target"} {
		if !strings.Contains(strings.Join(got, " "), n) {
			t.Errorf("tool %s not listed in %v", n, got)
		}
	}
	for _, n := range []string{"create_token", "revoke_token"} {
		if strings.Contains(strings.Join(got, " "), n) {
			t.Errorf("%s must not be offered", n)
		}
	}
}

func TestAdminToolsNeedAdminScope(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	ts := httptest.NewServer(a.srv.Handler())
	defer ts.Close()
	cs, err := httpClientSession(t, ts.URL, a.mcpToken("actor", store.ScopeAct))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if strings.Contains(strings.Join(toolNames(t, cs), " "), "set_mode") {
		t.Error("an act token lists set_mode")
	}
}

func TestAdminSetModeNeedsConfirmForAuto(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	out := m.ok("set_mode", map[string]any{"mode": "auto"})
	if !strings.Contains(out, "needs_confirm") {
		t.Fatalf("no needs_confirm: %s", out)
	}
	if got := m.a.srv.effective(context.Background()).EffectiveMode(); got == config.ModeAuto {
		t.Fatal("mode changed without confirm")
	}
	m.ok("set_mode", map[string]any{"mode": "auto", "confirm": true})
	if got := m.a.srv.effective(context.Background()).EffectiveMode(); got != config.ModeAuto {
		t.Fatalf("mode = %s", got)
	}
	m.ok("set_mode", map[string]any{"mode": "approve"})
	if got := m.a.srv.effective(context.Background()).EffectiveMode(); got != config.ModeApprove {
		t.Fatalf("mode = %s", got)
	}
	if _, isErr := m.call("set_mode", map[string]any{"mode": "bogus"}); !isErr {
		t.Error("bogus mode accepted")
	}
}

func TestAdminPresets(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	out := m.ok("set_download_preset", map[string]any{"preset": "new_only", "per_day": 3})
	if !strings.Contains(out, "new_only") || !strings.Contains(out, "would_look_for") {
		t.Errorf("download preset: %s", out)
	}
	if _, isErr := m.call("set_download_preset", map[string]any{"preset": "nonsense"}); !isErr {
		t.Error("bad download preset accepted")
	}
	// The bare test store has no seeded rules, so its setup counts as custom.
	if out := m.ok("set_quality_preset", map[string]any{"preset": "1080p"}); !strings.Contains(out, "needs_confirm") {
		t.Errorf("custom setup replaced without confirm: %s", out)
	}
	if out := m.ok("set_quality_preset", map[string]any{"preset": "1080p", "confirm": true}); strings.Contains(out, "needs_confirm") {
		t.Errorf("quality preset: %s", out)
	}
	if _, isErr := m.call("set_quality_preset", map[string]any{"preset": "ultra"}); !isErr {
		t.Error("bad quality preset accepted")
	}
	m.ok("set_language", map[string]any{"audio": "dual", "hardsub": "avoid"})
	if _, isErr := m.call("set_language", map[string]any{"audio": "klingon"}); !isErr {
		t.Error("bad language accepted")
	}
}

// TestAdminCredentialsWriteOnly: no output, error or audit row holds the value.
func TestAdminCredentialsWriteOnly(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	outs := []string{
		m.ok("set_credential", map[string]any{"key": "qbittorrent.password", "value": adminSecret}),
		m.ok("list_connections", nil),
		m.ok("add_connection", map[string]any{"group": "qbittorrent", "settings": map[string]any{
			"qbittorrent_url": "http://qb.example:8080", "qbittorrent_username": "admin"}}),
	}
	if !strings.Contains(outs[0], `\"set\":true`) {
		t.Errorf("not reported as set: %s", outs[0])
	}
	// A URL with user info is refused without repeating it.
	bad, isErr := m.call("add_connection", map[string]any{"group": "qbittorrent", "settings": map[string]any{
		"qbittorrent_url": "http://user:" + adminSecret + "@qb.example"}})
	if !isErr {
		t.Error("URL with a password accepted")
	}
	outs = append(outs, bad)
	// A bad key and a bad value: errors do not repeat the value.
	e1, isErr := m.call("set_credential", map[string]any{"key": "no.such.key", "value": adminSecret})
	if !isErr {
		t.Error("unknown key accepted")
	}
	e2, _ := m.call("set_credential", map[string]any{"key": "notify.url", "value": adminSecret + "\nsecond line"})
	outs = append(outs, e1, e2, m.ok("clear_credential", map[string]any{"key": "qbittorrent.password"}))
	for i, o := range outs {
		if strings.Contains(o, adminSecret) {
			t.Errorf("output %d holds the secret: %s", i, o)
		}
	}
	rows, err := m.a.st.ListAudit(context.Background(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no audit rows")
	}
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Action] = true
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), adminSecret) {
			t.Errorf("audit row holds the secret: %s", b)
		}
	}
	for _, want := range []string{"tool.set_credential", "tool.add_connection", "tool.clear_credential"} {
		if !seen[want] {
			t.Errorf("no audit row %s (have %v)", want, seen)
		}
	}
}

func TestAdminAddConnectionNotConfigured(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	conns := m.ok("list_connections", nil)
	if !strings.Contains(conns, "not_configured") || strings.Contains(conns, "config_lines") {
		t.Fatalf("no not_configured, or config lines: %s", conns)
	}
	// Each entry names its fields and page.
	if !strings.Contains(conns, `\"type\":\"transmission\"`) || !strings.Contains(conns, `\"key\":\"url\",\"label\":\"Address of the RPC endpoint\",\"required\":true`) ||
		!strings.Contains(conns, `\"page\":\"/settings/client\"`) {
		t.Errorf("not_configured lacks the fields or the page: %s", conns)
	}
	// A type with a form of its own: nothing stored, the page named.
	out := m.ok("add_connection", map[string]any{"group": "subsplease"})
	if strings.Contains(out, "config_lines") || !strings.Contains(out, `\"configured\":false`) ||
		!strings.Contains(out, "Add it on Settings, Release sources (/settings/sources)") {
		t.Errorf("subsplease: %s", out)
	}
	// A type with the generic form is stored through its save.
	out = m.ok("add_connection", map[string]any{"group": "kitsu"})
	if !strings.Contains(out, `\"configured\":true`) || !strings.Contains(out, `\"group\":\"lists.kitsu\"`) {
		t.Errorf("kitsu: %s", out)
	}
	if lists, _ := m.a.srv.effective(t.Context()).SettingJSON("lists"); !strings.Contains(string(lists), `"type":"kitsu"`) {
		t.Errorf("lists = %s", lists)
	}
	// A second one needs a name; a field is checked and the URL never repeated.
	if out, isErr := m.call("add_connection", map[string]any{"group": "kitsu"}); !isErr || !strings.Contains(out, "name") {
		t.Errorf("second kitsu without a name: %s", out)
	}
	out, isErr := m.call("add_connection", map[string]any{"group": "transmission", "settings": map[string]any{"url": "ftp://u:secret@x"}})
	if !isErr || !strings.Contains(out, "url:") || strings.Contains(out, "secret") {
		t.Errorf("bad url: %s", out)
	}
	out = m.ok("add_connection", map[string]any{"group": "transmission", "settings": map[string]any{
		"url": "http://10.0.0.9:9091/transmission/rpc", "path_map": []map[string]string{{"local": "/data", "remote": "/downloads"}}}})
	client, _ := m.a.srv.effective(t.Context()).SettingJSON("client")
	if !strings.Contains(out, `\"group\":\"client.transmission\"`) || !sameJSON(t, string(client),
		`{"type":"transmission","url":"http://10.0.0.9:9091/transmission/rpc","path_map":[{"local":"/data","remote":"/downloads"}]}`) {
		t.Errorf("transmission: %s; client = %s", out, client)
	}
	// An edit of one field keeps the others.
	m.ok("add_connection", map[string]any{"group": "client.transmission", "settings": map[string]any{"category": "tv"}})
	if client, _ := m.a.srv.effective(t.Context()).SettingJSON("client"); !sameJSON(t, string(client),
		`{"type":"transmission","url":"http://10.0.0.9:9091/transmission/rpc","category":"tv","path_map":[{"local":"/data","remote":"/downloads"}]}`) {
		t.Errorf("after the edit, client = %s", client)
	}
	if _, isErr := m.call("add_connection", map[string]any{"group": "nosuch"}); !isErr {
		t.Error("unknown integration accepted")
	}
	res, err := m.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if strings.Contains(tl.Description, "settings set") {
			t.Errorf("%s names a command: %s", tl.Name, tl.Description)
		}
	}
}

func TestAPIModeNeedsConfirmation(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tok := header("Authorization", "Bearer "+a.mcpToken("adm", store.ScopeAdmin))
	if rec := a.do("PUT", "/api/mode", `{"mode":"auto"}`, tok); rec.Code != 400 || !strings.Contains(rec.Body.String(), "confirmation required") {
		t.Errorf("auto without confirm: %d %s", rec.Code, rec.Body)
	}
	if rec := a.do("PUT", "/api/mode", `{"mode":"auto","confirm":true}`, tok); rec.Code != 200 {
		t.Errorf("auto with confirm: %d %s", rec.Code, rec.Body)
	}
	if rec := a.do("PUT", "/api/presets/download", `{"preset":"all_missing"}`, tok); rec.Code != 200 {
		t.Errorf("download preset: %d %s", rec.Code, rec.Body)
	}
	if rec := a.do("PUT", "/api/presets/quality", `{"preset":"small","confirm":true}`, tok); rec.Code != 200 {
		t.Errorf("quality preset: %d %s", rec.Code, rec.Body)
	}
}

// TestAdminToolsWalkSetup is the acceptance test for the admin tools: on a fresh install with only the admin
// password set, an admin token does what the wizard does with the tools alone, except the
// library folder, which stays a config-file setting.
func TestAdminToolsWalkSetup(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil) // config.Defaults: nothing but the admin password
	v, err := secrets.New(a.st, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeAniList(t)
	const alToken = "anilist-token-of-the-owner"
	f.users[alToken] = "owner"
	a.srv = New(Options{Config: a.cfg, Store: a.st, Secrets: v, Now: func() time.Time { return a.now }})
	a.srv.o.AniListURL = f.srv.URL + "/graphql"
	t.Cleanup(a.srv.Wait)
	ts := httptest.NewServer(a.srv.Handler())
	t.Cleanup(ts.Close)
	cs, err := httpClientSession(t, ts.URL, a.mcpToken("agent", store.ScopeAdmin))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	m := &adminMCP{t: t, a: a, cs: cs}
	ctx := context.Background()

	live := func() []string {
		t.Helper()
		st, err := a.srv.setup.Live(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.Missing
	}
	if got := live(); !slices.Equal(got, []string{setup.List, setup.Client, setup.Library}) {
		t.Fatalf("a fresh install misses %v", got)
	}

	m.ok("set_credential", map[string]any{"key": "anilist.token", "value": alToken})
	m.ok("add_connection", map[string]any{"group": "qbittorrent", "settings": map[string]any{
		"qbittorrent_url": "http://qb.example:8080", "qbittorrent_username": "admin"}})
	m.ok("set_credential", map[string]any{"key": "qbittorrent.password", "value": adminSecret})
	m.ok("set_download_preset", map[string]any{"preset": "new_only"})
	m.ok("set_mode", map[string]any{"mode": "approve"})
	if got := live(); !slices.Equal(got, []string{setup.Library}) {
		t.Fatalf("after the tools, missing %v, want only the library", got)
	}
	if mode := a.srv.effective(ctx).EffectiveMode(); mode != config.ModeApprove {
		t.Errorf("mode %s", mode)
	}

	// The owner adds the library line to the config file; then nothing is missing.
	a.cfg.LibraryRoot = t.TempDir()
	if got := live(); len(got) != 0 {
		t.Errorf("with the library, missing %v", got)
	}
}
