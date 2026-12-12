// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// A next-airing time in the past says the episode aired and was not found; a future one says
// "next episode". The Details tab shows the airing status in words.
func TestSeriesHeaderNextAiring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
		not  string
	}{
		{"past", testNow.Add(-7 * 24 * time.Hour), "episode 14 aired 7d ago, not found yet", "next episode"},
		{"future", testNow.Add(48 * time.Hour), "next episode 14 in 2d", "not found yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			at := tc.at
			if err := e.st.UpsertSeries(context.Background(), store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV",
				AiringStatus: "RELEASING", Episodes: ptr(28), NextAiringEp: ptr(14), NextAiringAt: &at, ListStatus: "CURRENT",
				Monitored: true, UpdatedAt: testNow}); err != nil {
				t.Fatal(err)
			}
			body := mainOf(t, e.page("GET", "/series/154587", nil, 200).Body.String())
			if !strings.Contains(body, tc.want) || strings.Contains(body, tc.not) {
				t.Errorf("header: want %q, not %q in\n%s", tc.want, tc.not, body)
			}
			details := mainOf(t, e.page("GET", "/series/154587?tab=details", nil, 200).Body.String())
			if !strings.Contains(details, "airing") || strings.Contains(details, "RELEASING") {
				t.Errorf("details tab:\n%s", details)
			}
		})
	}
}
