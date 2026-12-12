// SPDX-License-Identifier: GPL-3.0-or-later

package manual

import (
	"context"
	"errors"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// stubSource is never searched: GrabWith refuses before it judges anything.
type stubSource struct{ source.Source }

// TestGrabWithModeChanged: a grab refuses when the effective mode is not the preview's, and
// adds and queues nothing.
func TestGrabWithModeChanged(t *testing.T) {
	cases := []struct{ name, was, now, queue string }{
		{"dry_run to auto", config.ModeDryRun, config.ModeAuto, ""},
		{"approve to auto with a token", config.ModeApprove, config.ModeAuto, "token:t"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, err := store.Open(ctx, storetest.Dir(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			cfg := config.Defaults()
			cfg.Mode = tc.was
			svc := &Service{Store: st, Source: stubSource{}, Config: func(context.Context) *config.Config { return &cfg }}
			cfg.Mode = tc.now // the switch between the preview and the grab

			_, err = svc.GrabWith(ctx, 1, "abc", GrabOptions{Queue: tc.queue, Mode: tc.was})
			if !errors.Is(err, ErrModeChanged) {
				t.Fatalf("err = %v, want ErrModeChanged", err)
			}
			want := "the mode changed since the preview (was " + tc.was + ", now " + tc.now + "); plan again"
			if err.Error() != want {
				t.Errorf("text = %q, want %q", err, want)
			}
			if aps, err := st.ListApprovals(ctx, 0); err != nil || len(aps) != 0 {
				t.Errorf("approvals = %v, %v; want none", aps, err)
			}
		})
	}
}
