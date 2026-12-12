// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/doctor"
)

const emptyHelpMarkup = `class="empty"><strong>`

func TestEmptyStatesGiveANextStep(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, p := range []string{"/runs", "/diagnostics/conflicts", "/diagnostics/unidentified", "/diagnostics/activity"} {
		if body := e.page("GET", p, nil, 200).Body.String(); !strings.Contains(body, emptyHelpMarkup) {
			t.Errorf("%s: no emptyhelp markup", p)
		}
	}
	if body := e.page("GET", "/runs", nil, 200).Body.String(); !strings.Contains(body, `href="/plan"`) {
		t.Errorf("/runs: no link to Plan")
	}
}

func TestFoldersBeforeAScan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/folders", nil, 200).Body.String()
	if !strings.Contains(body, "not scanned yet") || strings.Contains(body, "belongs to a series") {
		t.Errorf("folders before a scan: %s", body)
	}
}

func TestPlanWithoutJobHasNoPreviewCard(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if body := e.page("GET", "/plan", nil, 200).Body.String(); strings.Contains(body, `id="preview"`) {
		t.Errorf("plan renders an empty preview card")
	}
}

func TestHubPagesHaveBackCrumb(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, p := range []string{"/doctor", "/runs", "/diagnostics/activity", "/diagnostics/conflicts", "/diagnostics/unidentified"} {
		if body := e.page("GET", p, nil, 200).Body.String(); !strings.Contains(body, `<p class="crumb"><a href="/diagnostics">`) {
			t.Errorf("%s: no crumb to /diagnostics", p)
		}
	}
}

func TestDoctorOrdersAndLinksHints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Doctor = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{
			{Name: "aaa-pass", Status: doctor.Pass, Detail: "ok"},
			{Name: "bbb-warn", Status: doctor.Warn, Detail: "slow"},
			{Name: "ccc-fail", Status: doctor.Fail, Detail: "no login", Hint: "set the password under its Settings page"},
			{Name: "ddd-same", Status: doctor.Fail, Detail: "check the qBittorrent WebUI", Hint: "check the qBittorrent WebUI"},
		}}
	}
	body := e.page("GET", "/doctor", nil, 200).Body.String()
	// The hints lead, once each; the table of every check is collapsed below them.
	head, table, ok := strings.Cut(body, "<details>")
	if !ok {
		t.Fatalf("no collapsed table:\n%s", body)
	}
	f, w, p := strings.Index(table, "ccc-fail"), strings.Index(table, "bbb-warn"), strings.Index(table, "aaa-pass")
	if f >= w || w >= p {
		t.Errorf("order fail=%d warn=%d pass=%d", f, w, p)
	}
	if !strings.Contains(head, `href="`+overviewPath+`"`) {
		t.Errorf("hint naming Settings is not linked")
	}
	if strings.Count(head, "check the qBittorrent WebUI") != 1 || strings.Index(head, "set the password") > strings.Index(head, "bbb-warn") {
		t.Errorf("the hints do not lead, failures first:\n%s", head)
	}
}
