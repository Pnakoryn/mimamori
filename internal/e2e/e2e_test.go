// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

// minScenarios guards against the scenario files silently not being found.
const minScenarios = 10

// TestScenarios runs every scenario in testdata/scenarios.
func TestScenarios(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "scenarios", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < minScenarios {
		t.Fatalf("%d scenario files, want at least %d", len(files), minScenarios)
	}
	for _, f := range files {
		s, err := LoadScenario(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(strings.TrimSuffix(filepath.Base(f), ".yaml"), func(t *testing.T) {
			t.Parallel() // each scenario has its own data dir, fakes and clock
			Run(t, s)
		})
	}
}
