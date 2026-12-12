// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Adapter credentials: the credentials page is generated from the declarations of the
// adapters of the configured instances (provider.Descriptor.Credentials), so a new adapter
// gets its settings form, its write-only handling, its audit trail and its test button
// (provider.Checker) without UI code. Credentials of kind oauth are obtained by the flows the
// adapter declares (internal/oauth): a pasted token or code, a browser redirect with or
// without PKCE, or the password grant; the page shows when the token expires and can refresh it.

// oauthCallbackPath is where services send the browser back after an OAuth authorization.
const oauthCallbackPath = "/settings/oauth/callback"

func (s *Server) reg() adapters.Registries {
	if s.o.Adapters != nil {
		return *s.o.Adapters
	}
	return s.builtin
}

// instances are the configured adapter instances.
func (s *Server) instances(ctx context.Context) []provider.Instance {
	if s.o.Instances != nil {
		return s.o.Instances(ctx)
	}
	return adapters.Instances(s.effective(ctx))
}

// catalog is the set of credentials: the built-in ones plus the declared ones.
func (s *Server) catalog(ctx context.Context) *secrets.Catalog {
	return secrets.NewCatalog(secrets.FieldsFor(s.instances(ctx), s.reg().Describe))
}

func (s *Server) statuses(ctx context.Context) ([]secrets.CredentialStatus, error) {
	sts, err := s.catalog(ctx).Statuses(ctx, s.o.Secrets, s.o.Config)
	if err != nil {
		return nil, err
	}
	out := make([]secrets.CredentialStatus, len(sts))
	for i, st := range sts {
		out[i] = secrets.CredentialStatus{Status: st}
		if st.Kind == secrets.KindOAuth && st.Set {
			if val, err := s.secretValue(ctx, st.Key); err == nil {
				info := oauth.Describe(val, s.now())
				out[i].Token = &info
			}
		}
	}
	return out, nil
}

// deps are what adapters get when the UI builds an instance to test it: the secret
// resolver (configuration first, then the store) and a writer for refreshed tokens.
func (s *Server) deps(ctx context.Context) provider.Deps {
	cfg := func() *config.Config { return s.o.Config }
	d := provider.Deps{HTTP: s.o.HTTP, Log: s.log, Store: s.o.Store, Now: s.now, DataDir: s.o.Config.DataDir}
	if s.o.Secrets != nil {
		d.Secrets = secrets.Resolver(s.o.Secrets, cfg)
		d.SetSecrets = secrets.Writer(s.o.Secrets, cfg, route.Actor(ctx))
	}
	return d
}

// groupInstance finds the instance whose credentials form the group.
func (s *Server) groupInstance(ctx context.Context, group string) (provider.Instance, bool) {
	return s.groupInstanceIn(s.instances(ctx), group)
}

func (s *Server) groupInstanceIn(insts []provider.Instance, group string) (provider.Instance, bool) {
	for _, inst := range insts {
		if provider.ConfigSection(inst.Kind)+"."+inst.Name == group {
			return inst, true
		}
	}
	return provider.Instance{}, false
}

// checkInstance builds the instance and runs its provider.Checker with the credentials the
// service uses now. The detail is the adapter's error, which the contract suites guarantee
// to be free of secrets.
func (s *Server) checkInstance(ctx context.Context, inst provider.Instance) *doctor.Report {
	name := inst.String()
	res := doctor.Result{Name: name, Status: doctor.Pass, Detail: "the connection works"}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.reg().Check(ctx, inst, s.deps(ctx)); err != nil {
		res.Status, res.Detail = doctor.Fail, err.Error()
		switch {
		case errors.Is(err, provider.ErrUnauthorized):
			res.Hint = "Check the credentials above."
		case errors.Is(err, adapters.ErrNoCheck):
			res.Status, res.Detail = doctor.Skip, "this adapter has no connection test"
		}
	}
	return &doctor.Report{Results: []doctor.Result{res}}
}

// --- OAuth ---

// oauthView is what the page shows of an oauth credential.
type oauthView struct {
	Connected   bool
	Expired     bool
	Refreshable bool
	// Expires is "in 29 days" / "2 hours ago" and ExpiresAt the exact time; empty when the
	// token does not expire (or its lifetime is unknown).
	Expires   string
	ExpiresAt string
	// Flows the page offers.
	Pin, Code, Password bool
	// Browser is true when a redirect flow is declared; Missing says what must be set first.
	Browser bool
	Missing string
	// Redirect is the address to register with the service's API client.
	Redirect string
}

func (s *Server) oauthView(ctx context.Context, st secrets.CredentialStatus) *oauthView {
	v := &oauthView{}
	if st.Token != nil {
		v.Connected, v.Expired, v.Refreshable = st.Token.Connected, st.Token.Expired, st.Token.Refreshable
		if st.Token.Expires != nil {
			v.Expires, v.ExpiresAt = untilString(s.now(), *st.Token.Expires), st.Token.Expires.UTC().Format("2006-01-02 15:04 UTC")
		}
	}
	for _, f := range st.OAuth {
		switch f {
		case provider.FlowPin:
			v.Pin = true
		case provider.FlowAuthorizationCode, provider.FlowPKCE:
			v.Code, v.Browser = true, true
		case provider.FlowPassword:
			v.Password = true
		}
	}
	if v.Browser {
		if base := s.baseURL(ctx); base != "" {
			v.Redirect = strings.TrimRight(base, "/") + oauthCallbackPath
		} else {
			v.Missing = "Set the address of this service under This service first: the service redirects the browser back to it."
		}
	}
	return v
}

// oauthField returns the oauth credential of key that offers flow.
func (s *Server) oauthField(ctx context.Context, key, flow string) (secrets.Field, error) {
	f, ok := s.catalog(ctx).Lookup(key)
	if !ok {
		return f, &route.HTTPError{Status: http.StatusNotFound, Msg: "no credential named " + key}
	}
	if f.Kind != secrets.KindOAuth {
		return f, badRequest("%s is not an OAuth credential", key)
	}
	browser := slices.Contains(f.OAuth, provider.FlowPKCE) || slices.Contains(f.OAuth, provider.FlowAuthorizationCode)
	if !slices.Contains(f.OAuth, flow) && (flow != "code" || !browser) {
		return f, badRequest("%s cannot be connected with the %s flow", key, flow)
	}
	if s.o.Secrets == nil {
		return f, errNoStore
	}
	if v, o := secrets.ConfigValue(s.o.Config, key); v != "" {
		return f, conflict("%s is set by %s and cannot be changed here", key, originText(o))
	}
	return f, nil
}

// oauthClient builds the OAuth client for f with the client id and secret that its instance
// stores next to it. redirect may be empty for flows that need none.
func (s *Server) oauthClient(ctx context.Context, f secrets.Field, redirect string) (*oauth.Client, error) {
	if f.Spec == nil {
		return nil, badRequest("%s has no OAuth endpoints", f.Key)
	}
	prefix := f.Key[:strings.LastIndex(f.Key, ".")+1]
	c := &oauth.Client{AuthURL: f.Spec.AuthURL, TokenURL: f.Spec.TokenURL, Scopes: f.Spec.Scopes, PKCEPlain: f.Spec.PKCEPlain,
		RedirectURL: redirect, HTTP: s.o.HTTP, Now: s.now}
	var err error
	if f.Spec.ClientIDKey != "" {
		if c.ClientID, err = s.secretValue(ctx, prefix+f.Spec.ClientIDKey); err != nil {
			return nil, err
		}
		if c.ClientID == "" {
			return nil, badRequest("set the client id (%s) first", prefix+f.Spec.ClientIDKey)
		}
	}
	if f.Spec.ClientSecretKey != "" {
		if c.ClientSecret, err = s.secretValue(ctx, prefix+f.Spec.ClientSecretKey); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// saveOAuthToken stores a token set under the credential's name.
func (s *Server) saveOAuthToken(ctx context.Context, key string, t oauth.Token) error {
	if t.SavedAt.IsZero() {
		t.SavedAt = s.now().UTC()
	}
	if err := s.o.Secrets.Set(ctx, key, t.Encode(), route.Actor(ctx)); err != nil {
		return err
	}
	s.credentialChanged(ctx, key)
	s.log.Info("credential changed", "key", key, "action", "oauth", "by", route.Actor(ctx))
	return nil
}

// oauthErr shortens an error of the token endpoint for the page.
func oauthErr(err error) error {
	var oe *oauth.Error
	if errors.As(err, &oe) {
		return badRequest("%s", oe.Error())
	}
	return badRequest("the service could not be reached: %v", err)
}

// formOAuthStart sends the browser to the service's authorization page.
func (s *Server) formOAuthStart(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	f, err := s.oauthField(r.Context(), key, "code")
	if err == nil {
		var loc string
		if loc, err = s.oauthStartURL(r.Context(), f); err == nil {
			http.Redirect(w, r, loc, http.StatusSeeOther) //nolint:gosec // G710: loc is the provider's authorize URL, built server-side by oauthStartURL
			return nil
		}
	}
	return formErr(w, r, target, err)
}

func (s *Server) oauthStartURL(ctx context.Context, f secrets.Field) (string, error) {
	base := s.baseURL(ctx)
	if base == "" {
		return "", badRequest("set the public address (base_url) first; the service redirects the browser back to it")
	}
	c, err := s.oauthClient(ctx, f, strings.TrimRight(base, "/")+oauthCallbackPath)
	if err != nil {
		return "", err
	}
	verifier := ""
	if slices.Contains(f.OAuth, provider.FlowPKCE) {
		if verifier, err = oauth.NewVerifier(); err != nil {
			return "", err
		}
	}
	state, err := s.flows.Begin(f.Key, verifier)
	if err != nil {
		return "", badRequest("%v", err)
	}
	loc, err := c.AuthCodeURL(state, verifier)
	if err != nil {
		return "", badRequest("%v", err)
	}
	return loc, nil
}

// completeCode trades an authorization code for a token and stores it.
func (s *Server) completeCode(ctx context.Context, f secrets.Field, code, verifier string) error {
	redirect := ""
	if base := s.baseURL(ctx); base != "" {
		redirect = strings.TrimRight(base, "/") + oauthCallbackPath
	}
	c, err := s.oauthClient(ctx, f, redirect)
	if err != nil {
		return err
	}
	t, err := c.Exchange(ctx, code, verifier)
	if err != nil {
		return oauthErr(err)
	}
	return s.saveOAuthToken(ctx, f.Key, t)
}

// oauthCallback receives the browser after the user authorized (or refused) the application.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	p, ok := s.flows.Take(q.Get("state"))
	if !ok {
		redirect(w, r, overviewPath, "", "That authorization has expired or was not started here. Start it again.")
		return nil
	}
	target := s.cardLink(r.Context(), p.Key)
	if e := q.Get("error"); e != "" {
		redirectAt(w, r, target, "", "The service refused access: "+e)
		return nil
	}
	f, err := s.oauthField(r.Context(), p.Key, "code")
	if err == nil {
		err = s.completeCode(r.Context(), f, q.Get("code"), p.Verifier)
	}
	if err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Connected.", "")
	return nil
}

// formOAuthPaste takes what the user pastes: a token (pin flow) or the code, or the whole
// redirect address, of a browser flow that could not reach this service.
func (s *Server) formOAuthPaste(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	err := s.pasteToken(r.Context(), key, r.PostFormValue("flow"), r.PostFormValue("value"))
	if err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Connected.", "")
	return nil
}

func (s *Server) pasteToken(ctx context.Context, key, flow, value string) error {
	if flow != "pin" {
		flow = "code"
	}
	f, err := s.oauthField(ctx, key, flow)
	if err != nil {
		return err
	}
	if flow == "pin" {
		v, err := secrets.Normalize(value)
		if err != nil {
			return badRequest("%s: %v", key, err)
		}
		t, err := oauth.Parse(v)
		if err != nil {
			return badRequest("%s: want the token or its JSON", key)
		}
		return s.saveOAuthToken(ctx, key, t)
	}
	code, state, err := oauth.ParsePaste(value)
	if err != nil {
		return badRequest("%v", err)
	}
	if state == "" {
		state, _ = s.flows.Latest(key)
	}
	p, ok := s.flows.Take(state)
	if !ok || p.Key != key {
		return badRequest("There is no waiting authorization. Start the browser flow first, then paste the address it ends on.")
	}
	return s.completeCode(ctx, f, code, p.Verifier)
}

// formOAuthPassword exchanges a user name and password for a token. The password is not kept.
func (s *Server) formOAuthPassword(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	f, err := s.oauthField(r.Context(), key, provider.FlowPassword)
	if err == nil {
		var c *oauth.Client
		if c, err = s.oauthClient(r.Context(), f, ""); err == nil {
			var t oauth.Token
			if t, err = c.Password(r.Context(), strings.TrimSpace(r.PostFormValue("username")), r.PostFormValue("password")); err != nil {
				err = oauthErr(err)
			} else {
				err = s.saveOAuthToken(r.Context(), key, t)
			}
		}
	}
	if err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Connected.", "")
	return nil
}

// formOAuthRefresh refreshes the token now instead of when it is next used.
func (s *Server) formOAuthRefresh(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	if err := s.refreshToken(r.Context(), key); err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Refreshed.", "")
	return nil
}

func (s *Server) refreshToken(ctx context.Context, key string) error {
	f, ok := s.catalog(ctx).Lookup(key)
	if !ok || f.Kind != secrets.KindOAuth {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "no OAuth credential named " + key}
	}
	if s.o.Secrets == nil {
		return errNoStore
	}
	if v, o := secrets.ConfigValue(s.o.Config, key); v != "" {
		return conflict("%s is set by %s and cannot be changed here", key, originText(o))
	}
	raw, err := s.secretValue(ctx, key)
	if err != nil {
		return err
	}
	t, err := oauth.Parse(raw)
	if err != nil || t.RefreshToken == "" {
		return badRequest("%s has no refresh token; connect it again", key)
	}
	c, err := s.oauthClient(ctx, f, "")
	if err != nil {
		return err
	}
	nt, err := c.Refresh(ctx, t.RefreshToken)
	if err != nil {
		return oauthErr(err)
	}
	return s.saveOAuthToken(ctx, key, nt)
}
