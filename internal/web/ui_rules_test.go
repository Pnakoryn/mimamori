// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// TestRuleLabelsCoverTheMatcher: every field and test the matcher knows has words, and every
// field belongs to a subject of the field select.
func TestRuleLabelsCoverTheMatcher(t *testing.T) {
	t.Parallel()
	for f, ops := range rules.FieldOps() {
		if fieldLabels[f] == "" {
			t.Errorf("field %q has no label in fieldLabels", f)
		}
		prefix, _, _ := strings.Cut(f, ".")
		known := false
		for _, s := range fieldSubjects {
			known = known || s.Prefix == prefix
		}
		if !known {
			t.Errorf("field %q has no subject in fieldSubjects", f)
		}
		for _, o := range ops {
			if opLabels[o] == "" {
				t.Errorf("test %q (of %s) has no label in opLabels", o, f)
			}
		}
	}
	for _, f := range rules.Fields() {
		if fieldLabels[f] == "" {
			t.Errorf("field %q has no label", f)
		}
	}
}

func TestRuleEditorSpeaksWords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/rules/new", nil, 200).Body.String()
	main := mainOf(t, body)

	_, sel, _ := strings.Cut(main, `<select name="cond_field"`)
	sel, _, _ = strings.Cut(sel, "</select>")
	opts := regexp.MustCompile(`<option value="([^"]*)"[^>]*>([^<]*)</option>`).FindAllStringSubmatch(sel, -1)
	if len(opts) < len(rules.Fields()) {
		t.Fatalf("%d field options, want %d:\n%s", len(opts), len(rules.Fields()), sel)
	}
	for _, o := range opts {
		value, text := o[1], strings.TrimSpace(o[2])
		if value == "" {
			continue
		}
		if text == value || strings.ContainsAny(text, "._") {
			t.Errorf("field option %q shows %q", value, text)
		}
	}
	outside := regexp.MustCompile(`(?s)<optgroup[^>]*>.*?</optgroup>`).ReplaceAllString(sel, "")
	if regexp.MustCompile(`<option value="[^"]`).MatchString(outside) {
		t.Errorf("a field option is outside an <optgroup>:\n%s", outside)
	}

	_, ops, _ := strings.Cut(main, `<select name="cond_op"`)
	ops, _, _ = strings.Cut(ops, "</select>")
	for _, bare := range []string{">eq<", ">lt<", ">ne<", ">regex<"} {
		if strings.Contains(ops, bare) {
			t.Errorf("the test select shows %s:\n%s", bare, ops)
		}
	}
	if !strings.Contains(ops, `<option value="lt">is less than</option>`) {
		t.Errorf("the test select lacks the words of lt:\n%s", ops)
	}

	if !regexp.MustCompile(`<button[^>]*>Add a condition</button>`).MatchString(main) {
		t.Error(`no "Add a condition" button`)
	}
	if !regexp.MustCompile(`(?s)<template[^>]*>\s*<tr>.*name="cond_field".*</template>`).MatchString(main) {
		t.Error("no <template> holding a condition row")
	}
	for _, gone := range []string{"Save to get more rows", "matches every release", "Ctrl"} {
		if strings.Contains(body, gone) {
			t.Errorf("the editor still says %q", gone)
		}
	}
	// One spare empty row (outside the template) for a form without scripts.
	rows := strings.Count(strings.Split(main, "<template")[0], `name="cond_field"`)
	if rows != 1 {
		t.Errorf("a new rule has %d condition rows, want 1", rows)
	}
}

func TestRulesListInWords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := e.st.CreateRule(context.Background(), store.Rule{Name: "Small", Action: "discard", Match: "all", Enabled: true,
		Priority: 10, Conditions: []store.RuleCondition{{Field: "release.size_per_episode", Op: "lt", Value: "50MiB"}}}); err != nil {
		t.Fatal(err)
	}
	main := mainOf(t, e.page("GET", "/rules", nil, 200).Body.String())
	if !strings.Contains(main, "Size per episode is less than <code>50MiB</code>") || strings.Contains(main, "release.size_per_episode") {
		t.Errorf("the condition is not in words:\n%s", main)
	}
}

func TestRuleFormRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// No conditions: refused at the conditions.
	body := e.page("POST", "/rules", ruleForm("Empty", "discard", [3]string{"", "eq", ""}), 200).Body.String()
	wantFieldError(t, body, "conditions")
	if !strings.Contains(body, `<span class="field-error" id="err-conditions">Add at least one condition.</span>`) {
		t.Errorf("no owner's sentence at the conditions:\n%s", mainOf(t, body))
	}

	// A second rule with an existing name: the name is marked.
	e.post("/rules", ruleForm("No CAM", "discard", [3]string{"release.title", "contains", "cam"}))
	body = e.page("POST", "/rules", ruleForm("no cam", "discard", [3]string{"release.title", "contains", "ts"}), 200).Body.String()
	wantFieldError(t, body, "name")
	if !strings.Contains(body, "Another rule is already called no cam.") {
		t.Errorf("no duplicate name error:\n%s", mainOf(t, body))
	}
	if got := ruleNames(t, e); len(got) != 1 {
		t.Errorf("a duplicate was saved: %v", got)
	}

	// Saving a rule under its own name is allowed; another rule's name is not.
	rs, _ := e.st.ListRules(context.Background())
	id := rs[0].ID
	e.post(fmt.Sprintf("/rules/%d", id), ruleForm("No CAM", "discard", [3]string{"release.title", "contains", "telesync"}))
	if r, _ := e.st.GetRule(context.Background(), id); r.Conditions[0].Value != "telesync" {
		t.Errorf("a save under the rule's own name was refused: %+v", r)
	}
	e.post("/rules", ruleForm("Other", "discard", [3]string{"release.title", "contains", "x"}))
	wantFieldError(t, e.page("POST", fmt.Sprintf("/rules/%d", id), ruleForm("Other", "discard", [3]string{"release.title", "contains", "x"}), 200).Body.String(), "name")
}

func TestRuleMissing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, rec := range []string{
		e.page("GET", "/rules/999999", nil, 404).Body.String(),
		e.page("POST", "/rules/999999", ruleForm("x", "discard", [3]string{"release.title", "contains", "x"}), 404).Body.String(),
	} {
		main := mainOf(t, rec)
		if !strings.Contains(main, "This rule does not exist (it may have been deleted).") ||
			!strings.Contains(main, `<a href="/rules">Back to Rules</a>`) || strings.Contains(main, "store:") {
			t.Errorf("missing rule page:\n%s", main)
		}
	}
}

// htmxPost sends a form to target as htmx does (HX-Request) and returns the answer.
func (e *env) htmxPost(target string, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

var arrowID = regexp.MustCompile(`<button id="([^"]+)"[^>]*name="dir"`)

// arrowIDs are the ids of the arrow buttons of a page; it fails on a button without an id or
// an id used twice.
func arrowIDs(t *testing.T, body string) []string {
	t.Helper()
	if n := strings.Count(body, `name="dir"`); n != len(arrowID.FindAllString(body, -1)) {
		t.Errorf("%d arrows, %d with an id:\n%s", n, len(arrowID.FindAllString(body, -1)), body)
	}
	var ids []string
	for _, m := range arrowID.FindAllStringSubmatch(body, -1) {
		if slices.Contains(ids, m[1]) || strings.Count(body, `id="`+m[1]+`"`) != 1 {
			t.Errorf("id %q is not unique in the page", m[1])
		}
		ids = append(ids, m[1])
	}
	return ids
}

// moveStatus checks an htmx answer to a move: the list only, the status line out of band.
func moveStatus(t *testing.T, rec *httptest.ResponseRecorder, say string) string {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, body)
	}
	if strings.Contains(body, "<html") || strings.Contains(body, `id="site-menu"`) || strings.Contains(body, "<nav") {
		t.Errorf("the answer is more than the list:\n%s", body)
	}
	if !regexp.MustCompile(`<p id="[a-z]+-say"[^>]* role="status" hx-swap-oob="innerHTML">` + regexp.QuoteMeta(say) + `</p>`).MatchString(body) {
		t.Errorf("no status line %q out of band:\n%s", say, body)
	}
	return body
}

// TestRuleMoveWithHTMX: an arrow posted by htmx gets the table body and the status line;
// without htmx the redirect goes to the rule's row. The arrows keep their ids across a move.
func TestRuleMoveWithHTMX(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, n := range []string{"C", "B", "A"} { // new rules go to the top: A, B, C
		e.post("/rules", ruleForm(n, "discard", [3]string{"release.title", "contains", n}))
	}
	rs, _ := e.st.ListRules(context.Background())
	a := rs[0].ID
	before := arrowIDs(t, e.page("GET", "/rules", nil, 200).Body.String())
	if len(before) != 6 || !slices.Contains(before, fmt.Sprintf("rule-%d-up", a)) || !slices.Contains(before, fmt.Sprintf("rule-%d-down", a)) {
		t.Fatalf("arrow ids %v", before)
	}

	body := moveStatus(t, e.htmxPost(fmt.Sprintf("/rules/%d/move", a), url.Values{"dir": {"down"}}), "Moved A to position 2 of 3.")
	if !strings.HasPrefix(strings.TrimSpace(body), `<tbody id="rules-list">`) {
		t.Errorf("the answer does not start with the table body:\n%s", body)
	}
	if got := ruleNames(t, e); !slices.Equal(got, []string{"B", "A", "C"}) {
		t.Errorf("order %v", got)
	}
	if i, j := strings.Index(body, ">B</a>"), strings.Index(body, ">A</a>"); i < 0 || j < i {
		t.Errorf("the answer is not in the new order:\n%s", body)
	}
	after := arrowIDs(t, e.page("GET", "/rules", nil, 200).Body.String())
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		t.Errorf("ids changed: %v, then %v", before, after)
	}
	// At the bottom the down arrow is disabled: the up arrow gets the focus.
	body = moveStatus(t, e.htmxPost(fmt.Sprintf("/rules/%d/move", a), url.Values{"dir": {"down"}}), "Moved A to position 3 of 3.")
	if !strings.Contains(body, fmt.Sprintf(`id="rule-%d-up" name="dir" value="up" type="submit" aria-label="Move A up" autofocus>`, a)) {
		t.Errorf("the other arrow has no autofocus:\n%s", body)
	}
	if strings.Count(body, "autofocus") != 1 {
		t.Errorf("autofocus on more than one arrow:\n%s", body)
	}

	if loc := e.post(fmt.Sprintf("/rules/%d/move", a), url.Values{"dir": {"up"}}); !strings.HasSuffix(loc, fmt.Sprintf("#rule-%d", a)) {
		t.Errorf("plain post redirects to %q", loc)
	}
	if page := e.page("GET", "/rules", nil, 200).Body.String(); !strings.Contains(page, fmt.Sprintf(`<tr id="rule-%d"`, a)) ||
		strings.Contains(page, "autofocus") {
		t.Errorf("the page lacks the anchor or has autofocus:\n%s", page)
	}
}

// TestGroupMoveWithHTMX: as TestRuleMoveWithHTMX for the group priority list.
func TestGroupMoveWithHTMX(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/groups/add", url.Values{"name": {"SubsPlease, Erai-raws, ASW"}})
	before := arrowIDs(t, e.page("GET", "/groups", nil, 200).Body.String())
	if len(before) != 6 || !slices.Contains(before, "group-erai_2draws-up") {
		t.Fatalf("arrow ids %v", before)
	}

	rec := e.htmxPost("/groups/move", url.Values{"series": {"0"}, "name": {"Erai-raws"}, "dir": {"up"}})
	body := moveStatus(t, rec, "Moved Erai-raws to position 1 of 3.")
	if !strings.HasPrefix(strings.TrimSpace(body), `<ol class="ranked" id="ranked"`) {
		t.Errorf("the answer does not start with the list:\n%s", body)
	}
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "SubsPlease", "ASW"}) {
		t.Errorf("order %v", got)
	}
	if i, j := strings.Index(body, `data-group="Erai-raws"`), strings.Index(body, `data-group="SubsPlease"`); i < 0 || j < i {
		t.Errorf("the answer is not in the new order:\n%s", body)
	}
	if !strings.Contains(body, `id="group-erai_2draws-down" type="submit" name="dir" value="down" aria-label="Move Erai-raws down" autofocus>`) {
		t.Errorf("at the top the down arrow has no autofocus:\n%s", body)
	}
	after := arrowIDs(t, e.page("GET", "/groups", nil, 200).Body.String())
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		t.Errorf("ids changed: %v, then %v", before, after)
	}

	if loc := e.post("/groups/move", url.Values{"series": {"0"}, "name": {"ASW"}, "dir": {"up"}}); !strings.HasSuffix(loc, "#group-asw") {
		t.Errorf("plain post redirects to %q", loc)
	}
	// A group gone in the meantime: the list as it is and why nothing moved.
	moveStatus(t, e.htmxPost("/groups/move", url.Values{"name": {"Gone"}, "dir": {"up"}}), "That group is not on the list any more.")
}
