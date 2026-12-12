// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/doctor"
)

// The doctor page rendered a skip badge via <span class="badge {{.Status}}">;
// the skip-to-content link used the same class name (.skip), which moved the
// badge off-screen.  This test asserts the fix: the badge takes its tone from the
// state (skip is neutral: no class), the skip link uses .skip-link, and no CSS
// rule positions .skip off screen.
func TestDoctorSkipBadgeNotHiddenBySkipLink(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Doctor = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{
			{Name: "anilist rate limit", Status: doctor.Skip, Detail: "rate limit reached"},
			{Name: "config", Status: doctor.Pass},
		}}
	}
	body := e.page("GET", "/doctor", nil, 200).Body.String()

	// The badge takes its tone from the state; a skipped check is listed once as not run.
	if !strings.Contains(body, `<span class="badge ok">pass</span>`) || !strings.Contains(body, "1 check not run: anilist rate limit (rate limit reached).") {
		t.Errorf("doctor page missing the badge or the check not run: %s", body)
	}
	// The skip link uses .skip-link and points to #main.
	if !strings.Contains(body, `class="skip-link"`) {
		t.Error("skip link missing .skip-link class")
	}
	if !strings.Contains(body, `href="#main"`) {
		t.Error("skip link missing href=\"#main\"")
	}

	// No CSS rule positions .skip off screen (the old skip-link selector).
	css := readUI(t, "static/app.css")
	for _, line := range strings.Split(css, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ".skip {") || strings.HasPrefix(trimmed, ".skip,") || strings.HasPrefix(trimmed, ".skip\n") {
			t.Errorf("app.css has a standalone .skip selector that moves elements off screen: %s", trimmed)
		}
	}
	if !strings.Contains(css, ".skip-link {") {
		t.Error("app.css missing the .skip-link selector")
	}
}
