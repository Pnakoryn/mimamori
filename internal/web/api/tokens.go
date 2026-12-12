// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// TokenListItem is the shape returned by GET /api/tokens.
type TokenListItem struct {
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	CreatedAt  *time.Time `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// tokenCreated is the shape returned by POST /api/tokens on success.
type tokenCreated struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	Token string `json:"token"`
}

// TokenListItems maps stored tokens to the shape returned by GET /api/tokens.
func TokenListItems(ts []store.APIToken) []TokenListItem {
	out := make([]TokenListItem, len(ts))
	for i, t := range ts {
		out[i] = TokenListItem{Name: t.Name, Scope: string(t.Scope), CreatedAt: &t.CreatedAt, LastUsedAt: t.LastUsedAt}
	}
	return out
}

// GetTokens returns every token, oldest first, without the token value or hash.
func (a *API) GetTokens(w http.ResponseWriter, r *http.Request) error {
	ts, err := a.Store.ListAPITokens(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, TokenListItems(ts))
	return nil
}

// PostTokens creates a new API token. The token value is returned only here.
func (a *API) PostTokens(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	if err := store.ValidTokenName(in.Name); err != nil {
		return badRequest("name: %v", err)
	}
	if in.Scope == "" {
		in.Scope = string(store.ScopeRead)
	}
	scope, err := store.ParseScope(in.Scope)
	if err != nil {
		return badRequest("scope: %v", err)
	}
	if a.GenerateToken == nil {
		return errors.New("no token generator: refusing to create a token")
	}
	tok, hash, err := a.GenerateToken()
	if err != nil {
		return err
	}
	if _, err := a.Store.CreateAPIToken(r.Context(), in.Name, hash, scope, a.Now()); err != nil {
		if errors.Is(err, store.ErrTokenExists) {
			return conflict("a token named %q already exists", in.Name)
		}
		return err
	}
	route.WriteJSON(w, http.StatusCreated, tokenCreated{
		Name:  in.Name,
		Scope: string(scope),
		Token: tok,
	})
	return nil
}

// DeleteToken revokes the token with the given name.
func (a *API) DeleteToken(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if name == "" {
		return badRequest("name is required")
	}
	if err := a.Store.RevokeAPIToken(r.Context(), name); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
