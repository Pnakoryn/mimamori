// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
)

func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "mimamori") {
		t.Fatalf("unexpected output %q", out.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	l, err := newLogger(&buf, "warn")
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown")
	if s := buf.String(); strings.Contains(s, "hidden") || !strings.Contains(s, `"msg":"shown"`) {
		t.Fatalf("unexpected log output %q", s)
	}
	if _, err := newLogger(&buf, "bogus"); err == nil {
		t.Fatal("expected error for bad level")
	}
}

func TestConfigCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.toml")
	body := fmt.Sprintf("library_root = %q\n[qbittorrent]\nurl = \"http://q:1\"\npassword = \"topsecret\"\n", filepath.ToSlash(dir))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"config", "check", "--config", path}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if strings.Contains(out.String(), "topsecret") || !strings.Contains(out.String(), "mode = \"dry_run\"") {
		t.Fatalf("unexpected output %q", out.String())
	}
	// It prints the file, not what the database stores.
	if !strings.HasPrefix(out.String(), "# bootstrap file (settings stored in the database win; see `settings get`)\n") {
		t.Errorf("config check output lacks the bootstrap file label: %q", out.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"config", "check", "--config", filepath.Join(dir, "missing.toml")}, &out, &errb); code != 1 {
		t.Fatalf("explicit missing file: exit %d, want 1", code)
	}
}

// Flags may follow the positionals: the usage strings put [--config path] last.
func TestFlagsAfterPositional(t *testing.T) {
	cfg := overridesFixture(t)
	set := func(args ...string) (string, error) {
		return runCmd(t, func(a []string, o, e *bytes.Buffer) error { return cmdSettings(a, o, e) }, args...)
	}
	sec := func(args ...string) (string, error) {
		return runCmd(t, func(a []string, o, e *bytes.Buffer) error { return cmdSecrets(a, strings.NewReader(""), o, e) }, args...)
	}
	if _, err := set(append([]string{"set", "base_url", "https://a.example", "--if-missing"}, cfg...)...); err != nil {
		t.Fatal(err)
	}
	if _, err := set(append([]string{"set", "base_url", "https://b.example", "--if-missing=true"}, cfg...)...); err != nil {
		t.Fatal(err)
	}
	got, err := set(append([]string{"get", "base_url"}, cfg...)...)
	if err != nil || !strings.Contains(got, "https://a.example") {
		t.Fatalf("get = %q, %v", got, err)
	}
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := sec(append([]string{"set", "qbittorrent.password", "--file", pw}, cfg...)...); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("secrets set = %q, %v", out, err)
	}
	if _, err := set(append([]string{"set", "base_url", "https://c.example", "extra"}, cfg...)...); err == nil {
		t.Error("settings set with two values accepted")
	}
	if _, err := set(append([]string{"get", "base_url", "--if-missing"}, cfg...)...); err == nil {
		t.Error("settings get accepted --if-missing")
	}

	// parseFlags (corpus, user) keeps "-Bar-" a positional: it is not a flag of the set,
	// --config is. After "--" even a flag name is a positional.
	for _, args := range [][]string{
		append([]string{"Foo", "-Bar-"}, cfg...),
		append(append([]string{}, cfg...), "5", "--", "--config"),
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		path := addConfigFlag(fs)
		if err := parseFlags(fs, args); err != nil {
			t.Fatal(err)
		}
		want := args[:2]
		if args[0] == "--config" {
			want = []string{"5", "--config"}
		}
		if *path != cfg[1] || !slices.Equal(fs.Args(), want) {
			t.Errorf("parseFlags(%q): config %q, positionals %q", args, *path, fs.Args())
		}
	}
}

func TestStrayArgumentsExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{"serve", "junk", "--config", "/nonexistent.toml"},
		{"config", "check", "junk"},
		{"version", "extra"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, code, errb.String())
		} else if !strings.Contains(errb.String(), "usage: mimamori") {
			t.Errorf("%v: no usage text in %q", args, errb.String())
		}
	}
}

// --help says what the command line is for, and that config check prints the file.
func TestHelpSaysSetupAndMaintenance(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--help"}, &out, &errb); code != 0 {
		t.Fatalf("--help: exit %d: %s", code, errb.String())
	}
	for _, want := range []string{
		"Setup and maintenance. Daily use is in the web UI, the REST API and the agent endpoint.",
		"config check: validate and print the bootstrap file",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("--help lacks %q:\n%s", want, out.String())
		}
	}
}

// The mcp help names the flags it accepts, --config too.
func TestMCPHelpNamesConfig(t *testing.T) {
	out, err := runCmd(t, func(a []string, o, _ *bytes.Buffer) error { return cmdMCP(a, o) }, "--help")
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(out, "-config") || !strings.Contains(out, "-token-file") {
		t.Errorf("mcp --help: %v %q", err, out)
	}
	out, _ = runCmd(t, func(_ []string, o, _ *bytes.Buffer) error { usage(o); return nil })
	if !strings.Contains(out, "mcp        [--url URL | --config F] [--token-file F]") {
		t.Errorf("usage line: %q", out)
	}
}

// A removed or unknown adapter entry fails `config check` and the start (openStore) with the
// same message, naming the problem.
func TestConfigCheckAndStartRejectRemovedAdapterEntries(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"plex media server":     {"[[media_servers]]\ntype = \"plex\"\nurl = \"http://p:32400\"\n", "plex"},
		"removed torznab limit": {"[[sources]]\ntype = \"torznab\"\nurl = \"http://p/1/\"\napi_key = \"k\"\nlimit = 50\n", "limit"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "c.toml")
			body := fmt.Sprintf("data_dir = %q\n", filepath.ToSlash(dir)) + tc.body
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errb bytes.Buffer
			if code := run([]string{"config", "check", "--config", path}, &out, &errb); code != 1 || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("config check: exit %d, stderr %q, want exit 1 naming %q", code, errb.String(), tc.want)
			}
			cfg, err := config.Load(path, func(string) (string, bool) { return "", false })
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := openStore(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(errb.String(), err.Error()) {
				t.Errorf("openStore: %v, want the message of config check %q", err, errb.String())
			}
		})
	}
}
