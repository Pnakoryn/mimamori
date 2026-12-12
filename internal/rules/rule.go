// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Action is what a rule does with the candidates it matches.
type Action string

// Rule actions (Taiga's three, see the package documentation for their exact meaning).
const (
	ActionDiscard Action = "discard"
	ActionSelect  Action = "select"
	ActionPrefer  Action = "prefer"
)

// MatchMode says how a rule combines its conditions.
type MatchMode string

// Match modes.
const (
	MatchAll MatchMode = "all"
	MatchAny MatchMode = "any"
)

// Op is a condition operator.
type Op string

// Condition operators. String comparisons ignore case, except regex (use "(?i)").
const (
	OpEq          Op = "eq"
	OpNe          Op = "ne"
	OpGt          Op = "gt"
	OpGe          Op = "ge"
	OpLt          Op = "lt"
	OpLe          Op = "le"
	OpBegins      Op = "begins"
	OpEnds        Op = "ends"
	OpContains    Op = "contains"
	OpNotContains Op = "not_contains"
	OpRegex       Op = "regex"
)

var opsByKind = map[kind][]Op{
	kindString: {OpEq, OpNe, OpBegins, OpEnds, OpContains, OpNotContains, OpRegex},
	kindNumber: {OpEq, OpNe, OpGt, OpGe, OpLt, OpLe},
	kindBool:   {OpEq, OpNe},
}

var opSymbols = map[Op]string{
	OpEq: "=", OpNe: "≠", OpGt: ">", OpGe: "≥", OpLt: "<", OpLe: "≤",
	OpBegins: "begins with", OpEnds: "ends with", OpContains: "contains",
	OpNotContains: "does not contain", OpRegex: "matches",
}

// condition is a compiled store.RuleCondition.
type condition struct {
	name  string
	field field
	op    Op
	raw   string
	want  value // parsed comparison value (s lower-cased for string ops)
	re    *regexp.Regexp
}

func compileCondition(c store.RuleCondition) (condition, error) {
	f, ok := fields[c.Field]
	if !ok {
		return condition{}, fmt.Errorf("unknown field %q", c.Field)
	}
	op := Op(c.Op)
	if !slices.Contains(opsByKind[f.kind], op) {
		return condition{}, fmt.Errorf("operator %q does not apply to %s field %q", c.Op, f.kind, c.Field)
	}
	cond := condition{name: c.Field, field: f, op: op, raw: c.Value}
	switch f.kind {
	case kindString:
		if op == OpRegex {
			re, err := regexp.Compile(c.Value)
			if err != nil {
				return condition{}, fmt.Errorf("field %q: %w", c.Field, err)
			}
			cond.re = re
		}
		cond.want.s = strings.ToLower(c.Value)
	case kindNumber:
		var (
			n   float64
			err error
		)
		if f.size {
			n, err = parseSize(c.Value)
		} else {
			n, err = strconv.ParseFloat(strings.TrimSpace(c.Value), 64)
		}
		if err != nil {
			return condition{}, fmt.Errorf("field %q: bad number %q", c.Field, c.Value)
		}
		cond.want.n = n
	case kindBool:
		b, err := strconv.ParseBool(strings.TrimSpace(c.Value))
		if err != nil {
			return condition{}, fmt.Errorf("field %q: bad bool %q", c.Field, c.Value)
		}
		cond.want.b = b
	}
	return cond, nil
}

func (c *condition) eval(cand *Candidate) bool {
	got := c.field.get(cand)
	switch c.field.kind {
	case kindNumber:
		switch c.op {
		case OpEq:
			return got.n == c.want.n
		case OpNe:
			// An unknown value (NaN) matches no operator, "ne" included.
			return !math.IsNaN(got.n) && got.n != c.want.n
		case OpGt:
			return got.n > c.want.n
		case OpGe:
			return got.n >= c.want.n
		case OpLt:
			return got.n < c.want.n
		case OpLe:
			return got.n <= c.want.n
		default:
			// Text operators never match a number.
		}
	case kindBool:
		if c.op == OpEq {
			return got.b == c.want.b
		}
		return got.b != c.want.b
	default:
		if c.op == OpRegex {
			return c.re.MatchString(got.s)
		}
		s := strings.ToLower(got.s)
		switch c.op {
		case OpEq:
			return s == c.want.s
		case OpNe:
			return s != c.want.s
		case OpBegins:
			return strings.HasPrefix(s, c.want.s)
		case OpEnds:
			return strings.HasSuffix(s, c.want.s)
		case OpContains:
			return strings.Contains(s, c.want.s)
		case OpNotContains:
			return !strings.Contains(s, c.want.s)
		default:
			// Comparisons never match text.
		}
	}
	return false
}

// describe explains the condition against a candidate: "release.seeders 0 < 1".
func (c *condition) describe(cand *Candidate) string {
	got := c.field.get(cand)
	var g, w string
	switch c.field.kind {
	case kindNumber:
		if c.field.size {
			g, w = formatSize(got.n), formatSize(c.want.n)
		} else {
			g, w = strconv.FormatFloat(got.n, 'f', -1, 64), strconv.FormatFloat(c.want.n, 'f', -1, 64)
		}
	case kindBool:
		g, w = strconv.FormatBool(got.b), strconv.FormatBool(c.want.b)
	default:
		g, w = strconv.Quote(got.s), strconv.Quote(c.raw)
		if c.op == OpRegex {
			w = "/" + c.raw + "/"
		}
	}
	if c.field.kind == kindBool && c.op == OpEq {
		return fmt.Sprintf("%s %s", c.name, g)
	}
	return fmt.Sprintf("%s %s %s %s", c.name, g, opSymbols[c.op], w)
}

// Rule is a compiled, validated store.Rule.
type Rule struct {
	ID       int64
	Name     string
	Enabled  bool
	Priority int
	Action   Action
	Match    MatchMode
	Scope    []int64
	conds    []condition
}

// Compile validates a stored rule and prepares it for evaluation.
func Compile(sr store.Rule) (*Rule, error) {
	r := &Rule{
		ID: sr.ID, Name: sr.Name, Enabled: sr.Enabled, Priority: sr.Priority,
		Action: Action(sr.Action), Match: MatchMode(sr.Match), Scope: slices.Clone(sr.Scope),
	}
	if strings.TrimSpace(r.Name) == "" {
		return nil, fmt.Errorf("rules: rule %d has no name", sr.ID)
	}
	switch r.Action {
	case ActionDiscard, ActionSelect, ActionPrefer:
	default:
		return nil, fmt.Errorf("rules: rule %q: unknown action %q", r.Name, sr.Action)
	}
	switch r.Match {
	case MatchAll, MatchAny:
	case "":
		r.Match = MatchAll
	default:
		return nil, fmt.Errorf("rules: rule %q: unknown match %q", r.Name, sr.Match)
	}
	if len(sr.Conditions) == 0 {
		return nil, fmt.Errorf("rules: rule %q has no conditions", r.Name)
	}
	for i, c := range sr.Conditions {
		cc, err := compileCondition(c)
		if err != nil {
			return nil, fmt.Errorf("rules: rule %q condition %d: %w", r.Name, i+1, err)
		}
		r.conds = append(r.conds, cc)
	}
	slices.Sort(r.Scope)
	return r, nil
}

// Validate reports whether a stored rule compiles; use it before saving user edits.
func Validate(sr store.Rule) error {
	_, err := Compile(sr)
	return err
}

// inScope reports whether the rule applies to the candidate's series.
func (r *Rule) inScope(c *Candidate) bool {
	if len(r.Scope) == 0 {
		return true
	}
	_, ok := slices.BinarySearch(r.Scope, c.Match.SeriesID)
	return ok
}

// matches evaluates the rule's conditions and returns what decided it: every condition for
// "all", the matching ones for "any".
func (r *Rule) matches(c *Candidate) (bool, []string) {
	if r.Match == MatchAny {
		var why []string
		for i := range r.conds {
			if r.conds[i].eval(c) {
				why = append(why, r.conds[i].describe(c))
			}
		}
		return len(why) > 0, why
	}
	why := make([]string, 0, len(r.conds))
	for i := range r.conds {
		if !r.conds[i].eval(c) {
			return false, []string{r.conds[i].describe(c)}
		}
		why = append(why, r.conds[i].describe(c))
	}
	return true, why
}

// strong reports a prefer rule that is a requirement: scoped to specific series, it rejects
// the candidates that do not match even when none does (Taiga's rule).
func (r *Rule) strong() bool { return r.Action == ActionPrefer && len(r.Scope) > 0 }
