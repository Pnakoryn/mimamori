// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Kind is what a credential is, which decides how the UI asks for it.
type Kind string

// Credential kinds.
const (
	KindPassword Kind = "password"
	KindToken    Kind = "token"
	KindURL      Kind = "url" // a URL that holds a secret (webhook URLs, private topics)
	KindAPIKey   Kind = "api_key"
	KindOAuth    Kind = "oauth" // an OAuth token set, obtained by connecting an account
)

// Field declares a credential: its key (the dotted config key, which is also its name in
// the store), the component it belongs to and how to ask for it. Group is also the name of
// the doctor checks that test it.
type Field struct {
	Key   string `json:"key"`
	Group string `json:"group"`
	Label string `json:"label"`
	Kind  Kind   `json:"kind"`
	Help  string `json:"help,omitempty"`
	// Title names the group in the UI; empty for the built-in groups, which the UI names.
	Title string `json:"title,omitempty"`
	// Instance is the adapter instance a declared credential belongs to, e.g. "sources.prowlarr";
	// empty for the built-in fields.
	Instance string `json:"instance,omitempty"`
	// Required credentials must be set before the instance can be used.
	Required bool `json:"required,omitempty"`
	// OAuth lists the flows an oauth credential can be obtained with.
	OAuth []string `json:"oauth,omitempty"`
	// Spec holds the OAuth endpoints of an oauth credential.
	Spec *provider.OAuthSpec `json:"-"`
}

// Groups of credentials.
const (
	GroupQBittorrent = "qbittorrent"
	GroupAniList     = "anilist"
	GroupNotify      = "notify"
)

var fields = []Field{
	{Key: "qbittorrent.password", Group: GroupQBittorrent, Label: "qBittorrent password", Kind: KindPassword,
		Help: "The WebUI password of the user above."},
	{Key: "anilist.token", Group: GroupAniList, Label: "AniList token", Kind: KindToken,
		Help: "Set it on the AniList page: the token is checked with AniList before it is saved."},
	{Key: "anilist.client_secret", Group: GroupAniList, Label: "AniList client secret", Kind: KindPassword,
		Help: "Only for the authorization-code flow (needs base_url)."},
	{Key: "notify.ntfy.url", Group: GroupNotify, Label: "ntfy topic URL", Kind: KindURL,
		Help: "For example https://ntfy.sh/my-topic; anyone who knows it can read the topic."},
	{Key: "notify.ntfy.token", Group: GroupNotify, Label: "ntfy access token", Kind: KindToken,
		Help: "Only for a protected topic."},
	{Key: "notify.discord.url", Group: GroupNotify, Label: "Discord webhook URL", Kind: KindURL},
	{Key: "notify.webhook.url", Group: GroupNotify, Label: "Webhook URL", Kind: KindURL,
		Help: "Receives a JSON POST per event."},
	{Key: "notify.webhook.token", Group: GroupNotify, Label: "Webhook token", Kind: KindToken,
		Help: "Sent as Authorization: Bearer."},
}

// Fields returns the built-in credentials in display order (see Catalog for the credentials
// that adapters declare).
func Fields() []Field { return append([]Field(nil), fields...) }

// Lookup returns the built-in credential with the key.
func Lookup(key string) (Field, bool) { return builtin.Lookup(key) }

// Sources of a credential's value, in order of precedence.
const (
	SourceEnv    = config.OriginEnv    // an MIMAMORI_* environment variable
	SourceFile   = config.OriginFile   // a *_file of the configuration
	SourceConfig = config.OriginConfig // the config file itself
	SourceStore  = config.OriginStore  // set in the web UI
	SourceUnset  = ""
)

// Status is what may be shown about a credential: never its value.
type Status struct {
	Field
	Set bool `json:"set"`
	// Source is where the value in use comes from (Source* constants); empty when unset.
	Source string `json:"source"`
	// Ref names the environment variable or file of an env or file source.
	Ref string `json:"ref,omitempty"`
	// ReadOnly is true when the configuration sets the value, so the UI cannot change it.
	ReadOnly bool `json:"read_only"`
	// Stored is true when the store holds a value, also one the configuration overrides.
	Stored    bool       `json:"stored"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	// Unreadable is true when the stored value cannot be decrypted with the current key.
	Unreadable bool `json:"unreadable,omitempty"`
}

// Statuses reports every built-in credential: set or not, and where from. v may be nil
// (no store).
func Statuses(ctx context.Context, v *Vault, cfg *config.Config) ([]Status, error) {
	return builtin.Statuses(ctx, v, cfg)
}

// Value returns the credential in use for key: the configuration's, else the stored one,
// else "". ErrUnreadable when only an undecryptable stored value exists.
func Value(ctx context.Context, v *Vault, cfg *config.Config, key string) (string, error) {
	if val, _ := configValue(cfg, key); val != "" {
		return val.Reveal(), nil
	}
	if v == nil {
		return "", nil
	}
	val, err := v.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	return val, nil
}

// Fill returns base with every credential that the configuration leaves unset taken from
// the store. A stored value that cannot be read stays unset and is reported in the error;
// the returned configuration is usable either way. v may be nil.
func Fill(ctx context.Context, v *Vault, base *config.Config) (*config.Config, error) {
	if v == nil {
		return base, nil
	}
	values := map[string]config.Secret{}
	var errs []error
	for _, key := range config.SecretKeys() {
		cur, o := base.SecretValue(key)
		if cur != "" && o.Kind != config.OriginStore {
			continue
		}
		val, err := v.Get(ctx, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if cur != "" {
				values[key] = "" // filled before, cleared since
			}
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		default:
			values[key] = config.Secret(val)
		}
	}
	if len(values) == 0 {
		return base, errors.Join(errs...)
	}
	return base.WithSecrets(values), errors.Join(errs...)
}
