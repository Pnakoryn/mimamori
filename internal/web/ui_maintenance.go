// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Pnakoryn/mimamori/internal/backup"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The two maintenance tasks of Settings > Advanced that once needed a shell: changing
// the admin password and making a backup. Restoring stays on the server (the service has to
// be stopped for it), and backups are not downloadable here (they may hold secrets).

// passwordView is the "Change password" card. Its inputs never carry a value.
type passwordView struct {
	Shown bool // auth mode password
	Errs  formErrs
}

// formPassword changes the admin password: the current one must be right (a wrong one counts
// against the login lockout), the new one is checked and hashed like in the wizard. Every
// session ends; a session that made the change gets a new one, so it stays signed in.
func (s *Server) formPassword(w http.ResponseWriter, r *http.Request) error {
	if s.auth.Mode() != config.AuthPassword {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "there is no password to change: auth.mode is " + strconv.Quote(s.auth.Mode())}
	}
	ctx := r.Context()
	ip := clientIP(r)
	refuse := func(status int, errs formErrs) error {
		if errs[""] == "" {
			errs[""] = "Password not changed. Fix the marked fields."
		}
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.Password.Errs = errs
		s.render(w, r, status, "system", "System", "system", d)
		return nil
	}
	if wait := s.auth.limit.retryAfter(ip, s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		return refuse(http.StatusTooManyRequests, formErrs{"": "Password not changed: too many wrong passwords; try again later."})
	}
	hash, err := s.o.Store.AdminPasswordHash(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return &route.HTTPError{Status: http.StatusConflict, Msg: "no admin password is set; set it at /setup"}
	}
	if err != nil {
		return err
	}
	cur := r.PostFormValue("current_password")
	if len(cur) > maxPasswordLen || bcrypt.CompareHashAndPassword([]byte(hash), []byte(cur)) != nil {
		s.auth.limit.fail(ip, s.now())
		s.log.Warn("wrong current password on a password change", "ip", ip)
		return refuse(http.StatusOK, formErrs{"current_password": "That is not the current password."})
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("password_again") {
		return refuse(http.StatusOK, formErrs{"password_again": "The two new passwords differ."})
	}
	newHash, err := HashPassword(pw)
	if err != nil {
		return refuse(http.StatusOK, formErrs{"password": err.Error()})
	}
	if err := s.o.Store.SetAdminPasswordHash(ctx, newHash, s.now()); err != nil { // ends every session
		return err
	}
	s.auth.limit.reset(ip)
	s.log.Info("admin password changed in the web UI", "ip", ip)
	msg := "Password changed. Every other signed-in browser was signed out."
	if p := route.PrincipalOf(r); p != nil && p.Via == "session" {
		if _, _, err := s.createSession(w, r); err != nil {
			return err
		}
	}
	redirectAt(w, r, systemPath+"#password", msg, "")
	return nil
}

// backupsView is the "Back up now" form and the backups in the backup folder, newest first.
type backupsView struct {
	Dir            string
	List           []backup.Entry
	ListErr        string // the folder cannot be read
	IncludeSecrets bool   // the choice the form starts with: backup.include_secrets
	Errs           formErrs
}

// backupDir is the folder the backups of c go to.
func backupDir(c *config.Config) string {
	if c.Backup.Dir != "" {
		return c.Backup.Dir
	}
	return backup.DefaultDir(c.DataDir)
}

func backupsFrom(c *config.Config) backupsView {
	v := backupsView{Dir: backupDir(c), IncludeSecrets: c.Backup.IncludeSecrets}
	list, err := backup.List(v.Dir)
	if err != nil {
		v.ListErr = err.Error()
	}
	slices.Reverse(list)
	v.List = list
	return v
}

// formBackupNow makes the backup `mimamori backup` makes (a manual one, which
// retention never removes) into the backup folder. One runs at a time: a second post while
// one runs is refused.
func (s *Server) formBackupNow(w http.ResponseWriter, r *http.Request) error {
	withSecrets := r.PostFormValue("include_secrets") != ""
	refuse := func(status int, msg string) error {
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.Backups.IncludeSecrets, d.Backups.Errs = withSecrets, formErrs{"": msg}
		s.render(w, r, status, "system", "System", "system", d)
		return nil
	}
	if !s.backupBusy.TryLock() {
		return refuse(http.StatusOK, "Not started: a backup is running already. Reload this page when it has finished.")
	}
	defer s.backupBusy.Unlock()
	eff := s.effective(r.Context())
	res, err := backup.Create(r.Context(), backup.Options{DataDir: eff.DataDir, ConfigPath: eff.Path,
		SecretFiles: eff.SecretFiles(), Dir: backupDir(eff), IncludeSecrets: withSecrets, Kind: backup.KindManual,
		AppVersion: s.o.Version, Now: s.now})
	if err != nil {
		s.log.Error("backup failed", "err", err)
		return refuse(http.StatusInternalServerError, "The backup failed: "+err.Error())
	}
	s.log.Info("backup written", "path", res.Path, "schema", res.Meta.SchemaVersion, "secrets", res.Meta.IncludesSecrets)
	msg := "Backup written to " + res.Path + "."
	if res.Meta.IncludesSecrets {
		msg += " It holds your credentials: keep it as private as the config file."
	}
	for _, warn := range res.Warnings {
		msg += " Note: " + warn + "."
	}
	redirectAt(w, r, systemPath+"#backup-now", msg, "")
	return nil
}
