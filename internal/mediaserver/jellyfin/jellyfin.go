// SPDX-License-Identifier: GPL-3.0-or-later

// Package jellyfin is the Jellyfin media server adapter: it asks Jellyfin to rescan the
// library after downloads complete. It speaks the REST API of Jellyfin 10.8 and later with an API key
// (Dashboard, API Keys).
//
// Jellyfin reports paths as it sees them; `path_map` translates them, like the download
// client's.
package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Type is the adapter type (`type = "jellyfin"`).
const Type = "jellyfin"

// CredentialAPIKey is the key of the adapter's credential; the secret name is
// media_servers.<instance>.api_key.
const CredentialAPIKey = "api_key"

// Settings are the keys of a Jellyfin instance.
type Settings struct {
	// URL is the server's address (http://jellyfin.lan:8096).
	URL string `toml:"url"`
	// User names the Jellyfin user whose played state the progress sync reads; empty
	// turns the sync off.
	User string `toml:"user"`
	// PathMap translates between this service's folders and Jellyfin's.
	PathMap []config.PathMapping `toml:"path_map"`
}

var credentials = []provider.Credential{{
	Key: CredentialAPIKey, Label: "API key", Kind: provider.CredentialAPIKey, Required: true,
	Help: "Create one in Jellyfin under Dashboard, API Keys.",
}}

// Adapter declares the Jellyfin media server. Instances are not singletons.
func Adapter() mediaserver.Adapter {
	return mediaserver.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindMediaServer,
			Type:        Type,
			DisplayName: "Jellyfin",
			APIVersion:  mediaserver.APIVersion,
			Credentials: credentials,
			Fields: []provider.Field{
				{Key: "url", Label: "Address of the server", Kind: provider.FieldURL, Required: true,
					Help: "For example http://10.0.0.60:8096"},
				{Key: "user", Label: "User", Kind: provider.FieldText,
					Help: "Whose played episodes raise your AniList progress; empty turns it off."},
				{Key: "path_map", Label: "Folder mapping", Kind: provider.FieldPathMap,
					Help: "Only when Jellyfin sees other paths than this service."},
			},
		},
		New: func(inst provider.Instance, d provider.Deps) (mediaserver.Server, error) {
			var s Settings
			if err := inst.Decode(&s, credentials...); err != nil {
				return nil, err
			}
			base, err := url.Parse(strings.TrimRight(s.URL, "/"))
			switch {
			case s.URL == "":
				return nil, fmt.Errorf("%s: url is required", inst)
			case err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "":
				return nil, fmt.Errorf("%s: url must be an http(s) address", inst)
			case base.User != nil:
				return nil, fmt.Errorf("%s: url must not hold credentials; use the api_key credential", inst)
			}
			hc := d.HTTP
			if hc == nil {
				hc = &http.Client{Timeout: 60 * time.Second}
			}
			return &Server{name: inst.Name, base: base.String(), user: s.User, paths: client.NewPathMap(s.PathMap),
				http: hc, key: func(ctx context.Context) (string, error) { return d.SecretValue(ctx, CredentialAPIKey) }}, nil
		},
	}
}

// Server is a Jellyfin server.
type Server struct {
	name  string
	base  string
	user  string
	paths client.PathMap
	http  *http.Client
	key   func(ctx context.Context) (string, error)

	mu     sync.Mutex
	userID string // cached after the first successful lookup of user
}

var _ mediaserver.PlayedReader = (*Server)(nil)

// resolveUser returns the ID of the configured user (GET /Users, case-insensitive name).
func (s *Server) resolveUser(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.userID != "" {
		return s.userID, nil
	}
	var users []struct{ ID, Name string }
	if err := s.do(ctx, http.MethodGet, "/Users", nil, nil, &users); err != nil {
		return "", err
	}
	for _, u := range users {
		if strings.EqualFold(u.Name, s.user) && u.ID != "" {
			s.userID = u.ID
			return u.ID, nil
		}
	}
	return "", fmt.Errorf("jellyfin %s: no user named %q", s.name, s.user)
}

// Played implements mediaserver.PlayedReader: the played episodes and movies of the
// configured user, with their paths mapped to this service's folders.
func (s *Server) Played(ctx context.Context) ([]mediaserver.Played, error) {
	if strings.TrimSpace(s.user) == "" {
		return nil, mediaserver.ErrNoUser
	}
	id, err := s.resolveUser(ctx)
	if err != nil {
		return nil, err
	}
	const page = 500
	var out []mediaserver.Played
	for start := 0; ; {
		// GET /Items?userId= (Jellyfin 10.9+); /Users/{id}/Items is gone from 12.x, and its
		// answer there decoded as "no items".
		q := url.Values{
			"userId":           {id},
			"isPlayed":         {"true"},
			"includeItemTypes": {"Episode,Movie"},
			"recursive":        {"true"},
			"fields":           {"Path"},
			"startIndex":       {strconv.Itoa(start)},
			"limit":            {strconv.Itoa(page)},
		}
		var res struct {
			Items []struct {
				Path     string
				UserData struct{ LastPlayedDate time.Time }
			}
			TotalRecordCount *int
		}
		if err := s.do(ctx, http.MethodGet, "/Items", q, nil, &res); err != nil {
			return nil, err
		}
		if res.TotalRecordCount == nil { // not an items answer: never read it as "nothing played"
			return nil, fmt.Errorf("jellyfin %s: /Items answered without TotalRecordCount", s.name)
		}
		for _, it := range res.Items {
			if it.Path != "" {
				out = append(out, mediaserver.Played{Path: s.paths.ToLocal(it.Path), PlayedAt: it.UserData.LastPlayedDate})
			}
		}
		start += len(res.Items)
		if len(res.Items) == 0 || start >= *res.TotalRecordCount {
			return out, nil
		}
	}
}

// Name implements mediaserver.Server.
func (s *Server) Name() string { return s.name }

// String names the server without its key (fmt skips String on unexported fields).
func (s *Server) String() string { return "jellyfin " + s.name }

// GoString implements fmt.GoStringer for %#v.
func (s *Server) GoString() string { return "&jellyfin.Server{name: " + strconv.Quote(s.name) + "}" }

// Check implements provider.Checker: the server accepts the key.
func (s *Server) Check(ctx context.Context) error {
	var info struct{ ServerName, Version string }
	return s.do(ctx, http.MethodGet, "/System/Info", nil, nil, &info)
}

// Refresh implements mediaserver.Server. Without paths the whole library is scanned
// (POST /Library/Refresh); with paths Jellyfin is told that those folders changed
// (POST /Library/Media/Updated), which scans just them.
func (s *Server) Refresh(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return s.do(ctx, http.MethodPost, "/Library/Refresh", nil, nil, nil)
	}
	type update struct {
		Path       string
		UpdateType string
	}
	body := struct{ Updates []update }{}
	for _, p := range paths {
		body.Updates = append(body.Updates, update{Path: s.paths.ToRemote(p), UpdateType: "Modified"})
	}
	return s.do(ctx, http.MethodPost, "/Library/Media/Updated", nil, body, nil)
}

// do sends one request with the API key and decodes a JSON answer into out (when not nil).
func (s *Server) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	key, err := s.key(ctx)
	if err != nil {
		return err
	}
	if key == "" {
		return provider.Unauthorized("jellyfin " + s.name + ": no API key is set")
	}
	u := s.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+key+`"`)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin %s: %w", s.name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return provider.Unauthorized(fmt.Sprintf("jellyfin %s: the server rejected the API key (HTTP %d)", s.name, resp.StatusCode))
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("jellyfin %s: %s %s: HTTP %d", s.name, method, path, resp.StatusCode)
	case out == nil:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("jellyfin %s: %w", s.name, errors.Join(ctx.Err(), err))
		}
		return fmt.Errorf("jellyfin %s: %s: unreadable answer: %w", s.name, path, err)
	}
	return nil
}
