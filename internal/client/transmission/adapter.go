// SPDX-License-Identifier: GPL-3.0-or-later

package transmission

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "transmission"`).
const Type = "transmission"

// Credentials are the Transmission adapter's secrets: the RPC password.
var Credentials = []provider.Credential{
	{Key: "password", Label: "Transmission password", Kind: provider.CredentialPassword,
		Help: "The rpc-password of the user above (leave empty when RPC authentication is off)."},
}

// settings are the keys of the `[client]` table that the adapter reads.
type settings struct {
	URL      string              `toml:"url"`
	Username string              `toml:"username"`
	Category string              `toml:"category"`
	PathMap  config.PathMappings `toml:"path_map"`
}

// Adapter declares the Transmission download client. The password is a credential, read for
// every call, so a change applies at once. An empty url is allowed: every call then fails
// with ErrNotConfigured until one is set.
func Adapter() client.Adapter {
	return client.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindClient,
			Type:        Type,
			DisplayName: "Transmission",
			APIVersion:  client.APIVersion,
			Frozen:      true,
			Credentials: Credentials,
			Fields: []provider.Field{
				{Key: "url", Label: "Address of the RPC endpoint", Kind: provider.FieldURL, Required: true,
					Help: "For example http://10.0.0.7:9091/transmission/rpc"},
				{Key: "username", Label: "User name", Kind: provider.FieldText},
				{Key: "category", Label: "Category", Kind: provider.FieldText},
				{Key: "path_map", Label: "Folder mapping", Kind: provider.FieldPathMap,
					Help: "Only when the client sees other paths than this service."},
			},
		},
		New: func(inst provider.Instance, d provider.Deps) (client.DownloadClient, error) {
			var s settings
			if err := inst.Decode(&s, Credentials...); err != nil {
				return nil, err
			}
			if strings.TrimSpace(s.URL) == "" {
				return unconfigured{ErrNotConfigured}, nil // every call says so until a url is set
			}
			return New(Options{URL: s.URL, Username: s.Username, Category: s.Category,
				PathMap: client.NewPathMap(s.PathMap), HTTP: d.HTTP,
				Password: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, "password") }})
		},
	}
}

// capabilities are Transmission's (RPC 16 and later): labels carry tags and the category.
var capabilities = client.Capabilities{Magnet: true, TorrentURL: true, TorrentFile: true, Tags: true,
	Category: true, StoppedAdd: true}

// Capabilities implements client.Capable.
func (c *Client) Capabilities() client.Capabilities { return capabilities }

// Check implements provider.Checker: it asks for the session (login and version).
func (c *Client) Check(ctx context.Context) error {
	_, _, err := c.Version(ctx)
	return err
}

// String names the client by its URL. fmt does not call String on unexported fields, so a
// formatted Client could otherwise show them.
func (c *Client) String() string { return "transmission " + redactURL(c.endpoint) }

// GoString implements fmt.GoStringer for %#v.
func (c *Client) GoString() string {
	return "&transmission.Client{endpoint: " + strconv.Quote(redactURL(c.endpoint)) + "}"
}

// redactURL hides a password in the URL's user info.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "<invalid URL>"
	}
	return u.Redacted()
}

// unconfigured is the client of an instance without a URL.
type unconfigured struct{ err error }

func (u unconfigured) Add(context.Context, client.AddRequest) error { return u.err }
func (u unconfigured) List(context.Context, string) ([]client.Torrent, error) {
	return nil, u.err
}
func (u unconfigured) Remove(context.Context, string, bool) error { return u.err }
func (unconfigured) Capabilities() client.Capabilities            { return capabilities }
func (u unconfigured) Check(context.Context) error                { return u.err }
