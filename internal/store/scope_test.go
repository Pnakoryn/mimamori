// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"fmt"
	"strings"
	"testing"
)

// ParseScope accepts one name or a list and returns the highest one named.
func TestParseScope(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Scope
	}{
		{"read", ScopeRead},
		{"act", ScopeAct},
		{"admin", ScopeAdmin},
		{"ADMIN", ScopeAdmin},
		{" act ", ScopeAct},
		{"read,act", ScopeAct},
		{"admin,read", ScopeAdmin},
	} {
		got, err := ParseScope(c.in)
		if err != nil || got != c.want {
			t.Errorf("parse %q = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []struct {
		in    string
		names string // the error has to name this
	}{
		{"", ""},
		{"owner", "owner"},
		{"read,", "read,"},
		{"read,,act", "read,,act"},
	} {
		got, err := ParseScope(bad.in)
		if err == nil || got != "" {
			t.Errorf("parse %q = %q, %v; want an error", bad.in, got, err)
			continue
		}
		if !strings.Contains(fmt.Sprint(err), bad.names) {
			t.Errorf("parse %q: the error does not name the bad value: %v", bad.in, err)
		}
	}
}

// Includes is the scope order: admin includes act includes read.
func TestScopeIncludes(t *testing.T) {
	all := []Scope{ScopeRead, ScopeAct, ScopeAdmin}
	want := map[Scope]map[Scope]bool{
		ScopeRead:  {ScopeRead: true, ScopeAct: false, ScopeAdmin: false},
		ScopeAct:   {ScopeRead: true, ScopeAct: true, ScopeAdmin: false},
		ScopeAdmin: {ScopeRead: true, ScopeAct: true, ScopeAdmin: true},
	}
	for _, by := range all {
		for _, need := range all {
			got := by.Includes(need)
			if got != want[by][need] {
				t.Errorf("%s includes %s = %v, want %v", by, need, got, want[by][need])
			}
		}
	}
	// Fail closed: an unknown or unset scope, on either side, includes nothing and
	// is included by nothing, not even admin.
	for _, odd := range []Scope{"", "bogus", "ADMIN"} {
		for _, s := range all {
			if s.Includes(odd) {
				t.Errorf("%s includes %q", s, odd)
			}
			if odd.Includes(s) {
				t.Errorf("%q includes %s", odd, s)
			}
		}
	}
}
