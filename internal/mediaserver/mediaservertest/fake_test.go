// SPDX-License-Identifier: GPL-3.0-or-later

package mediaservertest

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/mediaserver"
)

// The reference fake passes the suite, which keeps the suite honest about what it demands.
func TestFakeContract(t *testing.T) {
	Run(t, Harness{Root: "/mnt/anime",
		New: func(_ *testing.T, sc Scenario) mediaserver.Server {
			f := NewFake()
			f.SetUnauthorized(sc == Unauthorized)
			return f
		}})
}
