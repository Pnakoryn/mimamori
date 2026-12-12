// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Aliases and pins change what recognition matches, so every change reloads the
// pipeline's engine and a running service picks it up without a restart.

// PinView is a pin of a release to a series.
type PinView struct {
	Kind     string `json:"kind"` // infohash or prefix
	Key      string `json:"key"`
	SeriesID int64  `json:"series_id"`
}

// PinsOf lists the pins of series id.
func PinsOf(ctx context.Context, st *store.Store, id int64) ([]PinView, error) {
	pins, err := st.ListPins(ctx)
	if err != nil {
		return nil, err
	}
	out := []PinView{}
	for _, p := range pins {
		if p.SeriesID == id {
			out = append(out, PinView{string(p.Kind), p.Key, p.SeriesID})
		}
	}
	return out, nil
}

func (a *API) writeAliases(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	aliases, err := a.editor().ListAliases(r.Context(), id)
	if err != nil {
		return err
	}
	if aliases == nil {
		aliases = []string{}
	}
	route.WriteJSON(w, status, aliases)
	return nil
}

func (a *API) writePins(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	pins, err := PinsOf(r.Context(), a.Store, id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, status, pins)
	return nil
}

// ListAliases is GET /api/series/{id}/aliases.
func (a *API) ListAliases(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	return a.writeAliases(w, r, id, http.StatusOK)
}

// AddAlias is POST /api/series/{id}/aliases.
func (a *API) AddAlias(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var b struct {
		Title string `json:"title"`
	}
	if err := Decode(r, &b); err != nil {
		return err
	}
	if err := a.editor().AddAlias(r.Context(), id, b.Title); err != nil {
		return badRequest("%v", err)
	}
	if err := a.reload(r.Context()); err != nil {
		return err
	}
	return a.writeAliases(w, r, id, http.StatusCreated)
}

// DeleteAlias removes the alias named by ?title=.
func (a *API) DeleteAlias(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	title := r.URL.Query().Get("title")
	if title == "" {
		return badRequest("the title query parameter is required")
	}
	if err := a.editor().RemoveAlias(r.Context(), id, title); err != nil {
		return err
	}
	if err := a.reload(r.Context()); err != nil {
		return err
	}
	return a.writeAliases(w, r, id, http.StatusOK)
}

// ListPins is GET /api/series/{id}/pins.
func (a *API) ListPins(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	return a.writePins(w, r, id, http.StatusOK)
}

// ParsePinKind reads the kind of a pin: infohash or prefix.
func ParsePinKind(k string) (store.PinKind, error) {
	kind := store.PinKind(k)
	if kind != store.PinInfoHash && kind != store.PinPrefix {
		return "", badRequest("kind must be %q or %q", store.PinInfoHash, store.PinPrefix)
	}
	return kind, nil
}

// NormalizePin is the stored form of a pin key of kind.
func NormalizePin(kind store.PinKind, key string) (string, error) {
	if kind == store.PinInfoHash {
		return recognition.NormalizeInfoHash(key)
	}
	return recognition.NormalizePrefix(key)
}

// AddPin is POST /api/series/{id}/pins.
func (a *API) AddPin(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var b struct {
		Kind string `json:"kind"`
		Key  string `json:"key"`
	}
	if err := Decode(r, &b); err != nil {
		return err
	}
	kind, err := ParsePinKind(b.Kind)
	if err != nil {
		return err
	}
	if err := a.editor().AddPin(r.Context(), kind, b.Key, id); err != nil {
		return badRequest("%v", err)
	}
	if err := a.reload(r.Context()); err != nil {
		return err
	}
	return a.writePins(w, r, id, http.StatusCreated)
}

// DeletePin removes the pin of this series named by ?kind= and ?key=.
func (a *API) DeletePin(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	kind, err := ParsePinKind(r.URL.Query().Get("kind"))
	if err != nil {
		return err
	}
	key, err := NormalizePin(kind, r.URL.Query().Get("key"))
	if err != nil {
		return badRequest("%v", err)
	}
	pins, err := a.Store.ListPins(r.Context())
	if err != nil {
		return err
	}
	owned := false
	for _, p := range pins {
		owned = owned || (p.SeriesID == id && p.Kind == kind && p.Key == key)
	}
	if !owned {
		return fmt.Errorf("series %d has no %s pin %q: %w", id, kind, key, store.ErrNotFound)
	}
	if err := a.editor().RemovePin(r.Context(), kind, key); err != nil {
		return err
	}
	if err := a.reload(r.Context()); err != nil {
		return err
	}
	return a.writePins(w, r, id, http.StatusOK)
}
