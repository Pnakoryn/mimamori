// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// AniList connect: paste a token (the pin flow of docs/DESIGN.md, which needs no public
// address), or, when base_url and the client secret are configured, let AniList redirect
// back to /auth/anilist/callback with an authorization code. The token is sealed in the
// secret store; the AniList client reads it for every request, so it applies at once.

const (
	settingOAuthState = "anilist.oauth_state"
	oauthStateTTL     = 10 * time.Minute
)

// oauthState is the pending authorization-code connect, kept server-side: the callback
// trusts nothing on its URL but the state it compares with this one.
type oauthState struct {
	State   string    `json:"state"`
	Expires time.Time `json:"expires"`
	// Return is the page the callback goes back to (a wizard step, else the card); Redirect
	// is the redirect URI sent to AniList, which the code exchange must repeat.
	Return   string `json:"return,omitempty"`
	Redirect string `json:"redirect,omitempty"`
}

// aniListCard is what the AniList card shows beyond its credential rows.
type aniListCard struct {
	// Source is where the token in use comes from: "config", "stored" or "" (none).
	Source string
	// Origin says how the configuration sets it ("the environment variable X", ...).
	Origin    string
	User      string
	UserID    int
	SavedAt   *time.Time
	ExpiresAt *time.Time
	Expired   bool

	ClientID bool // anilist.client_id is set
	PinURL   string
	// CodeFlow is true when base_url, the client id and the client secret are all set.
	CodeFlow    bool
	CallbackURL string // what to register with the API client when base_url is set
	CodeMissing []string
	RegisterPin string
}

// baseURLView feeds the base_url form of the settings and AniList pages.
type baseURLView struct {
	// URL is the address in force; Source is "config" (read-only), "stored" or "".
	URL, Source string
	// Typed is the address of a refused save; it wins over URL and Suggest. Errs are its
	// errors by field name.
	Typed string
	Errs  formErrs
	// Suggest is the address this page was reached at, when it differs from URL and
	// base_url may be set here.
	Suggest string
	// Return is the page the form comes back to.
	Return string
}

// aniListBack is where the AniList forms come back to: the wizard step or the card.
func (s *Server) aniListBack(r *http.Request) string {
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		return rt
	}
	return connLink(secrets.GroupAniList)
}

func (s *Server) anilistClient(token anilist.TokenFunc) *anilist.Client {
	return anilist.New(anilist.Options{URL: s.o.AniListURL, HTTPClient: s.o.HTTP, Token: token})
}

// baseURL is the address in force (the configuration's, else the one stored through the UI).
func (s *Server) baseURL(ctx context.Context) string { return s.effective(ctx).BaseURL }

func (s *Server) callbackURL(ctx context.Context) string {
	if b := s.baseURL(ctx); b != "" {
		return strings.TrimRight(b, "/") + anilist.CallbackPath
	}
	return ""
}

// connectRedirect is the redirect URI the authorization-code flow sends: the callback under
// base_url, else under the address this request reached the service at when that is not a
// loopback one (AniList sends the browser back there, so a LAN address works). "" when
// neither: the instance has no address AniList could send a browser back to.
func (s *Server) connectRedirect(r *http.Request) string {
	if cb := s.callbackURL(r.Context()); cb != "" {
		return cb
	}
	if o := requestOrigin(r); o != "" && !loopbackHost(r.Host) {
		return o + anilist.CallbackPath
	}
	return ""
}

// loopbackHost reports whether the host (with or without a port) names this machine only.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// requestOrigin is scheme and host as this request reached the service (forwarded
// headers are not read: behind a TLS-terminating proxy, set base_url).
func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if r.Host == "" {
		return ""
	}
	return scheme + "://" + r.Host
}

// baseURLState reports the address in force, where it comes from, and the address of the
// request when base_url may be set to it.
func (s *Server) baseURLState(r *http.Request) (url, source, suggest string, err error) {
	v, err := settings.Get(context.WithoutCancel(r.Context()), s.o.Store, s.o.Config, "base_url")
	if err != nil {
		return "", "", "", err
	}
	if v.Value != "" {
		url, source = v.Value, v.Source
	}
	if sg := requestOrigin(r); sg != "" && sg != strings.TrimRight(url, "/") {
		suggest = sg
	}
	return url, source, suggest, nil
}

// formBaseURL stores base_url (an empty value clears it).
func (s *Server) formBaseURL(w http.ResponseWriter, r *http.Request) error {
	if err := s.saveBaseURL(r.Context(), r.PostFormValue("base_url")); err != nil {
		var he *route.HTTPError
		if !errors.As(err, &he) || he.Status >= 500 {
			return err
		}
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.Base.Typed = strings.TrimSpace(r.PostFormValue("base_url"))
		d.Base.Errs = formErrs{"base_url": "An address looks like http://host:8080."}.finish()
		s.renderSystem(w, r, d)
		return nil
	}
	redirectAt(w, r, systemPath+"#address", "Address saved. It applies at once.", "")
	return nil
}

func (s *Server) saveBaseURL(ctx context.Context, raw string) error {
	if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, map[string]string{"base_url": raw}); err != nil {
		return badRequest("%v", err)
	}
	s.log.Info("base_url changed", "by", route.Actor(ctx))
	return nil
}

func (s *Server) aniListCard(ctx context.Context) (*aniListCard, error) {
	cfg := s.o.Config
	clientID := s.effective(ctx).AniList.ClientID
	clientSecret, err := s.secretValue(ctx, "anilist.client_secret")
	if err != nil {
		return nil, err
	}
	d := &aniListCard{ClientID: clientID != "", RegisterPin: anilist.PinRedirect, CallbackURL: s.callbackURL(ctx)}
	if d.ClientID {
		d.PinURL = anilist.AuthorizeURL(clientID)
	}
	if s.baseURL(ctx) == "" {
		d.CodeMissing = append(d.CodeMissing, "the address of this service")
	}
	if clientID == "" {
		d.CodeMissing = append(d.CodeMissing, "the API client id")
	}
	if clientSecret == "" {
		d.CodeMissing = append(d.CodeMissing, "the API client secret")
	}
	d.CodeFlow = len(d.CodeMissing) == 0

	st, err := anilist.LoadToken(ctx, s.o.Secrets)
	switch tok, origin := cfg.SecretValue(anilist.SettingToken); {
	case tok != "":
		d.Source, d.Origin = "config", originText(origin)
		if exp, ok := anilist.TokenExpiry(tok.Reveal()); ok {
			d.ExpiresAt = &exp
		}
	case err == nil && st.AccessToken != "":
		d.Source = "stored"
		d.User, d.UserID, d.SavedAt, d.ExpiresAt = st.UserName, st.UserID, &st.SavedAt, st.ExpiresAt
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	if d.ExpiresAt != nil {
		d.Expired = !d.ExpiresAt.After(s.now())
	}
	return d, nil
}

// refusedError is AniList's reason for not accepting a token; nothing is stored then.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return e.reason }

// saveToken checks the token with AniList and stores it together with who it belongs to.
// A *refusedError means AniList did not accept the token; other errors are failures to store it.
func (s *Server) saveToken(ctx context.Context, token string, expires *time.Time) (anilist.User, error) {
	user, err := s.anilistClient(anilist.StaticToken(token)).Viewer(ctx)
	if err != nil {
		return anilist.User{}, &refusedError{err.Error()}
	}
	s.noteAniList(nil)
	rec := anilist.StoredToken{AccessToken: token, SavedAt: s.now().UTC(), ExpiresAt: expires, UserID: user.ID, UserName: user.Name}
	if rec.ExpiresAt == nil {
		if exp, ok := anilist.TokenExpiry(token); ok {
			rec.ExpiresAt = &exp
		}
	}
	return user, anilist.SaveStoredToken(ctx, s.o.Secrets, rec, route.Actor(ctx))
}

// aniListFields are the form fields of the AniList card and of the wizard's paste form.
var aniListFields = []string{"anilist_client_id", "anilist_client_secret", "anilist_token"}

// hasAniListFields reports whether a parsed form carries any of the AniList fields.
func hasAniListFields(form url.Values) bool {
	return slices.ContainsFunc(aniListFields, form.Has)
}

// saveAniList is the one Save of the AniList card (and of the wizard's paste form): it stores
// what the form holds (storeAniList), then verifies the token in force with AniList. It
// returns the message for the page; an *route.HTTPError below 500 is the user's to fix.
func (s *Server) saveAniList(ctx context.Context, form url.Values) (string, error) {
	user, err := s.storeAniList(ctx, form)
	if err != nil {
		return "", err
	}
	if user == nil {
		a, err := s.aniListCard(ctx)
		if err != nil {
			return "", err
		}
		if a.Source == "" {
			return "Saved. AniList is not connected yet: connect it or paste a token.", nil
		}
		cfgTok, _ := s.o.Config.SecretValue(anilist.SettingToken)
		u, err := s.anilistClient(anilist.TokenSource(cfgTok.Reveal(), s.o.Secrets)).Viewer(ctx)
		s.noteAniList(err)
		if err != nil {
			return "", badRequest("Saved, but AniList did not accept the token in use: %v", err)
		}
		user = &u
	}
	return "Saved. Connected as " + user.Name + ".", nil
}

// storeAniList stores the client id, the client secret and the pasted token the form holds;
// a field the form lacks, and an empty secret or token, keep what is stored. Everything is
// checked before anything is stored, and a token AniList refuses leaves nothing stored. The
// user is the account of the pasted token, nil without one.
func (s *Server) storeAniList(ctx context.Context, form url.Values) (*anilist.User, error) {
	var secret, token string
	var err error
	if v := strings.TrimSpace(form.Get("anilist_client_secret")); v != "" {
		if secret, err = s.checkSecret(ctx, "anilist.client_secret", v); err != nil {
			return nil, err
		}
	}
	if v := strings.TrimSpace(form.Get("anilist_token")); v != "" {
		if token, err = s.checkSecret(ctx, anilist.SettingToken, v); err != nil {
			return nil, err
		}
	}
	var clientID *string
	if form.Has("anilist_client_id") {
		if v := strings.TrimSpace(form.Get("anilist_client_id")); v != s.effective(ctx).AniList.ClientID {
			clientID = &v
		}
	}
	var user *anilist.User
	if token != "" {
		u, err := s.saveToken(ctx, token, nil)
		if refused := new(refusedError); errors.As(err, &refused) {
			return nil, badRequest("AniList did not accept that token: %s", refused.reason)
		}
		if err != nil {
			return nil, err
		}
		user = &u
		s.log.Info("credential changed", "key", anilist.SettingToken, "action", "set", "by", route.Actor(ctx))
	}
	if clientID != nil {
		if err := s.saveConnection(ctx, nil, nil, clientID); err != nil {
			return nil, err
		}
	}
	if secret != "" {
		if err := s.o.Secrets.Set(ctx, "anilist.client_secret", secret, route.Actor(ctx)); err != nil {
			return nil, err
		}
		s.log.Info("credential changed", "key", "anilist.client_secret", "action", "set", "by", route.Actor(ctx))
	}
	return user, nil
}

// formAniListSave is the Save of the AniList card.
func (s *Server) formAniListSave(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	msg, err := s.saveAniList(r.Context(), r.PostForm)
	if he := new(route.HTTPError); errors.As(err, &he) && he.Status < 500 {
		return s.refuseAniList(w, r, he)
	}
	if err != nil {
		return err
	}
	redirectAt(w, r, s.aniListBack(r), msg, "")
	return nil
}

// aniListErrFields maps the prefix of a refusal to the input it belongs to.
var aniListErrFields = map[string]string{"anilist.client_id": "anilist_client_id",
	"anilist.client_secret": "anilist_client_secret", "anilist.token": "anilist_token"}

// refuseAniList shows the Lists page again, or setup step 2 when the card was posted from
// there, with what was typed in the card and the refusal at its field (docs/UI.md, Form
// errors). The secret and the token never come back.
func (s *Server) refuseAniList(w http.ResponseWriter, r *http.Request, he *route.HTTPError) error {
	errs := aniListErrs(he)
	if r.PostFormValue("return") == "/setup?step=2" {
		d, err := s.setupPageData(r, 2, nil)
		if err != nil {
			return err
		}
		keepAniList(r, d.Cards, errs)
		s.showSetup(w, r, http.StatusOK, d)
		return nil
	}
	d, err := s.listsData(r, nil)
	if err != nil {
		return err
	}
	for i := range d.Sections {
		keepAniList(r, d.Sections[i].Cards, errs)
	}
	s.render(w, r, http.StatusOK, "lists", "Lists", "lists", d)
	return nil
}

// keepAniList puts the errors and the client id typed on the AniList card among cards.
func keepAniList(r *http.Request, cards []connCard, errs formErrs) {
	for i := range cards {
		if c := &cards[i]; c.Form == "anilist" {
			c.Errs = errs
			if r.PostForm.Has("anilist_client_id") {
				c.Conn.AniListClientID = strings.TrimSpace(r.PostFormValue("anilist_client_id"))
			}
		}
	}
}

// aniListErrs puts a refused save of the AniList card at its fields.
func aniListErrs(he *route.HTTPError) formErrs {
	msg := he.Msg
	switch {
	case he.Status == http.StatusConflict: // "<key> is set by the configuration ..."
		msg = strings.Fields(msg)[0] + ": This value is set by the configuration and cannot be changed here."
	case strings.HasPrefix(msg, "AniList did not accept"):
		msg = anilist.SettingToken + ": " + msg
	}
	errs := formErrs{}
	errs.splitErrors([]string{msg}, aniListErrFields)
	if errs[""] == "" { // "" holds a save that happened: "Saved, but AniList did not accept ..."
		errs = errs.finish()
	} else if strings.HasPrefix(errs[""], "Saved, but") {
		errs.partial()
	}
	return errs
}

// formAniListDisconnect forgets the stored token. A token from the config file stays.
func (s *Server) formAniListDisconnect(w http.ResponseWriter, r *http.Request) error {
	if err := anilist.DeleteToken(r.Context(), s.o.Secrets, route.Actor(r.Context())); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	s.noteTest(secrets.GroupAniList, nil)
	s.log.Info("credential changed", "key", anilist.SettingToken, "action", "clear", "by", route.Actor(r.Context()))
	msg := "The stored token is gone."
	if s.o.Config.AniList.Token != "" {
		msg += " The token set by the configuration is still in use."
	}
	redirect(w, r, s.aniListBack(r), msg, "")
	return nil
}

func (s *Server) oauth(ctx context.Context) (anilist.OAuth, error) {
	secret, err := s.secretValue(ctx, "anilist.client_secret")
	return anilist.OAuth{ClientID: s.effective(ctx).AniList.ClientID, ClientSecret: secret,
		RedirectURI: s.callbackURL(ctx), TokenURL: s.o.AniListTokenURL, HTTP: s.o.HTTP}, err
}

// formAniListConnect starts the authorization-code flow: it stores the client id and
// secret the form holds (the wizard asks for them next to the button), remembers a random
// state together with the page to come back to, and sends the browser to AniList.
func (s *Server) formAniListConnect(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	ctx, back := r.Context(), s.aniListBack(r)
	if form := r.PostForm; hasAniListFields(form) {
		form.Del("anilist_token") // only the id and the secret: the token is what this flow gets
		if _, err := s.storeAniList(ctx, form); err != nil {
			if he := new(route.HTTPError); errors.As(err, &he) && he.Status < 500 {
				redirect(w, r, back, "", he.Msg)
				return nil
			}
			return err
		}
	}
	o, err := s.oauth(ctx)
	if err != nil {
		return err
	}
	o.RedirectURI = s.connectRedirect(r)
	if o.RedirectURI == "" || o.ClientID == "" || o.ClientSecret == "" {
		redirect(w, r, back, "", "The callback flow needs the address of this service (base_url) and the client id and secret on the AniList card (Settings, Lists).")
		return nil
	}
	state, err := randomString(24)
	if err != nil {
		return err
	}
	if err := s.o.Store.SetSettingJSON(ctx, settingOAuthState,
		oauthState{State: state, Expires: s.now().Add(oauthStateTTL), Return: back, Redirect: o.RedirectURI}); err != nil {
		return err
	}
	http.Redirect(w, r, anilist.AuthorizeCodeURL(o.ClientID, o.RedirectURI, state), http.StatusSeeOther) //nolint:gosec // G710: AniList's fixed authorize URL; the request only reaches its query
	return nil
}

// anilistCallback receives the authorization code. The request is a navigation from
// anilist.co, so the session cookie (SameSite=Lax) comes along; the state ties the
// answer to the connect click made in this service.
func (s *Server) anilistCallback(w http.ResponseWriter, r *http.Request) error {
	ctx, q := r.Context(), r.URL.Query()
	var want oauthState
	err := s.o.Store.GetSettingJSON(ctx, settingOAuthState, &want)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	_ = s.o.Store.DeleteSetting(ctx, settingOAuthState) // single use
	// Where to go back to and what was sent come from the stored state, never from the URL;
	// the return page is checked again all the same.
	back, sent := connLink(secrets.GroupAniList), want.Redirect
	if wizardReturn.MatchString(want.Return) {
		back = want.Return
	}
	if sent == "" {
		sent = s.callbackURL(ctx)
	}
	got := q.Get("state")
	if e := q.Get("error"); e != "" {
		redirect(w, r, back, "", oauthProblem(e, q.Get("error_description"), sent))
		return nil
	}
	if want.State == "" || !s.now().Before(want.Expires) || subtle.ConstantTimeCompare([]byte(got), []byte(want.State)) != 1 {
		redirect(w, r, back, "", "The AniList answer did not match a connect started here (or it took too long). Start again.")
		return nil
	}
	code := q.Get("code")
	if code == "" {
		redirect(w, r, back, "", "AniList sent no authorization code.")
		return nil
	}
	o, err := s.oauth(ctx)
	if err != nil {
		return err
	}
	o.RedirectURI = sent
	token, expires, err := o.Exchange(ctx, code)
	if err != nil {
		redirect(w, r, back, "", exchangeProblem(err, o.RedirectURI))
		return nil
	}
	user, err := s.saveToken(ctx, token, expires)
	if refused := new(refusedError); errors.As(err, &refused) {
		redirect(w, r, back, "", "AniList did not accept the new token: "+refused.reason)
		return nil
	}
	if err != nil {
		return err
	}
	s.log.Info("credential changed", "key", anilist.SettingToken, "action", "set", "by", route.Actor(ctx))
	redirect(w, r, back, "Connected as "+user.Name+".", "")
	return nil
}

// mismatchHint is what to check when AniList turns the callback flow down: the redirect URL
// registered with the API client must be the one this service sent, character for
// character, and the client must be registered for this flow and not for the pin one.
func mismatchHint(sent string) string {
	if sent == "" {
		sent = "(base_url is not set)"
	}
	return " This usually means the redirect URL registered with your AniList API client is not the one this service sent, or the client is registered for the pin flow. " +
		"This service sent " + sent + "; register exactly that at anilist.co/settings/developer (or choose the pin flow above if you registered " + anilist.PinRedirect + ")."
}

// oauthProblem words the error AniList put on the callback URL (error, error_description).
func oauthProblem(code, desc, sent string) string {
	msg := "AniList refused the authorization (" + code + ")"
	if desc != "" {
		msg += ": " + desc
	}
	msg += "."
	if code == "access_denied" {
		return msg + " Nothing was stored; connect again and choose Authorize on AniList."
	}
	return msg + mismatchHint(sent)
}

// exchangeProblem words a failed code-for-token exchange.
func exchangeProblem(err error, sent string) string {
	return err.Error() + "." + mismatchHint(sent)
}
