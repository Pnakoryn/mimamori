// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"
)

// The help lists every command.
func TestHelpListsEveryCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"help"}, &out, &errb); code != 0 {
		t.Fatalf("help: exit %d", code)
	}
	help := out.String()
	for _, kept := range []string{"serve", "healthcheck", "config", "corpus", "user", "secrets", "settings", "mcp", "doctor", "smoke", "backup", "restore", "version"} {
		if !strings.Contains(help, "\n  "+kept+" ") {
			t.Errorf("help does not list %q", kept)
		}
	}
}
