// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"fmt"
	"strings"
)

// Scope is what an API token may do: read < act < admin (ADR 0005 §3.1).
type Scope string

// ScopeRead may only read. ScopeAct may also change the wanted list and run jobs.
// ScopeAdmin may do everything. These are the only valid values; the CHECK on
// auth_tokens.scope agrees.
const (
	ScopeRead  Scope = "read"
	ScopeAct   Scope = "act"
	ScopeAdmin Scope = "admin"
)

// scopeRank orders the scopes (read < act < admin); anything else ranks -1.
func scopeRank(s Scope) int {
	switch s {
	case ScopeRead:
		return 0
	case ScopeAct:
		return 1
	case ScopeAdmin:
		return 2
	default:
		return -1
	}
}

// Includes reports whether s is at least as permissive as other, so admin
// includes act and act includes read. It fails closed: a scope outside the three,
// the empty one included, neither includes nor is included by anything, so a
// requirement left unset (a zero Scope) admits no token.
func (s Scope) Includes(other Scope) bool {
	need := scopeRank(other)
	return need >= 0 && scopeRank(s) >= need
}

// ParseScope accepts one scope name or a comma-separated list ("read,act"): it
// trims spaces, ignores case and returns the highest scope named. An empty
// string, an empty element or an unknown name is an error naming the bad value.
func ParseScope(s string) (Scope, error) {
	if s == "" {
		return Scope(""), errors.New("store: scope: empty")
	}
	best, bestRank := Scope(""), -1
	for _, part := range strings.Split(s, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			return Scope(""), fmt.Errorf("store: scope %q: empty element in %q", part, s)
		}
		var sc Scope
		switch name {
		case "read":
			sc = ScopeRead
		case "act":
			sc = ScopeAct
		case "admin":
			sc = ScopeAdmin
		default:
			return Scope(""), fmt.Errorf("store: scope %q: unknown (want read, act or admin)", part)
		}
		if rank := scopeRank(sc); rank > bestRank {
			best, bestRank = sc, rank
		}
	}
	return best, nil
}
