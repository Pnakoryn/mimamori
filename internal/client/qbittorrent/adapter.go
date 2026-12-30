// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"net/url"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "qbittorrent"`).
const Type = "qbittorrent"

// Credentials are the qBittorrent adapter's secrets: the WebUI password. The default instance
// of the [qbittorrent] section stores it as "qbittorrent.password".
var Credentials = []provider.Credential{
	{Key: "password", Label: "qBittorrent password", Kind: provider.CredentialPassword,
		Help: "The WebUI password of the user above."},
}

// Adapter declares the qBittorrent download client. Its settings are those of the
// [qbittorrent] section (url, username, category, path_map); the password is a credential,
// read whenever the client connects, so a change applies to the next run (Live). An empty
// url is allowed: every call then fails with ErrNotConfigured until one is set.
func Adapter() client.Adapter {
	return client.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindClient,
			Type:        Type,
			DisplayName: "qBittorrent",
			APIVersion:  client.APIVersion,
			Credentials: Credentials,
		},
		New: func(inst provider.Instance, d provider.Deps) (client.DownloadClient, error) {
			var s config.QBittorrent
			if err := inst.Decode(&s, Credentials...); err != nil {
				return nil, err
			}
			return NewLive(s, d.HTTP, func(ctx context.Context) (Conn, error) {
				pass, err := d.SecretValue(ctx, "password")
				return Conn{URL: s.URL, Username: s.Username, Password: config.Secret(pass)}, err
			}), nil
		},
	}
}

// capabilities are qBittorrent's (WebUI API v2, 4.x and 5.x).
var capabilities = client.Capabilities{Magnet: true, TorrentURL: true, TorrentFile: true, Tags: true,
	Category: true, StoppedAdd: true, IncompleteDir: true, FileSelection: true}

// Capabilities implements client.Capable.
func (c *Client) Capabilities() client.Capabilities { return capabilities }

// Capabilities implements client.Capable.
func (l *Live) Capabilities() client.Capabilities { return capabilities }

// SupportsIncompleteDir implements client.IncompleteDirClient, like the clients it hands out.
func (l *Live) SupportsIncompleteDir() bool { return true }

// Check implements provider.Checker: it logs in and asks for the WebUI API version.
func (c *Client) Check(ctx context.Context) error {
	_, err := c.Version(ctx)
	return err
}

// Check implements provider.Checker with the current client.
func (l *Live) Check(ctx context.Context) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.Check(ctx)
}

// String names the client by its URL. fmt does not call String on unexported fields, so
// without it a formatted Client would show the password.
func (c *Client) String() string { return "qbittorrent " + redactURL(c.base) }

// GoString implements fmt.GoStringer for %#v, for the same reason as String.
func (c *Client) GoString() string {
	return "&qbittorrent.Client{base: " + strconv.Quote(redactURL(c.base)) + "}"
}

// String names the live client without its connection settings (see Client.String).
func (l *Live) String() string { return "qbittorrent (live)" }

// GoString implements fmt.GoStringer for %#v.
func (l *Live) GoString() string { return "&qbittorrent.Live{}" }

// redactURL hides a password in the URL's user info.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "<invalid URL>"
	}
	return u.Redacted()
}
