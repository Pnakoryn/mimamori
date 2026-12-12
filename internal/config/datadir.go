// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
)

// Rules that pick the data folder (DataDirRule), worded for the start log.
const (
	RuleEnv     = "MIMAMORI_DATA_DIR"
	RuleFile    = "data_dir in the config file"
	RuleDefault = "default for a user"
)

// DefaultDataDir returns the data folder of a user running the binary on goos (ADR 0006 §1.1):
// $XDG_DATA_HOME/mimamori or ~/.local/share/mimamori on Linux and the BSDs,
// ~/Library/Application Support/mimamori on macOS, %LOCALAPPDATA%\mimamori on
// Windows. It is empty when the platform gives no usable base (no home, no LOCALAPPDATA).
// It is pure: goos, the environment (lookup) and the home directory are passed in.
func DefaultDataDir(goos string, lookup LookupFunc, home string) string {
	get := func(k string) string {
		if lookup == nil {
			return ""
		}
		v, _ := lookup(k)
		return v
	}
	const app = "mimamori"
	switch goos {
	case "windows":
		if d := get("LOCALAPPDATA"); d != "" {
			return d + `\` + app
		}
		if home != "" {
			return home + `\AppData\Local\` + app
		}
	case "darwin":
		if home != "" {
			return filepath.Join(home, "Library", "Application Support", app)
		}
	default:
		if d := get("XDG_DATA_HOME"); filepath.IsAbs(d) {
			return filepath.Join(d, app)
		}
		if home != "" {
			return filepath.Join(home, ".local", "share", app)
		}
	}
	return ""
}

// resolveDataDir fills c.DataDir with the platform default when neither the environment nor
// the file set it, and records which rule picked the folder.
func (c *Config) resolveDataDir(fromFile, fromEnv bool, lookup LookupFunc, goos string) {
	switch {
	case fromEnv:
		c.DataDirRule = RuleEnv
	case fromFile:
		c.DataDirRule = RuleFile
	default:
		home, _ := os.UserHomeDir()
		c.DataDir = DefaultDataDir(goos, lookup, home)
		c.DataDirRule = RuleDefault
	}
}

// EnsureDataDir creates the data folder (mode 0700) when it is missing.
func (c *Config) EnsureDataDir() error {
	return os.MkdirAll(c.DataDir, 0o700)
}
