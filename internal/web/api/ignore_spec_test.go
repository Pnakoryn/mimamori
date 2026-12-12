// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"fmt"
	"testing"
)

func TestParseEpisodeSpecBounds(t *testing.T) {
	for _, spec := range []string{
		"1,1-9223372036854775807",
		"1-9223372036854775807",
		"1-5,1-9223372036854775807",
		fmt.Sprintf("1-%d,1-%d", MaxRedownload, MaxRedownload),
		fmt.Sprintf("1,1-%d", MaxRedownload),
		fmt.Sprintf("1-%d", MaxRedownload+1),
	} {
		if _, err := ParseEpisodeSpec(spec); err == nil {
			t.Errorf("ParseEpisodeSpec(%q) succeeded", spec)
		}
	}
	if got, err := ParseEpisodeSpec(fmt.Sprintf("1-%d", MaxRedownload)); err != nil || len(got) != MaxRedownload {
		t.Errorf("a range of MaxRedownload: %d, %v", len(got), err)
	}
}
