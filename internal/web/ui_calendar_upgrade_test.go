// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
)

// An episode whose file is being upgraded is on disk for the calendar (§4.2.13).
func TestCalendarUpgradingIsOnDisk(t *testing.T) {
	t.Parallel()
	c := calendarEntry{State: string(ledger.Upgrading)}
	if c.Label() != "downloaded, upgrading" || stateTone(c.State) != toneNeutral || stateTone(string(ledger.OnDisk)) != toneNeutral {
		t.Errorf("label %q tone %q", c.Label(), stateTone(c.State))
	}
}
