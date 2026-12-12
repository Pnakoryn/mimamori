// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import "testing"

func TestBaseName(t *testing.T) {
	for in, want := range map[string]string{
		"/mnt/anime/Frieren":      "Frieren",
		`D:\Media\Anime\Frieren\`: "Frieren",
		"Frieren":                 "Frieren",
	} {
		if got := baseName(in); got != want {
			t.Errorf("baseName(%q) = %q, want %q", in, got, want)
		}
	}
}
