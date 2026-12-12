// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !dev

package demo

import (
	"go/build/constraint"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A build without the tag `dev` has no demo data and no stand-ins: every file of the package
// (but this test) is constrained to `dev`, so the package is empty there and importing it does
// not compile ("build constraints exclude all Go files").
func TestEveryFileNeedsTheDevTag(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if f == "nodev_test.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(src), "\n")
		i := slices.IndexFunc(lines, constraint.IsGoBuild)
		if i < 0 {
			t.Errorf("%s has no //go:build line: it would be compiled into a release binary", f)
			continue
		}
		expr, err := constraint.Parse(lines[i])
		if err != nil {
			t.Fatal(err)
		}
		if expr.Eval(func(tag string) bool { return tag != "dev" }) {
			t.Errorf("%s: %q is satisfied without the tag dev", f, lines[i])
		}
		checked++
	}
	if checked == 0 {
		t.Error("no file checked")
	}
}
