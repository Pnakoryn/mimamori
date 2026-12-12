// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// The design tokens of ui/static/app.css, read from the stylesheet itself so that the styleguide
// page and the contrast test (docs/UI.md) can never show other values than the ones the pages use.

// cssToken is one custom property of the three token blocks of app.css.
type cssToken struct {
	Name  string // "--surface"
	Layer string // "primitives", "semantic" or "component"
	Dark  string // the value as written; dark is the default theme
	Light string // the value the light theme redefines it with, else empty
}

var (
	cssDeclRe = regexp.MustCompile(`(--[a-z0-9-]+):\s*([^;]+);`)
	cssVarRe  = regexp.MustCompile(`^var\((--[a-z0-9-]+)\)$`)
	cssHexRe  = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// parseCSSTokens returns the tokens of the stylesheet in the order they are declared. A block
// starts at a comment "Tokens: <layer>" and the last one ends at the comment "==== Base"; the
// declarations inside `@media (prefers-color-scheme: light)` are the light theme.
func parseCSSTokens(css []byte) []cssToken {
	var out []cssToken
	index := map[string]int{}
	layer, light := "", false
	sc := bufio.NewScanner(bytes.NewReader(css))
	sc.Buffer(nil, len(css)+1)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.Contains(line, "==== Base"):
			return out
		case strings.Contains(line, "==== Tokens: "):
			_, rest, _ := strings.Cut(line, "==== Tokens: ")
			layer, _, _ = strings.Cut(rest, " ")
		case strings.Contains(line, "prefers-color-scheme: light"):
			light = true
		case line == "}":
			light = false
		}
		if layer == "" {
			continue
		}
		for _, m := range cssDeclRe.FindAllStringSubmatch(line, -1) {
			name, value := m[1], strings.TrimSpace(m[2])
			i, known := index[name]
			switch {
			case light && known:
				out[i].Light = value
			case light: // a theme may only redefine: keep it visible for the test
				out = append(out, cssToken{Name: name, Layer: "light only", Light: value})
			default:
				index[name] = len(out)
				out = append(out, cssToken{Name: name, Layer: layer, Dark: value})
			}
		}
	}
	return out
}

// cssTheme resolves token values for one theme.
type cssTheme struct {
	tokens map[string]cssToken
	light  bool
}

func newCSSTheme(tokens []cssToken, light bool) cssTheme {
	th := cssTheme{tokens: map[string]cssToken{}, light: light}
	for _, t := range tokens {
		th.tokens[t.Name] = t
	}
	return th
}

// hex follows var() references from the token name to a "#rrggbb" literal; ok is false for a
// token that is not a plain colour (a size, a font, a color-mix).
func (th cssTheme) hex(name string) (string, bool) {
	for range 8 {
		t, found := th.tokens[name]
		if !found {
			return "", false
		}
		v := t.Dark
		if th.light && t.Light != "" {
			v = t.Light
		}
		if cssHexRe.MatchString(v) {
			return v, true
		}
		m := cssVarRe.FindStringSubmatch(v)
		if m == nil {
			return "", false
		}
		name = m[1]
	}
	return "", false
}

// styleguideToken is a row of the styleguide's token tables.
type styleguideToken struct {
	cssToken
	DarkHex, LightHex string // the resolved colours; empty for a token that is not a colour
}

// styleguideTokens groups the tokens of the stylesheet by layer, each with its resolved colours.
func styleguideTokens(css []byte) (map[string][]styleguideToken, error) {
	tokens := parseCSSTokens(css)
	if len(tokens) == 0 {
		return nil, fmt.Errorf("no token block found in app.css")
	}
	dark, light := newCSSTheme(tokens, false), newCSSTheme(tokens, true)
	out := map[string][]styleguideToken{}
	for _, t := range tokens {
		row := styleguideToken{cssToken: t}
		row.DarkHex, _ = dark.hex(t.Name)
		row.LightHex, _ = light.hex(t.Name)
		out[t.Layer] = append(out[t.Layer], row)
	}
	return out, nil
}
