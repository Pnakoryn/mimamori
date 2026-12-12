// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"path/filepath"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// formLoginOn is "Require a login" in System's Login card: in auth mode none it sets
// the admin password, writes LoginRequiredFile and switches the mode to password for good.
// Nothing in the web UI or the API switches it back; that is done on the server.
func (s *Server) formLoginOn(w http.ResponseWriter, r *http.Request) error {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.auth.Mode() != config.AuthNone {
		return conflict("The login is already on.")
	}
	refuse := func(errs formErrs) error {
		errs[""] = "The login is still off. Fix the marked fields."
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.LoginOn.Errs = errs
		s.renderSystem(w, r, d)
		return nil
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("password_again") {
		return refuse(formErrs{"password_again": "The two passwords differ."})
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return refuse(formErrs{"password": err.Error()})
	}
	if s.o.Config.DataDir == "" {
		return errors.New("no data folder is configured, so the login cannot be switched on")
	}
	ctx := r.Context()
	if err := s.o.Store.SetAdminPasswordHash(ctx, hash, s.now()); err != nil { // ends every session
		return err
	}
	// The stored password does no harm while the mode stays none: only the marker switches.
	if err := writePrivateFile(filepath.Join(s.o.Config.DataDir, LoginRequiredFile),
		"The login was switched on in the web UI. Delete this file (with auth.mode = \"none\") and restart to switch it off."); err != nil {
		return &route.HTTPError{Status: http.StatusInternalServerError, Msg: "the login is still off: cannot write " + LoginRequiredFile + ": " + err.Error()}
	}
	if !s.auth.requireLogin() {
		return conflict("The login is already on.")
	}
	ip := clientIP(r)
	s.log.Info("login switched on in the web UI", "ip", ip)
	if _, _, err := s.createSession(w, r); err != nil {
		return err
	}
	redirectAt(w, r, systemPath+"#login", "The login is on. This browser is signed in; every other one has to log in.", "")
	return nil
}
