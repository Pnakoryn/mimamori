// SPDX-License-Identifier: GPL-3.0-or-later

// Package version holds build metadata injected via -ldflags.
package version

import "fmt"

// Set at build time: -ldflags "-X .../internal/version.Version=..."
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String renders the build metadata on one line.
func String() string {
	return fmt.Sprintf("mimamori %s (commit %s, built %s)", Version, Commit, Date)
}
