// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

const (
	// AuditDefaultLimit is the page size of the audit log, here and on the activity page.
	AuditDefaultLimit = 50
	auditMaxLimit     = 500
)

// AuditEntry is one entry of GET /api/audit. Args holds only the fields the route's
// allowlist let through when it was recorded, never a secret.
type AuditEntry struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Via    string          `json:"via"`
	Action string          `json:"action"`
	Target string          `json:"target"`
	Args   json.RawMessage `json:"args"`
	Result string          `json:"result"`
	Detail string          `json:"detail"`
}

// GetAudit lists the audit log, newest first.
func (a *API) GetAudit(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, err := QueryInt(r, "limit", AuditDefaultLimit)
	if err != nil {
		return err
	}
	if limit == 0 {
		limit = AuditDefaultLimit
	}
	limit = min(limit, auditMaxLimit)
	before, err := QueryInt(r, "before", 0)
	if err != nil {
		return err
	}
	f := store.AuditFilter{Actor: q.Get("actor"), Via: q.Get("via"), BeforeID: int64(before), Limit: limit}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return badRequest("since: %q is not an RFC 3339 time", v)
		}
		f.Since = t
	}
	rows, err := a.Store.ListAudit(r.Context(), f)
	if err != nil {
		return err
	}
	out := make([]AuditEntry, len(rows))
	for i, e := range rows {
		out[i] = AuditEntry{ID: e.ID, At: e.At, Actor: e.Actor, Via: e.Via, Action: e.Action,
			Target: e.Target, Args: e.Args, Result: e.Result, Detail: e.Detail}
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}
