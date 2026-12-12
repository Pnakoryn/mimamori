// SPDX-License-Identifier: GPL-3.0-or-later

// Package mediaserver defines media servers (Jellyfin): the library refresh after a
// download completes. mediaservertest is the contract suite; docs/adr/0002-provider-adapters.md
// explains the model.
package mediaserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// APIVersion is the version of the Server interface. It changes when a method or the
// meaning of a field changes incompatibly; new optional interfaces, capabilities and fields
// that may stay zero keep it.
const APIVersion = 1

// Server is a media server.
//
// The contract (checked by mediaservertest):
//   - Name is the instance name.
//   - Refresh asks the server to rescan the folders (local paths, mapped by the adapter;
//     none means the whole library) and returns once the server accepted the request, not
//     when the scan ends.
//   - Rejected credentials match provider.ErrUnauthorized; a cancelled ctx ends a call;
//     safe for concurrent use; errors and the formatted server never contain a credential.
type Server interface {
	Name() string
	Refresh(ctx context.Context, paths []string) error
}

// ErrNoUser is returned by PlayedReader.Played when the server has no user configured.
var ErrNoUser = errors.New("mediaserver: no user is configured")

// Played is one item the configured user has played.
type Played struct {
	// Path is the item's local path (this service's side of path_map).
	Path string
	// PlayedAt is when the server last saw it played; zero when unknown.
	PlayedAt time.Time
}

// PlayedReader is an optional interface of a Server: it lists what the configured user
// played. It fails (never returns an empty list) when the list cannot be read, and returns
// ErrNoUser when no user is configured.
type PlayedReader interface {
	Played(ctx context.Context) ([]Played, error)
}

// Registry holds the media-server adapters.
type Registry = provider.Registry[Server]

// Adapter is a registered media-server adapter.
type Adapter = provider.Adapter[Server]

// NewRegistry returns an empty media-server registry.
func NewRegistry() *Registry {
	return provider.NewRegistry[Server](provider.KindMediaServer, APIVersion)
}

// Refresh asks every server to rescan (the whole library). A server that fails does not
// keep the others from being asked; the errors are joined.
func Refresh(ctx context.Context, servers []Server) error {
	var errs []error
	for _, srv := range servers {
		if err := srv.Refresh(ctx, nil); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", srv.Name(), err))
		}
	}
	return errors.Join(errs...)
}
