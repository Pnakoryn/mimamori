// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The Jellyfin card edits one jellyfin-type instance of media_servers, by its name: URL, user
// and folder mapping. The API key is a credential row of the card. Saving and removing touch
// only that entry; it applies after a restart. "Add Jellyfin" adds the entry named jellyfin.
const jellyfinType = "jellyfin"

// jellyfinView is the Jellyfin form: the values (as stored, or as typed after an error), the
// errors by field, and the outcome of the last Save.
type jellyfinView struct {
	Configured bool
	Name       string // the instance name; the type for an entry without one
	URL, User  string
	Rows       []config.PathMapping // a blank row last
	Errs       formErrs
	Msg        string
	Test       *doctor.GroupReport
	CSRF       string
}

// inst is the provider instance of the form.
func (v jellyfinView) inst() provider.Instance {
	return provider.Instance{Kind: provider.KindMediaServer, Type: jellyfinType, Name: v.Name}
}

// Group is the instance's credential group, `media_servers.<name>`.
func (v jellyfinView) Group() string {
	return provider.ConfigSection(provider.KindMediaServer) + "." + v.Name
}

// Anchor is the id of the instance's card.
func (v jellyfinView) Anchor() string { return connAnchor(v.Group()) }

// isJellyfin reports whether the media_servers entry is the jellyfin instance with the name
// (an entry without a name is named after its type).
func isJellyfin(tbl map[string]any, name string) bool {
	if t, _ := tbl["type"].(string); t != jellyfinType {
		return false
	}
	n, _ := tbl["name"].(string)
	if n == "" {
		n = jellyfinType
	}
	return n == name
}

// hasJellyfin reports whether any jellyfin-type entry is configured.
func hasJellyfin(cfg *config.Config) bool {
	return slices.ContainsFunc(cfg.MediaServers, func(tbl map[string]any) bool {
		t, _ := tbl["type"].(string)
		return t == jellyfinType
	})
}

// jellyfinFromConfig reads the jellyfin instance with the name from the media_servers setting.
func jellyfinFromConfig(cfg *config.Config, name string) jellyfinView {
	v := jellyfinView{Name: name}
	for _, tbl := range cfg.MediaServers {
		if !isJellyfin(tbl, name) {
			continue
		}
		v.Configured = true
		v.URL, _ = tbl["url"].(string)
		v.User, _ = tbl["user"].(string)
		if b, err := json.Marshal(tbl["path_map"]); err == nil {
			_ = json.Unmarshal(b, &v.Rows)
		}
		break
	}
	v.Rows = append(v.Rows, config.PathMapping{})
	return v
}

// jellyfinViewFor is the form of the named instance for the request.
func jellyfinViewFor(r *http.Request, cfg *config.Config, name string) *jellyfinView {
	v := jellyfinFromConfig(cfg, name)
	if p := route.PrincipalOf(r); p != nil {
		v.CSRF = p.CSRF
	}
	return &v
}

// postedJellyfinName is the instance the form was posted for; jellyfin when it names none.
func postedJellyfinName(r *http.Request) string {
	if n := strings.TrimSpace(r.PostFormValue("name")); n != "" {
		return n
	}
	return jellyfinType
}

// formValues are the posted values, the mapping rows as entered (blank ones included).
func jellyfinFormFromRequest(r *http.Request, v *jellyfinView) {
	v.URL = strings.TrimSpace(r.PostFormValue("url"))
	v.User = strings.TrimSpace(r.PostFormValue("user"))
	v.Rows = nil
	locals, remotes := r.PostForm["local"], r.PostForm["remote"]
	for i, l := range locals {
		m := config.PathMapping{Local: strings.TrimSpace(l)}
		if i < len(remotes) {
			m.Remote = strings.TrimSpace(remotes[i])
		}
		if m != (config.PathMapping{}) {
			v.Rows = append(v.Rows, m)
		}
	}
}

// validate returns the filled rows and the errors of the form.
func (v *jellyfinView) validate() ([]config.PathMapping, formErrs) {
	errs := formErrs{}
	if v.URL == "" {
		errs.add("url", "the URL is required")
	} else if u, err := url.Parse(v.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs.add("url", `"`+v.URL+`" is not an http(s) address`)
	} else if u.User != nil {
		errs.add("url", "the URL must not hold a user name or password")
	}
	rows := []config.PathMapping{}
	for _, m := range v.Rows {
		switch {
		case m.Local == "" && m.Remote == "":
		case m.Local == "" || m.Remote == "":
			errs.add("path_map", "a folder mapping needs both paths")
		default:
			for _, p := range []string{m.Local, m.Remote} {
				if !strings.HasPrefix(p, "/") {
					errs.add("path_map", `"`+p+`" is not an absolute path`)
				}
			}
			rows = append(rows, m)
		}
	}
	return rows, errs.finish()
}

// formJellyfinCard saves the instance, then runs its connection test. A failing test does
// not undo the save.
func (s *Server) formJellyfinCard(w http.ResponseWriter, r *http.Request) error {
	_ = r.ParseForm()
	ctx := r.Context()
	name := postedJellyfinName(r)
	d, err := s.libraryData(r, nil)
	if err != nil {
		return err
	}
	v := d.jellyfin(name)
	if v == nil {
		return badRequest("no Jellyfin named %s", name)
	}
	jellyfinFormFromRequest(r, v)
	rows, errs := v.validate()
	if errs != nil {
		v.Errs = errs
		v.Rows = append(v.Rows, config.PathMapping{})
		return s.showJellyfin(w, r, d)
	}
	// Only this entry changes: its other keys (enabled) stay, the other entries stay in order.
	set := func(entry map[string]any) map[string]any {
		entry = maps.Clone(entry)
		entry["type"], entry["name"], entry["url"], entry["path_map"] = jellyfinType, name, v.URL, rows
		if v.User != "" {
			entry["user"] = v.User
		} else {
			delete(entry, "user")
		}
		return entry
	}
	servers := slices.Clone(s.effective(ctx).MediaServers)
	if i := slices.IndexFunc(servers, func(tbl map[string]any) bool { return isJellyfin(tbl, name) }); i >= 0 {
		servers[i] = set(servers[i])
	} else {
		servers = append(servers, set(map[string]any{}))
	}
	raw, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{"media_servers": raw}); err != nil {
		v.Errs = formErrs{"": "Not saved: " + strings.ReplaceAll(err.Error(), "\n", "; ")}
		return s.showJellyfin(w, r, d)
	}
	s.log.Info("connection settings changed", "by", route.Actor(ctx))
	settingsMap := map[string]any{"url": v.URL, "path_map": rows}
	if v.User != "" {
		settingsMap["user"] = v.User
	}
	inst := v.inst()
	inst.Settings = settingsMap
	rep := s.checkInstance(ctx, inst)
	group := v.Group()
	s.noteTest(group, rep)
	// Rebuild the page: it was built before the save and lacks the API key field.
	d, err = s.libraryData(r, nil)
	if err != nil {
		return err
	}
	if v := d.jellyfin(name); v != nil {
		v.Msg = "Saved. Applies after a restart."
		v.Test = &doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results}
	}
	return s.showJellyfin(w, r, d)
}

// formJellyfinRemove removes the instance and its API key; the other entries stay.
func (s *Server) formJellyfinRemove(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := postedJellyfinName(r)
	eff := s.effective(ctx)
	v := jellyfinFromConfig(eff, name)
	if !v.Configured {
		return badRequest("no Jellyfin named %s", name)
	}
	// The key goes first: the catalog knows it only while the instance is configured. A key
	// that was never stored or declared is nothing to clear.
	var he *route.HTTPError
	err := s.clearSecret(ctx, provider.SecretName(v.inst(), "api_key"))
	undeclared := errors.As(err, &he) && he.Status == http.StatusNotFound
	if err != nil && !undeclared && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, errNoStore) {
		return err
	}
	servers := slices.DeleteFunc(slices.Clone(eff.MediaServers), func(tbl map[string]any) bool { return isJellyfin(tbl, name) })
	raw, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{"media_servers": raw}); err != nil {
		return badRequest("%v", err)
	}
	s.log.Info("connection settings changed", "by", route.Actor(ctx))
	redirect(w, r, libraryPath+"#media-server", "Jellyfin removed. The change applies after a restart.", "")
	return nil
}

// showJellyfin renders the Library page with the form as it is in d.Jelly.
func (s *Server) showJellyfin(w http.ResponseWriter, r *http.Request, d libraryData) error {
	s.renderLibrary(w, r, http.StatusOK, d)
	return nil
}
