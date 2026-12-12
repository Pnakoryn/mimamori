// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web"
)

func TestUserSetPassword(t *testing.T) {
	cfg := overridesFixture(t)
	var out, errb bytes.Buffer
	args := append([]string{"set-password", "--password-stdin"}, cfg...)
	if err := cmdUser(args, strings.NewReader("a long secret\n"), &out, &errb); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dataDirOf(t, cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	h, err := st.AdminPasswordHash(context.Background())
	if err != nil || bcrypt.CompareHashAndPassword([]byte(h), []byte("a long secret")) != nil {
		t.Fatalf("stored hash %q does not match (%v)", h, err)
	}
	if err := cmdUser(args, strings.NewReader("short\n"), &out, &errb); err == nil {
		t.Error("short password accepted")
	}
	if err := cmdUser(args, strings.NewReader(""), &out, &errb); err == nil {
		t.Error("empty stdin accepted")
	}
	if err := cmdUser(nil, nil, &out, &errb); err == nil {
		t.Error("no usage error")
	}
}

// Setting the password ends the setup code: its file in data_dir goes (ADR 0006 §2).
func TestUserSetPasswordRemovesSetupCode(t *testing.T) {
	cfg := overridesFixture(t)
	args := append([]string{"set-password", "--password-stdin"}, cfg...)
	file := filepath.Join(dataDirOf(t, cfg), web.SetupCodeFile)
	if err := os.WriteFile(file, []byte("123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"with file", "without file"} {
		var out, errb bytes.Buffer
		if err := cmdUser(args, strings.NewReader("a long secret\n"), &out, &errb); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if errb.Len() != 0 {
			t.Errorf("%s: stderr = %q", name, errb.String())
		}
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: setup code file still there (%v)", name, err)
		}
	}
}

// dataDirOf returns the data_dir of the config named by overridesFixture's "--config <path>".
func dataDirOf(t *testing.T, cfgArgs []string) string {
	t.Helper()
	c, err := config.Load(cfgArgs[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.DataDir
}
