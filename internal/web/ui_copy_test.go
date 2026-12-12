// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCopyJSReferenced ensures copy.js is either referenced by the token page
// (system.html) or the file has been deleted.
func TestCopyJSReferenced(t *testing.T) {
	t.Parallel()
	cssPath := filepath.Join("ui", "static", "copy.js")
	if _, err := os.Stat(cssPath); os.IsNotExist(err) {
		return // file gone: requirement satisfied
	}
	// File exists: it must be referenced by a template.
	refs := 0
	err := filepath.Walk("ui/templates", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "copy.js") || strings.Contains(string(b), "data-copy") {
			refs++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk templates: %v", err)
	}
	if refs == 0 {
		t.Error("copy.js exists but is not referenced by any template")
	}
}

// TestTemplatesNoInlineStyle: the CSP is style-src 'self', so the browser ignores a style
// attribute; layout belongs in app.css.
func TestTemplatesNoInlineStyle(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("ui", "templates", "*.html"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob templates: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "style=") {
			t.Errorf("%s has a style attribute", f)
		}
	}
}
