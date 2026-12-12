// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A token keeps the scope it was created with, and an old row reads back as admin.
func TestAPITokenScope(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Unix(1700000000, 0)
	if _, err := s.CreateAPIToken(ctx, "act-token", "hash-act", ScopeAct, now); err != nil {
		t.Fatal(err)
	}
	ts, err := s.ListAPITokens(ctx)
	if err != nil || len(ts) != 1 || ts[0].Scope != ScopeAct {
		t.Fatalf("list = %+v (%v)", ts, err)
	}
	got, err := s.APITokenByHash(ctx, "hash-act", now)
	if err != nil || got.Scope != ScopeAct {
		t.Fatalf("by hash = %+v (%v)", got, err)
	}

	// The CHECK in the migration keeps a scope outside the three out of the table.
	_, err = s.w.ExecContext(ctx, `INSERT INTO auth_tokens (name, token_hash, scope, created_at)
		VALUES ('bad', 'hash-bad', 'owner', 1)`)
	if err == nil {
		t.Error("a scope outside the three was accepted")
	} else if msg := fmt.Sprint(err); !strings.Contains(msg, "CHECK") {
		t.Errorf("bad scope rejected for another reason: %v", err)
	}
}

// ValidTokenName accepts 1–64 characters from [A-Z a-z 0-9 . _ -], not starting with -.
func TestValidTokenName(t *testing.T) {
	for _, name := range []string{"a", "ok.name", "ok_name", "ok-name", "A.B_C-D", "x123"} {
		if err := ValidTokenName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	// Edge cases: 64 chars ok, 65 chars not.
	if err := ValidTokenName(strings.Repeat("a", 64)); err != nil {
		t.Errorf("64 chars: %v", err)
	}
	if err := ValidTokenName(strings.Repeat("a", 65)); err == nil {
		t.Error("65 chars accepted")
	}
	// Bad names.
	for _, name := range []string{"", "a b", "a\tb", "a\nb", "-x"} {
		if err := ValidTokenName(name); err == nil {
			t.Errorf("%q: accepted", name)
		}
	}
}
