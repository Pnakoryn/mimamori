// SPDX-License-Identifier: GPL-3.0-or-later

package torrentfile

import (
	"strings"
	"testing"
)

func nested(depth int) []byte {
	return []byte("d4:infod" + strings.Repeat("l", depth) + strings.Repeat("e", depth) + "ee")
}

func TestDepthIsBounded(t *testing.T) {
	// A body of millions of levels must be refused without recursing.
	if _, err := InfoHash([]byte("d4:info" + strings.Repeat("l", 5_000_000) + "e")); err == nil {
		t.Error("deeply nested body accepted")
	}
	if err := CheckDepth(nested(MaxDepth + 1)); err == nil {
		t.Error("body nested past the limit accepted")
	}
	if _, err := InfoHash(nested(MaxDepth - 5)); err != nil {
		t.Errorf("body just below the limit: %v", err)
	}
	// Brackets inside strings are not levels.
	if err := CheckDepth([]byte("d3:key" + "200:" + strings.Repeat("l", 200) + "e")); err != nil {
		t.Error(err)
	}
}
