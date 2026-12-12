// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// A forgotten admin password is reset in the browser with a fresh setup code (ADR 0006
// §2): the same proof of access to the server as the first password. The code is made on
// request, written to the log and the setup-code file only, and works for resetCodeTTL.

// resetCodeTTL is how long a reset code works.
const resetCodeTTL = 30 * time.Minute

type resetData struct {
	// SetupCode is the code typed, shown again only when it was right.
	SetupCode string
	Errs      formErrs
}

// resetAllowed reports whether a reset is possible: mode password with a password stored.
// Any other state, and a failed lookup, allows none.
func (s *Server) resetAllowed(ctx context.Context) (bool, error) {
	if s.auth.Mode() != config.AuthPassword {
		return false, nil
	}
	if _, err := s.o.Store.AdminPasswordHash(ctx); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// resetCodeValid reports whether the current code is a reset code that still works. The
// caller holds setupMu.
func (s *Server) resetCodeValid(now time.Time) bool {
	return s.setupCode != "" && !s.setupCodeExp.IsZero() && now.Before(s.setupCodeExp)
}

func (s *Server) resetPage(w http.ResponseWriter, r *http.Request) error {
	ok, err := s.resetAllowed(r.Context())
	if err != nil {
		return err
	}
	if !ok {
		target := "/login"
		if s.needsPassword(r.Context()) {
			target = "/setup"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return nil
	}
	s.renderReset(w, r, http.StatusOK, resetData{})
	return nil
}

func (s *Server) renderReset(w http.ResponseWriter, r *http.Request, status int, d resetData) {
	s.render(w, r, status, "reset", "Reset the password", "login", d)
}

// resetCodeForm makes a reset code unless one still works: a stranger cannot replace the
// owner's code. The answer names when the code was made, never the code.
func (s *Server) resetCodeForm(w http.ResponseWriter, r *http.Request) error {
	ok, err := s.resetAllowed(r.Context())
	if err != nil {
		return err
	}
	if !ok {
		http.NotFound(w, r)
		return nil
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return nil
	}
	s.setupMu.Lock()
	now := s.now()
	if !s.resetCodeValid(now) {
		code, file, err := s.newSetupCode(now, now.Add(resetCodeTTL))
		if err != nil {
			s.setupMu.Unlock()
			return fmt.Errorf("making a setup code: %w", err)
		}
		s.log.Warn(fmt.Sprintf("a password reset was asked for: enter the setup code %s (also in %s) at %s/login/reset; it is valid until %s",
			code, file, s.hostForLog(), clock(s.setupCodeExp)), "ip", clientIP(r))
	}
	msg := fmt.Sprintf("A setup code was made at %s; it is valid until %s.", clock(s.setupCodeAt), clock(s.setupCodeExp))
	s.setupMu.Unlock()
	redirect(w, r, "/login/reset", msg, "")
	return nil
}

// clock is a time of day as the service's log shows it.
func clock(t time.Time) string { return t.Local().Format("15:04") }

// resetForm sets a new admin password with a right reset code, ends every session and signs
// this browser in. A wrong code counts against the login limiter.
func (s *Server) resetForm(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ok, err := s.resetAllowed(ctx)
	if err != nil {
		return err
	}
	if !ok {
		http.NotFound(w, r)
		return nil
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return nil
	}
	ip := clientIP(r)
	if wait := s.auth.limit.retryAfter(ip, s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		s.renderReset(w, r, http.StatusTooManyRequests, resetData{Errs: formErrs{"": "Too many failed attempts; try again later."}})
		return nil
	}
	refuse := func(status int, field, msg string, codeOK bool) error {
		d := resetData{Errs: formErrs{field: msg}.finish()}
		if codeOK {
			d.SetupCode = r.PostFormValue("setup_code")
		}
		s.renderReset(w, r, status, d)
		return nil
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	now := s.now()
	if !s.resetCodeValid(now) {
		return refuse(http.StatusOK, "setup_code", "There is no valid setup code: make one above. A code works for 30 minutes.", false)
	}
	got := normalizeCode(r.PostFormValue("setup_code"))
	if len(got) > 64 || subtle.ConstantTimeCompare([]byte(got), []byte(s.setupCode)) != 1 {
		s.auth.limit.fail(ip, now)
		s.log.Warn("wrong setup code", "ip", ip)
		return refuse(http.StatusForbidden, "setup_code",
			"That setup code is not right. It is in the service's log and in the file "+SetupCodeFile+" in its data folder.", false)
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("password_again") {
		return refuse(http.StatusOK, "password_again", "The two passwords differ.", true)
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return refuse(http.StatusOK, "password", err.Error(), true)
	}
	if err := s.o.Store.SetAdminPasswordHash(ctx, hash, now); err != nil { // ends every session
		return err
	}
	s.dropSetupCode()
	s.auth.limit.reset(ip)
	if _, _, err := s.createSession(w, r); err != nil {
		return err
	}
	s.log.Info("admin password reset with a setup code", "ip", ip)
	redirect(w, r, "/", "Password reset. Every other browser was signed out.", "")
	return nil
}
