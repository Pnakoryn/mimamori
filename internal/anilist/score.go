// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"fmt"
	"math"
)

// CheckScore reports whether score is allowed in AniList's score format. 0 always means "no
// score". An unknown or empty format refuses every score.
func CheckScore(format string, score float64) error {
	var top float64
	var step string
	switch format {
	case "POINT_100":
		top = 100
	case "POINT_10_DECIMAL":
		top, step = 10, " in steps of 0.1"
	case "POINT_10":
		top = 10
	case "POINT_5":
		top = 5
	case "POINT_3":
		top = 3
	default:
		return fmt.Errorf("unknown score format %q", format)
	}
	scaled := score
	if format == "POINT_10_DECIMAL" {
		scaled = score * 10
	}
	if math.IsNaN(score) || score < 0 || score > top || math.Abs(scaled-math.Round(scaled)) > 1e-9 {
		return fmt.Errorf("score %v is not allowed: the %s format takes 0 to %v%s", score, format, top, step)
	}
	return nil
}
