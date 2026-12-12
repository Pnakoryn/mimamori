// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !live

package live

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEnvFileVariant(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "pw")
	if err := os.WriteFile(f, []byte("s3cret-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("E2E_QBIT_PASSWORD", "")
	t.Setenv("E2E_QBIT_PASSWORD_FILE", f)
	t.Setenv("E2E_ANILIST_TOKEN", "tok-from-env")
	e, err := LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if e.QBitPassword != "s3cret-from-file" || e.AniListToken != "tok-from-env" {
		t.Fatalf("unexpected env %+v", e)
	}
	if got := len(e.Secrets()); got != 2 {
		t.Fatalf("Secrets() = %d values, want 2", got)
	}
}

func TestLoadEnvMissingFile(t *testing.T) {
	t.Setenv("E2E_SMB_PASSWORD", "")
	t.Setenv("E2E_SMB_PASSWORD_FILE", filepath.Join(t.TempDir(), "nope"))
	if _, err := LoadEnv(); err == nil {
		t.Fatal("expected an error for an unreadable *_FILE")
	}
}

// Every secret field must be covered by Secrets, or masking would silently miss it.
func TestMaskCoversEverySecret(t *testing.T) {
	e := Env{AniListToken: "anilist-TOKEN-1", QBitPassword: "qbit-PASS-2", SMBPassword: "smb-PASS-3"}
	line := "tok=" + e.AniListToken + " qb=" + e.QBitPassword + " smb=" + e.SMBPassword
	got := e.Mask(line)
	if Leaks(got, e.Secrets()) || strings.Contains(got, "PASS") || strings.Contains(got, "TOKEN") {
		t.Fatalf("secret survived masking: %q", got)
	}
	if !Leaks(line, e.Secrets()) {
		t.Fatal("Leaks missed a secret")
	}
}

func TestSplitShare(t *testing.T) {
	for in, want := range map[string][2]string{
		"//192.0.2.30/media": {"192.0.2.30", "media"},
		`\nas:445\media\`:    {"nas:445", "media"},
	} {
		h, s, err := SplitShare(in)
		if err != nil || h != want[0] || s != want[1] {
			t.Errorf("SplitShare(%q) = %q, %q, %v", in, h, s, err)
		}
	}
	for _, bad := range []string{"", "//host", "//host/a/b", "media"} {
		if _, _, err := SplitShare(bad); err == nil {
			t.Errorf("SplitShare(%q) should fail", bad)
		}
	}
}
