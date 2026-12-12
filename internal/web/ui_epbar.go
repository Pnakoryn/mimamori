// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"fmt"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// epBar is the episode bar: aired, on disk and watched, drawn as counts from 0 on one scale.
type epBar struct {
	Scale                  int  // viewBox width: the episode total, or the open-ended stand-in
	Aired, OnDisk, Watched int  // clamped to [0, Scale]
	Open                   bool // the total is unknown; the bar gets a dashed end
	Label                  string
}

func newEpBar(v api.SeriesView, onDisk int) epBar {
	total := 0
	if v.Episodes != nil {
		total = *v.Episodes
	}
	aired, airedKnown := 0, true
	switch {
	case v.NextAiringEp != nil:
		aired = *v.NextAiringEp - 1
	case v.AiringStatus == "FINISHED" && total > 0:
		aired = total
	case v.AiringStatus == "NOT_YET_RELEASED":
	default:
		airedKnown = false
		aired = max(onDisk, v.Progress)
	}
	b := epBar{Scale: total}
	if total <= 0 {
		b.Scale, b.Open = max(aired, onDisk, v.Progress, 1), true
	}
	clamp := func(n int) int { return min(max(n, 0), b.Scale) }
	b.Aired, b.OnDisk, b.Watched = clamp(aired), clamp(onDisk), clamp(v.Progress)

	eps := "? eps"
	if total > 0 {
		eps = fmt.Sprintf("%d eps", total)
	}
	b.Label = fmt.Sprintf("Watched %d · %d on disk · %s", v.Progress, onDisk, eps)
	if airedKnown && (total <= 0 || aired != total) {
		b.Label += fmt.Sprintf(" (%d aired)", aired)
	}
	return b
}
