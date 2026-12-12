// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Language and format preferences live in the ranking setting next to the criteria.
// The global ones are edited on Settings > Quality, under the Custom language choice;
// a series' overrides through the API.

// loadRanking reads the stored ranking, the defaults when there is none.
func (s *Server) loadRanking(ctx context.Context, st settings.SettingReader) (rules.Ranking, error) {
	return settings.LoadRanking(ctx, st, s.o.Config.Preferences.Resolution)
}

// mediaConfig returns the stored preferences (empty when none were saved).
func (s *Server) mediaConfig(ctx context.Context) (rules.MediaConfig, error) {
	rk, err := s.loadRanking(ctx, s.o.Store)
	if err != nil || rk.Media == nil {
		return rules.MediaConfig{}, err
	}
	return *rk.Media, nil
}

// saveMedia changes the preferences in one transaction so that it cannot lose a concurrent
// ranking edit.
func (s *Server) saveMedia(ctx context.Context, change func(mc *rules.MediaConfig)) error {
	return s.o.Store.WithTx(ctx, func(tx *store.Tx) error {
		rk, err := s.loadRanking(ctx, tx)
		if err != nil {
			return err
		}
		rk = rules.WithMedia(rk)
		change(rk.Media)
		return tx.SetSettingJSON(ctx, rules.SettingRanking, rk)
	})
}

// setMedia stores the preferences of a series (0: the global ones); an empty override
// removes it.
func (s *Server) setMedia(ctx context.Context, series int64, p rules.MediaPrefs) error {
	if err := p.Validate(); err != nil {
		return badRequest("%v", err)
	}
	return s.saveMedia(ctx, func(mc *rules.MediaConfig) {
		switch {
		case series == 0:
			mc.Global = p
		case p.IsZero():
			delete(mc.Series, series)
		default:
			if mc.Series == nil {
				mc.Series = map[int64]rules.MediaPrefs{}
			}
			mc.Series[series] = p
		}
	})
}

// mediaForm is the form of the global language and format preferences.
type mediaForm struct {
	// Fields are the five policies, in display order.
	Fields    []policyField
	Codecs    string
	BitDepths string
	Sources   string
	// Errs are the errors of a refused save by field name.
	Errs formErrs
}

type policyField struct {
	Name, Label string
	Value       rules.Policy
	Options     []rules.Policy
}

// listText shows a preference list in the form: best first, comma separated.
func listText[T string | int](xs []T) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		switch v := any(x).(type) {
		case string:
			parts[i] = v
		case int:
			parts[i] = strconv.Itoa(v)
		}
	}
	return strings.Join(parts, ", ")
}

// newMediaForm fills the form with the global preferences g (the defaults where g is empty).
func newMediaForm(g rules.MediaPrefs) mediaForm {
	g = rules.DefaultMediaPrefs().Merge(g)
	opts := rules.Policies()
	return mediaForm{
		Fields: []policyField{
			{"sub", "Original audio with subtitles", g.Sub, opts},
			{"dual", "Dual or multi audio", g.Dual, opts},
			{"dub", "Dub only", g.Dub, opts},
			{"hardsub", "Hardsubbed", g.Hardsub, opts},
			{"cinema", "Cinema recordings (CAM, TS)", g.Cinema, []rules.Policy{rules.PolicyReject, rules.PolicyAllow}},
		},
		Codecs: listText(g.Codecs), BitDepths: listText(g.BitDepths), Sources: listText(g.Sources),
	}
}

// listField reads a comma separated list from a form, lower-cased; empty is the list that is off.
func listField(v string) []string {
	out := []string{}
	for _, f := range strings.FieldsFunc(v, func(c rune) bool { return c == ',' || c == ' ' || c == '\n' }) {
		out = append(out, strings.ToLower(f))
	}
	return out
}

// readMediaForm reads the global preferences from a posted form. On errors it returns the
// form as typed with the errors marked.
func readMediaForm(r *http.Request) (rules.MediaPrefs, *mediaForm) {
	p := rules.MediaPrefs{
		Sub: rules.Policy(r.PostFormValue("sub")), Dual: rules.Policy(r.PostFormValue("dual")),
		Dub: rules.Policy(r.PostFormValue("dub")), Hardsub: rules.Policy(r.PostFormValue("hardsub")),
		Cinema:    rules.Policy(r.PostFormValue("cinema")),
		Codecs:    listField(r.PostFormValue("codecs")),
		Sources:   listField(r.PostFormValue("sources")),
		BitDepths: []int{},
	}
	errs := formErrs{}
	for _, d := range listField(r.PostFormValue("bit_depths")) {
		n, err := strconv.Atoi(d)
		if err != nil {
			errs.add("bit_depths", "Use 8 or 10, best first, for example 10, 8.")
			break
		}
		p.BitDepths = append(p.BitDepths, n)
	}
	// Each list is checked on its own, so that every wrong field is marked.
	if errs["bit_depths"] == "" && (rules.MediaPrefs{BitDepths: p.BitDepths}).Validate() != nil {
		errs.add("bit_depths", "Use 8 or 10, best first, for example 10, 8.")
	}
	if (rules.MediaPrefs{Codecs: p.Codecs}).Validate() != nil {
		errs.add("codecs", "Use hevc, avc or av1, best first.")
	}
	if (rules.MediaPrefs{Sources: p.Sources}).Validate() != nil {
		errs.add("sources", "Use bd, web, dvd, tv or ld, best first.")
	}
	pol := rules.MediaPrefs{Sub: p.Sub, Dual: p.Dual, Dub: p.Dub, Hardsub: p.Hardsub, Cinema: p.Cinema}
	if pol.Sub == "" || pol.Dual == "" || pol.Dub == "" || pol.Hardsub == "" || pol.Cinema == "" || pol.Validate() != nil {
		errs.add("", "Choose prefer, allow, avoid or reject for each kind of release.")
	}
	if len(errs) == 0 {
		return p, nil
	}
	f := newMediaForm(rules.MediaPrefs{})
	f.Errs = errs.finish()
	f.Codecs, f.BitDepths, f.Sources = strings.TrimSpace(r.PostFormValue("codecs")),
		strings.TrimSpace(r.PostFormValue("bit_depths")), strings.TrimSpace(r.PostFormValue("sources"))
	for i := range f.Fields {
		f.Fields[i].Value = rules.Policy(r.PostFormValue(f.Fields[i].Name))
	}
	return p, &f
}
