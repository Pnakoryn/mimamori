// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
)

// loginForm is the Login card of System as text; Errs as in upgradesForm. Shown is
// auth mode password: with mode none there is no login to configure.
type loginForm struct {
	Shown                                         bool
	SessionTTL, CookieSecure, MaxFailures, Window string
	Errs                                          formErrs
}

func loginFormFrom(c *config.Config, mode string) loginForm {
	return loginForm{Shown: mode == config.AuthPassword,
		SessionTTL: c.FormatSettingHuman("auth.session_ttl"), CookieSecure: c.Auth.CookieSecure,
		MaxFailures: c.FormatSetting("auth.login_max_failures"), Window: c.FormatSettingHuman("auth.login_window")}
}

// agentForm is the "Serve the agent endpoint /mcp" form of the tokens card.
type agentForm struct {
	MCP  bool
	Errs formErrs
}

func (s *Server) renderSystem(w http.ResponseWriter, r *http.Request, d settingsPageData) {
	s.render(w, r, http.StatusOK, "system", "System", "system", d)
}

// systemPage is Settings > System: the service itself, its login, access and maintenance.
func (s *Server) systemPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.settingsData(r)
	if err != nil {
		return err
	}
	s.renderSystem(w, r, d)
	return nil
}

// formAuth saves the Login card; a refusal shows System again with what was typed.
func (s *Server) formAuth(w http.ResponseWriter, r *http.Request) error {
	f := loginForm{
		SessionTTL: strings.TrimSpace(r.PostFormValue("session_ttl")), CookieSecure: strings.TrimSpace(r.PostFormValue("cookie_secure")),
		MaxFailures: strings.TrimSpace(r.PostFormValue("login_max_failures")), Window: strings.TrimSpace(r.PostFormValue("login_window")),
	}
	f.Errs = s.saveCard(r.Context(), map[string]string{
		"auth.session_ttl": f.SessionTTL, "auth.cookie_secure": f.CookieSecure,
		"auth.login_max_failures": f.MaxFailures, "auth.login_window": f.Window,
	}, map[string]string{"auth.session_ttl": "session_ttl", "auth.cookie_secure": "cookie_secure",
		"auth.login_max_failures": "login_max_failures", "auth.login_window": "login_window"},
		map[string]string{"session_ttl": "Use a duration longer than 0, for example 7d.",
			"cookie_secure":      "Choose Automatic, Always or Never.",
			"login_max_failures": "Use a whole number, 1 or more.",
			"login_window":       "Use a duration longer than 0, for example 15m."})
	if f.Errs != nil {
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		f.Shown = d.Login.Shown
		d.Login = f
		s.renderSystem(w, r, d)
		return nil
	}
	redirectAt(w, r, systemPath+"#login", "Saved. It applies after a restart.", "")
	return nil
}

// formAgent saves the agent endpoint switch of the tokens card.
func (s *Server) formAgent(w http.ResponseWriter, r *http.Request) error {
	f := agentForm{MCP: r.PostFormValue("mcp") != ""}
	f.Errs = s.saveCard(r.Context(), map[string]string{"api.mcp": boolText(f.MCP)}, map[string]string{"api.mcp": "mcp"}, nil)
	if f.Errs != nil {
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.Agent = f
		s.renderSystem(w, r, d)
		return nil
	}
	redirectAt(w, r, systemPath+"#tokens", "Saved. It applies after a restart.", "")
	return nil
}
