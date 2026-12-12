// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// contrastPairs are the documented colour pairs of the design system (docs/UI.md, "Contrast"):
// a foreground token on a background token, the WCAG ratio it needs (4.5 text, 3 large text,
// control borders and other non-text marks) and where the pair is used.
var contrastPairs = []struct {
	fg, bg string
	need   float64
	use    string
}{
	{"--text", "--bg", 4.5, "body text on the page"},
	{"--text", "--surface", 4.5, "body text on panels, tables, inputs, the rail"},
	{"--text", "--surface-2", 4.5, "text on hover rows, the neutral alert, the current nav item; progress value"},
	{"--muted", "--bg", 4.5, "secondary text on the page"},
	{"--muted", "--surface", 4.5, "secondary text, labels, placeholder, off episode cells"},
	{"--muted", "--surface-2", 4.5, "table head, counts, neutral badge"},
	{"--accent-text", "--accent", 4.5, "primary button label, filled count, current chip"},
	{"--accent-text", "--accent-hover", 4.5, "primary button label, hover"},
	{"--accent-ink", "--bg", 4.5, "hovered link on the page, current tab underline"},
	{"--accent-ink", "--surface", 4.5, "hovered link on a panel, the week guide's \"now\" label"},
	{"--accent-ink", "--surface-2", 4.5, "hovered link on a hover row, current-item marker in the rail and on today in the week guide"},
	{"--ok", "--ok-bg", 4.5, "ok badge"},
	{"--ok", "--surface", 4.5, "ok text or icon on a panel"},
	{"--ok", "--bg", 4.5, "ok text or icon on the page"},
	{"--text", "--ok-bg", 4.5, "text of an ok alert"},
	{"--warn", "--warn-bg", 4.5, "warn badge, icon of a warn alert"},
	{"--warn", "--surface", 4.5, "warn text or icon on a panel"},
	{"--warn", "--bg", 4.5, "warn text or icon on the page"},
	{"--text", "--warn-bg", 4.5, "text of a warn alert"},
	{"--bad", "--bad-bg", 4.5, "bad badge, summary of an open confirmation"},
	{"--bad", "--surface", 4.5, "field error, danger button"},
	{"--bad", "--bg", 4.5, "bad text or icon on the page"},
	{"--bad-bg", "--bad", 4.5, "pressed danger button"},
	{"--text", "--bad-bg", 4.5, "text of a bad alert or an open confirmation"},
	{"--info", "--info-bg", 4.5, "info badge"},
	{"--info", "--surface", 4.5, "info text or icon on a panel"},
	{"--info", "--surface-2", 4.5, "icon of the neutral alert"},
	{"--info", "--bg", 4.5, "info text or icon on the page"},
	{"--text", "--info-bg", 4.5, "text of an info alert"},
	{"--inflight", "--inflight-bg", 4.5, "in-flight badge and episode cell"},
	{"--text", "--inflight-bg", 4.5, "title of an in-flight slot"},
	{"--inflight", "--surface", 3, "in-flight cell outline"},
	{"--wanted", "--wanted-bg", 4.5, "wanted badge and episode cell"},
	{"--wanted", "--surface", 4.5, "wanted cell outline, state word of a wanted slot"},
	{"--present", "--present-bg", 4.5, "episode cell: on disk"},
	{"--line-strong", "--surface", 3, "control border on a panel"},
	{"--line-strong", "--bg", 3, "control border on the page"},
	{"--focus", "--bg", 3, "focus ring on the page"},
	{"--focus", "--surface", 3, "focus ring on a panel"},
	{"--focus", "--surface-2", 3, "focus ring on a hover row"},
	{"--accent", "--bg", 3, "primary button fill on the page"},
	{"--accent", "--surface", 3, "primary button fill, selected choice border, the week guide's \"now\" line"},
}

func readTokens(t *testing.T) (string, []cssToken) {
	t.Helper()
	css := readUI(t, "static/app.css")
	tokens := parseCSSTokens([]byte(css))
	if len(tokens) < 60 {
		t.Fatalf("parsed %d tokens from app.css, want the three blocks", len(tokens))
	}
	return css, tokens
}

// contrastTable renders the pairs as the Markdown table of docs/UI.md and reports the pairs
// below their threshold.
func contrastTable(tokens []cssToken) (table string, failed []string) {
	var b strings.Builder
	b.WriteString("| Foreground | Background | Dark | Light | Needs | Used for |\n|---|---|---:|---:|---:|---|\n")
	for _, p := range contrastPairs {
		fmt.Fprintf(&b, "| `%s` | `%s` |", p.fg, p.bg)
		for _, light := range []bool{false, true} {
			th := newCSSTheme(tokens, light)
			fg, okF := th.hex(p.fg)
			bg, okB := th.hex(p.bg)
			if !okF || !okB {
				failed = append(failed, fmt.Sprintf("%s on %s: not a plain colour token", p.fg, p.bg))
				continue
			}
			r := contrastRatio(fg, bg)
			if r < p.need {
				failed = append(failed, fmt.Sprintf("%s %s on %s %s (light=%v): %.2f, needs %g", p.fg, fg, p.bg, bg, light, r, p.need))
			}
			fmt.Fprintf(&b, " %.2f |", r)
		}
		fmt.Fprintf(&b, " %g | %s |\n", p.need, p.use)
	}
	return b.String(), failed
}

// luminance is the WCAG 2 relative luminance of a "#rrggbb" colour.
func luminance(hex string) float64 {
	var sum float64
	for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
		n, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		c := float64(n) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		sum += weight * c
	}
	return sum
}

// contrastRatio is the WCAG 2 contrast ratio of two "#rrggbb" colours, from 1 to 21.
func contrastRatio(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05)
}

func TestContrastRatio(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want float64
	}{{"#000000", "#ffffff", 21}, {"#ffffff", "#ffffff", 1}, {"#767676", "#ffffff", 4.54}} {
		if got := contrastRatio(c.a, c.b); got < c.want-0.01 || got > c.want+0.01 {
			t.Errorf("contrastRatio(%s, %s) = %.3f, want %.2f", c.a, c.b, got, c.want)
		}
	}
}

// Every documented pair meets its threshold in both themes, and the table in docs/UI.md is the
// one computed from the stylesheet.
func TestTokenContrast(t *testing.T) {
	t.Parallel()
	_, tokens := readTokens(t)
	table, failed := contrastTable(tokens)
	for _, f := range failed {
		t.Error(f)
	}
	doc, err := os.ReadFile("../../docs/UI.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), table) {
		t.Errorf("docs/UI.md does not hold the computed contrast table; replace the table there with:\n%s", table)
	}
}

// The three layers keep their roles: colour literals are primitives, a theme redefines semantic
// tokens only, and nothing but a semantic token reads a colour primitive.
var (
	cssCommentRe       = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssColourLiteralRe = regexp.MustCompile(`:[^;{}]*(#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\()[^;{}]*`)
)

// ruleColourLiteral returns the first colour literal in a declaration of css,
// ignoring comments (a ticket reference is not a colour).
func ruleColourLiteral(css string) string {
	return cssColourLiteralRe.FindString(cssCommentRe.ReplaceAllString(css, ""))
}

func TestRuleColourLiteralIgnoresComments(t *testing.T) {
	t.Parallel()
	if m := ruleColourLiteral("/* see: #843 */ a { margin: 0 }"); m != "" {
		t.Errorf("a comment was read as a colour literal: %q", m)
	}
	if m := ruleColourLiteral("a { color: #fff }"); m == "" {
		t.Error("a rule with color: #fff was not found")
	}
}

func TestTokenLayers(t *testing.T) {
	t.Parallel()
	css, tokens := readTokens(t)
	var ramp []string // the colour primitives
	for _, tok := range tokens {
		isHex := cssHexRe.MatchString(tok.Dark)
		switch {
		case tok.Layer == "primitives" && isHex:
			ramp = append(ramp, "var("+tok.Name+")")
		case tok.Layer != "primitives" && (strings.Contains(tok.Dark, "#") || strings.Contains(tok.Light, "#")):
			t.Errorf("%s (%s) holds a colour literal; add a primitive and point at it", tok.Name, tok.Layer)
		}
		if tok.Light != "" && tok.Layer != "semantic" {
			t.Errorf("the light theme redefines %s (%s); a theme redefines semantic tokens only", tok.Name, tok.Layer)
		}
	}
	if len(ramp) == 0 {
		t.Fatal("no colour primitives")
	}
	_, rules, found := strings.Cut(css, "==== Base")
	if !found {
		t.Fatal("app.css has no \"==== Base\" heading after the tokens")
	}
	if m := ruleColourLiteral(rules); m != "" {
		t.Errorf("a rule holds a colour literal (%q); use a semantic token", m)
	}
	for _, tok := range tokens {
		if tok.Layer != "component" {
			continue
		}
		for _, p := range ramp {
			if strings.Contains(tok.Dark, p) {
				t.Errorf("component token %s reads the primitive %s; point it at a semantic token", tok.Name, p)
			}
		}
	}
	for _, p := range ramp {
		if strings.Contains(rules, p) {
			t.Errorf("a rule reads the colour primitive %s; use a semantic token", p)
		}
	}
}
