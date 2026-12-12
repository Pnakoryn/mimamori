// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The rules editor and the group priority editor. Both are read at the start of every run,
// so a change applies to the next one. Reordering is a form post per step (with htmx the answer
// is the list only); the
// drag-and-drop of static/reorder.js only adds a shortcut that posts the whole order.

// ruleStep is the distance between the priorities the editor hands out, so that a rule
// created through the API can still be slotted in between.
const ruleStep = 10

type ruleRow struct {
	store.Rule
	Series []string   // titles (or ids) of the scope
	When   []condText // the conditions in words
	First  bool
	Last   bool
}

type rulesPageData struct {
	Rows []ruleRow
	// The answer to an htmx move: Say fills the status line, Focus is the id of the arrow
	// that gets autofocus because the one pressed is disabled now (empty: htmx keeps the focus).
	Say, Focus string
}

func (s *Server) rulesPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.rulesData(r)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "rules", "Rules", "rules", d)
	return nil
}

func (s *Server) rulesData(r *http.Request) (rulesPageData, error) {
	rs, err := s.o.Store.ListRules(r.Context())
	if err != nil {
		return rulesPageData{}, err
	}
	titles, err := s.titles(r)
	if err != nil {
		return rulesPageData{}, err
	}
	d := rulesPageData{}
	for i, rl := range rs {
		row := ruleRow{Rule: rl, First: i == 0, Last: i == len(rs)-1}
		for _, id := range rl.Scope {
			row.Series = append(row.Series, titleOr(titles, id))
		}
		for _, c := range rl.Conditions {
			row.When = append(row.When, condWords(c))
		}
		d.Rows = append(d.Rows, row)
	}
	return d, nil
}

// moveSay is the status line of a move: where the item is now, and the id of the arrow to focus
// when the one pressed (dir) is disabled at the new place.
func moveSay(name string, at, n int, dir, idPrefix string) (say, focus string) {
	say = fmt.Sprintf("Moved %s to position %d of %d.", name, at+1, n)
	switch {
	case dir == "down" && at == n-1 && n > 1:
		focus = idPrefix + "-up"
	case dir != "down" && at == 0 && n > 1:
		focus = idPrefix + "-down"
	}
	return say, focus
}

// titles maps series IDs to display titles.
func (s *Server) titles(r *http.Request) (map[int64]string, error) {
	all, err := s.o.Store.ListSeries(r.Context())
	if err != nil {
		return nil, err
	}
	m := make(map[int64]string, len(all))
	for _, sr := range all {
		m[sr.ID] = storeTitle(sr)
	}
	return m, nil
}

func storeTitle(s store.Series) string {
	switch {
	case s.TitleRomaji != "":
		return s.TitleRomaji
	case s.TitleEnglish != "":
		return s.TitleEnglish
	case s.TitleNative != "":
		return s.TitleNative
	}
	return "Series " + strconv.FormatInt(s.ID, 10)
}

func titleOr(m map[int64]string, id int64) string {
	if t, ok := m[id]; ok {
		return t
	}
	return "Series " + strconv.FormatInt(id, 10)
}

// fieldLabels and opLabels are the words the rule editor and the rules list show for the
// matcher's field and test names. The stored rule and the REST API keep the names.
// TestRuleLabelsCoverTheMatcher fails when a field or test of the matcher has no words here.
var fieldLabels = map[string]string{
	"release.title":            "Release title",
	"release.source":           "Source site",
	"release.category":         "Category",
	"release.size":             "Size",
	"release.size_per_episode": "Size per episode",
	"release.seeders":          "Seeders",
	"release.leechers":         "Leechers",
	"release.downloads":        "Downloads",
	"release.trusted":          "Trusted uploader",
	"release.remake":           "Remake",

	"episode.title":      "Episode title",
	"episode.group":      "Release group",
	"episode.resolution": "Resolution",
	"episode.version":    "Version",
	"episode.number":     "Episode number",
	"episode.last":       "Last episode number",
	"episode.count":      "Number of episodes",
	"episode.batch":      "Batch",
	"episode.video":      "Video terms",
	"episode.audio":      "Audio",
	"episode.subs":       "Subtitles",
	"episode.codec":      "Codec",
	"episode.bit_depth":  "Bit depth",
	"episode.source":     "Video source",
	"episode.type":       "Episode type",
	"episode.extension":  "File extension",

	"match.identified": "Identified",
	"match.confidence": "Match confidence",
	"match.method":     "Match method",

	"series.id":            "Series ID",
	"series.title":         "Series title",
	"series.format":        "Format",
	"series.airing_status": "Airing status",
	"series.list_status":   "List status",
	"series.episodes":      "Episodes of the series",
	"series.progress":      "Episodes watched",

	"local.available":  "In the library",
	"local.group":      "Group in the library",
	"local.resolution": "Resolution in the library",
	"local.version":    "Version in the library",
}

var opLabels = map[string]string{
	string(rules.OpEq):          "is",
	string(rules.OpNe):          "is not",
	string(rules.OpGt):          "is more than",
	string(rules.OpGe):          "is at least",
	string(rules.OpLt):          "is less than",
	string(rules.OpLe):          "is at most",
	string(rules.OpBegins):      "starts with",
	string(rules.OpEnds):        "ends with",
	string(rules.OpContains):    "contains",
	string(rules.OpNotContains): "does not contain",
	string(rules.OpRegex):       "matches the pattern",
}

// fieldSubjects are the groups of the field select, by the prefix of a field name, in order.
var fieldSubjects = []struct{ Prefix, Label string }{
	{"release", "Release"}, {"episode", "Episode"}, {"series", "Series"}, {"match", "Match"}, {"local", "Library"},
}

// labelOr is the words of name in labels, else name itself (a stored rule naming a field
// the matcher no longer knows still shows).
func labelOr(labels map[string]string, name string) string {
	if l, ok := labels[name]; ok {
		return l
	}
	return name
}

// condText is a condition of the rules list: the field and test in words ("Size per episode
// is less than") and the value as typed ("50MiB").
type condText struct{ Words, Value string }

func condWords(c store.RuleCondition) condText {
	return condText{labelOr(fieldLabels, c.Field) + " " + labelOr(opLabels, c.Op), c.Value}
}

// choice is an option of a select: the submitted value and its words.
type choice struct{ Value, Label string }

// fieldChoice is an option of the field select. Ops are the tests that fit it (space
// separated names, for rule_edit.js), OpWords the same in words.
type fieldChoice struct {
	Value, Label, Ops, OpWords string
}

type fieldGroup struct {
	Label  string
	Fields []fieldChoice
}

// condRow is a condition row of the rule form.
// Ops are the tests that fit Field, all of them while no field is chosen.
type condRow struct {
	Field, Op, Value string
	Ops              []choice
	Groups           []fieldGroup
	// AllOps are the names of every test (space separated), OpLabels the words of every test
	// as JSON: rule_edit.js rebuilds the Test select from them when the field changes.
	AllOps, OpLabels string
}

type ruleFormData struct {
	ID      int64 // 0 for a new rule
	Name    string
	Action  string
	Match   string
	Enabled bool
	// Choices are the series a rule can apply to, Selected the ones it does.
	Choices  []seriesChoice
	Selected map[int64]bool
	// Conds are the rows of the rule's conditions and one spare empty row; Blank is the empty
	// row "Add a condition" copies.
	Conds   []condRow
	Blank   condRow
	Actions []string
	Matches []string
	Groups  []fieldGroup
	// Errs are the errors of a refused save by field name; the conditions share "conditions".
	Errs formErrs
}

// blankCondRow is an empty condition row with the matcher's fields and tests; its Ops are
// every test.
func blankCondRow() condRow {
	fieldOps := rules.FieldOps()
	var all []string
	for _, ops := range fieldOps {
		for _, o := range ops {
			if !slices.Contains(all, o) {
				all = append(all, o)
			}
		}
	}
	sort.Strings(all)
	words := func(ops []string) []choice {
		out := make([]choice, 0, len(ops))
		for _, o := range ops {
			out = append(out, choice{o, labelOr(opLabels, o)})
		}
		return out
	}
	row := condRow{AllOps: strings.Join(all, " "), Ops: words(all)}
	labels := map[string]string{}
	for _, o := range all {
		labels[o] = labelOr(opLabels, o)
	}
	js, _ := json.Marshal(labels) // a map of strings always marshals
	row.OpLabels = string(js)
	groups := make([]fieldGroup, len(fieldSubjects))
	other := fieldGroup{Label: "Other"}
	for _, f := range rules.Fields() {
		var ws []string
		for _, c := range words(fieldOps[f]) {
			ws = append(ws, c.Label)
		}
		fc := fieldChoice{f, labelOr(fieldLabels, f), strings.Join(fieldOps[f], " "), strings.Join(ws, ", ")}
		prefix, _, _ := strings.Cut(f, ".")
		i := slices.IndexFunc(fieldSubjects, func(s struct{ Prefix, Label string }) bool { return s.Prefix == prefix })
		if i < 0 {
			other.Fields = append(other.Fields, fc)
			continue
		}
		groups[i].Label = fieldSubjects[i].Label
		groups[i].Fields = append(groups[i].Fields, fc)
	}
	for _, g := range append(groups, other) {
		if len(g.Fields) == 0 {
			continue
		}
		slices.SortFunc(g.Fields, func(a, b fieldChoice) int { return strings.Compare(a.Label, b.Label) })
		row.Groups = append(row.Groups, g)
	}
	return row
}

func (s *Server) newRuleForm(r *http.Request, rl store.Rule) (ruleFormData, error) {
	blank := blankCondRow()
	d := ruleFormData{
		ID: rl.ID, Name: rl.Name, Action: rl.Action, Match: rl.Match, Enabled: rl.Enabled,
		Actions: []string{string(rules.ActionDiscard), string(rules.ActionSelect), string(rules.ActionPrefer)},
		Matches: []string{string(rules.MatchAll), string(rules.MatchAny)},
		Blank:   blank, Groups: blank.Groups,
	}
	fieldOps := rules.FieldOps()
	all, err := s.o.Store.ListSeries(r.Context())
	if err != nil {
		return d, err
	}
	d.Selected = map[int64]bool{}
	for _, id := range rl.Scope {
		d.Selected[id] = true
	}
	for _, sr := range all {
		d.Choices = append(d.Choices, seriesChoice{sr.ID, storeTitle(sr)})
	}
	slices.SortFunc(d.Choices, func(a, b seriesChoice) int {
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	for _, c := range rl.Conditions {
		row := blank
		row.Field, row.Op, row.Value = c.Field, c.Op, c.Value
		if ops, ok := fieldOps[c.Field]; ok {
			row.Ops = nil
			for _, o := range ops {
				row.Ops = append(row.Ops, choice{o, labelOr(opLabels, o)})
			}
		}
		if c.Op != "" && !slices.ContainsFunc(row.Ops, func(o choice) bool { return o.Value == c.Op }) {
			// an invalid pair shown again keeps what was chosen
			row.Ops = append(slices.Clone(row.Ops), choice{c.Op, labelOr(opLabels, c.Op)})
		}
		d.Conds = append(d.Conds, row)
	}
	d.Conds = append(d.Conds, blank) // the spare row: without scripts, "Add a condition" cannot add one
	return d, nil
}

func (s *Server) ruleNewPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.newRuleForm(r, store.Rule{Enabled: true, Action: string(rules.ActionDiscard), Match: string(rules.MatchAll)})
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "rule_edit", "New rule", "rules", d)
	return nil
}

func (s *Server) ruleEditPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	rl, err := s.o.Store.GetRule(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.ruleMissing(w, r)
		return nil
	}
	if err != nil {
		return err
	}
	d, err := s.newRuleForm(r, rl)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "rule_edit", rl.Name, "rules", d)
	return nil
}

// ruleMissing answers a rule ID that does not exist (any more).
func (s *Server) ruleMissing(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusNotFound, "error", http.StatusText(http.StatusNotFound), "rules", errorPage{
		Status: http.StatusNotFound, Message: "This rule does not exist (it may have been deleted).",
		Back: "/rules", BackLabel: "Back to Rules",
	})
}

// ruleFromForm reads a rule form of rule id (0 for a new one) and validates it with the
// engine's own compiler. The errors are by field; the engine's complaints are about the
// conditions. A name another rule has is refused.
func (s *Server) ruleFromForm(r *http.Request, id int64) (store.Rule, formErrs, error) {
	rl, errs := ruleFields(r)
	if rl.Name != "" {
		all, err := s.o.Store.ListRules(r.Context())
		if err != nil {
			return rl, nil, err
		}
		if slices.ContainsFunc(all, func(o store.Rule) bool { return o.ID != id && strings.EqualFold(o.Name, rl.Name) }) {
			errs.add("name", "Another rule is already called "+rl.Name+".")
		}
	}
	return rl, errs.finish(), nil
}

// ruleFields reads and checks the fields of a rule form; the caller finishes the errors.
func ruleFields(r *http.Request) (store.Rule, formErrs) {
	errs := formErrs{}
	rl := store.Rule{
		Name: strings.TrimSpace(r.PostFormValue("name")), Action: r.PostFormValue("action"),
		Match: r.PostFormValue("match"), Enabled: r.PostFormValue("enabled") != "",
		Scope: []int64{}, Conditions: []store.RuleCondition{},
	}
	if rl.Name == "" {
		errs.add("name", "the rule needs a name")
	}
	if !slices.Contains([]string{string(rules.ActionDiscard), string(rules.ActionSelect), string(rules.ActionPrefer)}, rl.Action) {
		errs.add("action", fmt.Sprintf("%q is not discard, select or prefer", rl.Action))
	}
	if !slices.Contains([]string{string(rules.MatchAll), string(rules.MatchAny)}, rl.Match) {
		errs.add("match", fmt.Sprintf("%q is not all or any", rl.Match))
	}
	for _, f := range strings.FieldsFunc(strings.Join(r.PostForm["scope"], ","), func(c rune) bool { return c == ',' || c == ' ' || c == ';' }) {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil || id <= 0 {
			errs.add("scope", fmt.Sprintf("%q is not a series ID", f))
			continue
		}
		if !slices.Contains(rl.Scope, id) {
			rl.Scope = append(rl.Scope, id)
		}
	}
	fields, ops, vals := r.PostForm["cond_field"], r.PostForm["cond_op"], r.PostForm["cond_value"]
	for i, f := range fields {
		var op, val string
		if i < len(ops) {
			op = ops[i]
		}
		if i < len(vals) {
			val = strings.TrimSpace(vals[i])
		}
		if f == "" && val == "" {
			continue // an unused row
		}
		rl.Conditions = append(rl.Conditions, store.RuleCondition{Field: f, Op: op, Value: val})
	}
	switch {
	case len(rl.Conditions) == 0:
		errs.add("conditions", "Add at least one condition.")
	case errs["name"] == "" && errs["action"] == "" && errs["match"] == "":
		if err := rules.Validate(rl); err != nil {
			errs.add("conditions", strings.TrimPrefix(err.Error(), "rules: "))
		}
	}
	return rl, errs
}

// ruleFormBack renders the rule form again with what was entered and the reason it was refused.
func (s *Server) ruleFormBack(w http.ResponseWriter, r *http.Request, id int64, errs formErrs) error {
	rl := store.Rule{ID: id, Name: r.PostFormValue("name"), Action: r.PostFormValue("action"), Match: r.PostFormValue("match"),
		Enabled: r.PostFormValue("enabled") != ""}
	for _, v := range r.PostForm["scope"] {
		if sid, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			rl.Scope = append(rl.Scope, sid)
		}
	}
	fields, ops, vals := r.PostForm["cond_field"], r.PostForm["cond_op"], r.PostForm["cond_value"]
	for i, f := range fields {
		c := store.RuleCondition{Field: f}
		if i < len(ops) {
			c.Op = ops[i]
		}
		if i < len(vals) {
			c.Value = vals[i]
		}
		if c.Field != "" || c.Value != "" {
			rl.Conditions = append(rl.Conditions, c)
		}
	}
	d, err := s.newRuleForm(r, rl)
	if err != nil {
		return err
	}
	d.Errs = errs
	title := "New rule"
	if id != 0 {
		title = rl.Name
	}
	s.render(w, r, http.StatusOK, "rule_edit", title, "rules", d)
	return nil
}

func (s *Server) formRuleCreate(w http.ResponseWriter, r *http.Request) error {
	rl, errs, err := s.ruleFromForm(r, 0)
	if err != nil {
		return err
	}
	if errs != nil {
		return s.ruleFormBack(w, r, 0, errs)
	}
	all, err := s.o.Store.ListRules(r.Context())
	if err != nil {
		return err
	}
	rl.Priority = ruleStep
	if len(all) > 0 {
		rl.Priority = all[0].Priority + ruleStep // new rules go to the top
	}
	if _, err := s.o.Store.CreateRule(r.Context(), rl); err != nil {
		return err
	}
	redirect(w, r, "/rules", "Rule created. It applies to the next run.", "")
	return nil
}

func (s *Server) formRuleUpdate(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	old, err := s.o.Store.GetRule(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.ruleMissing(w, r)
		return nil
	}
	if err != nil {
		return err
	}
	rl, errs, err := s.ruleFromForm(r, id)
	if err != nil {
		return err
	}
	if errs != nil {
		return s.ruleFormBack(w, r, id, errs)
	}
	rl.ID, rl.Priority = id, old.Priority
	if err := s.o.Store.UpdateRule(r.Context(), rl); err != nil {
		return err
	}
	redirect(w, r, "/rules", "Rule saved. It applies to the next run.", "")
	return nil
}

func (s *Server) formRuleEnable(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	rl, err := s.o.Store.GetRule(r.Context(), id)
	if err != nil {
		return err
	}
	rl.Enabled = r.PostFormValue("enabled") == "1"
	if err := rules.Validate(rl); err != nil {
		redirect(w, r, "/rules", "", fmt.Sprintf("Rule %q is invalid and stays as it was: %v", rl.Name, err))
		return nil
	}
	if err := s.o.Store.UpdateRule(r.Context(), rl); err != nil {
		return err
	}
	redirect(w, r, "/rules", "", "")
	return nil
}

// formRuleMove moves a rule one place up or down by renumbering the priorities.
func (s *Server) formRuleMove(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	all, err := s.o.Store.ListRules(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(rl store.Rule) bool { return rl.ID == id })
	if i < 0 {
		return store.ErrNotFound
	}
	dir := r.PostFormValue("dir")
	j := i - 1
	if dir == "down" {
		j = i + 1
	}
	if j >= 0 && j < len(all) {
		all[i], all[j] = all[j], all[i]
		n := len(all)
		for k, rl := range all {
			if p := (n - k) * ruleStep; rl.Priority != p {
				rl.Priority = p
				if err := s.o.Store.UpdateRule(ctx, rl); err != nil {
					return err
				}
			}
		}
	} else {
		j = i
	}
	anchor := "rule-" + strconv.FormatInt(id, 10)
	if r.Header.Get("HX-Request") == "" {
		redirect(w, r, "/rules#"+anchor, "", "")
		return nil
	}
	// htmx: the list only, and the status line out of band.
	d, err := s.rulesData(r)
	if err != nil {
		return err
	}
	d.Say, d.Focus = moveSay(all[j].Name, j, len(all), dir, anchor)
	s.renderBlock(w, r, http.StatusOK, "rules", "rulesmoved", "Rules", "rules", d)
	return nil
}

func (s *Server) formRuleDelete(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	if err := s.o.Store.DeleteRule(r.Context(), id); err != nil {
		return err
	}
	redirect(w, r, "/rules", "Rule deleted.", "")
	return nil
}

// --- group priority ---

type seriesChoice struct {
	ID    int64
	Title string
}

type groupsPageData struct {
	SeriesID    int64 // 0 = the global list
	SeriesTitle string
	Groups      []string
	// Overrides lists the series that have a list of their own.
	Overrides []seriesChoice
	// Choices are the series a list can be made for.
	Choices []seriesChoice
	// Language is the global language and format preference in words; it is edited on
	// Settings > Quality. SeriesOwnMedia: the series has preferences of its own.
	Language       string
	SeriesOwnMedia bool
	// Removed is the group just removed (?removed=), offered to be added back while it is
	// not on the list.
	Removed string
	// Say and Focus: the answer to an htmx move, as in rulesPageData.
	Say, Focus string
}

// groupSlug is a release group name as a part of an HTML id: letters and digits in lower case,
// every other byte as _ and its hex code, so that two names on a list (unique ignoring case)
// never share an id.
func groupSlug(name string) string {
	var b strings.Builder
	for _, c := range []byte(strings.ToLower(name)) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

// groupScope reads the series of a request: 0 or empty means the global list.
func (s *Server) groupScope(r *http.Request, value string) (int64, error) {
	if value == "" || value == "0" {
		return 0, nil
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id < 0 {
		return 0, badRequest("%q is not a series id", value)
	}
	if _, err := s.o.Store.GetSeries(r.Context(), id); err != nil {
		return 0, err
	}
	return id, nil
}

func groupsURL(series int64) string {
	if series == 0 {
		return "/groups"
	}
	return "/groups?series=" + strconv.FormatInt(series, 10)
}

// groupsBack is where a group list form returns to: the page it was posted from when it says so
// (the simple list of Settings > Quality), else the group priority page of the scope.
func groupsBack(r *http.Request, series int64, frag string) string {
	if back := postedBack(r, ""); back != "" && !strings.Contains(back, "#") {
		return back + frag
	}
	return groupsURL(series) + frag
}

func (s *Server) groupsOf(r *http.Request, series int64) ([]string, error) {
	gs, err := s.o.Store.ListGroupPriority(r.Context())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range gs { // ordered by scope, then rank
		if g.SeriesID == series {
			out = append(out, g.Group)
		}
	}
	return out, nil
}

func (s *Server) groupsPage(w http.ResponseWriter, r *http.Request) error {
	series, err := s.groupScope(r, r.URL.Query().Get("series"))
	if err != nil {
		return err
	}
	list, err := s.groupsOf(r, series)
	if err != nil {
		return err
	}
	all, err := s.o.Store.ListSeries(r.Context())
	if err != nil {
		return err
	}
	gs, err := s.o.Store.ListGroupPriority(r.Context())
	if err != nil {
		return err
	}
	has := map[int64]bool{}
	for _, g := range gs {
		if g.SeriesID != 0 {
			has[g.SeriesID] = true
		}
	}
	d := groupsPageData{SeriesID: series, Groups: list}
	if rm := r.URL.Query().Get("removed"); rm != "" && !slices.Contains(list, rm) {
		d.Removed = rm
	}
	mc, err := s.mediaConfig(r.Context())
	if err != nil {
		return err
	}
	d.Language = rules.DetectLanguage(&mc).Title()
	d.SeriesOwnMedia = series != 0 && !mc.Series[series].IsZero()
	for _, sr := range all {
		c := seriesChoice{sr.ID, storeTitle(sr)}
		if sr.ID == series {
			d.SeriesTitle = c.Title
		}
		if has[sr.ID] {
			d.Overrides = append(d.Overrides, c)
		}
		d.Choices = append(d.Choices, c)
	}
	byTitle := func(a, b seriesChoice) int {
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	}
	slices.SortFunc(d.Overrides, byTitle)
	slices.SortFunc(d.Choices, byTitle)
	title := "Group priority"
	s.render(w, r, http.StatusOK, "groups", title, "groups", d)
	return nil
}

func (s *Server) saveGroups(r *http.Request, series int64, list []string) error {
	ctx := r.Context()
	return s.o.Store.WithTx(ctx, func(tx *store.Tx) error { return tx.ReplaceGroupPriority(ctx, series, list) })
}

// groupForm reads the series and the current list for the post handlers.
func (s *Server) groupForm(r *http.Request) (int64, []string, error) {
	series, err := s.groupScope(r, r.PostFormValue("series"))
	if err != nil {
		return 0, nil, err
	}
	list, err := s.groupsOf(r, series)
	return series, list, err
}

func (s *Server) formGroupAdd(w http.ResponseWriter, r *http.Request) error {
	series, list, err := s.groupForm(r)
	if err != nil {
		return err
	}
	// Several names may be added at once, one per line or separated by commas.
	var added int
	for _, n := range strings.FieldsFunc(r.PostFormValue("name"), func(c rune) bool { return c == '\n' || c == ',' || c == '\r' }) {
		n = strings.TrimSpace(n)
		if n == "" || slices.ContainsFunc(list, func(g string) bool { return strings.EqualFold(g, n) }) {
			continue
		}
		list = append(list, n)
		added++
	}
	if added == 0 {
		redirect(w, r, groupsBack(r, series, ""), "", "Enter a group name that is not on the list yet.")
		return nil
	}
	if err := s.saveGroups(r, series, list); err != nil {
		return err
	}
	redirect(w, r, groupsBack(r, series, ""), "Added to the end of the list.", "")
	return nil
}

func (s *Server) formGroupRemove(w http.ResponseWriter, r *http.Request) error {
	series, list, err := s.groupForm(r)
	if err != nil {
		return err
	}
	name := r.PostFormValue("name")
	i := slices.Index(list, name)
	if i < 0 {
		redirect(w, r, groupsBack(r, series, ""), "", "That group is not on the list any more.")
		return nil
	}
	if err := s.saveGroups(r, series, slices.Delete(list, i, i+1)); err != nil {
		return err
	}
	// The group page offers to add it back (#removed); a page without that panel shows the
	// message at the top.
	u, err := url.Parse(groupsBack(r, series, ""))
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("removed", name)
	u.RawQuery, u.Fragment = q.Encode(), "removed"
	redirectAt(w, r, u.String(), "Removed "+name+". Adding it back puts it at the end of the list.", "")
	return nil
}

// formGroupMove moves one group a place up or down.
func (s *Server) formGroupMove(w http.ResponseWriter, r *http.Request) error {
	series, list, err := s.groupForm(r)
	if err != nil {
		return err
	}
	name := r.PostFormValue("name")
	htmx := r.Header.Get("HX-Request") != ""
	i := slices.Index(list, name)
	if i < 0 {
		if htmx { // the list as it is now, and why nothing moved
			s.renderBlock(w, r, http.StatusOK, "groups", "groupsmoved", "Group priority", "groups",
				groupsPageData{SeriesID: series, Groups: list, Say: "That group is not on the list any more."})
			return nil
		}
		redirect(w, r, groupsBack(r, series, ""), "", "That group is not on the list any more.")
		return nil
	}
	dir := r.PostFormValue("dir")
	j := i - 1
	if dir == "down" {
		j = i + 1
	}
	if j >= 0 && j < len(list) {
		list[i], list[j] = list[j], list[i]
		if err := s.saveGroups(r, series, list); err != nil {
			return err
		}
	} else {
		j = i
	}
	anchor := "group-" + groupSlug(name)
	if !htmx {
		redirect(w, r, groupsBack(r, series, "#"+anchor), "", "")
		return nil
	}
	d := groupsPageData{SeriesID: series, Groups: list}
	d.Say, d.Focus = moveSay(name, j, len(list), dir, anchor)
	s.renderBlock(w, r, http.StatusOK, "groups", "groupsmoved", "Group priority", "groups", d)
	return nil
}

// formGroupOrder stores a complete new order (the drag-and-drop shortcut). The posted names
// must be the ones on the list, so that a stale page cannot drop or resurrect a group.
func (s *Server) formGroupOrder(w http.ResponseWriter, r *http.Request) error {
	series, list, err := s.groupForm(r)
	if err != nil {
		return err
	}
	posted := r.PostForm["group"]
	a, b := slices.Clone(list), slices.Clone(posted)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		redirect(w, r, groupsBack(r, series, ""), "", "The list changed in the meantime; reordering was not saved.")
		return nil
	}
	if err := s.saveGroups(r, series, posted); err != nil {
		return err
	}
	redirect(w, r, groupsBack(r, series, "#list"), "Order saved.", "")
	return nil
}

// formGroupClear removes the list of one series, which then follows the global list.
func (s *Server) formGroupClear(w http.ResponseWriter, r *http.Request) error {
	series, _, err := s.groupForm(r)
	if err != nil {
		return err
	}
	if series == 0 {
		return badRequest("the global list is not removed, only emptied one group at a time")
	}
	if err := s.saveGroups(r, series, nil); err != nil {
		return err
	}
	redirect(w, r, "/groups", "The series follows the global list again.", "")
	return nil
}
