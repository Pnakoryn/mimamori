// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The pipeline reads rules, group priority and the settings at the start of every run, so
// a change here applies to the next run.

// SettingsBody is GET /api/settings.
type SettingsBody struct {
	// Listen comes from the config file and is read-only here.
	Listen string `json:"listen"`
	// Mode is dry_run, approve or auto; it is changed on the settings page.
	Mode string `json:"mode"`
	// WantedPolicy is the preset the global list-progress gate corresponds to
	// (all_missing, after_progress, or custom); the gates themselves are under /api/gates.
	WantedPolicy string        `json:"wanted_policy"`
	WantedGrace  string        `json:"wanted_grace"`
	Ranking      rules.Ranking `json:"ranking"`
	// AniListStatuses are the list statuses whose series are monitored (anilist.statuses,
	// read-only); the sync imports every status.
	AniListStatuses []string `json:"anilist_statuses"`
}

func (a *API) currentSettings(r *http.Request) (SettingsBody, error) {
	ctx, st := r.Context(), a.Store
	grace, err := wanted.Grace(ctx, st)
	if err != nil {
		return SettingsBody{}, err
	}
	cfg, _, err := a.globalGates(ctx)
	if err != nil {
		return SettingsBody{}, err
	}
	rk, err := settings.LoadRanking(ctx, st, a.Base.Preferences.Resolution)
	if err != nil {
		return SettingsBody{}, err
	}
	rk = rules.WithMedia(rk)
	if rk.Criteria == nil {
		rk.Criteria = []rules.Criterion{}
	}
	if rk.Resolutions == nil {
		rk.Resolutions = []string{}
	}
	return SettingsBody{Mode: a.Config(r.Context()).EffectiveMode(), Listen: a.Base.Listen, WantedPolicy: gates.PresetOf(cfg),
		WantedGrace: grace.String(), Ranking: rk, AniListStatuses: slices.Clone(a.Config(r.Context()).AniList.Statuses)}, nil
}

// GetSettings is GET /api/settings.
func (a *API) GetSettings(w http.ResponseWriter, r *http.Request) error {
	b, err := a.currentSettings(r)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// PutSettings changes the runtime settings; fields left out stay as they are.
func (a *API) PutSettings(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		WantedPolicy *string        `json:"wanted_policy"`
		WantedGrace  *string        `json:"wanted_grace"`
		Ranking      *rules.Ranking `json:"ranking"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	u := settings.Update{WantedPolicy: in.WantedPolicy, WantedGrace: in.WantedGrace, Ranking: in.Ranking}
	if err := a.settingsWriter().Update(r.Context(), u); err != nil {
		return DomainErr(err)
	}
	return a.GetSettings(w, r)
}

// RuleBody is a rule as the API shows and accepts it.
type RuleBody struct {
	ID         int64                 `json:"id"`
	Name       string                `json:"name"`
	Enabled    bool                  `json:"enabled"`
	Priority   int                   `json:"priority"`
	Action     string                `json:"action"` // discard, select or prefer
	Match      string                `json:"match"`  // all or any
	Scope      []int64               `json:"scope"`  // series IDs; empty = every series
	Conditions []store.RuleCondition `json:"conditions"`
}

func newRuleBody(r store.Rule) RuleBody {
	b := RuleBody{r.ID, r.Name, r.Enabled, r.Priority, r.Action, r.Match, r.Scope, r.Conditions}
	if b.Scope == nil {
		b.Scope = []int64{}
	}
	if b.Conditions == nil {
		b.Conditions = []store.RuleCondition{}
	}
	return b
}

func (b RuleBody) store() store.Rule {
	return store.Rule{ID: b.ID, Name: b.Name, Enabled: b.Enabled, Priority: b.Priority, Action: b.Action,
		Match: b.Match, Scope: b.Scope, Conditions: b.Conditions}
}

// ListRules is GET /api/rules.
func (a *API) ListRules(w http.ResponseWriter, r *http.Request) error {
	rs, err := a.Store.ListRules(r.Context())
	if err != nil {
		return err
	}
	out := make([]RuleBody, 0, len(rs))
	for _, rl := range rs {
		out = append(out, newRuleBody(rl))
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// RuleFields lists the field names rule conditions can test.
func (a *API) RuleFields(w http.ResponseWriter, _ *http.Request) error {
	route.WriteJSON(w, http.StatusOK, rules.Fields())
	return nil
}

func decodeRule(r *http.Request) (RuleBody, error) {
	b := RuleBody{Enabled: true, Match: string(rules.MatchAll)}
	if err := Decode(r, &b); err != nil {
		return b, err
	}
	if strings.TrimSpace(b.Name) == "" {
		return b, badRequest("name is required")
	}
	if err := rules.Validate(b.store()); err != nil {
		return b, badRequest("%v", err)
	}
	return b, nil
}

// CreateRule is POST /api/rules.
func (a *API) CreateRule(w http.ResponseWriter, r *http.Request) error {
	b, err := decodeRule(r)
	if err != nil {
		return err
	}
	id, err := a.Store.CreateRule(r.Context(), b.store())
	if err != nil {
		return err
	}
	rl, err := a.Store.GetRule(r.Context(), id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusCreated, newRuleBody(rl))
	return nil
}

// UpdateRule is PUT /api/rules/{id}.
func (a *API) UpdateRule(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	b, err := decodeRule(r)
	if err != nil {
		return err
	}
	if b.ID != 0 && b.ID != id {
		return badRequest("id %d in the body does not match %d in the path", b.ID, id)
	}
	b.ID = id
	if err := a.Store.UpdateRule(r.Context(), b.store()); err != nil {
		return err
	}
	rl, err := a.Store.GetRule(r.Context(), id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, newRuleBody(rl))
	return nil
}

// DeleteRule is DELETE /api/rules/{id}.
func (a *API) DeleteRule(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	if err := a.Store.DeleteRule(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// GroupsBody is GET /api/groups.
type GroupsBody struct {
	// Global is the group priority list, best first.
	Global []string `json:"global"`
	// Series are the per-series overrides by series ID.
	Series map[int64][]string `json:"series"`
}

// GetGroups is GET /api/groups.
func (a *API) GetGroups(w http.ResponseWriter, r *http.Request) error {
	gs, err := a.Store.ListGroupPriority(r.Context())
	if err != nil {
		return err
	}
	b := GroupsBody{Global: []string{}, Series: map[int64][]string{}}
	for _, g := range gs { // ordered by scope, then rank
		if g.SeriesID == 0 {
			b.Global = append(b.Global, g.Group)
		} else {
			b.Series[g.SeriesID] = append(b.Series[g.SeriesID], g.Group)
		}
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// PutGroups replaces the global list, or the override of series_id when it is given.
func (a *API) PutGroups(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		SeriesID int64    `json:"series_id"`
		Groups   []string `json:"groups"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	if err := a.settingsWriter().SetGroups(r.Context(), in.SeriesID, in.Groups); err != nil {
		return DomainErr(err)
	}
	return a.GetGroups(w, r)
}
