// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNotifyConfig(t *testing.T) {
	dir := t.TempDir()
	urlFile := write(t, dir, "ntfy.url", "https://ntfy.sh/topic\n")
	body := minimal(dir) + "[notify]\non_added = false\n[notify.ntfy]\nurl_file = \"" + filepath.ToSlash(urlFile) + "\"\n"
	cfg, err := Load(write(t, dir, "c.toml", body), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.Notify
	if n.Ntfy.URL.Reveal() != "https://ntfy.sh/topic" || n.OnAdded || !n.OnCompleted || !n.OnTokenExpiry {
		t.Errorf("notify %+v", n)
	}
	if out, _ := cfg.Redacted(); strings.Contains(out, "ntfy.sh") {
		t.Error("redacted output shows the URL")
	}

	// An environment override of the value replaces the file.
	cfg, err = Load(write(t, dir, "c.toml", body), env(map[string]string{"MIMAMORI_NOTIFY_NTFY_URL": "https://x.example/t"}))
	if err != nil || cfg.Notify.Ntfy.URL.Reveal() != "https://x.example/t" {
		t.Errorf("env override: %v %+v", err, cfg.Notify.Ntfy)
	}

	_, err = Load(write(t, dir, "c.toml", minimal(dir)+"[notify.discord]\nurl = \"not a url\"\n"), env(nil))
	if err == nil || !strings.Contains(err.Error(), "notify.discord.url") || strings.Contains(err.Error(), "not a url") {
		t.Errorf("bad url error: %v", err)
	}
}
