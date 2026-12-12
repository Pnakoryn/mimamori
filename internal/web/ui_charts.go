// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Run-history charts are plain inline SVG built on the server: no script, no CDN, and no
// style attributes (the CSP forbids them), so colours come from classes in app.css.

const (
	chartW, chartH   = 600, 120
	chartMaxRuns     = 40
	chartHistoryRows = 300 // runs read to find chartMaxRuns that are not tracking runs
)

type chartBar struct {
	X, Y, W, H float64
	Class      string
	Title      string
	Href       string
}

type chart struct {
	Title string
	Unit  string
	Max   string // the value of the full height
	W, H  int
	Bars  []chartBar
	Key   []chartKey
}

type chartKey struct{ Class, Label string }

// runCharts builds the history charts from runs (newest first). Tracking runs are left
// out: they happen every minute and would hide the rest.
func runCharts(runs []store.Run) []chart {
	var rs []store.Run
	for _, r := range runs {
		if r.Kind == string(orchestrator.KindTrack) || r.FinishedAt == nil {
			continue
		}
		if rs = append(rs, r); len(rs) == chartMaxRuns {
			break
		}
	}
	if len(rs) == 0 {
		return nil
	}
	slices.Reverse(rs) // oldest on the left

	stats := make([]orchestrator.Stats, len(rs))
	for i, r := range rs {
		_ = json.Unmarshal([]byte(r.StatsJSON), &stats[i])
	}
	slot := float64(chartW) / float64(chartMaxRuns)
	label := func(i int) string {
		r := rs[i]
		return fmt.Sprintf("#%d %s, %s", r.ID, r.Kind, r.StartedAt.Format("2006-01-02 15:04"))
	}
	href := func(i int) string { return fmt.Sprintf("/runs/%d", rs[i].ID) }

	dur := chart{Title: "Run duration", Unit: "s", W: chartW, H: chartH,
		Key: []chartKey{{"bar-ok", "ok"}, {"bar-bad", "failed"}}}
	secs := make([]float64, len(rs))
	var maxSecs float64
	for i, r := range rs {
		secs[i] = r.FinishedAt.Sub(r.StartedAt).Seconds()
		maxSecs = max(maxSecs, secs[i])
	}
	dur.Max = fmt.Sprintf("%.1f s", maxSecs)
	for i, r := range rs {
		class := "bar-ok"
		if r.Error != "" {
			class = "bar-bad"
		}
		h := scale(secs[i], maxSecs)
		dur.Bars = append(dur.Bars, chartBar{X: float64(i) * slot, Y: chartH - h, W: slot - 2, H: h, Class: class,
			Title: fmt.Sprintf("%s: %.1f s%s", label(i), secs[i], errSuffix(r.Error)), Href: href(i)})
	}

	picks := chart{Title: "Picks and downloads added", Unit: "releases", W: chartW, H: chartH,
		Key: []chartKey{{"bar-pick", "picks"}, {"bar-add", "added"}}}
	var maxN float64
	for _, st := range stats {
		maxN = max(maxN, float64(st.Picks), float64(st.Added))
	}
	picks.Max = fmt.Sprintf("%d", int(maxN))
	for i, st := range stats {
		hp, ha := scale(float64(st.Picks), maxN), scale(float64(st.Added), maxN)
		x, w := float64(i)*slot, (slot-2)/2
		t := fmt.Sprintf("%s: %d picks, %d added", label(i), st.Picks, st.Added)
		picks.Bars = append(picks.Bars,
			chartBar{X: x, Y: chartH - hp, W: w, H: hp, Class: "bar-pick", Title: t, Href: href(i)},
			chartBar{X: x + w, Y: chartH - ha, W: w, H: ha, Class: "bar-add", Title: t, Href: href(i)})
	}

	q := chart{Title: "Source queries and problems", Unit: "count", W: chartW, H: chartH,
		Key: []chartKey{{"bar-pick", "queries"}, {"bar-bad", "problems"}}}
	var maxQ float64
	probs := make([]int, len(stats))
	for i, st := range stats {
		probs[i] = len(st.Errors)
		for _, s := range st.Steps {
			if s.Status == orchestrator.StatusDegraded || s.Status == orchestrator.StatusFailed {
				probs[i]++
			}
		}
		maxQ = max(maxQ, float64(st.Queries), float64(probs[i]))
	}
	q.Max = fmt.Sprintf("%d", int(maxQ))
	for i, st := range stats {
		hq, hp := scale(float64(st.Queries), maxQ), scale(float64(probs[i]), maxQ)
		x, w := float64(i)*slot, (slot-2)/2
		t := fmt.Sprintf("%s: %d queries, %d problems", label(i), st.Queries, probs[i])
		q.Bars = append(q.Bars,
			chartBar{X: x, Y: chartH - hq, W: w, H: hq, Class: "bar-pick", Title: t, Href: href(i)},
			chartBar{X: x + w, Y: chartH - hp, W: w, H: hp, Class: "bar-bad", Title: t, Href: href(i)})
	}
	return []chart{dur, picks, q}
}

// scale maps v in [0, top] to a bar height; a non-zero value is at least one pixel tall.
func scale(v, top float64) float64 {
	if v <= 0 || top <= 0 {
		return 0
	}
	return max(1, v/top*(chartH-2))
}

func errSuffix(e string) string {
	if e == "" {
		return ""
	}
	return " (failed: " + strings.TrimSpace(e) + ")"
}
