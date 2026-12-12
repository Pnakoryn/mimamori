// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/planner"
)

// checksView is a doctor report as the Connections page, the wizard and the Doctor page show
// it (template "checks"): the hints of the failed and warned checks as sentences first, then
// in a closed block every check that ran with its raw detail and, once, the ones not run.
type checksView struct {
	Failed bool
	// NoTest: every result is a skip, so nothing was tested (an adapter without a test).
	NoTest bool
	// Pass is the sentence shown when nothing failed.
	Pass         string
	Fails, Warns []checkLine
	// Rows are the checks that ran, failures first.
	Rows []doctor.Result
	// NotRun are the names of the skipped checks, NotRunWhy their distinct reasons.
	NotRun, NotRunWhy []string
}

// checkLine is one sentence of a checksView; Link, when set, opens the page the hint names.
type checkLine struct {
	Text, Link string
	// Label is the link's text: it names the target page.
	Label string
}

// linkLabel is the text of a link to path, naming the page it opens.
func linkLabel(path string) string {
	switch p, _, _ := strings.Cut(path, "#"); {
	case p == "":
		return ""
	case p == "/plan":
		return "Open Plan"
	case p == "/doctor":
		return "Open the doctor"
	case p != overviewPath && settingsTabTitle(p) != "":
		return "Open " + settingsTabTitle(p)
	case strings.HasPrefix(p, "/settings"):
		return "Open Settings"
	}
	return "Open the page"
}

// checksOf builds the view of results. A line links to the result's Link; without one and
// with links, a line whose hint names a form or a Settings page links to Overview (the
// Doctor page; the others are those pages).
func checksOf(results []doctor.Result, pass string, links bool) checksView {
	v := checksView{Pass: pass, NoTest: notTested(results)}
	seen := map[string]bool{}
	for _, r := range results {
		switch r.Status {
		case doctor.Skip:
			v.NotRun = append(v.NotRun, r.Name)
			if r.Detail != "" && !slices.Contains(v.NotRunWhy, r.Detail) {
				v.NotRunWhy = append(v.NotRunWhy, r.Detail)
			}
			continue
		case doctor.Fail, doctor.Warn:
			text := r.Hint
			if text == "" {
				text = "The test failed."
				if r.Status == doctor.Warn {
					text = r.Name + ": " + r.Detail
				}
			}
			if !seen[text] {
				seen[text] = true
				l := checkLine{Text: text, Link: r.Link}
				if l.Link == "" && links && (strings.Contains(r.Hint, " form") || strings.Contains(r.Hint, "Settings")) {
					l.Link = overviewPath
				}
				l.Label = linkLabel(l.Link)
				if r.Status == doctor.Fail {
					v.Fails = append(v.Fails, l)
				} else {
					v.Warns = append(v.Warns, l)
				}
			}
			v.Failed = v.Failed || r.Status == doctor.Fail
		case doctor.Pass:
		}
		v.Rows = append(v.Rows, r)
	}
	rank := func(st doctor.Status) int {
		switch st {
		case doctor.Fail:
			return 0
		case doctor.Warn:
			return 1
		case doctor.Pass, doctor.Skip:
		}
		return 2
	}
	slices.SortStableFunc(v.Rows, func(a, b doctor.Result) int { return rank(a.Status) - rank(b.Status) })
	return v
}

// sourceFailure is the alert for the sources that failed during a search or a preview
// (template "srcfail"): one sentence, and the raw errors for the closed block.
type sourceFailure struct {
	Tone, Sentence string
	Errors         []string
}

// searchFailure is the alert of a manual search whose sources failed; nil when none did.
func searchFailure(qs []planner.QueryLog, errs []string) *sourceFailure {
	names, searched := failedSources(qs)
	if names == "" {
		if len(errs) == 0 {
			return nil
		}
		names = "A source"
	}
	rest := "Nothing was searched."
	if searched {
		rest = "The other sources were searched."
	}
	return &sourceFailure{Tone: "bad", Sentence: names + " did not answer. " + rest, Errors: errs}
}

// planFailure is the alert of a preview whose sources failed; nil when none did.
func planFailure(p *planner.Plan) *sourceFailure {
	names, _ := failedSources(p.Queries)
	if names == "" {
		if len(p.Errors) == 0 {
			return nil
		}
		names = "A source"
	}
	return &sourceFailure{Tone: "warn", Sentence: names + " did not answer. The preview is built from what was found before.",
		Errors: p.Errors}
}

// failedSources names the sources that failed in the request log ("" when none did), and
// reports whether a request succeeded.
func failedSources(qs []planner.QueryLog) (string, bool) {
	var names []string
	searched := false
	reg := adapters.Builtin().Sources
	for _, q := range qs {
		if q.Err == "" {
			searched = true
			continue
		}
		name := q.Source
		if a, ok := reg.Lookup(name); ok {
			name = a.DisplayName
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "", searched
	}
	n := strings.Join(names, ", ")
	if i := strings.LastIndex(n, ", "); i >= 0 {
		n = n[:i] + " and " + n[i+2:]
	}
	return n, searched
}
