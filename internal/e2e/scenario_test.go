// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadScenarioRejectsUnknownKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.yaml")
	body := "name: x\nsteps:\n  - expect: {pickz: []}\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadScenario(p); err == nil || !strings.Contains(err.Error(), "pickz") {
		t.Fatalf("a misspelt key was accepted: %v", err)
	}
}

func TestExpandFeeds(t *testing.T) {
	items := expandFeeds([]Feed{{Title: "[G] Show - %02d", From: 9, To: 11}, {Title: "[H] Other"}})
	if len(items) != 4 || items[0].Title != "[G] Show - 09" || items[2].user != "G" || items[3].user != "H" {
		t.Fatalf("%+v", items)
	}
	if items[0].hash == items[1].hash || len(items[0].hash) != 40 {
		t.Errorf("hashes: %s %s", items[0].hash, items[1].hash)
	}
}
