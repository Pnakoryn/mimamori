// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func seedUnknownFile(t *testing.T, e *env, p, reason string, sugg *int64) {
	t.Helper()
	if err := e.st.UpsertLocalFile(context.Background(), store.LocalFile{Path: p, Version: 1, Status: store.FileUnknown,
		Reason: reason, Suggestion: sugg, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
}

func TestUnrecognisedFilesOnFoldersAndDashboard(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if err := e.st.UpsertLibraryFolder(context.Background(), store.LibraryFolder{Path: "Mystery", Method: store.FolderNone,
		ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	lib, neg := int64(154587), int64(-5)
	seedUnknownFile(t, e, "Mystery/01.mkv", "inside folder reason", nil)
	seedUnknownFile(t, e, "Loose/a.mkv", "reason A", &lib)
	seedUnknownFile(t, e, "Loose/b.mkv", "reason B", &neg)

	main := mainOf(t, e.page("GET", "/folders", nil, 200).Body.String())
	for _, want := range []string{`id="unrecognised"`, "Loose/a.mkv", "reason A", "Loose/b.mkv", "reason B",
		`href="/series/154587/fix"`} {
		if !strings.Contains(main, want) {
			t.Errorf("/folders lacks %q:\n%s", want, main)
		}
	}
	if strings.Contains(main, "inside folder reason") {
		t.Error("a file inside an unmapped folder is listed")
	}
	if strings.Contains(main, "/series/-5") {
		t.Error("a non-library guess is linked")
	}
	if n := strings.Count(main, "/fix"); n != 1 {
		t.Errorf("%d fix links, want 1", n)
	}

	dash := mainOf(t, e.dashboard())
	if !strings.Contains(dash, `<h3>Unrecognised files <span class="count">2</span></h3>`) ||
		!strings.Contains(dash, `href="/folders#unrecognised"`) {
		t.Errorf("dashboard lacks the count or the link:\n%s", dash)
	}
}

func TestNoUnrecognisedFilesNoSection(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, body := range map[string]string{
		"/folders": e.page("GET", "/folders", nil, 200).Body.String(),
		"/":        e.dashboard(),
	} {
		if m := mainOf(t, body); strings.Contains(m, "Unrecognised files") || strings.Contains(m, "unrecognised") {
			t.Errorf("%s shows the section with no unknown files", name)
		}
	}
}
