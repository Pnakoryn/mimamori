// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Credentials (docs/API.md, "Credentials"): the secrets of internal/secrets plus the
// qBittorrent URL and user name and the AniList client id, which are plain settings stored
// as tuning overrides. Values are write-only: nothing here ever sends a secret back, not
// even to the admin; responses say whether it is set, where it comes from and when it
// changed. A secret set by the configuration (environment, *_file, config file) wins and
// is read-only here. The components read credentials through providers at the start of
// every run (qBittorrent, notifications) or every request (AniList), so a change applies
// without a restart.

// originText says where the configuration takes a secret from, for the UI.
func originText(o config.Origin) string {
	switch o.Kind {
	case config.OriginEnv:
		return "the environment variable " + o.Ref
	case config.OriginFile:
		return "the file " + o.Ref
	}
	return "the config file"
}

// secretValue is the credential in use for key (configuration, else the store).
func (s *Server) secretValue(ctx context.Context, key string) (string, error) {
	return secrets.Value(ctx, s.o.Secrets, s.o.Config, key)
}

// errNoStore answers when the server was built without a secret store.
var errNoStore = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "the secret store is not available"}

// checkSecret validates a credential the way setSecret does, without storing it, and
// returns the normalized value. A form that stores other settings with the credential
// calls it first, so a rejected credential leaves nothing stored.
func (s *Server) checkSecret(ctx context.Context, key, value string) (string, error) {
	f, ok := s.catalog(ctx).Lookup(key)
	if !ok {
		return "", &route.HTTPError{Status: http.StatusNotFound, Msg: "no credential named " + key}
	}
	if s.o.Secrets == nil {
		return "", errNoStore
	}
	if v, o := secrets.ConfigValue(s.o.Config, key); v != "" {
		return "", conflict("%s is set by %s and cannot be changed here", key, originText(o))
	}
	v, err := secrets.Normalize(value)
	if err != nil {
		return "", badRequest("%s: %v", key, err)
	}
	if f.Kind == secrets.KindURL && config.CheckHTTPURL(v) != nil {
		// The URL is a secret: do not repeat it.
		return "", badRequest("%s: must be an http(s) URL with a host", key)
	}
	if f.Kind == secrets.KindOAuth {
		if _, err := oauth.Parse(v); err != nil {
			return "", badRequest("%s: want the token or its JSON", key)
		}
	}
	return v, nil
}

// setSecret validates and stores a credential. The AniList token is checked with AniList
// first and stored with its record, like the AniList page does.
func (s *Server) setSecret(ctx context.Context, key, value string) error {
	v, err := s.checkSecret(ctx, key, value)
	if err != nil {
		return err
	}
	if key == anilist.SettingToken {
		if _, err := s.saveToken(ctx, strings.TrimSpace(v), nil); err != nil {
			if refused := new(refusedError); errors.As(err, &refused) {
				return badRequest("AniList did not accept the token: %s", refused.reason)
			}
			return err
		}
	} else {
		if err := s.o.Secrets.Set(ctx, key, v, route.Actor(ctx)); err != nil {
			return err
		}
		s.credentialChanged(ctx, key) // saveToken has tested the AniList token
	}
	s.log.Info("credential changed", "key", key, "action", "set", "by", route.Actor(ctx))
	return nil
}

// clearSecret removes a stored credential; store.ErrNotFound when none is stored.
func (s *Server) clearSecret(ctx context.Context, key string) error {
	if _, ok := s.catalog(ctx).Lookup(key); !ok {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "no credential named " + key}
	}
	if s.o.Secrets == nil {
		return errNoStore
	}
	var err error
	if key == anilist.SettingToken {
		err = anilist.DeleteToken(ctx, s.o.Secrets, route.Actor(ctx))
	} else {
		err = s.o.Secrets.Clear(ctx, key, route.Actor(ctx))
	}
	if err != nil {
		return err
	}
	s.credentialChanged(ctx, key)
	s.log.Info("credential changed", "key", key, "action", "clear", "by", route.Actor(ctx))
	return nil
}

// connection are the plain connection settings of the credentials page.
// connection is the connection settings in effect.
func (s *Server) connection(ctx context.Context) api.Connection {
	eff := s.effective(ctx)
	return api.Connection{QBitURL: eff.QBittorrent.URL, QBitUsername: eff.QBittorrent.Username, AniListClientID: eff.AniList.ClientID}
}

// saveConnection stores the fields that are set (nil leaves a field as it is).
func (s *Server) saveConnection(ctx context.Context, url, user, clientID *string) error {
	vals := map[string]string{}
	for k, in := range map[string]*string{"qbittorrent.url": url, "qbittorrent.username": user, "anilist.client_id": clientID} {
		if in != nil {
			vals[k] = *in
		}
	}
	if url != nil && strings.TrimSpace(*url) != "" {
		if err := config.CheckHTTPURL(strings.TrimSpace(*url)); err != nil {
			return badRequest("qbittorrent_url: %v", err)
		}
	}
	if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, vals); err != nil {
		return badRequest("%v", err)
	}
	s.log.Info("connection settings changed", "by", route.Actor(ctx))
	return nil
}

// testCredentials runs the doctor checks of a credential group with the credentials the
// service uses now.
func (s *Server) testCredentials(ctx context.Context, group string) (*doctor.Report, error) {
	rep, err := s.runCredentialTest(ctx, group)
	if err == nil {
		s.noteTest(group, rep)
		s.noteClientTest(ctx, group, rep)
	}
	return rep, err
}

func (s *Server) runCredentialTest(ctx context.Context, group string) (*doctor.Report, error) {
	switch group {
	case secrets.GroupQBittorrent:
		return s.qbitTest(ctx), nil
	case secrets.GroupAniList, secrets.GroupNotify:
		return doctor.Run(ctx, doctor.Options{Config: s.o.Config, Store: s.o.Store, Secrets: s.o.Secrets,
			AniListURL: s.o.AniListURL, HTTP: s.o.HTTP, Only: []string{group}}), nil
	}
	if inst, ok := s.groupInstance(ctx, group); ok {
		return s.checkInstance(ctx, inst), nil
	}
	return nil, &route.HTTPError{Status: http.StatusNotFound, Msg: "no credential group named " + group}
}

// statusOf is the status of the credential key.
func (s *Server) statusOf(ctx context.Context, key string) (secrets.CredentialStatus, error) {
	sts, err := s.statuses(ctx)
	if err != nil {
		return secrets.CredentialStatus{}, err
	}
	for _, st := range sts {
		if st.Key == key {
			return st, nil
		}
	}
	return secrets.CredentialStatus{}, store.ErrNotFound
}

// --- UI ---

type credentialGroup struct {
	Key, Title string
	Rows       []credentialRow
	Test       *doctor.GroupReport
	// CanTest shows the test button; TestLabel is its text.
	CanTest   bool
	TestLabel string
	// Generated is true for the form of an adapter instance (rendered from its declaration).
	Generated bool
}

type credentialRow struct {
	secrets.CredentialStatus
	// Where is the source in words ("the environment variable X", "set here").
	Where string
	// OAuth is set for oauth credentials.
	OAuth *oauthView
}

type credentialsPageData struct {
	Groups     []credentialGroup
	Connection api.Connection
	Audit      []store.SecretAudit
	NoStore    bool
}

var groupTitles = []struct{ key, title string }{
	{secrets.GroupQBittorrent, "qBittorrent"}, {secrets.GroupAniList, "AniList"}, {secrets.GroupNotify, "Notifications"},
}

func (s *Server) credentialsData(ctx context.Context, test *doctor.GroupReport) (credentialsPageData, error) {
	sts, err := s.statuses(ctx)
	if err != nil {
		return credentialsPageData{}, err
	}
	d := credentialsPageData{Connection: s.connection(ctx), NoStore: s.o.Secrets == nil}

	// The built-in groups come first, then one group per adapter instance, in the order the
	// instances are configured.
	var order []credentialGroup
	for _, g := range groupTitles {
		order = append(order, credentialGroup{Key: g.key, Title: g.title, CanTest: true,
			TestLabel: map[string]string{secrets.GroupQBittorrent: "Test the login", secrets.GroupAniList: "Test the token"}[g.key]})
	}
	for _, st := range sts {
		if !slices.ContainsFunc(order, func(g credentialGroup) bool { return g.Key == st.Group }) {
			order = append(order, credentialGroup{Key: st.Group, Title: st.Title, Generated: true})
		}
	}
	insts := s.instances(ctx)
	for _, cg := range order {
		if cg.TestLabel == "" && !cg.Generated {
			cg.TestLabel = "Send a test notification"
		}
		if cg.Generated {
			if inst, ok := s.groupInstanceIn(insts, cg.Key); ok && s.reg().Checkable(inst, s.deps(ctx)) {
				cg.CanTest, cg.TestLabel = true, "Test the connection"
			}
		}
		if test != nil && test.Group == cg.Key {
			cg.Test = test
		}
		for _, st := range sts {
			if st.Group != cg.Key {
				continue
			}
			row := credentialRow{CredentialStatus: st}
			switch {
			case st.ReadOnly:
				_, o := secrets.ConfigValue(s.o.Config, st.Key)
				row.Where = originText(o)
			case st.Set:
				row.Where = "set here"
			}
			if st.Kind == secrets.KindOAuth {
				row.OAuth = s.oauthView(ctx, st)
			}
			cg.Rows = append(cg.Rows, row)
		}
		d.Groups = append(d.Groups, cg)
	}
	if s.o.Secrets != nil {
		if d.Audit, err = s.o.Secrets.Audit(ctx, 10); err != nil {
			return credentialsPageData{}, err
		}
	}
	return d, nil
}

// formErr turns an expected failure into a redirect with its message; other errors pass.
func formErr(w http.ResponseWriter, r *http.Request, target string, err error) error {
	var he *route.HTTPError
	if errors.As(err, &he) && he.Status < 500 {
		redirectAt(w, r, target, "", he.Msg)
		return nil
	}
	if errors.Is(err, store.ErrNotFound) {
		redirectAt(w, r, target, "", "Nothing is stored.")
		return nil
	}
	return err
}

func (s *Server) formCredential(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	if err := s.setSecret(r.Context(), key, r.PostFormValue("value")); err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Saved. It applies to the next run; no restart is needed.", "")
	return nil
}

func (s *Server) formCredentialClear(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	target := s.cardTarget(r, key)
	if err := s.clearSecret(r.Context(), key); err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Removed.", "")
	return nil
}

func (s *Server) formConnection(w http.ResponseWriter, r *http.Request) error {
	field := func(name string) *string {
		if _, ok := r.PostForm[name]; !ok {
			return nil
		}
		v := r.PostFormValue(name)
		return &v
	}
	_ = r.ParseForm()
	target := overviewPath
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		target = rt
	}
	if err := s.saveConnection(r.Context(), field("qbittorrent_url"), field("qbittorrent_username"), field("anilist_client_id")); err != nil {
		return formErr(w, r, target, err)
	}
	redirectAt(w, r, target, "Saved. It applies to the next run; no restart is needed.", "")
	return nil
}
