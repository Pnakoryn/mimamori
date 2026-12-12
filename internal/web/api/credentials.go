// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"errors"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The credentials API (docs/DESIGN.md): secrets are never shown, the answers say whether
// a secret is set and where it comes from.

// CredentialsBody is GET /api/credentials.
type CredentialsBody struct {
	Credentials []secrets.CredentialStatus `json:"credentials"`
	Connection  Connection                 `json:"connection"`
}

// GetCredentials is GET /api/credentials.
func (a *API) GetCredentials(w http.ResponseWriter, r *http.Request) error {
	sts, err := a.Backend.CredentialStatuses(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, CredentialsBody{Credentials: sts, Connection: a.Backend.Connection(r.Context())})
	return nil
}

// PatchCredentials changes the Connection settings; fields left out stay as they are.
func (a *API) PatchCredentials(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		QBitURL         *string `json:"qbittorrent_url"`
		QBitUsername    *string `json:"qbittorrent_username"`
		AniListClientID *string `json:"anilist_client_id"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	if err := a.Backend.SaveConnection(r.Context(), in.QBitURL, in.QBitUsername, in.AniListClientID); err != nil {
		return err
	}
	return a.GetCredentials(w, r)
}

// PutCredential sets a secret. The answer is its status, never the value.
func (a *API) PutCredential(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Value string `json:"value"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	key := r.PathValue("key")
	if err := a.Backend.SetSecret(r.Context(), key, in.Value); err != nil {
		return err
	}
	st, err := a.Backend.CredentialStatus(r.Context(), key)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, st)
	return nil
}

// DeleteCredential is DELETE /api/credentials/{key}.
func (a *API) DeleteCredential(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	if err := a.Backend.ClearSecret(r.Context(), key); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &route.HTTPError{Status: http.StatusNotFound, Msg: key + " is not stored"}
		}
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// PostCredentialTest is POST /api/credentials/test/{group}: the checks of a credential group.
func (a *API) PostCredentialTest(w http.ResponseWriter, r *http.Request) error {
	group := r.PathValue("group")
	rep, err := a.Backend.TestCredentials(r.Context(), group)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results})
	return nil
}

// Connection is the plain connection settings of qBittorrent and AniList.
type Connection struct {
	QBitURL         string `json:"qbittorrent_url"`
	QBitUsername    string `json:"qbittorrent_username"`
	AniListClientID string `json:"anilist_client_id"`
}
