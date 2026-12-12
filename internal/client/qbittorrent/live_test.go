// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
)

// Live builds a new client (a fresh login) only when the connection settings change, and
// a client handed out before keeps working with the settings it was built for.
func TestLiveSwapsOnChange(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	var mu sync.Mutex
	conn := Conn{URL: srv.URL, Username: "admin", Password: "wrong"}
	l := NewLive(config.QBittorrent{Category: "anime"}, nil, func(context.Context) (Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		return conn, nil
	})
	ctx := context.Background()
	if _, err := l.List(ctx, ""); !errors.Is(err, ErrLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	old, err := l.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	conn.Password = "secret"
	mu.Unlock()
	if _, err := l.List(ctx, ""); err != nil {
		t.Fatalf("after the change: %v", err)
	}
	cur, _ := l.Current(ctx)
	if cur == old {
		t.Fatal("the client was not rebuilt")
	}
	if _, err := old.List(ctx, ""); !errors.Is(err, ErrLogin) {
		t.Errorf("the old client changed its settings: %v", err)
	}
	if again, _ := l.Current(ctx); again != cur {
		t.Error("rebuilt without a change")
	}
	if f.logins != 1 {
		t.Errorf("logins %d", f.logins)
	}
	var _ client.Provider = l
}

func TestLiveNotConfigured(t *testing.T) {
	l := NewLive(config.QBittorrent{}, nil, func(context.Context) (Conn, error) { return Conn{}, nil })
	if err := l.Add(context.Background(), client.AddRequest{Magnet: "magnet:?xt=urn:btih:x"}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("err = %v", err)
	}
	boom := errors.New("store down")
	l = NewLive(config.QBittorrent{}, nil, func(context.Context) (Conn, error) { return Conn{}, boom })
	if err := l.Remove(context.Background(), "h", false); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}
