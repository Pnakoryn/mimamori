// SPDX-License-Identifier: GPL-3.0-or-later

package library

import "testing"

func TestIsExtra(t *testing.T) {
	for path, want := range map[string]bool{
		"Show - 01.mkv": false, "Season 1/Show - 01.mkv": false, "01.mkv": false,
		"Extras/Show - 01.mkv": true, "NC/op.mkv": true, "Show NCOP - 01.mkv": true,
		"Show - NCED2.mkv": true, "sample.mkv": true, "Show - Creditless OP.mkv": true,
		"Show - Menu.mkv": true, ".hidden.mkv": true,
	} {
		if got := IsExtra(path); got != want {
			t.Errorf("IsExtra(%q) = %v", path, got)
		}
	}
}
