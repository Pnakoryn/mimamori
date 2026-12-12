// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"testing"

	"time"

	"github.com/Pnakoryn/mimamori/internal/nonet"
)

// TestMain keeps the commands under test from downloading the offline mapping database
// (about 60 MB): they use the embedded snapshot. It also points the default data directory
// at a temporary one, so a command run without a data directory never opens (and migrates)
// the database in the developer's home. The fake qBittorrent lists a stopped add at once, so
// the client need not wait its production poll interval between checks.
func TestMain(m *testing.M) {
	nonet.Block()
	offlineURL = ""
	qbitStopPoll = time.Millisecond
	dir, err := os.MkdirTemp("", "mimamori-cmd-test")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("XDG_DATA_HOME", dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
