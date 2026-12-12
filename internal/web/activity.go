// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

type activityData struct {
	Actor, Via string
	// Vias are the values of the Via filter.
	Vias  []string
	Rows  []store.AuditEntry
	Limit int
	// Older is the URL of the next (older) page, empty on the last one.
	Older string
}

// activityPage is /diagnostics/activity: the audit log, newest first, filtered by actor and
// via, api.AuditDefaultLimit a page; ?before=<id> pages back.
func (s *Server) activityPage(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	d := activityData{Actor: q.Get("actor"), Via: q.Get("via"), Vias: []string{"api", "link", "mcp", "ui"}, Limit: api.AuditDefaultLimit}
	before, err := api.QueryInt(r, "before", 0)
	if err != nil {
		return err
	}
	// One row more than a page tells whether an older page exists.
	rows, err := s.o.Store.ListAudit(r.Context(), store.AuditFilter{Actor: d.Actor, Via: d.Via,
		BeforeID: int64(before), Limit: d.Limit + 1})
	if err != nil {
		return err
	}
	if len(rows) > d.Limit {
		rows = rows[:d.Limit]
		next := url.Values{"before": {strconv.FormatInt(rows[len(rows)-1].ID, 10)}}
		if d.Actor != "" {
			next.Set("actor", d.Actor)
		}
		if d.Via != "" {
			next.Set("via", d.Via)
		}
		d.Older = "/diagnostics/activity?" + next.Encode()
	}
	if d.Via != "" && !slices.Contains(d.Vias, d.Via) {
		d.Vias = append(d.Vias, d.Via) // keep an unknown value from the URL selectable
	}
	d.Rows = rows
	s.render(w, r, http.StatusOK, "activity", "Agent activity", "diagnostics", d)
	return nil
}

// latestTokenActions maps a token name to its latest audit entry.
func (s *Server) latestTokenActions(r *http.Request, tokens []api.TokenListItem) (map[string]store.AuditEntry, error) {
	out := map[string]store.AuditEntry{}
	for _, t := range tokens {
		rows, err := s.o.Store.ListAudit(r.Context(), store.AuditFilter{Actor: "token:" + t.Name, Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			out[t.Name] = rows[0]
		}
	}
	return out, nil
}
