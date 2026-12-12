// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/source/torznab"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Settings > Release sources: nyaa, SubsPlease, AnimeTosho and the Torznab
// instances. nyaa is the `nyaa` settings and planner.category; SubsPlease and the Torznab
// instances are the `sources` setting, AnimeTosho the `animetosho` settings, all stored through
// internal/settings; an API key goes through the credentials path (setSecret). One Save per
// panel, which also runs the source's connection test. nyaa is the primary source and has no
// switch: the planner needs it. The order of the [[sources]] tables (SubsPlease, Torznab) is
// their position.

const sourcesPath = connectionsPath + "/sources/"

const sourcesTitle = "Release sources"

// srcRow is one Torznab instance on the card.
type srcRow struct {
	Name, URL, Categories string
	Position              int
}

// sourcesCard is what the sources forms render: the state and the outcome of the last Save.
type sourcesCard struct {
	CSRF          string
	Nyaa          nyaaForm
	SubsPlease    bool
	SubsPleasePos int
	AnimeTosho    bool // as stored: the badge
	// ATChecked is the checkbox: the stored state, or what a refused save sent.
	ATChecked bool
	// ATBaseURL and ATMinInterval are AnimeTosho's address and pause, as stored or as sent by
	// a refused save.
	ATBaseURL, ATMinInterval string
	// Unmatched are the titles of SubsPlease's schedule the last bind could not match.
	Unmatched []string
	Torznab   []srcRow
	New       srcRow
	// Target says which form the outcome belongs to: "nyaa", "subsplease", "animetosho",
	// "torznab:<name>" or "torznab:" for the add form.
	Target   string
	Msg, Err string
	Test     *doctor.GroupReport
	// Errs are the errors of a refused save by field name, for the form Target names.
	Errs formErrs
}

// nyaaForm is the nyaa panel as text: nyaa.base_url, nyaa.min_interval, nyaa.filter and
// planner.category.
type nyaaForm struct {
	BaseURL, MinInterval, Filter, Category string
}

// nyaaFilters are the choices of nyaa.filter, in the owner's words.
var nyaaFilters = []struct{ Value, Label string }{
	{"0", "All releases"}, {"1", "No remakes"}, {"2", "Trusted uploaders only"},
}

// Filters are the options of the nyaa filter select.
func (sourcesCard) Filters() []struct{ Value, Label string } { return nyaaFilters }

// ErrsFor returns the field errors of the form target names, nil for every other form.
func (c sourcesCard) ErrsFor(target string) formErrs {
	if c.Target == target {
		return c.Errs
	}
	return nil
}

// srcStr, srcPos and srcCategories read a stored [[sources]] table.
func srcStr(t map[string]any, k string) string { s, _ := t[k].(string); return s }

func srcName(t map[string]any) string {
	if n := srcStr(t, "name"); n != "" {
		return n
	}
	return srcStr(t, "type")
}

func srcCategories(t map[string]any) string {
	l, _ := t["categories"].([]any)
	parts := make([]string, 0, len(l))
	for _, c := range l {
		parts = append(parts, fmt.Sprint(c))
	}
	return strings.Join(parts, ", ")
}

// srcIndex is the position of the table of typ (and name, when not empty), or -1.
func srcIndex(list []map[string]any, typ, name string) int {
	return slices.IndexFunc(list, func(t map[string]any) bool {
		return srcStr(t, "type") == typ && (name == "" || srcName(t) == name)
	})
}

// sourcesView builds the card from the effective settings. With no [[sources]] at all,
// SubsPlease is on (the default airing source, asked first).
func sourcesView(eff *config.Config, csrf string) sourcesCard {
	c := sourcesCard{CSRF: csrf, AnimeTosho: eff.AnimeTosho.Enabled, ATChecked: eff.AnimeTosho.Enabled,
		Nyaa: nyaaForm{BaseURL: eff.Nyaa.BaseURL, MinInterval: eff.FormatSettingHuman("nyaa.min_interval"),
			Filter: eff.FormatSettingHuman("nyaa.filter"), Category: eff.Planner.Category},
		ATBaseURL: eff.AnimeTosho.BaseURL, ATMinInterval: eff.FormatSettingHuman("animetosho.min_interval")}
	if len(eff.Sources) == 0 {
		c.SubsPlease, c.SubsPleasePos = true, 1
	}
	for i, t := range eff.Sources {
		switch srcStr(t, "type") {
		case subsplease.Type:
			on, has := t["enabled"].(bool)
			c.SubsPlease, c.SubsPleasePos = !has || on, i+1
		case torznab.Type:
			c.Torznab = append(c.Torznab, srcRow{Name: srcName(t), URL: srcStr(t, "url"), Categories: srcCategories(t), Position: i + 1})
		}
	}
	return c
}

// materialize copies the tables; an empty list becomes the SubsPlease default it stands for,
// so a change never switches the implicit default off.
func materialize(cur []map[string]any) []map[string]any {
	if len(cur) == 0 {
		return []map[string]any{{"type": subsplease.Type}}
	}
	out := make([]map[string]any, len(cur))
	for i, t := range cur {
		out[i] = maps.Clone(t)
	}
	return out
}

// moveTo puts the table at index i at the 1-based position pos (clamped); 0 keeps it.
func moveTo(list []map[string]any, i, pos int) []map[string]any {
	if pos <= 0 {
		return list
	}
	t := list[i]
	list = slices.Delete(list, i, i+1)
	return slices.Insert(list, min(pos-1, len(list)), t)
}

func parseCategories(s string) ([]int, error) {
	var out []int
	for f := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 {
			return nil, badRequest("categories: Use category numbers such as 5070, 5000.")
		}
		out = append(out, n)
	}
	return out, nil
}

// storeSources validates the new list of tables like the service does at start, then stores it.
func (s *Server) storeSources(ctx context.Context, list []map[string]any) error {
	tmp := *s.effective(ctx)
	tmp.Sources = list
	if _, err := adapters.ConfiguredSources(&tmp, s.reg().Sources); err != nil {
		return badRequest("%v", err)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{"sources": raw}); err != nil {
		return badRequest("%v", err)
	}
	return nil
}

// sourceTest runs the connection test of the source instance of the group, when it is built.
func (s *Server) sourceTest(ctx context.Context, name string) *doctor.GroupReport {
	group := "sources." + name
	inst, ok := s.groupInstance(ctx, group)
	if !ok {
		return nil
	}
	rep := s.checkInstance(ctx, inst)
	s.noteTest(group, rep)
	return &doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results}
}

func savedMsg() string {
	if config.SettingNeedsRestart("sources") {
		return "Saved. The change applies after a restart."
	}
	return "Saved."
}

// formSourcesSubsPlease saves the SubsPlease card: on or off, and its position.
func (s *Server) formSourcesSubsPlease(w http.ResponseWriter, r *http.Request) error {
	_ = r.ParseForm()
	on := r.PostForm.Has("enabled")
	pos, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("position")))
	msg, err := s.saveSubsPlease(r.Context(), on, pos)
	if err == nil {
		redirectAt(w, r, sourcesPagePath+"#c-sources-subsplease", msg, "")
		return nil
	}
	return s.finishSources(w, r, "subsplease", msg, err, nil, nil)
}

func (s *Server) saveSubsPlease(ctx context.Context, on bool, pos int) (string, error) {
	list := materialize(s.effective(ctx).Sources)
	i := srcIndex(list, subsplease.Type, "")
	if i < 0 {
		list = append(list, map[string]any{"type": subsplease.Type})
		i = len(list) - 1
	}
	if on {
		delete(list[i], "enabled")
	} else {
		list[i]["enabled"] = false
	}
	if err := s.storeSources(ctx, moveTo(list, i, pos)); err != nil {
		return "", err
	}
	s.log.Info("source settings changed", "source", subsplease.Type, "by", route.Actor(ctx))
	return savedMsg(), nil
}

// restartMsg is the message of a saved source panel: every source setting is read at start.
const restartMsg = "Saved. The change applies after a restart."

// Messages of the nyaa and AnimeTosho fields; the setting's own message names the key.
const (
	msgInterval = "Use a duration such as 3s, 0 or more."
	msgFilter   = "Choose one of the filters listed."
	msgCategory = `A nyaa category looks like 1_2.`
)

// formSourcesNyaa saves the nyaa panel through saveCard and runs the doctor's nyaa check with
// the saved values. A refused save shows the page again with what was sent.
func (s *Server) formSourcesNyaa(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	ctx := r.Context()
	f := nyaaForm{BaseURL: strings.TrimSpace(r.PostFormValue("base_url")), MinInterval: strings.TrimSpace(r.PostFormValue("min_interval")),
		Filter: r.PostFormValue("filter"), Category: strings.TrimSpace(r.PostFormValue("category"))}
	errs := s.saveCard(ctx, map[string]string{
		"nyaa.base_url": f.BaseURL, "nyaa.min_interval": f.MinInterval, "nyaa.filter": f.Filter, "planner.category": f.Category,
	}, map[string]string{"nyaa.base_url": "base_url", "nyaa.min_interval": "min_interval", "nyaa.filter": "filter", "planner.category": "category"},
		map[string]string{"base_url": "An address looks like https://nyaa.si.", "min_interval": msgInterval, "filter": msgFilter, "category": msgCategory})
	if errs != nil {
		return s.refusedSources(w, r, "nyaa", errs, func(c *sourcesCard) { c.Nyaa = f })
	}
	s.log.Info("source settings changed", "source", nyaa.Type, "by", route.Actor(ctx))
	return s.finishSources(w, r, "nyaa", restartMsg, nil, s.nyaaTest(ctx), nil)
}

// nyaaTest runs the doctor's nyaa check with the stored settings.
func (s *Server) nyaaTest(ctx context.Context) *doctor.GroupReport {
	rep := doctor.Run(ctx, doctor.Options{Config: s.o.Config, Store: s.o.Store, Secrets: s.o.Secrets, HTTP: s.o.HTTP,
		Only: []string{doctor.CheckNyaa}})
	return &doctor.GroupReport{Group: "sources." + nyaa.Type, Failed: rep.Failed(), Results: rep.Results}
}

// formSourcesAnimeTosho saves the AnimeTosho panel (the fallback source): on or off, and the
// address and pause the form sends; it tests the source when on.
func (s *Server) formSourcesAnimeTosho(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	ctx := r.Context()
	on := r.PostForm.Has("enabled")
	texts := map[string]string{"animetosho.enabled": boolText(on)}
	base, interval := strings.TrimSpace(r.PostFormValue("base_url")), strings.TrimSpace(r.PostFormValue("min_interval"))
	if r.PostForm.Has("base_url") {
		texts["animetosho.base_url"] = base
	}
	if r.PostForm.Has("min_interval") {
		texts["animetosho.min_interval"] = interval
	}
	errs := s.saveCard(ctx, texts, map[string]string{"animetosho.base_url": "base_url", "animetosho.min_interval": "min_interval"},
		map[string]string{"base_url": "An address looks like https://animetosho.org.", "min_interval": msgInterval})
	if errs != nil {
		return s.refusedSources(w, r, "animetosho", errs, func(c *sourcesCard) {
			c.ATChecked, c.ATBaseURL, c.ATMinInterval = on, base, interval
		})
	}
	s.log.Info("source settings changed", "source", animetosho.Type, "by", route.Actor(ctx))
	var tb *doctor.GroupReport
	if on {
		tb = s.sourceTest(ctx, animetosho.Type)
	}
	return s.finishSources(w, r, "animetosho", restartMsg, nil, tb, nil)
}

// refusedSources shows the page again after a refused save of the nyaa or AnimeTosho panel:
// fill puts back what was sent, errs marks the wrong fields.
func (s *Server) refusedSources(w http.ResponseWriter, r *http.Request, target string, errs formErrs, fill func(*sourcesCard)) error {
	d, err := s.sourcesData(r, nil)
	if err != nil {
		return err
	}
	d.Sources.Target, d.Sources.Errs = target, errs
	fill(&d.Sources)
	s.render(w, r, http.StatusOK, "sources", sourcesTitle, "sources", d)
	return nil
}

// sourcesData is the Release sources page: the source cards and add entries (connectionParts),
// the frozen ones in their collapsed section, and the forms of the sources.
type sourcesData struct {
	Sections []connSection
	Add      []addGroup
	NoStore  bool
	Sources  sourcesCard
}

// Cards are the cards of the source instances outside the collapsed section.
func (d sourcesData) Cards() []connCard {
	var out []connCard
	for _, sec := range d.Sections {
		if !sec.Collapsed {
			out = append(out, sec.Cards...)
		}
	}
	return out
}

func (s *Server) sourcesData(r *http.Request, test *doctor.GroupReport) (sourcesData, error) {
	secs, add, err := s.connectionParts(r, test, sourcesPagePath)
	if err != nil {
		return sourcesData{}, err
	}
	csrf := ""
	if p := route.PrincipalOf(r); p != nil {
		csrf = p.CSRF
	}
	d := sourcesData{Sections: secs, Add: add, NoStore: s.o.Secrets == nil, Sources: sourcesView(s.effective(r.Context()), csrf)}
	// The built-in sources have a panel of their own with the card's id: their cards are left
	// out, and a test result of one goes to its panel.
	for i := range d.Sections {
		d.Sections[i].Cards = slices.DeleteFunc(slices.Clone(d.Sections[i].Cards), func(c connCard) bool {
			if !slices.Contains(builtinSourceNames, c.Instance) {
				return false
			}
			if c.Test != nil {
				d.Sources.Target, d.Sources.Test = c.Instance, c.Test
			}
			return true
		})
	}
	if d.Sources.Unmatched, err = orchestrator.ScheduleUnmatched(r.Context(), s.o.Store); err != nil {
		return sourcesData{}, err
	}
	return d, nil
}

func (s *Server) sourcesPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.sourcesData(r, nil)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "sources", sourcesTitle, "sources", d)
	return nil
}

// formSourcesTorznab adds, edits or (with remove) removes a Torznab instance. The name of an
// instance is fixed once added: its API key is stored under it.
func (s *Server) formSourcesTorznab(w http.ResponseWriter, r *http.Request) error {
	_ = r.ParseForm()
	orig := strings.TrimSpace(r.PostFormValue("orig"))
	row := srcRow{Name: strings.TrimSpace(r.PostFormValue("name")), URL: strings.TrimSpace(r.PostFormValue("url")),
		Categories: strings.TrimSpace(r.PostFormValue("categories"))}
	row.Position, _ = strconv.Atoi(strings.TrimSpace(r.PostFormValue("position")))
	if orig != "" {
		row.Name = orig
	}
	target := "torznab:" + orig
	var msg string
	var tb *doctor.GroupReport
	var err error
	if r.PostForm.Has("remove") {
		msg, err = s.removeTorznab(r.Context(), orig)
		if err == nil {
			target = "torznab:" // the card of the instance is gone: the add card says so
		}
	} else {
		msg, tb, err = s.saveTorznab(r.Context(), orig, row, r.PostFormValue("api_key"))
	}
	return s.finishSources(w, r, target, msg, err, tb, &row)
}

func (s *Server) removeTorznab(ctx context.Context, name string) (string, error) {
	list := materialize(s.effective(ctx).Sources)
	i := srcIndex(list, torznab.Type, name)
	if name == "" || i < 0 {
		return "", badRequest("no Torznab instance named %q", name)
	}
	if err := s.storeSources(ctx, slices.Delete(list, i, i+1)); err != nil {
		return "", err
	}
	if s.o.Secrets != nil {
		if err := s.o.Secrets.Clear(ctx, "sources."+name+".api_key", route.Actor(ctx)); err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	s.log.Info("source settings changed", "source", torznab.Type, "name", name, "action", "remove", "by", route.Actor(ctx))
	return "Removed " + name + ". The change applies after a restart.", nil
}

// builtinSourceNames are the instance names of the built-in sources, which a Torznab
// instance cannot take.
var builtinSourceNames = []string{nyaa.Type, animetosho.Type, subsplease.Type}

// saveTorznab validates everything first, stores the table, then the API key and runs the test.
func (s *Server) saveTorznab(ctx context.Context, orig string, row srcRow, key string) (string, *doctor.GroupReport, error) {
	if row.Name == "" {
		return "", nil, badRequest("name: Give the indexer a name, for example prowlarr.")
	}
	if orig == "" && !provider.ValidName(row.Name) {
		return "", nil, badRequest("name: Use lower-case letters, digits and _, starting with a letter (at most 32).")
	}
	if row.URL == "" {
		return "", nil, badRequest("url: Enter the address of the indexer.")
	}
	if config.CheckHTTPURL(row.URL) != nil { // its message quotes the address, which may hold a key
		return "", nil, badRequest("url: An address looks like http://host:9696/1/api.")
	}
	cats, err := parseCategories(row.Categories)
	if err != nil {
		return "", nil, err
	}
	key = strings.TrimSpace(key)
	if key != "" {
		if s.o.Secrets == nil {
			return "", nil, errNoStore
		}
		if _, err := secrets.Normalize(key); err != nil {
			return "", nil, badRequest("api_key: %v", err)
		}
	}
	list := materialize(s.effective(ctx).Sources)
	var i int
	if orig == "" {
		// The built-in sources keep their names even while switched off: the connection test
		// and the credential group (sources.<name>) would otherwise resolve to them.
		if slices.Contains(builtinSourceNames, row.Name) {
			return "", nil, badRequest("name: That name belongs to a built-in source. Choose another.")
		}
		if slices.ContainsFunc(list, func(t map[string]any) bool { return srcName(t) == row.Name }) {
			return "", nil, badRequest("name: Another source already has this name. Choose another.")
		}
		list = append(list, map[string]any{"type": torznab.Type, "name": row.Name})
		i = len(list) - 1
	} else if i = srcIndex(list, torznab.Type, orig); i < 0 {
		return "", nil, badRequest("no Torznab instance named %q", orig)
	}
	list[i]["url"] = row.URL
	if len(cats) > 0 {
		list[i]["categories"] = cats
	} else {
		delete(list[i], "categories")
	}
	if err := s.storeSources(ctx, moveTo(list, i, row.Position)); err != nil {
		return "", nil, err
	}
	if key != "" {
		if err := s.setSecret(ctx, "sources."+row.Name+".api_key", key); err != nil {
			return "", nil, err
		}
	}
	s.log.Info("source settings changed", "source", torznab.Type, "name", row.Name, "by", route.Actor(ctx))
	return savedMsg(), s.sourceTest(ctx, row.Name), nil
}

// finishSources renders the Release sources page with the outcome on the panel. A client error
// (a refused value) is shown on the panel with the entered values; anything else is returned.
func (s *Server) finishSources(w http.ResponseWriter, r *http.Request, target, msg string, err error, tb *doctor.GroupReport, entered *srcRow) error {
	errMsg := ""
	if err != nil {
		var he *route.HTTPError
		if !errors.As(err, &he) || he.Status >= 500 {
			return err
		}
		errMsg = he.Msg
	}
	d, derr := s.sourcesData(r, nil)
	if derr != nil {
		return derr
	}
	sc := &d.Sources
	sc.Target, sc.Msg, sc.Err, sc.Test = target, msg, errMsg, tb
	status := http.StatusOK
	if errMsg != "" {
		formShown := false // a form of the page that the errors can be shown in
		if entered != nil {
			name := strings.TrimPrefix(target, "torznab:")
			if name == "" {
				sc.New, formShown = *entered, true
			}
			for i := range sc.Torznab {
				if sc.Torznab[i].Name == name {
					sc.Torznab[i].URL, sc.Torznab[i].Categories, sc.Torznab[i].Position = entered.URL, entered.Categories, entered.Position
					formShown = true
				}
			}
		}
		if formShown && strings.HasPrefix(target, "torznab:") && !r.PostForm.Has("remove") {
			// A refused Torznab save is shown at its fields; the "name: ..." prefix of the
			// message says which one. Without such a form (an instance that is gone) the
			// card-level alert stays.
			sc.Errs = formErrs{}
			sc.Errs.splitErrors([]string{errMsg}, map[string]string{"name": "name", "url": "url", "categories": "categories", "api_key": "api_key"})
			sc.Errs, sc.Err = sc.Errs.finish(), ""
		} else {
			status = http.StatusBadRequest
			if strings.HasPrefix(target, "torznab:") && !formShown {
				sc.Target = "torznab:" // no card of that name: the add card shows the alert
			}
		}
	}
	s.render(w, r, status, "sources", sourcesTitle, "sources", d)
	return nil
}
