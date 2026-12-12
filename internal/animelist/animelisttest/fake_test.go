// SPDX-License-Identifier: GPL-3.0-or-later

package animelisttest

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
)

// The reference fake passes the suite, which keeps the suite honest about what it demands.
func TestFakeContract(t *testing.T) {
	Run(t, Harness{Writable: true, New: func(_ *testing.T, sc Scenario) animelist.Provider {
		a, es := Sample()
		f := NewFake(a, es...)
		f.SetUnauthorized(sc == Unauthorized)
		return f
	}})
}
