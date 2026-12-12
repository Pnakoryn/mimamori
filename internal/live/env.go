// SPDX-License-Identifier: GPL-3.0-or-later

// Package live holds the live integration tests: they talk to the real AniList, qBittorrent,
// SMB share and release sources and so run only with the `live` build tag (make test-live).
// This file, the secret handling, has no build tag so that its own tests run in the normal suite.
package live

import (
	"fmt"
	"os"
	"strings"
)

// Folder, Category and Tag name everything the live suite creates. Nothing outside them is
// ever touched.
const (
	Folder   = "_mimamori-e2e"
	Category = "mimamori-e2e"
	Tag      = "mimamori-e2e"
)

// Env is the live suite's configuration. Empty fields mean "not configured" and the test
// that needs them skips.
type Env struct {
	AniListToken string

	QBitURL      string
	QBitUser     string
	QBitPassword string
	QBitPathMap  string // "local=remote,..." like MIMAMORI_QBITTORRENT_PATH_MAP
	QBitSavePath string // save path as qBittorrent sees it, when there is no path map

	SMBShare    string // //host/share
	SMBUser     string
	SMBPassword string
	SMBLibrary  string // library folder inside the share

	LibraryRoot string // plain filesystem library root, for runs inside the CT

	Sources       bool // opt in to the (secret-less) release source checks
	NyaaURL       string
	AnimeToshoURL string
}

// LoadEnv reads the configuration from the environment. A secret NAME may instead be
// given as NAME_FILE, the path of a file holding it.
func LoadEnv() (Env, error) {
	var err error
	get := func(name string) string {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
		path := strings.TrimSpace(os.Getenv(name + "_FILE"))
		if path == "" {
			return ""
		}
		b, rerr := os.ReadFile(path) //nolint:gosec // G304: *_FILE path from the live-test environment
		if rerr != nil && err == nil {
			err = fmt.Errorf("%s_FILE: %w", name, rerr)
		}
		return strings.TrimSpace(string(b))
	}
	e := Env{
		AniListToken:  get("E2E_ANILIST_TOKEN"),
		QBitURL:       get("E2E_QBIT_URL"),
		QBitUser:      get("E2E_QBIT_USER"),
		QBitPassword:  get("E2E_QBIT_PASSWORD"),
		QBitPathMap:   get("E2E_QBIT_PATH_MAP"),
		QBitSavePath:  get("E2E_QBIT_SAVE_PATH"),
		SMBShare:      get("E2E_SMB_SHARE"),
		SMBUser:       get("E2E_SMB_USER"),
		SMBPassword:   get("E2E_SMB_PASSWORD"),
		SMBLibrary:    get("E2E_SMB_LIBRARY"),
		LibraryRoot:   get("E2E_LIBRARY_ROOT"),
		Sources:       get("E2E_SOURCES") == "1",
		NyaaURL:       get("E2E_NYAA_URL"),
		AnimeToshoURL: get("E2E_ANIMETOSHO_URL"),
	}
	return e, err
}

// Secrets returns the values that must never appear in output.
func (e Env) Secrets() []string {
	var out []string
	for _, s := range []string{e.AniListToken, e.QBitPassword, e.SMBPassword} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

const mask = "***"

// Mask replaces every secret in s.
func (e Env) Mask(s string) string { return MaskAll(s, e.Secrets()) }

// MaskAll replaces every occurrence of each secret in s.
func MaskAll(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, mask)
		}
	}
	return s
}

// Leaks reports whether s contains any secret.
func Leaks(s string, secrets []string) bool {
	for _, sec := range secrets {
		if sec != "" && strings.Contains(s, sec) {
			return true
		}
	}
	return false
}

// SplitShare parses "//host[:port]/share" (or backslashes) into host and share.
func SplitShare(s string) (host, share string, err error) {
	t := strings.TrimLeft(strings.ReplaceAll(s, `\`, "/"), "/")
	host, share, ok := strings.Cut(t, "/")
	share = strings.Trim(share, "/")
	if !ok || host == "" || share == "" || strings.Contains(share, "/") {
		return "", "", fmt.Errorf("SMB share %q is not of the form //host/share", s)
	}
	return host, share, nil
}
