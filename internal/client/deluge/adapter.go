// SPDX-License-Identifier: GPL-3.0-or-later

package deluge

import (
	"context"
	"net/url"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "deluge"`).
const Type = "deluge"

// Credentials are the Deluge adapter's secrets: the Web UI password (Deluge has no user
// names; a fresh install's password is "deluge").
var Credentials = []provider.Credential{
	{Key: "password", Label: "Deluge Web UI password", Kind: provider.CredentialPassword,
		Help: "The password you log in to the Deluge Web UI with."},
}

// Settings are the adapter's settings (the keys of the `[client]` table besides type).
type Settings struct {
	URL string `toml:"url"`
	// Category is accepted like the other clients' (the dispatcher passes it on every add); Deluge
	// has labels only, see labelFor.
	Category string              `toml:"category"`
	Daemon   string              `toml:"daemon"`
	PathMap  config.PathMappings `toml:"path_map"`
}

// Adapter declares the Deluge download client. The password is a credential, read whenever
// the client logs in, so a change applies as soon as the session ends. An empty url is
// allowed: every call then fails with ErrNotConfigured until one is set.
func Adapter() client.Adapter {
	return client.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindClient,
			Type:        Type,
			DisplayName: "Deluge",
			APIVersion:  client.APIVersion,
			Frozen:      true,
			Credentials: Credentials,
			Fields: []provider.Field{
				{Key: "url", Label: "Address of the Deluge Web UI", Kind: provider.FieldURL, Required: true,
					Help: "For example http://10.0.0.50:8112"},
				{Key: "daemon", Label: "Daemon", Kind: provider.FieldText,
					Help: "The daemon the Web UI connects to: a host ID, host:port or a host name. Empty: the first one it knows."},
				{Key: "category", Label: "Category", Kind: provider.FieldText},
				{Key: "path_map", Label: "Folder mapping", Kind: provider.FieldPathMap,
					Help: "Only when the client sees other paths than this service."},
			},
		},
		New: func(inst provider.Instance, d provider.Deps) (client.DownloadClient, error) {
			var s Settings
			if err := inst.Decode(&s, Credentials...); err != nil {
				return nil, err
			}
			return New(Options{URL: s.URL, Daemon: s.Daemon, PathMap: s.PathMap, HTTP: d.HTTP,
				Password: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, "password") }})
		},
	}
}

// capabilities are Deluge's (2.x with the Label plugin). Tags and Category are the label,
// the only per-torrent text Deluge keeps (see labelFor). IncompleteDir is off: the
// dispatcher downloads into the download dir and copies, which also keeps the save path
// Deluge reports stable.
var capabilities = client.Capabilities{Magnet: true, TorrentURL: true, TorrentFile: true, Tags: true,
	Category: true, StoppedAdd: true}

// Capabilities implements client.Capable.
func (c *Client) Capabilities() client.Capabilities { return capabilities }

// String names the client by its URL, so that a formatted Client never shows more.
func (c *Client) String() string { return "deluge " + redactURL(c.base) }

// GoString implements fmt.GoStringer for %#v.
func (c *Client) GoString() string {
	return "&deluge.Client{base: " + strconv.Quote(redactURL(c.base)) + "}"
}

// redactURL hides a password in the URL's user info.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "<invalid URL>"
	}
	return u.Redacted()
}
