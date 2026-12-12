// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The styleguide exists in the dev build only: a normal run does not route it.
func TestStyleguideDevOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.page("GET", "/styleguide", nil, 404)

	e.srv.o.Dev = true
	e.srv.rebuildHandler()
	body := e.page("GET", "/styleguide", nil, 200).Body.String()
	_, tokens := readTokens(t)
	for _, tok := range tokens {
		if !strings.Contains(body, "<code>"+tok.Name+"</code>") {
			t.Errorf("the styleguide does not list the token %s", tok.Name)
		}
	}
	for _, want := range []string{
		`class="primary"`, `class="danger"`, `class="link"`, "is-hover", "is-focus", "is-active", "disabled", "Saving…", `aria-invalid="true"`,
		`badge ok"`, `badge warn"`, `badge bad"`, `badge info"`, `badge inflight"`, `badge wanted"`, `class="badge"`,
		`class="tape"`, `ep present"`, `ep in_flight"`, `ep wanted"`, `ep removed"`, `ep skipped"`, `ep blocked"`, `ep unavailable"`,
		`class="alert"`, `class="alert banner"`, `alert banner warn"`, `alert ok"`, `alert info"`, `alert warn"`, `alert bad"`,
		`class="panel"`, `class="empty"`, `<details class="danger">`, `<details class="danger" open>`, `<details class="confirm">`, `<details class="confirm" open>`,
		`class="stack narrow-form"`, `class="fields"`, `class="inline-form"`, `class="actions"`,
		`class="subnav"`, `aria-current="page"`, `<ol class="month"`, `class="month-day out`, `class="month-day past`, `class="month-day" id="day-2026-12-02" aria-current="date"`,
		`class="slot compact`, `2 more</a>`, `<ul class="legend month-legend small"`, `class="legend-key slot`,
		`id="sg-status-fine"`, `id="sg-status-warn"`, `id="sg-status-fail"`, "All fine", "2 warnings", "is not working.",
		`class="guide-scroll"`, `class="guide-day" aria-current="date"`, `class="guide-now"`, `<li class="guide-day empty">`, `1 more</a>`,
		`class="slot present"`, `class="slot in_flight"`, `class="slot wanted"`, `class="slot skipped"`, `class="slot blocked"`, `class="slot unavailable"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the styleguide lacks %q", want)
		}
	}
	// Every state the templates hand to `tone` is shown as a badge.
	for _, st := range badgeStates {
		if !strings.Contains(body, st+"</span>") {
			t.Errorf("the styleguide does not show the state %q as a badge", st)
		}
	}
	// Every icon of the sprite is shown, and every icon the page references exists.
	ids := spriteIDs(t)
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`/static/icons\.svg\?v=test#([a-z-]+)"`).FindAllStringSubmatch(body, -1) {
		used[m[1]] = true
		if !ids[m[1]] {
			t.Errorf("the styleguide references the icon %q, which the sprite lacks", m[1])
		}
	}
	for id := range ids {
		if !used[id] {
			t.Errorf("the styleguide does not show the icon %q", id)
		}
	}
}

// The route list of make ui-check exists in the dev build only and holds the GET page routes.
func TestStyleguideRoutesDevOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.page("GET", "/styleguide/routes", nil, 404)

	e.srv.o.Dev = true
	e.srv.rebuildHandler()
	body := e.page("GET", "/styleguide/routes", nil, 200).Body.String()
	lines := strings.Split(strings.TrimSpace(body), "\n")
	for _, want := range []string{"GET /{$}", "GET /series/{id}", "GET /setup", "GET /styleguide"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the route list lacks %q:\n%s", want, body)
		}
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "GET /") {
			t.Errorf("the route list holds %q, not a GET route", l)
		}
	}
}

// The state-to-tone function: every download, run, approval, decision, doctor and episode state
// the templates use, each in its tone. A state it does not know is neutral, so a new state shows
// as a plain badge instead of borrowing a meaning.
func TestStateTone(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{
		// downloads (store.DownloadState)
		"queued": toneInFlight, "downloading": toneInFlight, "completed": toneOK, "stalled": toneWarn, "failed": toneBad, "removed": toneNeutral,
		// runs and their steps (orchestrator)
		"ok": toneOK, "running": toneInfo, "degraded": toneWarn, "skipped": toneNeutral,
		// approvals (store.ApprovalStatus)
		"pending": toneInfo, "approved": toneOK, "rejected": toneBad, "expired": toneNeutral,
		// decisions
		"picked": toneOK,
		// doctor and connection tests
		"pass": toneOK, "warn": toneWarn, "fail": toneBad, "skip": toneNeutral,
		// upgrades
		"replaced": toneOK,
		// episodes: the ledger's words (calendar, dashboard) and the tape's
		"wanted": toneWanted, "on_disk": toneNeutral, "upgrading": toneNeutral, "watched": toneNeutral, "acquired_removed": toneNeutral,
		"blocked": toneNeutral, epPresent: toneNeutral, epInFlight: toneInFlight, epUnavailable: toneNeutral,
		// a tone names itself; anything else is neutral
		"bad": toneBad, "info": toneInfo, "inflight": toneInFlight, "": toneNeutral, "no such state": toneNeutral,
	} {
		if got := stateTone(state); got != want {
			t.Errorf("stateTone(%q) = %q, want %q", state, got, want)
		}
		if tone := stateTone(state); tone != toneNeutral && toneIcon(tone) == "" {
			t.Errorf("the tone %q of %q has no icon", tone, state)
		}
	}
	for _, st := range badgeStates {
		if !slices.Contains([]string{toneNeutral, toneOK, toneWarn, toneBad, toneInfo, toneInFlight, toneWanted}, stateTone(st)) {
			t.Errorf("stateTone(%q) = %q is not a tone", st, stateTone(st))
		}
	}
	if toneIcon(toneNeutral) != "" {
		t.Error("the neutral tone has an icon")
	}
}
