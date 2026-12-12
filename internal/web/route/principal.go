// SPDX-License-Identifier: GPL-3.0-or-later

package route

import (
	"context"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Principal is who a request acts as.
type Principal struct {
	Via   string // "session", "token" or "none"
	User  string
	Scope store.Scope // what the request may do; only a token can be narrower than admin
	CSRF  string      // the session's CSRF token (via "session")
}

type principalKey struct{}

// WithPrincipal returns ctx carrying p, the caller the authentication has identified.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf returns the caller of r, nil when the authentication has not identified one.
func PrincipalOf(r *http.Request) *Principal {
	return PrincipalFrom(r.Context())
}

// PrincipalFrom returns the caller ctx carries, nil when there is none.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

// Actor names the caller ctx carries for a log line: the user, "web" without a principal.
func Actor(ctx context.Context) string {
	p := PrincipalFrom(ctx)
	switch {
	case p == nil:
		return "web"
	case p.User != "":
		return p.User
	}
	return "web (auth " + p.Via + ")"
}
