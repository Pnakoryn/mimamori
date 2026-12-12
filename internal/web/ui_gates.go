// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The download gates in the UI: the global configuration under /settings/gates, a series'
// own overrides on its page. The global form holds every value; what differs from the
// config file is stored (like the tuning overrides). The series form holds only what the
// series changes: a blank field follows the global configuration.

// gateRow describes one gate of a configuration for the pages.
type gateRow struct {
	Name        gates.Name
	Title       string
	Description string
	On          bool
	// Settings summarises the gate's values ("max 3", "14 days").
	Settings string
	// Own is set on a series page when the series overrides something of this gate.
	Own bool
}

// gateRows lists the gates in chain order, the run caps last.
func gateRows(cfg gates.Config, own gates.Patch) []gateRow {
	names := append(cfg.Chain(), gates.RunCaps)
	out := make([]gateRow, 0, len(names))
	for _, n := range names {
		_, overridden := own[string(n)]
		out = append(out, gateRow{Name: n, Title: gates.Title(n), Description: gates.Describe(n), On: cfg.Enabled(n),
			Settings: gateSettings(cfg, n), Own: overridden})
	}
	return out
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func gateSettings(c gates.Config, n gates.Name) string {
	switch n {
	case gates.Ledger:
		return "always on" // not configurable (docs/OPTIONS.md)
	case gates.ListStatus:
		labels := make([]string, len(c.ListStatus.Statuses))
		for i, st := range c.ListStatus.Statuses {
			labels[i] = listStatusLabel(st)
		}
		s := strings.Join(labels, ", ")
		if c.ListStatus.PlanningOnlyAiring {
			s += "; Planning only while airing"
		}
		return s
	case gates.Format:
		return fmt.Sprintf("specials %s, OVAs %s, movies %s", onOff(c.Format.Specials), onOff(c.Format.OVA), onOff(c.Format.Movies))
	case gates.ListProgress:
		if c.ListProgress.Offset > 0 {
			return fmt.Sprintf("keep %d watched", c.ListProgress.Offset)
		}
		return ""
	case gates.AirDate:
		return fmt.Sprintf("%d days", c.AirDate.Days)
	case gates.LookAhead:
		return fmt.Sprintf("max %d", c.LookAhead.Max)
	case gates.RunCaps:
		lim := func(n int) string {
			if n == 0 {
				return "no limit"
			}
			return strconv.Itoa(n)
		}
		return fmt.Sprintf("per run %s, per 24 h %s", lim(c.RunCaps.PerRun), lim(c.RunCaps.PerDay))
	}
	return ""
}

type gatesPageData struct {
	// Cfg are the values the form fields show: after a refused save, what was submitted.
	Cfg gates.Config
	// InForce is each stored gate by name: what applies to the next run.
	InForce    map[string]gateRow
	Overridden bool
	// The choices of the list fields.
	ListStatuses []listStatusChoice
	// Errs are the errors of a refused save by field name; Raw is what was typed in the
	// number fields then, so that a value that is not a number comes back as typed.
	Errs formErrs
	Raw  map[string]string
}

// gatesNumberFields are the number inputs of the global form.
var gatesNumberFields = []string{"list_progress.offset", "air_date.days", "look_ahead.max", "run_caps.per_run", "run_caps.per_day"}

// gatesFieldKeys maps the prefix of a gates.Config.Validate message to its form field.
var gatesFieldKeys = map[string]string{
	"gates.list_status.statuses": "list_status.statuses", "gates.list_progress.offset": "list_progress.offset",
	"gates.air_date.days": "air_date.days", "gates.look_ahead.max": "look_ahead.max",
	"gates.run_caps": "run_caps.per_run",
}

// listStatusChoices are the list statuses the gates know; the series form takes them as typed.
var listStatusChoices = []string{"CURRENT", "PLANNING", "PAUSED", "REPEATING", "COMPLETED", "DROPPED"}

// listStatusChoice is a status checkbox: the stored status, the form value (lower case, the
// owner never sees a status code) and its label.
type listStatusChoice struct{ Code, Value, Label string }

func listStatusBoxes() []listStatusChoice {
	out := make([]listStatusChoice, len(listStatusChoices))
	for i, s := range listStatusChoices {
		out[i] = listStatusChoice{s, strings.ToLower(s), listStatusLabel(s)}
	}
	return out
}

// newGatesPage shows the stored configuration cfg, in force and in the form.
func newGatesPage(cfg gates.Config, own gates.Patch) gatesPageData {
	inForce := map[string]gateRow{}
	for _, g := range gateRows(cfg, nil) {
		inForce[string(g.Name)] = g
	}
	return gatesPageData{Cfg: cfg, InForce: inForce, Overridden: len(own) > 0, ListStatuses: listStatusBoxes()}
}

func (s *Server) gatesPage(w http.ResponseWriter, r *http.Request) error {
	cfg, own, err := s.globalGates(r.Context())
	if err != nil {
		return err
	}
	d := newGatesPage(cfg, own)
	s.render(w, r, http.StatusOK, "gates", "Gates", "settings", d)
	return nil
}

// formGates saves the global gates form: the values that differ from the config file are
// stored. Nothing is saved unless all of it is valid.
func (s *Server) formGates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	file := s.effective(ctx).Gates
	cfg, errs := parseGatesForm(r)
	stored, own, err := s.globalGates(ctx)
	if err != nil {
		return err
	}
	if _, sent := r.PostForm["run_caps.per_day"]; !sent {
		// The daily limit is edited on What to download; the gates page does not send
		// it, so keep the stored value rather than one rendered into a stale page.
		cfg.RunCaps.PerDay = stored.RunCaps.PerDay
	}
	if len(errs) > 0 {
		// What is in force stays the stored configuration; only the fields show what was sent.
		d := newGatesPage(stored, own)
		d.Cfg = cfg
		d.Errs = errs.finish()
		d.Raw = map[string]string{}
		for _, f := range gatesNumberFields {
			d.Raw[f] = strings.TrimSpace(r.PostFormValue(f))
		}
		s.render(w, r, http.StatusOK, "gates", "Gates", "settings", d)
		return nil
	}
	if err := s.saveGlobalGates(ctx, gates.Diff(file, cfg)); err != nil {
		return err
	}
	redirect(w, r, "/settings/gates", "Download gates saved. They apply to the next run.", "")
	return nil
}

func (s *Server) formGatesReset(w http.ResponseWriter, r *http.Request) error {
	if err := s.saveGlobalGates(r.Context(), nil); err != nil {
		return err
	}
	redirect(w, r, "/settings/gates", "Gates are back to their defaults.", "")
	return nil
}

// splitCommaList splits "a, b" into its non-empty items.
func splitCommaList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseGatesForm reads the global form into a complete configuration.
func parseGatesForm(r *http.Request) (gates.Config, formErrs) {
	errs := formErrs{}
	on := func(name string) bool { return r.PostFormValue(name) != "" }
	num := func(name string, dst *int) {
		v := strings.TrimSpace(r.PostFormValue(name))
		n, err := strconv.Atoi(v)
		if err != nil {
			errs.add(name, fmt.Sprintf("%q is not a whole number", v))
			return
		}
		*dst = n
	}
	var c gates.Config
	c.ListStatus.Enabled = on("list_status.enabled")
	c.ListStatus.Statuses = []string{}
	for _, s := range r.PostForm["list_status.statuses"] {
		c.ListStatus.Statuses = append(c.ListStatus.Statuses, strings.ToUpper(s))
	}
	c.ListStatus.PlanningOnlyAiring = on("list_status.planning_only_airing")
	c.Format.Enabled = on("format.enabled")
	c.Format.Specials, c.Format.OVA, c.Format.Movies = on("format.specials"), on("format.ova"), on("format.movies")
	c.ListProgress.Enabled = on("list_progress.enabled")
	num("list_progress.offset", &c.ListProgress.Offset)
	c.AirDate.Enabled = on("air_date.enabled")
	num("air_date.days", &c.AirDate.Days)
	c.LookAhead.Enabled = on("look_ahead.enabled")
	num("look_ahead.max", &c.LookAhead.Max)
	c.RunCaps.Enabled = on("run_caps.enabled")
	num("run_caps.per_run", &c.RunCaps.PerRun)
	if _, sent := r.PostForm["run_caps.per_day"]; sent {
		num("run_caps.per_day", &c.RunCaps.PerDay)
	}
	// Check the values in the same pass, so that every wrong field is marked at once; a field
	// that is not a number already has its error.
	if err := c.Validate(); err != nil {
		var lines []string
		for _, l := range strings.Split(err.Error(), "\n") {
			key, _, _ := strings.Cut(strings.TrimSpace(l), ": ")
			if f, known := gatesFieldKeys[key]; !known || errs[f] == "" {
				lines = append(lines, l)
			}
		}
		errs.splitErrors(lines, gatesFieldKeys)
	}
	return c, errs
}

// --- a series' own gates ---

// seriesGatesForm is the series form's current values: "gate.field" to the overridden value
// as the form shows it ("on", "off", "3", "CURRENT, PAUSED"); missing = follows the global.
func seriesGatesForm(p gates.Patch) map[string]string {
	out := map[string]string{}
	str := func(v any) string {
		switch x := v.(type) {
		case bool:
			return onOff(x)
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		case int:
			return strconv.Itoa(x)
		case []any:
			parts := make([]string, len(x))
			for i, e := range x {
				parts[i] = fmt.Sprint(e)
			}
			if len(parts) == 0 {
				return "none"
			}
			return strings.Join(parts, ", ")
		case []string:
			if len(x) == 0 {
				return "none"
			}
			return strings.Join(x, ", ")
		}
		return fmt.Sprint(v)
	}
	for k, v := range p {
		if m, ok := v.(map[string]any); ok {
			for f, fv := range m {
				out[k+"."+f] = str(fv)
			}
			continue
		}
		out[k] = str(v)
	}
	return out
}

// parseSeriesGatesForm builds a series' overrides from its form: a blank field follows the
// global configuration; "none" is an empty list.
func parseSeriesGatesForm(r *http.Request) (gates.Patch, []string) {
	var errs []string
	p := gates.Patch{}
	set := func(gate, field string, v any) {
		m, _ := p[gate].(map[string]any)
		if m == nil {
			m = map[string]any{}
			p[gate] = m
		}
		m[field] = v
	}
	val := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	tri := func(gate, field string) {
		switch v := val(gate + "." + field); v {
		case "":
		case "on":
			set(gate, field, true)
		case "off":
			set(gate, field, false)
		default:
			errs = append(errs, fmt.Sprintf("%s.%s: %q is not on or off", gate, field, v))
		}
	}
	num := func(gate, field string) {
		v := val(gate + "." + field)
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s.%s: %q is not a whole number", gate, field, v))
			return
		}
		set(gate, field, n)
	}
	list := func(gate, field string, upper bool) {
		v := val(gate + "." + field)
		switch {
		case v == "":
			return
		case strings.EqualFold(v, "none"):
			set(gate, field, []string{})
			return
		}
		items := splitCommaList(v)
		if upper {
			for i := range items {
				items[i] = strings.ToUpper(items[i])
			}
		}
		set(gate, field, items)
	}
	for _, n := range gates.DefaultOrder {
		if n != gates.Ledger { // always on
			tri(string(n), "enabled")
		}
	}
	list("list_status", "statuses", true)
	tri("list_status", "planning_only_airing")
	tri("format", "specials")
	tri("format", "ova")
	tri("format", "movies")
	num("list_progress", "offset")
	num("air_date", "days")
	num("look_ahead", "max")
	if len(p) == 0 {
		return nil, errs
	}
	return p, errs
}

func (s *Server) formSeriesGates(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	if r.PostFormValue("choice") != "" {
		return s.formSeriesDownload(w, r, id)
	}
	back := seriesBackOf(r, id, "details", "gates")
	ctx := r.Context()
	var p gates.Patch
	if r.PostFormValue("action") != "clear" {
		var errs []string
		p, errs = parseSeriesGatesForm(r)
		if len(errs) > 0 {
			redirect(w, r, back, "", "Not saved: "+strings.Join(errs, "; "))
			return nil
		}
	}
	if err := s.saveSeriesGates(ctx, id, p); err != nil {
		var he *route.HTTPError
		if !errors.As(err, &he) {
			return err
		}
		redirect(w, r, back, "", "Not saved: "+he.Msg)
		return nil
	}
	msg := "The series' download gates are saved."
	if p == nil {
		msg = "The series follows the global download gates."
	}
	redirect(w, r, back, msg, "")
	return nil
}
