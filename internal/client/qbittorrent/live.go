// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
)

// Conn are the connection settings that can change while the service runs (web UI).
type Conn struct {
	URL      string
	Username string
	Password config.Secret
}

// Live is a download client whose connection settings come from a provider, so that a
// password or URL changed in the web UI applies without a restart. Every Current call asks
// the provider; when the settings differ from those of the client in use, a new Client is
// built (it logs in afresh on its first request) and swapped in. Callers holding the old
// client finish with it: the orchestrator takes one client per run, so a change made while
// a run is in progress applies to the next run.
type Live struct {
	base config.QBittorrent
	http *http.Client
	conn func(ctx context.Context) (Conn, error)

	// StopPoll, when set, replaces the interval between the checks that a Paused add is
	// listed stopped (200 ms); tests shorten it. Set it before the first Client call.
	StopPoll time.Duration

	mu  sync.Mutex
	cur *Client
	key Conn
}

var (
	_ client.DownloadClient = (*Live)(nil)
	_ client.Provider       = (*Live)(nil)
	_ client.FileMover      = (*Live)(nil)
)

// NewLive returns a Live client. base supplies the category and path mapping; conn the
// URL, user name and password. httpClient may be nil.
func NewLive(base config.QBittorrent, httpClient *http.Client, conn func(ctx context.Context) (Conn, error)) *Live {
	return &Live{base: base, http: httpClient, conn: conn}
}

// Client returns the client for the current connection settings.
func (l *Live) Client(ctx context.Context) (*Client, error) {
	c, err := l.conn(ctx)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur != nil && c == l.key {
		return l.cur, nil
	}
	cfg := l.base
	cfg.URL, cfg.Username, cfg.Password = c.URL, c.Username, c.Password
	qb, err := New(cfg, l.http)
	if err != nil {
		return nil, err
	}
	if l.StopPoll > 0 {
		qb.stopPoll = l.StopPoll
	}
	l.cur, l.key = qb, c
	return qb, nil
}

// Current implements client.Provider.
func (l *Live) Current(ctx context.Context) (client.DownloadClient, error) {
	c, err := l.Client(ctx)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Add implements client.DownloadClient with the current client.
func (l *Live) Add(ctx context.Context, req client.AddRequest) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.Add(ctx, req)
}

// List implements client.DownloadClient with the current client.
func (l *Live) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	c, err := l.Client(ctx)
	if err != nil {
		return nil, err
	}
	return c.List(ctx, tag)
}

// Remove implements client.DownloadClient with the current client.
func (l *Live) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.Remove(ctx, hash, deleteFiles)
}

// SetLocation implements client.FileMover with the current client.
func (l *Live) SetLocation(ctx context.Context, hash, dir string) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.SetLocation(ctx, hash, dir)
}

// RenameFile implements client.FileMover with the current client.
func (l *Live) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.RenameFile(ctx, hash, oldPath, newPath)
}

// Files implements client.FileMover with the current client.
func (l *Live) Files(ctx context.Context, hash string) ([]string, error) {
	c, err := l.Client(ctx)
	if err != nil {
		return nil, err
	}
	return c.Files(ctx, hash)
}

// FileList implements client.FileSelector with the current client.
func (l *Live) FileList(ctx context.Context, hash string) ([]client.File, error) {
	c, err := l.Client(ctx)
	if err != nil {
		return nil, err
	}
	return c.FileList(ctx, hash)
}

// SelectFiles implements client.FileSelector with the current client.
func (l *Live) SelectFiles(ctx context.Context, hash string, on, off []int) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.SelectFiles(ctx, hash, on, off)
}

// Start implements client.FileSelector with the current client.
func (l *Live) Start(ctx context.Context, hash string) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.Start(ctx, hash)
}

// Retag implements client.FileSelector with the current client.
func (l *Live) Retag(ctx context.Context, hash string, add, remove []string) error {
	c, err := l.Client(ctx)
	if err != nil {
		return err
	}
	return c.Retag(ctx, hash, add, remove)
}
