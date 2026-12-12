// SPDX-License-Identifier: GPL-3.0-or-later

// Package assetmin minifies the stylesheet and the scripts of the web UI: the readable
// sources in internal/web/ui/static, the minified copies the server sends in internal/web/ui/min.
// `go generate ./internal/web` (part of `make build`) writes them; a test in internal/web fails
// when one is stale. The minifier is github.com/tdewolff/minify/v2, a module dependency pinned in go.mod.
package assetmin

import (
	"fmt"
	"path"
	"strings"

	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/minify/v2/js"
)

// Minified reports whether the server sends a minified copy of the static file name: a stylesheet
// or a script that is not minified already (htmx.min.js is vendored as it ships).
func Minified(name string) bool {
	ext := path.Ext(name)
	return (ext == ".css" || ext == ".js") && !strings.HasSuffix(name, ".min.js")
}

// Minify returns the minified src of the static file name, which must be Minified.
func Minify(name string, src []byte) ([]byte, error) {
	m := minify.New()
	switch path.Ext(name) {
	case ".css":
		m.AddFunc("text/css", css.Minify)
		return m.Bytes("text/css", src)
	case ".js":
		m.AddFunc("text/javascript", js.Minify)
		return m.Bytes("text/javascript", src)
	}
	return nil, fmt.Errorf("assetmin: %s is no stylesheet or script", name)
}
