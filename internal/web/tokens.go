// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// tokenFormError re-renders the Advanced page as the answer to a refused create form: 200,
// the typed name kept, the message on its field (docs/UI.md, Form errors).
func (s *Server) tokenFormError(w http.ResponseWriter, r *http.Request, name, field, msg string) error {
	d, err := s.settingsData(r)
	if err != nil {
		return err
	}
	d.TokenName = name
	d.TokenErrs = formErrs{field: msg}
	s.render(w, r, http.StatusOK, "system", "System", "system", d)
	return nil
}

// formTokens is the Advanced page's create form. The new token's value is shown once, in
// the response it renders here; it never goes into a redirect, a cookie or a log.
func (s *Server) formTokens(w http.ResponseWriter, r *http.Request) error {
	name := r.PostFormValue("name")
	if err := store.ValidTokenName(name); err != nil {
		return s.tokenFormError(w, r, name, "name",
			"The name must be 1 to 64 letters, digits, . _ or -, not starting with -.")
	}
	s2 := r.PostFormValue("scope")
	if s2 == "" {
		s2 = string(store.ScopeRead)
	}
	scope, err := store.ParseScope(s2)
	if err != nil {
		return s.tokenFormError(w, r, name, "scope", "The scope must be read, act or admin.")
	}
	tok, hash, err := GenerateToken()
	if err != nil {
		return err
	}
	if _, err := s.o.Store.CreateAPIToken(r.Context(), name, hash, scope, s.now()); err != nil {
		if errors.Is(err, store.ErrTokenExists) {
			return s.tokenFormError(w, r, name, "name", "A token named "+name+
				" already exists. The value of a token is shown only once, when it is created.")
		}
		return err
	}
	d, err := s.settingsData(r)
	if err != nil {
		return err
	}
	d.Created = tok
	// The answer carries the token's only copy: keep it out of every cache.
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, http.StatusOK, "system", "System", "system", d)
	return nil
}

// formTokenRevoke is the per-token revoke button. The name is a form field, not a path
// segment: names such as ".." or names with a slash would not survive a URL path.
func (s *Server) formTokenRevoke(w http.ResponseWriter, r *http.Request) error {
	name := r.PostFormValue("name")
	switch err := s.o.Store.RevokeAPIToken(r.Context(), name); {
	case errors.Is(err, store.ErrNotFound):
		redirectAt(w, r, systemTokens, "", "No token named "+name+" is stored.")
	case err != nil:
		return err
	default:
		redirectAt(w, r, systemTokens, "Revoked the token "+name+".", "")
	}
	return nil
}

// systemTokens is the API tokens section of Settings > System.
const systemTokens = systemPath + "#tokens" //nolint:gosec // G101: settings page URL, not a credential
