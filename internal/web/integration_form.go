// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The generic integration form: every integration type gets one form built from what its
// adapter declares (provider.Descriptor: Fields and Credentials), with Save and test. It adds an
// instance from the Add menu, and edits and removes one on its card. The types and instances in
// handMade keep a form of their own. Saving writes the kind's setting (lists, sources,
// media_servers, client) through settings.Store and the typed credentials through setSecret;
// add_connection of the agent tools saves through the same function (saveIntegration).

// integrationsPath is the prefix of the form's routes.
const integrationsPath = connectionsPath + "/integrations"

// handMade are the types (any instance) and the instances (a name) that keep their own form.
var handMade = []handMadeEntry{
	{provider.KindClient, qbittorrent.Type, ""},
	{provider.KindClient, embedded.Type, ""},
	{provider.KindMediaServer, jellyfinType, ""},
	{provider.KindSource, "nyaa", ""},
	{provider.KindSource, "subsplease", ""},
	{provider.KindSource, "animetosho", ""},
	{provider.KindSource, "torznab", ""},
	{provider.KindList, "anilist", "anilist"},
}

type handMadeEntry struct {
	kind      provider.Kind
	typ, name string
}

// handMadeType reports whether adding the type uses a form of its own.
func handMadeType(kind provider.Kind, typ string) bool {
	return slices.ContainsFunc(handMade, func(h handMadeEntry) bool {
		return h.kind == kind && h.typ == typ && h.name == ""
	})
}

// handMadeInstance reports whether the card of the instance has a form of its own.
func handMadeInstance(inst provider.Instance) bool {
	return slices.ContainsFunc(handMade, func(h handMadeEntry) bool {
		return h.kind == inst.Kind && h.typ == inst.Type && (h.name == "" || h.name == inst.Name)
	})
}

// genericKind reports whether the kind's integrations are offered on a page (kindTitles): the
// metadata kind is not.
func genericKind(kind provider.Kind) bool {
	return kindPage(kind) != overviewPath
}

// integrationForm is the generic form (the "integrationform" partial): an add, or the edit of
// a configured instance on its card.
type integrationForm struct {
	Action string
	// Anchor is the id of the element the form is in: the page comes back there.
	Anchor string
	Kind   provider.Kind
	Type   string
	Title  string
	// Group is the edited instance's credential group (empty on an add).
	Group string
	Edit  bool
	// NameField: the form asks for a name (an add, and not the client); NameRequired: the kind
	// has an instance of the type already, so the default (the type) is taken.
	NameField, NameRequired bool
	Name                    string
	Fields                  []integrationField
	Creds                   []integrationCred
	Errs                    formErrs
	// Busy: a client switch refused while downloads run in the current client.
	Busy *clientBusy
	// Open: a refused save; the details around the form is open.
	Open         bool
	CSRF, Return string
}

// integrationField is one declared field with its value (or, for a path map, its rows with a
// blank one last).
type integrationField struct {
	provider.Field
	Value string
	Rows  []config.PathMapping
}

// integrationCred is a credential the form takes, write-only.
type integrationCred struct {
	Key, Label, Help string
}

// formCredentials are the credentials the form takes: the non-OAuth ones (an OAuth token is
// connected on the card).
func formCredentials(d provider.Descriptor) []integrationCred {
	var out []integrationCred
	for _, c := range d.Credentials {
		if c.Kind != provider.CredentialOAuth {
			out = append(out, integrationCred{Key: c.Key, Label: c.Label, Help: c.Help})
		}
	}
	return out
}

// integrationEntries are the stored tables of the kind's setting; the client's one table.
func integrationEntries(eff *config.Config, kind provider.Kind) []map[string]any {
	switch kind {
	case provider.KindList:
		return eff.Lists
	case provider.KindSource:
		return eff.Sources
	case provider.KindMediaServer:
		return eff.MediaServers
	case provider.KindClient:
		if eff.Client != nil {
			return []map[string]any{eff.Client}
		}
	default:
		// The metadata kind has no form.
	}
	return nil
}

// entryName is the name of a stored table: its name, else its type.
func entryName(tbl map[string]any) string {
	if n, _ := tbl["name"].(string); n != "" {
		return n
	}
	t, _ := tbl["type"].(string)
	return t
}

// fieldValues fills the declared fields from a table (stored, or as the instance has it).
func fieldValues(d provider.Descriptor, tbl map[string]any) []integrationField {
	out := make([]integrationField, 0, len(d.Fields))
	for _, f := range d.Fields {
		v := integrationField{Field: f}
		switch f.Kind {
		case provider.FieldPathMap:
			if raw, ok := tbl[f.Key]; ok {
				if b, err := json.Marshal(raw); err == nil {
					_ = json.Unmarshal(b, &v.Rows) // a malformed value is reported where the instance is built
				}
			}
			v.Rows = append(v.Rows, config.PathMapping{})
		default:
			switch x := tbl[f.Key].(type) {
			case nil:
			case string:
				v.Value = x
			default:
				v.Value = fmt.Sprint(x)
			}
		}
		out = append(out, v)
	}
	return out
}

// typedFieldValues are the fields as the form sent them, a path map's rows with a blank one last.
func typedFieldValues(d provider.Descriptor, vals url.Values) []integrationField {
	out := make([]integrationField, 0, len(d.Fields))
	for _, f := range d.Fields {
		v := integrationField{Field: f, Value: vals.Get(f.Key)}
		if f.Kind == provider.FieldPathMap {
			locals, remotes := vals[f.Key+"_local"], vals[f.Key+"_remote"]
			for i := range max(len(locals), len(remotes)) {
				var m config.PathMapping
				if i < len(locals) {
					m.Local = locals[i]
				}
				if i < len(remotes) {
					m.Remote = remotes[i]
				}
				if strings.TrimSpace(m.Local+m.Remote) != "" {
					v.Rows = append(v.Rows, m)
				}
			}
			v.Rows = append(v.Rows, config.PathMapping{})
		}
		out = append(out, v)
	}
	return out
}

// hasType reports whether the kind has an instance or a stored table of the type.
func (s *Server) hasType(ctx context.Context, kind provider.Kind, typ string) bool {
	if slices.ContainsFunc(s.instances(ctx), func(i provider.Instance) bool { return i.Kind == kind && i.Type == typ }) {
		return true
	}
	return slices.ContainsFunc(integrationEntries(s.effective(ctx), kind), func(t map[string]any) bool { return t["type"] == typ })
}

// nameTaken reports whether the kind has an instance or a stored table named name.
func (s *Server) nameTaken(ctx context.Context, kind provider.Kind, name string) bool {
	if slices.ContainsFunc(s.instances(ctx), func(i provider.Instance) bool { return i.Kind == kind && i.Name == name }) {
		return true
	}
	return slices.ContainsFunc(integrationEntries(s.effective(ctx), kind), func(t map[string]any) bool { return entryName(t) == name })
}

// addForm is the blank add form of a type.
func (s *Server) addForm(ctx context.Context, d provider.Descriptor, csrf string) *integrationForm {
	f := &integrationForm{Action: integrationsPath, Anchor: addAnchor(d.Kind, d.Type), Kind: d.Kind, Type: d.Type, Title: d.DisplayName,
		NameField: d.Kind != provider.KindClient, Fields: fieldValues(d, nil), CSRF: csrf}
	f.NameRequired = f.NameField && s.hasType(ctx, d.Kind, d.Type)
	if s.o.Secrets != nil {
		f.Creds = formCredentials(d)
	}
	if rf := refusedForm(ctx); rf != nil && !rf.Edit && rf.Kind == d.Kind && rf.Type == d.Type {
		return rf
	}
	return f
}

// addAnchor is the id of the add form's details.
func addAnchor(kind provider.Kind, typ string) string {
	return "add-" + strings.ReplaceAll(provider.ConfigSection(kind), "_", "-") + "-" + typ
}

// editForm is the form on the card of a configured instance, filled with its stored values.
func (s *Server) editForm(ctx context.Context, d provider.Descriptor, inst provider.Instance, group, csrf string) *integrationForm {
	tbl := inst.Settings
	for _, t := range integrationEntries(s.effective(ctx), inst.Kind) {
		if entryName(t) == inst.Name || inst.Kind == provider.KindClient {
			tbl = t
			break
		}
	}
	f := &integrationForm{Action: integrationsPath + "/" + group, Anchor: connAnchor(group), Kind: inst.Kind, Type: inst.Type,
		Title: d.DisplayName, Group: group, Edit: true, Name: inst.Name, Fields: fieldValues(d, tbl), CSRF: csrf}
	if s.o.Secrets != nil {
		f.Creds = formCredentials(d)
	}
	if rf := refusedForm(ctx); rf != nil && rf.Edit && rf.Group == group {
		return rf
	}
	return f
}

// removeConsequence is what stops when an instance of the kind is removed.
func removeConsequence(kind provider.Kind) string {
	switch kind {
	case provider.KindList:
		return "its series stay in the library and are no longer synced from that account"
	case provider.KindMediaServer:
		return "the library refresh and progress sync stop"
	case provider.KindSource:
		return "it is no longer searched"
	default:
		return "it is no longer used"
	}
}

// refusedFormKey carries a refused form in the request's context, so the page built for the
// answer shows it as typed in place of the blank or stored one.
type refusedFormKey struct{}

func refusedForm(ctx context.Context) *integrationForm {
	f, _ := ctx.Value(refusedFormKey{}).(*integrationForm)
	return f
}

// integrationSave is one save of the generic form.
type integrationSave struct {
	Kind provider.Kind
	Type string
	// Orig is the name of the edited instance; empty adds one.
	Orig string
	// Vals are the name, the declared fields and the credentials as typed.
	Vals url.Values
}

// saveIntegration stores an integration: an add appends the table to the kind's setting
// (the client's replaces the one there is), an edit replaces the table with that name and keeps
// its undeclared keys (enabled, statuses, test hooks). Every value is checked first; a refused
// save returns the errors by field and stores nothing, neither the setting nor a secret. Then
// the setting goes through settings.Store and each typed credential through setSecret. The
// instance is returned as it is stored.
func (s *Server) saveIntegration(ctx context.Context, in integrationSave) (provider.Instance, formErrs, error) {
	d, ok := s.reg().Describe(provider.Instance{Kind: in.Kind, Type: in.Type})
	if !ok || !genericKind(in.Kind) {
		return provider.Instance{}, nil, badRequest("no integration of type %q", in.Type)
	}
	if in.Orig == "" && handMadeType(in.Kind, in.Type) {
		return provider.Instance{}, nil, badRequest("%s is added with its own form", d.DisplayName)
	}
	if in.Kind == provider.KindClient {
		// Another type replaces the client in force: refused while downloads run in it.
		busy, err := s.clientSwitchRefusal(ctx, in.Type)
		if err != nil {
			return provider.Instance{}, nil, err
		}
		if busy != nil {
			return provider.Instance{Kind: in.Kind, Type: in.Type}, nil, busy
		}
	}
	eff := s.effective(ctx)
	errs := formErrs{}
	inst := provider.Instance{Kind: in.Kind, Type: in.Type, Name: in.Orig}
	switch {
	case in.Orig != "":
	case in.Kind == provider.KindClient:
		inst.Name = in.Type
	default:
		name := strings.TrimSpace(in.Vals.Get("name"))
		exists := s.hasType(ctx, in.Kind, in.Type)
		switch {
		case name == "" && exists:
			errs.add("name", fmt.Sprintf("Enter a name: %s is set up already, under the name %s or another.", d.DisplayName, in.Type))
		case name == "" && s.nameTaken(ctx, in.Kind, in.Type):
			errs.add("name", fmt.Sprintf("Enter a name: %s is the name of another integration.", in.Type))
		case name == "":
			name = in.Type
		case !provider.ValidName(name):
			errs.add("name", "A name is up to 32 lower-case letters, digits and _, starting with a letter.")
		case s.nameTaken(ctx, in.Kind, name):
			errs.add("name", fmt.Sprintf("The name %s is taken; choose another.", name))
		}
		if d.Singleton && exists {
			errs.add("", d.DisplayName+" can be set up once, and it is.")
		}
		inst.Name = name
	}
	fields, ferrs := d.ParseFields(in.Vals)
	for k, msg := range ferrs {
		errs.add(k, msg)
	}
	typed := map[string]string{}
	for _, c := range d.Credentials {
		v := in.Vals.Get(c.Key)
		if c.Kind == provider.CredentialOAuth || strings.TrimSpace(v) == "" {
			continue
		}
		key := provider.SecretName(inst, c.Key)
		if s.o.Secrets == nil {
			errs.add(c.Key, "The secret store is not available, so it can only come from the configuration.")
			continue
		}
		if cv, o := secrets.ConfigValue(s.o.Config, key); cv != "" {
			errs.add(c.Key, "It is set by "+originText(o)+" and cannot be changed here.")
			continue
		}
		nv, err := secrets.Normalize(v)
		if err != nil {
			errs.add(c.Key, err.Error()+".")
			continue
		}
		if c.Kind == provider.CredentialURL && config.CheckHTTPURL(nv) != nil {
			errs.add(c.Key, "Enter an http or https address with a host.")
			continue
		}
		typed[key] = nv
	}
	if len(errs) > 0 {
		return inst, errs.finish(), nil
	}

	// The table: an edit starts from the stored one, without the declared keys (a field left
	// empty removes its key).
	entries := slices.Clone(integrationEntries(eff, in.Kind))
	at := -1
	tbl := map[string]any{"type": in.Type}
	if in.Orig != "" {
		at = slices.IndexFunc(entries, func(t map[string]any) bool {
			return entryName(t) == in.Orig || in.Kind == provider.KindClient && t["type"] == in.Type
		})
		if at < 0 {
			return inst, nil, badRequest("%s is not stored in the settings", inst)
		}
		tbl = maps.Clone(entries[at])
		for _, f := range d.Fields {
			delete(tbl, f.Key)
		}
	} else if inst.Name != in.Type {
		tbl["name"] = inst.Name
	}
	maps.Copy(tbl, fields)
	var raw []byte
	var err error
	switch {
	case in.Kind == provider.KindClient:
		raw, err = json.Marshal(tbl) // one client at a time
	case at >= 0:
		entries[at] = tbl
		raw, err = json.Marshal(entries)
	default:
		raw, err = json.Marshal(append(entries, tbl))
	}
	if err != nil {
		return inst, nil, err
	}
	key := provider.ConfigSection(in.Kind)
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{key: raw}); err != nil {
		return inst, formErrs{"": strings.ReplaceAll(err.Error(), "\n", "; ")}.finish(), nil
	}
	s.log.Info("integration saved", "integration", inst.String(), "by", route.Actor(ctx))
	for _, k := range slices.Sorted(maps.Keys(typed)) {
		if err := s.setSecret(ctx, k, typed[k]); err != nil {
			return inst, nil, err
		}
	}
	inst.Settings = map[string]any{}
	for k, v := range tbl {
		if k != "type" && k != "name" && k != "enabled" {
			inst.Settings[k] = v
		}
	}
	return inst, nil, nil
}

// testIntegration runs the connection test of a saved instance and records it on its card.
func (s *Server) testIntegration(ctx context.Context, inst provider.Instance) {
	s.noteTest(provider.ConfigSection(inst.Kind)+"."+inst.Name, s.checkInstance(ctx, inst))
}

// integrationTarget is where a successful save comes back to: the wizard step the form came
// from (as cardTarget), else the card on the kind's page.
func integrationTarget(r *http.Request, kind provider.Kind, group string) string {
	if rt := r.PostFormValue("return"); wizardReturn.MatchString(rt) {
		return rt
	}
	return kindPage(kind) + "#" + connAnchor(group)
}

const integrationSaved = "Saved. It applies after a restart."

// formIntegrationAdd is POST /settings/connections/integrations: the add form of a type.
func (s *Server) formIntegrationAdd(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	kind, typ := provider.Kind(r.PostFormValue("kind")), r.PostFormValue("type")
	inst, errs, err := s.saveIntegration(r.Context(), integrationSave{Kind: kind, Type: typ, Vals: r.PostForm})
	var busy *clientBusy
	if errors.As(err, &busy) {
		errs = formErrs{"": busy.Error()}
	} else if err != nil {
		return err
	}
	if errs != nil {
		d, _ := s.reg().Describe(inst)
		p := route.PrincipalOf(r)
		f := s.addForm(r.Context(), d, csrfOf(p))
		f.Name, f.Fields, f.Errs, f.Open, f.Return = strings.TrimSpace(r.PostFormValue("name")), typedFieldValues(d, r.PostForm), errs, true,
			wizardOnly(r.PostFormValue("return"))
		f.Busy = busy
		return s.renderKindPage(w, r.WithContext(context.WithValue(r.Context(), refusedFormKey{}, f)), kind, nil)
	}
	group := provider.ConfigSection(inst.Kind) + "." + inst.Name
	s.testIntegration(r.Context(), inst)
	redirectAt(w, r, integrationTarget(r, kind, group), integrationSaved, "")
	return nil
}

// formIntegrationEdit is POST /settings/connections/integrations/{group}: the form on the card.
func (s *Server) formIntegrationEdit(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	group := r.PathValue("group")
	inst, d, err := s.genericInstance(r.Context(), group)
	if err != nil {
		return err
	}
	saved, errs, err := s.saveIntegration(r.Context(), integrationSave{Kind: inst.Kind, Type: inst.Type, Orig: inst.Name, Vals: r.PostForm})
	if err != nil {
		return err
	}
	if errs != nil {
		f := s.editForm(r.Context(), d, inst, group, csrfOf(route.PrincipalOf(r)))
		f.Fields, f.Errs, f.Open = typedFieldValues(d, r.PostForm), errs, true
		return s.renderKindPage(w, r.WithContext(context.WithValue(r.Context(), refusedFormKey{}, f)), inst.Kind, nil)
	}
	s.testIntegration(r.Context(), saved)
	redirectAt(w, r, integrationTarget(r, inst.Kind, group), integrationSaved, "")
	return nil
}

// formIntegrationRemove is POST /settings/connections/integrations/{group}/remove: the entry
// goes, then its declared credentials (one that is not stored is no error). The client has
// no Remove: there is always one, and adding another switches.
func (s *Server) formIntegrationRemove(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	group := r.PathValue("group")
	inst, d, err := s.genericInstance(ctx, group)
	if err != nil {
		return err
	}
	if inst.Kind == provider.KindClient {
		return badRequest("the download client is not removed: add another client to switch")
	}
	entries := integrationEntries(s.effective(ctx), inst.Kind)
	kept := slices.DeleteFunc(slices.Clone(entries), func(t map[string]any) bool { return entryName(t) == inst.Name })
	if len(kept) == len(entries) {
		return badRequest("%s is not stored in the settings", inst)
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	if _, err := settings.Store(ctx, s.o.Store, s.o.Config, map[string]json.RawMessage{provider.ConfigSection(inst.Kind): raw}); err != nil {
		return badRequest("%v", err)
	}
	s.log.Info("integration removed", "integration", inst.String(), "by", route.Actor(ctx))
	// Then its credentials, by their secret names (the catalog no longer lists them). One that
	// is not stored is nothing to clear.
	if s.o.Secrets != nil {
		for _, c := range d.Credentials {
			key := provider.SecretName(inst, c.Key)
			err := s.o.Secrets.Clear(ctx, key, route.Actor(ctx))
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			s.log.Info("credential changed", "key", key, "action", "clear", "by", route.Actor(ctx))
		}
	}
	redirect(w, r, kindPage(inst.Kind), d.DisplayName+" ("+inst.Name+") removed. The change applies after a restart.", "")
	return nil
}

// genericInstance is the configured instance of the group, when its card has the generic form.
func (s *Server) genericInstance(ctx context.Context, group string) (provider.Instance, provider.Descriptor, error) {
	inst, ok := s.groupInstance(ctx, group)
	if !ok {
		return inst, provider.Descriptor{}, &route.HTTPError{Status: http.StatusNotFound, Msg: "no integration " + group}
	}
	d, ok := s.reg().Describe(inst)
	if !ok || handMadeInstance(inst) || !genericKind(inst.Kind) {
		return inst, d, badRequest("%s has a form of its own", group)
	}
	return inst, d, nil
}

// renderKindPage answers with the Settings page of the kind (kindPage); test is a test result
// shown in its card.
func (s *Server) renderKindPage(w http.ResponseWriter, r *http.Request, kind provider.Kind, test *doctor.GroupReport) error {
	switch kind {
	case provider.KindClient:
		d, err := s.clientData(r, test)
		if err != nil {
			return err
		}
		s.renderClient(w, r, d)
	case provider.KindList:
		d, err := s.listsData(r, test)
		if err != nil {
			return err
		}
		s.render(w, r, http.StatusOK, "lists", "Lists", "lists", d)
	case provider.KindSource:
		d, err := s.sourcesData(r, test)
		if err != nil {
			return err
		}
		s.render(w, r, http.StatusOK, "sources", sourcesTitle, "sources", d)
	case provider.KindMediaServer:
		d, err := s.libraryData(r, test)
		if err != nil {
			return err
		}
		s.renderLibrary(w, r, http.StatusOK, d)
	default:
		return s.renderOverview(w, r, test)
	}
	return nil
}

func csrfOf(p *route.Principal) string {
	if p == nil {
		return ""
	}
	return p.CSRF
}

// wizardOnly is rt when it is a wizard step a form may come back to, else "".
func wizardOnly(rt string) string {
	if wizardReturn.MatchString(rt) {
		return rt
	}
	return ""
}
