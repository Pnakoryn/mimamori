// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"strings"
	"testing"
)

func TestCheckScore(t *testing.T) {
	for _, tc := range []struct {
		format string
		score  float64
		ok     bool
	}{
		{"POINT_100", 0, true}, {"POINT_100", 85, true}, {"POINT_100", 100, true},
		{"POINT_100", 101, false}, {"POINT_100", 85.5, false}, {"POINT_100", -1, false},
		{"POINT_10_DECIMAL", 7.5, true}, {"POINT_10_DECIMAL", 10, true},
		{"POINT_10_DECIMAL", 7.55, false}, {"POINT_10_DECIMAL", 10.1, false},
		{"POINT_10", 8, true}, {"POINT_10", 8.5, false}, {"POINT_10", 11, false},
		{"POINT_5", 5, true}, {"POINT_5", 6, false}, {"POINT_5", 2.5, false},
		{"POINT_3", 3, true}, {"POINT_3", 4, false},
		{"", 5, false}, {"STARS", 5, false},
	} {
		err := CheckScore(tc.format, tc.score)
		if (err == nil) != tc.ok {
			t.Errorf("CheckScore(%q, %v) = %v, want ok=%v", tc.format, tc.score, err, tc.ok)
		}
	}
	// The message names the allowed range so the UI can show it.
	if err := CheckScore("POINT_10", 11); err == nil || !strings.Contains(err.Error(), "0 to 10") {
		t.Errorf("message %v does not name the range", err)
	}
}
