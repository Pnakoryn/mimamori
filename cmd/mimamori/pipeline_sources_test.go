// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
)

// An install that configured its sources keeps exactly those: the default SubsPlease is not
// injected. Opting into SubsPlease at 720p (the earlier way) leaves the 1080p airing episodes
// to nyaa, because the fake serves the 1080p releases only.
func TestExplicitSourcesKeepTheirOwn(t *testing.T) {
	f := newPipelineFixture(t, true)
	// Opt into SubsPlease explicitly at 720p, the earlier way: this stands for "configured".
	// The fake serves the 1080p releases only, so the 720p feed is empty.
	appendConfig(t, f.cfgPath, fmt.Sprintf(`
[[sources]]
type = "subsplease"
base_url = %q
resolution = "720"
`, f.subsURL))
	var out, errb bytes.Buffer
	runPipeline(t, f, orchestrator.KindPlan, false, &out, &errb)
	plan := out.String()
	// The explicit 720p instance was still polled (its feed is empty).
	if f.subrequests.Load() == 0 {
		t.Errorf("the explicit SubsPlease source was not polled:\n%s", plan)
	}
	// The default 1080p SubsPlease was not injected: no airing copy is attributed to it.
	if strings.Contains(plan, "subsplease (airing feed") {
		t.Errorf("the default SubsPlease was injected despite explicit sources:\n%s", plan)
	}
	// The airing episodes fell back to nyaa (the earlier plan).
	if !strings.Contains(plan, "source: nyaa") {
		t.Errorf("airing not from nyaa:\n%s", plan)
	}
}

// A fresh install (no [[sources]]) asks SubsPlease first and falls back to nyaa: the airing
// show comes from SubsPlease's feed, and the finished show, which is no longer among the
// feed's latest releases, is backfilled from nyaa (ADR 0006 §7).
func TestFreshInstallSubsPleaseFirstNyaaFallback(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.subsDrop = "Bocchi the Rock!"
	var out, errb bytes.Buffer
	runPipeline(t, f, orchestrator.KindPlan, false, &out, &errb)
	plan := out.String()
	if f.subrequests.Load() == 0 || f.nyaaRequests.Load() == 0 {
		t.Fatalf("SubsPlease asked %d times, nyaa %d times", f.subrequests.Load(), f.nyaaRequests.Load())
	}
	pick := func(title string) string {
		_, rest, ok := strings.Cut(plan, title+" (")
		if !ok {
			t.Fatalf("no pick %q:\n%s", title, plan)
		}
		_, src, _ := strings.Cut(rest, "- source: ")
		src, _, _ = strings.Cut(src, "\n")
		return src
	}
	if got := pick("[SubsPlease] Sousou no Frieren - 01 (1080p) [00000007].mkv"); !strings.HasPrefix(got, "subsplease") {
		t.Errorf("airing Frieren 1 from %q, want SubsPlease", got)
	}
	if got := pick("[SubsPlease] Bocchi the Rock! - 06 (1080p) [00001950].mkv"); got != "nyaa" {
		t.Errorf("backfill Bocchi 6 from %q, want nyaa", got)
	}
}
