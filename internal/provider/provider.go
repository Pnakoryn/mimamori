// SPDX-License-Identifier: GPL-3.0-or-later

// Package provider is the common ground of every adapter to an outside service: the kinds of
// adapter, the configuration of one instance (`type = "..."`), the declaration of an adapter
// (its type, interface version and credentials), the dependencies a factory gets and the
// compile-time registry that builds instances from configuration. The interfaces themselves
// live with their consumers:
//
//   - list providers (AniList, MyAnimeList, Kitsu): internal/animelist
//   - metadata providers (the lookup library): internal/metadata
//   - release sources (nyaa, AnimeTosho, Torznab): internal/source
//   - download clients (qBittorrent, Transmission): internal/client
//   - media servers (Jellyfin): internal/mediaserver
//
// Each of those packages has a contract test suite in its *test subpackage that every
// adapter must pass. docs/adr/0002-provider-adapters.md records the decisions.
package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Kind is the kind of service an adapter talks to. It is also the configuration section
// its instances live in (see ConfigSection).
type Kind string

// Adapter kinds.
const (
	KindList        Kind = "list"        // a user's anime list (animelist.Provider)
	KindMetadata    Kind = "metadata"    // titles, episodes, airing data, relations (metadata.Provider)
	KindSource      Kind = "source"      // torrent indexer (source.Source)
	KindClient      Kind = "client"      // torrent client (client.DownloadClient)
	KindMediaServer Kind = "mediaserver" // media library server (mediaserver.Server)
)

// Kinds lists every kind in a stable order.
var Kinds = []Kind{KindList, KindMetadata, KindSource, KindClient, KindMediaServer}

// ConfigSection is the TOML key that holds the instances of a kind: an array of tables
// (`[[sources]]`), except the download client, of which there is one (`[client]`).
func ConfigSection(k Kind) string {
	switch k {
	case KindList:
		return "lists"
	case KindMetadata:
		return "metadata"
	case KindSource:
		return "sources"
	case KindClient:
		return "client"
	case KindMediaServer:
		return "media_servers"
	}
	return string(k)
}

// namePattern is what instance names and adapter types look like: they end up in secret
// names, environment variables, stored rows and URLs.
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ValidName reports whether s can be an adapter type or instance name.
func ValidName(s string) bool { return namePattern.MatchString(s) }

// Instance is one configured instance of an adapter: a table of the kind's configuration
// section. Name and Type come from the `name` and `type` keys (Name defaults to Type), and
// Settings holds the remaining keys for the adapter to decode.
type Instance struct {
	Kind Kind
	// Name identifies the instance. It is what the core stores (releases.source for a
	// source), the prefix of its credentials in the secret store and how logs and the UI
	// name it, so it must stay stable once data refers to it.
	Name string
	// Type selects the adapter (`type = "nyaa"`).
	Type string
	// Settings are the other keys of the table, as TOML decoded them.
	Settings map[string]any
}

// String names the instance for messages: "source nyaa" or "source prowlarr (torznab)".
func (i Instance) String() string {
	if i.Name == i.Type || i.Type == "" {
		return fmt.Sprintf("%s %s", i.Kind, i.Name)
	}
	return fmt.Sprintf("%s %s (%s)", i.Kind, i.Name, i.Type)
}

// Decode decodes the instance's settings into v, a pointer to a struct with `toml` tags.
// Keys that v does not have are an error, so a typo does not silently fall back to a
// default. Credential keys (and their `_file` variants) are left to the core, which resolves
// them; adapters read credentials through Deps.Secret, never from Settings.
func (i Instance) Decode(v any, credentials ...Credential) error {
	settings := make(map[string]any, len(i.Settings))
	for k, val := range i.Settings {
		if isCredentialKey(k, credentials) {
			continue
		}
		settings[k] = val
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(settings); err != nil {
		return fmt.Errorf("%s: %w", i, err)
	}
	md, err := toml.NewDecoder(&buf).Decode(v)
	if err != nil {
		return fmt.Errorf("%s: %w", i, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, 0, len(extra))
		for _, k := range extra {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		return fmt.Errorf("%s: unknown setting %s", i, strings.Join(keys, ", "))
	}
	return nil
}

func isCredentialKey(k string, creds []Credential) bool {
	for _, c := range creds {
		if k == c.Key || k == c.Key+"_file" {
			return true
		}
	}
	return false
}

// CredentialKind says what a credential is, which decides how the UI asks for it.
type CredentialKind string

// Credential kinds. They extend secrets.Kind (password, token, url).
const (
	CredentialPassword CredentialKind = "password"
	CredentialToken    CredentialKind = "token"   // a bearer or access token pasted by the user
	CredentialAPIKey   CredentialKind = "api_key" // a static key (Torznab, Jellyfin)
	CredentialURL      CredentialKind = "url"     // a URL that holds a secret
	CredentialOAuth    CredentialKind = "oauth"   // obtained through an OAuth flow, never typed in
)

// Credential declares one secret an adapter needs. The core resolves it (configuration,
// `*_file`, environment, then the secret store) and renders the settings form from the
// declaration, so a new adapter gets its credentials page for free.
type Credential struct {
	// Key is the setting's key inside the instance table, e.g. "password" or "api_key".
	// `<key>_file` is accepted too. The secret's full name is SecretName(instance, Key).
	Key   string
	Label string
	Kind  CredentialKind
	// Required credentials must be set before the instance can be used; the doctor and
	// the UI say so instead of the adapter failing at its first request.
	Required bool
	Help     string
	// OAuth names the flows an oauth credential can be obtained with (e.g. "pin",
	// "authorization_code", "pkce"); empty for the other kinds.
	OAuth []string
	// OAuthSpec holds the endpoints of the browser flows (authorization_code, pkce) and
	// refresh; it is required when OAuth lists one of those.
	OAuthSpec *OAuthSpec
}

// OAuth flows an oauth credential can declare.
const (
	FlowPin               = "pin"                // the user pastes a token (or a code) the service displays
	FlowAuthorizationCode = "authorization_code" // browser redirect back to this service, with a client secret
	FlowPKCE              = "pkce"               // like authorization_code, protected by a code verifier
	FlowPassword          = "password"           // the user's name and password are exchanged for a token once
)

// OAuthSpec describes a service's OAuth endpoints. ClientIDKey and ClientSecretKey name
// other credentials of the same instance (kind api_key or password) that hold the
// application's client id and secret, so they are set in the same settings form.
type OAuthSpec struct {
	AuthURL         string
	TokenURL        string
	Scopes          []string
	ClientIDKey     string
	ClientSecretKey string
	// PKCEPlain selects the "plain" code challenge method for services that do not
	// support S256 (MyAnimeList).
	PKCEPlain bool
}

// HasFlow reports whether the credential offers the flow.
func (c Credential) HasFlow(flow string) bool { return slices.Contains(c.OAuth, flow) }

// SecretName is the name of an instance's credential in the secret store and in
// Config.SecretValue: `<section>.<instance>.<key>`, e.g. "sources.prowlarr.api_key".
// The default instances of the single sections use the section's names instead (see
// DefaultSecretNames).
func SecretName(inst Instance, key string) string {
	if n, ok := DefaultSecretNames[inst.Kind][inst.Name+"."+key]; ok {
		return n
	}
	return ConfigSection(inst.Kind) + "." + inst.Name + "." + key
}

// DefaultSecretNames maps "<instance>.<key>" of the default instances that the single
// configuration sections ([anilist], [qbittorrent]) stand for to their section's secret names.
var DefaultSecretNames = map[Kind]map[string]string{
	KindList: {
		"anilist.token":         "anilist.token",
		"anilist.client_secret": "anilist.client_secret",
	},
	KindClient: {
		"qbittorrent.password": "qbittorrent.password",
	},
}

// SecretResolver returns the current value of a secret by its full name (SecretName): the
// configuration's (`*_file`, environment, the file itself), else the secret store's, else "".
// The core provides it; it reads on every call, so values changed in the web UI apply
// without a restart.
type SecretResolver func(ctx context.Context, name string) (string, error)

// SecretFunc returns the current value of one of the instance's declared credentials, by
// Credential.Key; "" when it is unset. Asking for a key the adapter did not declare is an
// error, so every secret an adapter uses shows up in its declaration (and in the UI).
type SecretFunc func(ctx context.Context, key string) (string, error)

// Deps are what the core hands an adapter's factory. Every field may be zero: factories
// fall back to defaults (an HTTP client with a timeout, time.Now, a discarding logger) and
// work without a store (nothing cached or persisted).
type Deps struct {
	HTTP  *http.Client
	Store *store.Store
	Log   *slog.Logger
	Now   func() time.Time
	// DataDir is the service's data_dir. An adapter that keeps state of its own (an
	// embedded torrent engine, an offline database) uses a folder named after its instance
	// inside it.
	DataDir string
	// Secrets is set by the core. Registry.Build turns it into Secret for the instance.
	Secrets SecretResolver
	// Secret reads the instance's credentials. Adapters call it whenever they connect (or
	// per request), never once at construction, which is what makes credentials live.
	Secret SecretFunc
	// SetSecrets is set by the core; Registry.Build turns it into SetSecret for the instance.
	SetSecrets SecretWriter
	// SetSecret stores a new value of one of the instance's declared credentials in the
	// secret store (a refreshed OAuth token). It fails when the configuration sets the
	// credential or there is no store.
	SetSecret SecretSetFunc
}

// SecretWriter stores the value of a secret by its full name (SecretName).
type SecretWriter func(ctx context.Context, name, value string) error

// SecretSetFunc stores the value of one of the instance's declared credentials, by Credential.Key.
type SecretSetFunc func(ctx context.Context, key, value string) error

// SecretValue calls d.Secret, or returns "" when there is none.
func (d Deps) SecretValue(ctx context.Context, key string) (string, error) {
	if d.Secret == nil {
		return "", nil
	}
	return d.Secret(ctx, key)
}

// scoped returns deps whose Secret reads inst's declared credentials through d.Secrets.
func (d Deps) scoped(inst Instance, creds []Credential) Deps {
	declared := func(key string) error {
		if !slices.ContainsFunc(creds, func(c Credential) bool { return c.Key == key }) {
			return fmt.Errorf("%s: credential %q is not declared", inst, key)
		}
		return nil
	}
	d.Secret, d.SetSecret = nil, nil
	if resolve := d.Secrets; resolve != nil {
		d.Secret = func(ctx context.Context, key string) (string, error) {
			if err := declared(key); err != nil {
				return "", err
			}
			return resolve(ctx, SecretName(inst, key))
		}
	}
	if write := d.SetSecrets; write != nil {
		d.SetSecret = func(ctx context.Context, key, value string) error {
			if err := declared(key); err != nil {
				return err
			}
			return write(ctx, SecretName(inst, key), value)
		}
	}
	return d
}

// Descriptor declares an adapter type.
type Descriptor struct {
	Kind Kind
	// Type is the value of `type = "..."` that selects the adapter.
	Type string
	// DisplayName is how the UI names the service, e.g. "nyaa.si".
	DisplayName string
	// APIVersion is the version of the kind's interface the adapter implements; the
	// registry refuses adapters written against another version.
	APIVersion int
	// Singleton adapters allow one instance, named after the type. Use it for public sites
	// whose politeness limits are per process (one rate limiter for nyaa.si).
	Singleton bool
	// Frozen marks an integration kept but not actively developed (docs/adr/0006-simple-to-run.md
	// §6): it is compiled in and keeps its conformance suite, but it is not offered in setup and
	// not listed in the main Connections sections; it is listed under "More integrations" instead.
	Frozen bool
	// Credentials declares the adapter's secrets.
	Credentials []Credential
	// Fields declares the plain settings the owner sets (fields.go): the generic form of
	// Settings and the add_connection tool are built from them.
	Fields []Field
}

// Check validates the descriptor itself.
func (d Descriptor) Check() error {
	var errs []error
	if !slices.Contains(Kinds, d.Kind) {
		errs = append(errs, fmt.Errorf("unknown kind %q", d.Kind))
	}
	if !ValidName(d.Type) {
		errs = append(errs, fmt.Errorf("type %q must match %s", d.Type, namePattern))
	}
	if d.DisplayName == "" {
		errs = append(errs, errors.New("display name missing"))
	}
	if d.APIVersion <= 0 {
		errs = append(errs, errors.New("API version missing"))
	}
	seen := map[string]bool{}
	for _, c := range d.Credentials {
		switch {
		case !ValidName(c.Key):
			errs = append(errs, fmt.Errorf("credential key %q must match %s", c.Key, namePattern))
		case seen[c.Key]:
			errs = append(errs, fmt.Errorf("credential %q declared twice", c.Key))
		case c.Label == "":
			errs = append(errs, fmt.Errorf("credential %q has no label", c.Key))
		}
		seen[c.Key] = true
		switch c.Kind {
		case CredentialPassword, CredentialToken, CredentialAPIKey, CredentialURL:
			if len(c.OAuth) > 0 {
				errs = append(errs, fmt.Errorf("credential %q: OAuth flows on a %s", c.Key, c.Kind))
			}
		case CredentialOAuth:
			errs = append(errs, checkOAuth(c, d.Credentials)...)
		default:
			errs = append(errs, fmt.Errorf("credential %q: unknown kind %q", c.Key, c.Kind))
		}
	}
	errs = append(errs, d.checkFields()...)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("adapter %s %q: %w", d.Kind, d.Type, err)
	}
	return nil
}

// Checker is implemented by adapter instances that can test their connection and
// credentials cheaply (login, a version call, `Viewer`). The UI's test button and the
// doctor call it. Check must not change anything at the service.
type Checker interface {
	Check(ctx context.Context) error
}

// checkOAuth validates an oauth credential's flows and endpoints.
func checkOAuth(c Credential, all []Credential) []error {
	var errs []error
	if len(c.OAuth) == 0 {
		return []error{fmt.Errorf("credential %q: an oauth credential needs its flows", c.Key)}
	}
	browser := false
	for _, f := range c.OAuth {
		switch f {
		case FlowPin, FlowPassword:
		case FlowAuthorizationCode, FlowPKCE:
			browser = true
		default:
			errs = append(errs, fmt.Errorf("credential %q: unknown OAuth flow %q", c.Key, f))
		}
	}
	// Endpoints are optional: a service whose flows the UI does not drive (AniList's) declares
	// none. A declared spec must be complete.
	if spec := c.OAuthSpec; spec != nil {
		if spec.TokenURL == "" || (browser && spec.AuthURL == "") {
			errs = append(errs, fmt.Errorf("credential %q: OAuth endpoints incomplete", c.Key))
		}
		for _, k := range []string{spec.ClientIDKey, spec.ClientSecretKey} {
			if k != "" && !slices.ContainsFunc(all, func(o Credential) bool { return o.Key == k }) {
				errs = append(errs, fmt.Errorf("credential %q: client credential %q is not declared", c.Key, k))
			}
		}
	}
	return errs
}
