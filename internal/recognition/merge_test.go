// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"slices"
	"testing"
)

func TestMergeCatalogNames(t *testing.T) {
	have := map[int64][]string{
		1: {"Fate/Zero", "Fate Zero Main"},
		2: {"Fate/Zero Recap"},
		3: {"Other"},
	}
	names := map[int64][]string{
		1: {"Fate Zero", "Unique One", "Shared Alias", "fate/zero recap"}, // its own title; another series' title
		2: {"Shared Alias", "Unique Two", "  "},                           // offered to two series
	}
	got := MergeCatalogNames(have, names)
	if want := []string{"Unique One"}; !slices.Equal(got[1], want) {
		t.Errorf("series 1 takes %q, want %q", got[1], want)
	}
	if want := []string{"Unique Two"}; !slices.Equal(got[2], want) {
		t.Errorf("series 2 takes %q, want %q", got[2], want)
	}
	if len(got[3]) != 0 {
		t.Errorf("series 3 takes %q", got[3])
	}
}
