// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func overridesFixture(t *testing.T) (cfg []string) {
	t.Helper()
	args, dataDir := authFixture(t, func(http.ResponseWriter, *http.Request) {})
	st, err := store.Open(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	err = st.UpsertSeries(context.Background(), store.Series{ID: 5, TitleRomaji: "Test Show", Monitored: true, UpdatedAt: time.Now()})
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}
	return args[1:] // --config <path>
}

func runCmd(t *testing.T, f func([]string, *bytes.Buffer, *bytes.Buffer) error, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	err := f(args, &out, &errb)
	return out.String(), err
}

func TestCorpusExport(t *testing.T) {
	cfg := overridesFixture(t)
	run := func(f func([]string, *bytes.Buffer, *bytes.Buffer) error, args ...string) string {
		t.Helper()
		out, err := runCmd(t, f, append(append([]string{args[0]}, cfg...), args[1:]...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dataDirOf(t, cfg))
	if err != nil {
		t.Fatal(err)
	}
	ed := &recognition.Editor{Store: st}
	for _, err := range []error{
		ed.AddAlias(ctx, 5, "Short Name"),
		ed.AddPin(ctx, store.PinPrefix, "[Grp] Odd Name", 5),
		ed.AddPin(ctx, store.PinInfoHash, "0123456789abcdef0123456789abcdef01234567", 5),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	out := run(func(a []string, o, e *bytes.Buffer) error { return cmdCorpus(a, o, e) }, "export")
	for _, want := range []string{`"anilist_id": 5`, `"name": "Short Name"`, `"learned from a user pin"`} {
		if !strings.Contains(out, want) {
			t.Errorf("export lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "0123456789abcdef") {
		t.Errorf("export leaks an info hash:\n%s", out)
	}
	if _, err := runCmd(t, func(a []string, o, e *bytes.Buffer) error { return cmdCorpus(a, o, e) }, "bogus"); err == nil {
		t.Error("unknown subcommand accepted")
	}
}
