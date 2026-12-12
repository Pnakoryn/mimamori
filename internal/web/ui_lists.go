// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Settings > Lists: the list accounts' cards (connectionParts, shared with Overview), the
// follow target, and which list entries count: anilist.statuses and household.progress.

// listStatusLabels are the list statuses in the owner's words, in the order the form shows them.
var listStatusLabels = []struct{ Value, Label string }{
	{"CURRENT", "Watching"}, {"REPEATING", "Rewatching"}, {"PLANNING", "Planning"},
	{"PAUSED", "Paused"}, {"COMPLETED", "Completed"}, {"DROPPED", "Dropped"},
}

// listStatus is one checkbox of "Series to watch for".
type listStatus struct {
	Value, Label string
	Checked      bool
}

// listsForm is the "Which entries count" form: the boxes and the radio as stored, or as sent
// by a refused save together with its errors by field ("statuses", "progress", "").
type listsForm struct {
	Statuses []listStatus
	Progress string
	Errs     formErrs
}

func listsFormOf(statuses []string, progress string) listsForm {
	f := listsForm{Progress: progress}
	for _, st := range listStatusLabels {
		f.Statuses = append(f.Statuses, listStatus{Value: st.Value, Label: st.Label, Checked: slices.Contains(statuses, st.Value)})
	}
	return f
}

type listsData struct {
	// Sections are the list cards and the collapsed frozen section with only its list entries.
	Sections []connSection
	Add      []addGroup
	NoStore  bool
	Form     listsForm
	// Running: a run is in progress, so "Sync now" is disabled.
	Running bool
}

// Cards are the list cards of the panel "Anime lists" (the frozen ones are in the collapsed section).
func (d listsData) Cards() []connCard {
	var out []connCard
	for _, sec := range d.Sections {
		if !sec.Collapsed {
			out = append(out, sec.Cards...)
		}
	}
	return out
}

func (s *Server) listsData(r *http.Request, test *doctor.GroupReport) (listsData, error) {
	secs, add, err := s.connectionParts(r, test, listsPath)
	if err != nil {
		return listsData{}, err
	}
	eff := s.effective(r.Context())
	progress := eff.Household.Progress
	if progress == "" {
		progress = "min"
	}
	return listsData{Sections: secs, Add: add, NoStore: s.o.Secrets == nil,
		Form: listsFormOf(eff.AniList.Statuses, progress), Running: s.o.Runner != nil && s.o.Runner.Busy()}, nil
}

func (s *Server) listsPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.listsData(r, nil)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "lists", "Lists", "lists", d)
	return nil
}

// formListsSync is POST /settings/lists/sync: a run of kind sync, waited for, so the
// answer says what it found. A refusal or a failed sync is the panel's error message.
func (s *Server) formListsSync(w http.ResponseWriter, r *http.Request) error {
	sum, err := s.runStep(r.Context(), orchestrator.OptionsFor(orchestrator.KindSync), "sync")
	var he *route.HTTPError
	if errors.As(err, &he) {
		redirectAt(w, r, listsPath+"#lists", "", "Not synced: "+he.Msg)
		return nil
	}
	if err != nil {
		return err
	}
	redirectAt(w, r, listsPath+"#lists", "Synced: "+sum, "")
	return nil
}

// formLists saves "Which entries count" through saveCard, the validation of PUT /api/settings
// and `settings set`. A refused save shows the page again with what was sent.
func (s *Server) formLists(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	statuses, progress := r.PostForm["statuses"], r.PostFormValue("progress")
	errs := s.saveCard(r.Context(), map[string]string{
		"anilist.statuses": strings.Join(statuses, ","), "household.progress": progress,
	}, map[string]string{"anilist.statuses": "statuses", "household.progress": "progress"},
		map[string]string{"statuses": "Choose from the statuses listed.", "progress": "Choose when every or any account has watched it."})
	if errs == nil {
		redirectAt(w, r, listsPath+"#list-statuses", "Saved. It applies to the next sync.", "")
		return nil
	}
	if len(statuses) == 0 {
		errs["statuses"] = "Choose at least one status."
	}
	d, err := s.listsData(r, nil)
	if err != nil {
		return err
	}
	d.Form = listsFormOf(statuses, progress)
	d.Form.Errs = errs
	s.render(w, r, http.StatusOK, "lists", "Lists", "lists", d)
	return nil
}
