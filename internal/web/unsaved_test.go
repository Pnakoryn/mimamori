// SPDX-License-Identifier: GPL-3.0-or-later
package web

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// unsaved.js treats a single select as unchanged while it shows its first option marked
// selected, else its first option. The browser shows the last option marked selected, so a
// page that marks two would count as changed before any input: every single select marks at
// most one, and an untouched form reports no change.
func TestSelectsStartOnTheirDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, err := e.st.CreateRule(t.Context(), store.Rule{Name: "no cam", Enabled: true, Priority: 50, Action: "discard",
		Match: "all", Conditions: []store.RuleCondition{{Field: "release.title", Op: "contains", Value: "cam"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/rules/new", fmt.Sprintf("/rules/%d", id), "/groups", "/groups?series=130003"} {
		doc, err := html.Parse(strings.NewReader(mainOf(t, e.page("GET", p, nil, 200).Body.String())))
		if err != nil {
			t.Fatal(err)
		}
		selects := 0
		for n := range doc.Descendants() {
			if n.Type != html.ElementNode || n.Data != "select" || has(n, "multiple") {
				continue
			}
			selects++
			name, _ := attrOf(n, "name")
			marked := 0
			for o := range n.Descendants() {
				if o.Type == html.ElementNode && o.Data == "option" && has(o, "selected") {
					marked++
				}
			}
			if marked > 1 {
				t.Errorf("GET %s: select %q marks %d options selected, want at most 1", p, name, marked)
			}
		}
		if selects == 0 {
			t.Errorf("GET %s: no single select found", p)
		}
	}
}

func has(n *html.Node, key string) bool { _, ok := attrOf(n, key); return ok }

// attrOf returns the attribute key of n and whether n has it.
func attrOf(n *html.Node, key string) (string, bool) {
	i := slices.IndexFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key })
	if i < 0 {
		return "", false
	}
	return n.Attr[i].Val, true
}
