// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The admin tools of ADR 0005 §8.2. Every call is audited as "tool.<name>" with the
// allow-listed arguments only. A secret value is never an argument the audit keeps, never
// part of an output and, as a last guard, never part of an error text.

// adminSpec describes one admin tool.
type adminSpec[In, Out any] struct {
	name, description, title string
	class                    route.RateClass
	readOnly, idempotent     bool
	audit                    []string          // the input fields the audit log may record
	target                   func(In) string   // the audit target, may be nil
	redact                   func(In) []string // values that must not appear in an error
	run                      func(s *server, ctx context.Context, in In) (Out, error)
}

// adminTool builds the catalogue entry of a spec.
func adminTool[In, Out any](sp adminSpec[In, Out]) mcpTool {
	return mcpTool{
		name: sp.name, description: sp.description, scope: store.ScopeAdmin, class: sp.class,
		annotations: &mcp.ToolAnnotations{Title: sp.title, ReadOnlyHint: sp.readOnly, IdempotentHint: sp.idempotent},
		register: func(s *server, srv *mcp.Server, t *mcp.Tool) {
			mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
				user := ""
				if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
					user = req.Extra.TokenInfo.UserID
				}
				if user == "" { // fails closed: an admin tool never runs without a token
					var zero Out
					return nil, zero, errors.New("an admin tool needs a token")
				}
				ctx = route.WithPrincipal(ctx, &route.Principal{Via: "token", User: user, Scope: store.ScopeAdmin})
				out, err := sp.run(s, ctx, in)
				result, detail := "ok", ""
				if err != nil {
					result = "error"
					msg := strings.Join(strings.Fields(err.Error()), " ")
					if sp.redact != nil {
						for _, v := range sp.redact(in) {
							if v != "" {
								msg = strings.ReplaceAll(msg, v, "[redacted]")
							}
						}
					}
					detail = msg
					err = errors.New(msg)
				}
				var m map[string]any
				if raw, e := json.Marshal(in); e == nil {
					_ = json.Unmarshal(raw, &m)
				}
				target := ""
				if sp.target != nil {
					target = sp.target(in)
				}
				s.Audit(user, "tool."+sp.name, target, audit.Args(sp.audit, m), result, detail)
				return nil, out, err
			})
		},
	}
}

// mcpAdminTools are the tools of scope admin.
var mcpAdminTools = []mcpTool{
	adminTool(adminSpec[downloadPresetIn, settings.DownloadPresetResult]{
		name: "set_download_preset", title: "Set the download preset", class: route.RateUnlimited, idempotent: true,
		description: "Choose what to download: all_missing, new_only or keep_pace, with an optional per_day limit (0: none). Answers what the library would now look for.",
		audit:       []string{"preset", "per_day"},
		run: func(s *server, ctx context.Context, in downloadPresetIn) (settings.DownloadPresetResult, error) {
			return s.Backend.ChangeDownloadPreset(ctx, in.Preset, in.PerDay)
		},
	}),
	adminTool(adminSpec[qualityPresetIn, qualityPresetOut]{
		name: "set_quality_preset", title: "Set the quality preset", class: route.RateUnlimited, idempotent: true,
		description: "Choose the quality preset: best, 1080p or small. From a custom setup it changes nothing and answers needs_confirm unless confirm is true.",
		audit:       []string{"preset", "confirm"},
		run: func(s *server, ctx context.Context, in qualityPresetIn) (qualityPresetOut, error) {
			p := rules.Preset(in.Preset)
			if p == rules.PresetCustom {
				return qualityPresetOut{}, route.BadRequest("%q is not a preset to switch to", in.Preset)
			}
			needs, err := s.Backend.ApplyQualityPreset(ctx, p, in.Confirm)
			if err != nil {
				return qualityPresetOut{}, err
			}
			if needs {
				return qualityPresetOut{NeedsConfirm: true, Effect: settings.QualityConfirmEffect(p)}, nil
			}
			return qualityPresetOut{Preset: in.Preset}, nil
		},
	}),
	adminTool(adminSpec[languageIn, languageOut]{
		name: "set_language", title: "Set the language preference", class: route.RateUnlimited, idempotent: true,
		description: "Choose the audio preference (sub, dual or dub) and optionally the policy for hardsubbed releases (prefer, allow, avoid or reject).",
		audit:       []string{"audio", "hardsub"},
		run: func(s *server, ctx context.Context, in languageIn) (languageOut, error) {
			l, ok := map[string]rules.Language{"sub": rules.LangSubs, "dual": rules.LangDual, "dub": rules.LangDub}[in.Audio]
			if !ok {
				return languageOut{}, route.BadRequest("audio: want sub, dual or dub")
			}
			if in.Hardsub != "" && !slices.Contains(rules.Policies(), rules.Policy(in.Hardsub)) {
				return languageOut{}, route.BadRequest("hardsub: want one of %v", rules.Policies())
			}
			if err := s.Backend.ApplyLanguage(ctx, l, rules.Policy(in.Hardsub)); err != nil {
				return languageOut{}, err
			}
			return languageOut{Effective: l.Title(), Hardsub: in.Hardsub}, nil
		},
	}),
	adminTool(adminSpec[modeIn, settings.ModeResult]{
		name: "set_mode", title: "Set the mode", class: route.RateUnlimited, idempotent: true,
		description: "Set the run mode: dry_run, approve or auto. Switching to auto changes nothing and answers needs_confirm with the effect unless confirm is true.",
		audit:       []string{"mode", "confirm"},
		run: func(s *server, ctx context.Context, in modeIn) (settings.ModeResult, error) {
			return s.Backend.ChangeMode(ctx, in.Mode, in.Confirm)
		},
	}),
	adminTool(adminSpec[struct{}, listConnectionsOut]{
		name: "list_connections", title: "List the connections", class: route.RateUnlimited, readOnly: true,
		description: "The connections with their credentials (set or not, where from, never the value) and the integrations that are not configured.",
		run: func(s *server, ctx context.Context, _ struct{}) (listConnectionsOut, error) {
			return s.listConnections(ctx)
		},
	}),
	adminTool(adminSpec[testConnectionIn, doctor.GroupReport]{
		name: "test_connection", title: "Test a connection", class: route.RateOutbound, readOnly: true,
		description: "Run the checks of a connection group (for example qbittorrent, anilist, notify or sources.prowlarr) with the credentials in use.",
		audit:       []string{"group"},
		target:      func(in testConnectionIn) string { return "group:" + in.Group },
		run: func(s *server, ctx context.Context, in testConnectionIn) (doctor.GroupReport, error) {
			rep, err := s.Backend.TestCredentials(ctx, in.Group)
			if err != nil {
				return doctor.GroupReport{}, err
			}
			return doctor.GroupReport{Group: in.Group, Failed: rep.Failed(), Results: slices.Clone(rep.Results)}, nil
		},
	}),
	adminTool(adminSpec[setCredentialIn, secrets.CredentialStatus]{
		name: "set_credential", title: "Set a credential", class: route.RateUnlimited, idempotent: true,
		description: "Store a credential by key (see list_connections). Write-only: the answer is the status, never the value. anilist.token is checked with AniList first.",
		target:      func(in setCredentialIn) string { return "credential:" + in.Key },
		redact:      func(in setCredentialIn) []string { return []string{in.Value, strings.TrimSpace(in.Value)} },
		run: func(s *server, ctx context.Context, in setCredentialIn) (secrets.CredentialStatus, error) {
			if err := s.Backend.SetSecret(ctx, in.Key, in.Value); err != nil {
				return secrets.CredentialStatus{}, err
			}
			return s.Backend.CredentialStatus(ctx, in.Key)
		},
	}),
	adminTool(adminSpec[clearCredentialIn, secrets.CredentialStatus]{
		name: "clear_credential", title: "Clear a credential", class: route.RateUnlimited, idempotent: true,
		description: "Remove a stored credential by key. A value set by the configuration stays.",
		target:      func(in clearCredentialIn) string { return "credential:" + in.Key },
		run: func(s *server, ctx context.Context, in clearCredentialIn) (secrets.CredentialStatus, error) {
			if err := s.Backend.ClearSecret(ctx, in.Key); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return secrets.CredentialStatus{}, &route.HTTPError{Status: 404, Msg: in.Key + " is not stored"}
				}
				return secrets.CredentialStatus{}, err
			}
			return s.Backend.CredentialStatus(ctx, in.Key)
		},
	}),
	adminTool(adminSpec[addConnectionIn, addConnectionOut]{
		name: "add_connection", title: "Add or change a connection", class: route.RateUnlimited,
		description: "Set the connection settings of qbittorrent (qbittorrent_url, qbittorrent_username) or anilist (anilist_client_id); " +
			"add an integration (group: its type from list_connections' not_configured, name: required for a second one of a type, " +
			"settings: its fields; a path_map is a JSON array of {local, remote}); or change the fields of a configured one (group: its group). " +
			"An integration applies after a restart. One that has a form of its own changes nothing and names the Settings page to add it on. " +
			"Passwords and tokens go through set_credential.",
		audit:  []string{"group", "name"},
		target: func(in addConnectionIn) string { return "group:" + in.Group },
		run:    (*server).addConnection,
	}),
	adminTool(adminSpec[followTargetIn, followTargetOut]{
		name: "set_follow_target", title: "Set the follow target", class: route.RateUnlimited, idempotent: true,
		description: "Choose the list account that follow_series adds shows to (empty: clear it).",
		audit:       []string{"account"},
		run: func(s *server, ctx context.Context, in followTargetIn) (followTargetOut, error) {
			t, err := s.Backend.SetFollowTarget(ctx, in.Account)
			return followTargetOut{Account: t}, err
		},
	}),
}

type downloadPresetIn struct {
	Preset string `json:"preset" jsonschema:"all_missing, new_only or keep_pace"`
	PerDay *int   `json:"per_day,omitempty" jsonschema:"downloads per day, 0 for no limit"`
}

type qualityPresetIn struct {
	Preset  string `json:"preset" jsonschema:"best, 1080p or small"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"replace a custom setup"`
}

type qualityPresetOut struct {
	Preset       string `json:"preset,omitempty"`
	NeedsConfirm bool   `json:"needs_confirm,omitempty"`
	Effect       string `json:"effect,omitempty"`
}

type languageIn struct {
	Audio   string `json:"audio" jsonschema:"sub, dual or dub"`
	Hardsub string `json:"hardsub,omitempty" jsonschema:"prefer, allow, avoid or reject"`
}

type languageOut struct {
	Effective string `json:"effective"`
	Hardsub   string `json:"hardsub,omitempty"`
}

type modeIn struct {
	Mode    string `json:"mode" jsonschema:"dry_run, approve or auto"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"required to switch to auto"`
}

type testConnectionIn struct {
	Group string `json:"group" jsonschema:"a group of list_connections"`
}

type setCredentialIn struct {
	Key   string `json:"key" jsonschema:"a credential key of list_connections"`
	Value string `json:"value" jsonschema:"the secret; it is never returned"`
}

type clearCredentialIn struct {
	Key string `json:"key"`
}

type addConnectionIn struct {
	Group    string         `json:"group" jsonschema:"qbittorrent, anilist, the type of an integration to add or the group of a configured one"`
	Name     string         `json:"name,omitempty" jsonschema:"the name of the integration to add; required when one of the type is set up already"`
	Settings map[string]any `json:"settings,omitempty" jsonschema:"the fields: strings, a path_map a JSON array of {local, remote}"`
}

type addConnectionOut struct {
	Configured bool     `json:"configured"`
	Group      string   `json:"group"`
	Updated    []string `json:"updated,omitempty"`
	Note       string   `json:"note,omitempty"`
}

type followTargetIn struct {
	Account string `json:"account"`
}

type followTargetOut struct {
	Account string `json:"account"`
}

// connCredential is a credential in list_connections: its status, never its value.
type connCredential struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Set      bool   `json:"set"`
	Source   string `json:"source,omitempty"`
	ReadOnly bool   `json:"read_only"`
	Required bool   `json:"required,omitempty"`
}

type connectionOut struct {
	Group       string           `json:"group"`
	Title       string           `json:"title"`
	CanTest     bool             `json:"can_test"`
	Credentials []connCredential `json:"credentials"`
	Settings    map[string]any   `json:"settings,omitempty"`
}

// fieldOut is a field add_connection takes.
type fieldOut struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required,omitempty"`
}

type notConfiguredOut struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	Note  string `json:"note,omitempty"`
	// Fields are the settings add_connection takes; empty for one added on its page.
	Fields []fieldOut `json:"fields"`
	// Page is the Settings page that shows it.
	Page string `json:"page"`
}

type listConnectionsOut struct {
	Connections   []connectionOut    `json:"connections"`
	NotConfigured []notConfiguredOut `json:"not_configured"`
}

// listConnections is the Connections page as data. URLs are left out (they may carry user
// info); settings say only whether they are set.
func (s *server) listConnections(ctx context.Context) (listConnectionsOut, error) {
	sts, err := s.Backend.CredentialStatuses(ctx)
	if err != nil {
		return listConnectionsOut{}, err
	}
	conn := s.Backend.Connection(ctx)
	out := listConnectionsOut{Connections: []connectionOut{}, NotConfigured: []notConfiguredOut{}}
	add := func(key, title string) *connectionOut {
		out.Connections = append(out.Connections, connectionOut{Group: key, Title: title, Credentials: []connCredential{}})
		return &out.Connections[len(out.Connections)-1]
	}
	for _, g := range s.Backend.Groups() {
		c := add(g.Key, g.Title)
		c.CanTest = true
		switch g.Key {
		case secrets.GroupQBittorrent:
			c.Settings = map[string]any{"qbittorrent_url_set": conn.QBitURL != "", "qbittorrent_username": conn.QBitUsername}
		case secrets.GroupAniList:
			c.Settings = map[string]any{"anilist_client_id": conn.AniListClientID}
		}
	}
	for _, st := range sts {
		var c *connectionOut
		for i := range out.Connections {
			if out.Connections[i].Group == st.Group {
				c = &out.Connections[i]
			}
		}
		if c == nil {
			c = add(st.Group, st.Title)
			if s.Backend.Testable(ctx, st.Group) {
				c.CanTest = true
			}
		}
		c.Credentials = append(c.Credentials, connCredential{Key: st.Key, Label: st.Label, Set: st.Set, Source: st.Source,
			ReadOnly: st.ReadOnly, Required: st.Required})
	}
	for _, it := range s.Backend.AddMenu(ctx) {
		nc := notConfiguredOut{Type: it.Type, Title: it.Title, Note: it.Note, Fields: []fieldOut{}, Page: it.Page}
		if it.Form {
			for _, f := range it.Fields {
				nc.Fields = append(nc.Fields, fieldOut{Key: f.Key, Label: f.Label, Required: f.Required})
			}
		}
		out.NotConfigured = append(out.NotConfigured, nc)
	}
	return out, nil
}

// addConnection stores the plain settings of qbittorrent or anilist, or adds or edits an
// integration through the generic form's save (SaveIntegration); for one with a form of its own
// it names the Settings page instead.
func (s *server) addConnection(ctx context.Context, in addConnectionIn) (addConnectionOut, error) {
	switch in.Group {
	case secrets.GroupQBittorrent, secrets.GroupAniList:
		allowed := map[string][]string{
			secrets.GroupQBittorrent: {"qbittorrent_url", "qbittorrent_username"},
			secrets.GroupAniList:     {"anilist_client_id"},
		}[in.Group]
		var keys []string
		for k := range in.Settings {
			if !slices.Contains(allowed, k) {
				return addConnectionOut{}, route.BadRequest("settings: %q is not a setting of %s (want %s)", k, in.Group, strings.Join(allowed, ", "))
			}
			if _, ok := in.Settings[k].(string); !ok {
				return addConnectionOut{}, route.BadRequest("%s: want a string", k)
			}
			keys = append(keys, k)
		}
		if len(keys) == 0 {
			return addConnectionOut{}, route.BadRequest("settings: give at least one of %s", strings.Join(allowed, ", "))
		}
		slices.Sort(keys)
		var u, name, id *string
		pick := func(k string) *string {
			if v, ok := in.Settings[k].(string); ok {
				return &v
			}
			return nil
		}
		u, name, id = pick("qbittorrent_url"), pick("qbittorrent_username"), pick("anilist_client_id")
		if u != nil {
			// A URL may carry a password, so no error repeats it.
			p, err := url.Parse(strings.TrimSpace(*u))
			switch {
			case *u == "":
			case err != nil || config.CheckHTTPURL(strings.TrimSpace(*u)) != nil:
				return addConnectionOut{}, route.BadRequest("qbittorrent_url: must be an http(s) URL with a host")
			case p.User != nil:
				return addConnectionOut{}, route.BadRequest("qbittorrent_url: must not contain a user name or password; use qbittorrent_username and set_credential")
			}
		}
		if err := s.Backend.SaveConnection(ctx, u, name, id); err != nil {
			return addConnectionOut{}, err
		}
		return addConnectionOut{Configured: true, Group: in.Group, Updated: keys}, nil
	}
	for _, inst := range s.Backend.Instances(ctx) {
		if group := provider.ConfigSection(inst.Kind) + "." + inst.Name; group == in.Group && len(in.Settings) > 0 {
			fields, ok := s.Backend.IntegrationFields(inst)
			if !ok {
				return addConnectionOut{}, route.BadRequest("%s has no connection settings here; its credentials go through set_credential", in.Group)
			}
			vals, keys, err := integrationValues(fields, in)
			if err != nil {
				return addConnectionOut{}, err
			}
			if _, err := s.Backend.SaveIntegration(ctx, inst.Kind, inst.Type, group, vals); err != nil {
				return addConnectionOut{}, err
			}
			return addConnectionOut{Configured: true, Group: group, Updated: keys, Note: "Saved. It applies after a restart."}, nil
		}
	}
	for _, it := range s.Backend.AddMenu(ctx) {
		if !strings.EqualFold(it.Type, in.Group) {
			continue
		}
		if !it.Form {
			return addConnectionOut{Configured: false, Group: in.Group, Note: strings.TrimSpace(it.Note + " Add it on Settings, " + it.PageTitle + " (" + it.Page + ").")}, nil
		}
		vals, keys, err := integrationValues(it.Fields, in)
		if err != nil {
			return addConnectionOut{}, err
		}
		group, err := s.Backend.SaveIntegration(ctx, it.Kind, it.Type, "", vals)
		if err != nil {
			return addConnectionOut{}, err
		}
		return addConnectionOut{Configured: true, Group: group, Updated: keys,
			Note: "Added. It applies after a restart. Set its credentials with set_credential, then run test_connection."}, nil
	}
	if inst, ok := s.Backend.GroupInstance(ctx, in.Group); ok {
		return addConnectionOut{Configured: true, Group: inst.String(), Note: "already configured; set its credentials with set_credential"}, nil
	}
	return addConnectionOut{}, route.BadRequest("no integration named %q (see list_connections)", in.Group)
}

// integrationValues turns the settings of add_connection into the values of the generic form:
// each key a declared field, a path_map rows of {local, remote}. It returns the keys given.
func integrationValues(fields []provider.Field, in addConnectionIn) (map[string][]string, []string, error) {
	vals := map[string][]string{}
	if in.Name != "" {
		vals["name"] = []string{in.Name}
	}
	keys := make([]string, 0, len(in.Settings))
	for k, v := range in.Settings {
		i := slices.IndexFunc(fields, func(f provider.Field) bool { return f.Key == k })
		if i < 0 {
			want := make([]string, 0, len(fields))
			for _, f := range fields {
				want = append(want, f.Key)
			}
			return nil, nil, route.BadRequest("settings: %q is not a setting of %s (want %s)", k, in.Group, strings.Join(want, ", "))
		}
		keys = append(keys, k)
		if fields[i].Kind == provider.FieldPathMap {
			raw, err := json.Marshal(v)
			if str, ok := v.(string); ok {
				raw, err = []byte(str), nil
			}
			var rows []config.PathMapping
			if err != nil || json.Unmarshal(raw, &rows) != nil {
				return nil, nil, route.BadRequest("%s: want a JSON array of {local, remote}", k)
			}
			vals[k+"_local"], vals[k+"_remote"] = []string{}, []string{} // given, even when empty
			for _, r := range rows {
				vals[k+"_local"] = append(vals[k+"_local"], r.Local)
				vals[k+"_remote"] = append(vals[k+"_remote"], r.Remote)
			}
			continue
		}
		str, ok := v.(string)
		if !ok {
			return nil, nil, route.BadRequest("%s: want a string", k)
		}
		vals[k] = []string{str}
	}
	slices.Sort(keys)
	return vals, keys, nil
}
