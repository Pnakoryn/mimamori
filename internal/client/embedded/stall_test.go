// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"math"
	"testing"
	"time"
)

func TestStallDue(t *testing.T) {
	const sa = 10 * time.Second
	never := time.Duration(math.MaxInt64)
	for _, c := range []struct {
		name              string
		peers             int
		quiet, since      time.Duration
		wantAct, wantDrop bool
	}{
		{"no peers, before StallAfter", 0, sa - 1, never, false, false},
		{"no peers, at StallAfter", 0, sa, never, true, false},
		{"peers, at StallAfter", 2, sa, never, false, false},
		{"peers, before the factor", 2, connectedStallFactor*sa - 1, never, false, false},
		{"peers, at the factor", 2, connectedStallFactor * sa, never, true, true},
		{"data arrived (quiet reset)", 2, 0, never, false, false},
		{"no peers, announced a moment ago", 0, 3 * sa, sa - 1, false, false},
		{"no peers, announced StallAfter ago", 0, 3 * sa, sa, true, false},
		{"peers, announced a moment ago", 2, 9 * sa, connectedStallFactor*sa - 1, false, false},
		{"peers, announced the factor ago", 2, 9 * sa, connectedStallFactor * sa, true, true},
	} {
		act, drop := stallDue(c.peers, c.quiet, c.since, sa)
		if act != c.wantAct || drop != c.wantDrop {
			t.Errorf("%s: got act %v drop %v, want %v %v", c.name, act, drop, c.wantAct, c.wantDrop)
		}
	}
}
