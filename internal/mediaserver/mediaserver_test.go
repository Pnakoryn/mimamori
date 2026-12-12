// SPDX-License-Identifier: GPL-3.0-or-later

package mediaserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/mediaserver"
)

type stub struct {
	name  string
	err   error
	calls int
}

func (s *stub) Name() string { return s.name }
func (s *stub) Refresh(context.Context, []string) error {
	s.calls++
	return s.err
}

func TestRefreshKeepsGoing(t *testing.T) {
	boom1, boom2 := errors.New("boom1"), errors.New("boom2")
	a, b, c := &stub{name: "a", err: boom1}, &stub{name: "b"}, &stub{name: "c", err: boom2}
	err := mediaserver.Refresh(context.Background(), []mediaserver.Server{a, b, c})
	if a.calls != 1 || b.calls != 1 || c.calls != 1 {
		t.Fatalf("calls = %d %d %d, want every server asked once", a.calls, b.calls, c.calls)
	}
	if !errors.Is(err, boom1) || !errors.Is(err, boom2) {
		t.Fatalf("err = %v, want both failures joined", err)
	}
	if !strings.Contains(err.Error(), "a: boom1") || !strings.Contains(err.Error(), "c: boom2") {
		t.Errorf("err = %q, want the server names", err)
	}
	if err := mediaserver.Refresh(context.Background(), []mediaserver.Server{b}); err != nil {
		t.Errorf("healthy server: %v", err)
	}
}
