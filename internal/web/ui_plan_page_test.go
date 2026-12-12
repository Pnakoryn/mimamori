// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
)

var primaryRe = regexp.MustCompile(`class="(?:btn )?primary"`)

func mainOf(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, "<main")
	j := strings.Index(body, "</main>")
	if i < 0 || j < i {
		t.Fatal("no <main> in the page")
	}
	return body[i:j]
}

func TestDashboardCheckNowIsNotPrimary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	m := mainOf(t, e.dashboard())
	if !strings.Contains(m, "Check now") || primaryRe.MatchString(m) {
		t.Errorf("quiet dashboard: want Check now and no primary button")
	}

	e = newEnv(t)
	e.approveMode()
	e.queue(1)
	m = mainOf(t, e.dashboard())
	if n := len(primaryRe.FindAllString(m, -1)); n != 1 || !strings.Contains(m, `class="btn primary" href="/approvals"`) {
		t.Errorf("dashboard with an approval: %d primary buttons, want 1 on /approvals", n)
	}
}

func TestPlanPageNames(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/plan", nil, 200).Body.String()
	m := mainOf(t, body)
	for _, want := range []string{"<h1>Preview</h1>", `<p class="crumb"><a href="/">`, "Check now"} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{"Run (dry)", "Run now"} {
		if strings.Contains(body, gone) {
			t.Errorf("still has %q", gone)
		}
	}
	if n := len(primaryRe.FindAllString(m, -1)); n != 1 {
		t.Errorf("%d primary buttons, want 1", n)
	}
}

func TestPlanRunFlash(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Mode = config.ModeDryRun
	rec := e.page("POST", "/plan/run", url.Values{}, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil || !strings.HasPrefix(u.Query().Get("msg"), "Check started") {
		t.Errorf("redirect %q", loc)
	}
	e.srv.Wait()
}
