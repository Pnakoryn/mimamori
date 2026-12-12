// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/settings"
)

// chosenBuiltinEnv is newEnv with the built-in client chosen in the wizard (pending a restart).
func chosenBuiltinEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	if loc := e.post("/setup/3", url.Values{"client": {"embedded"}}); wizardStep(loc) != "3" {
		t.Fatalf("choosing the built-in client redirects to %q", loc)
	}
	return e
}

// The built-in client's card holds a form for its folder, port, limits and proxy. It
// stores them where `settings set` does (download_dir and the client table); a port out of
// range, a missing folder and a negative limit are each a form error and store nothing.
func TestBuiltinCardForm(t *testing.T) {
	t.Parallel()
	e := chosenBuiltinEnv(t)
	e.srv.o.Restart = func() {}
	ctx := context.Background()
	main := mainOf(t, e.page("GET", clientPath, nil, 200).Body.String())
	card := regexp.MustCompile(`(?s)<section class="panel" id="c-[^"]+">\s*<h3>Built-in torrent client .*?</section>`).FindString(main)
	for _, want := range []string{`action="/settings/connections/builtin#`, `name="download_dir"`, `name="listen_port"`,
		`name="download_limit"`, `name="upload_limit"`, `name="proxy"`, `id="builtin-restart"`, `<summary>Restart now</summary>`} {
		if !strings.Contains(card, want) {
			t.Errorf("the built-in client's card lacks %q:\n%s", want, main)
		}
	}
	for _, bad := range []string{"settings set", "mimamori "} {
		if strings.Contains(card, bad) {
			t.Errorf("the built-in client's card names the command line (%q):\n%s", bad, card)
		}
	}

	dir := t.TempDir()
	good := url.Values{"download_dir": {dir}, "listen_port": {"51413"}, "download_limit": {"5MiB"},
		"upload_limit": {"500KiB"}, "proxy": {"socks5://user@10.0.0.9:1080"}}
	stored := func() string {
		t.Helper()
		var c map[string]any
		_ = e.st.GetSettingJSON(ctx, "client", &c)
		var d string
		_ = e.st.GetSettingJSON(ctx, "download_dir", &d)
		return fmt.Sprint(c, " ", d)
	}
	before := stored()
	for name, tc := range map[string]struct{ field, value string }{
		"port out of range": {"listen_port", "70000"},
		"missing folder":    {"download_dir", filepath.Join(dir, "missing")},
		"negative limit":    {"upload_limit", "-1"},
	} {
		form := url.Values{}
		for k, v := range good {
			form[k] = v
		}
		form.Set(tc.field, tc.value)
		body := e.page("POST", builtinPath, form, http.StatusOK).Body.String()
		wantMarked(t, body, tc.field, tc.value)
		if got := stored(); got != before {
			t.Errorf("%s: stored %s, want %s", name, got, before)
		}
	}

	loc := e.post(builtinPath, good)
	if !strings.HasPrefix(loc, clientPath+"?") || !strings.Contains(loc, "#c-") || !strings.Contains(loc, "Saved") {
		t.Errorf("a saved form redirects to %q", loc)
	}
	eff := e.srv.effective(ctx)
	if eff.DownloadDir != dir {
		t.Errorf("download_dir %q, want %q", eff.DownloadDir, dir)
	}
	want := map[string]string{"type": "embedded", "listen_port": "51413", "download_limit": "5MiB",
		"upload_limit": "500KiB", "proxy": "socks5://user@10.0.0.9:1080"}
	v := e.srv.builtinViewFor(eff, "")
	got := map[string]string{"type": eff.Client["type"].(string), "listen_port": v.Port, "download_limit": v.Down,
		"upload_limit": v.Up, "proxy": v.Proxy}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("client.%s = %q, want %q (%+v)", k, got[k], w, eff.Client)
		}
	}
	if bad := settings.IntegrationProblems(eff); len(bad) > 0 {
		t.Errorf("the stored client setting is not usable: %v", bad)
	}
	// Emptied fields remove their keys: back to the defaults.
	e.post(builtinPath, url.Values{"download_dir": {""}})
	if c := e.srv.effective(ctx).Client; len(c) != 1 || e.srv.effective(ctx).DownloadDir != "" {
		t.Errorf("after emptying the form: client %+v, download_dir %q", c, e.srv.effective(ctx).DownloadDir)
	}
}

// Step 3 with the built-in client names no command; it links to the card's form.
func TestSetupStep3BuiltinNoCommand(t *testing.T) {
	t.Parallel()
	e := chosenBuiltinEnv(t)
	main := mainOf(t, e.page("GET", "/setup?step=3", nil, 200).Body.String())
	for _, bad := range []string{"settings set", "mimamori "} {
		if strings.Contains(main, bad) {
			t.Errorf("step 3 names the command line (%q):\n%s", bad, main)
		}
	}
	if !strings.Contains(main, `href="/settings/client#c-`) {
		t.Errorf("step 3 does not link to the built-in client's card:\n%s", main)
	}
}

// "Finish setup" with the built-in client chosen restarts the service: the restart
// hook is called, the page waits for the service and goes on to the dashboard, and the
// service that starts from the stored settings has nothing left to restart for.
func TestSetupFinishRestartsForBuiltin(t *testing.T) {
	t.Parallel()
	e := chosenBuiltinEnv(t)
	readyWizard(t, e)
	ctx := context.Background()
	calls := 0
	e.srv.o.Restart = func() { calls++ }
	body := e.page("POST", "/setup/6", url.Values{"mode": {"approve"}}, http.StatusOK).Body.String()
	if calls != 1 {
		t.Fatalf("restart called %d times", calls)
	}
	for _, want := range []string{`id="setup-restarting"`, `data-restarting`, `data-next="/?msg=Setup`, `/static/restart.js`} {
		if !strings.Contains(body, want) {
			t.Errorf("the finished step lacks %q:\n%s", want, mainOf(t, body))
		}
	}
	if js := e.get("/static/restart.js").Body.String(); !strings.Contains(js, "[data-restarting]") || !strings.Contains(js, "dataset.next") {
		t.Errorf("restart.js does not wait for a restart started elsewhere:\n%s", js)
	}
	// The restarted service is built from the stored settings: the built-in client runs, and
	// no restart is pending.
	started, err := settings.Effective(ctx, e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if typ, _ := started.Client["type"].(string); typ != "embedded" {
		t.Errorf("client after the restart %+v", started.Client)
	}
	restarted := New(Options{Config: started, Store: e.st, Secrets: e.vault, Restart: func() {}})
	t.Cleanup(restarted.Wait)
	if p := restarted.serverState(restarted.effective(ctx)).Pending; len(p) > 0 {
		t.Errorf("pending after the restart: %v", p)
	}

	// Without a pending restart, Finish setup goes straight to the dashboard.
	e.srv.o.Config = started
	if loc := e.post("/setup/6", url.Values{"mode": {"approve"}}); !strings.HasPrefix(loc, "/?") || calls != 1 {
		t.Errorf("finish without a pending restart: %q, %d restarts", loc, calls)
	}
}

// A pending restart is a "Needs you" item on the dashboard with "Restart now".
func TestDashboardPendingRestart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Restart = func() {}
	if strings.Contains(e.dashboard(), `id="pending-restart"`) {
		t.Error("the dashboard shows a restart with nothing pending")
	}
	e.post("/setup/3", url.Values{"client": {"embedded"}})
	main := mainOf(t, e.dashboard())
	needs, _, ok := strings.Cut(main[strings.Index(main, `id="needs-you"`)+1:], "</section>")
	if !ok || !strings.Contains(needs, `id="pending-restart"`) || !strings.Contains(needs, "Download client applies after a restart.") ||
		!strings.Contains(needs, "<summary>Restart now</summary>") || !strings.Contains(needs, `action="/api/restart"`) {
		t.Errorf("Needs you lacks the pending restart:\n%s", main)
	}
}
