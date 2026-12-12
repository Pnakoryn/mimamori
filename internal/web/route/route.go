// SPDX-License-Identifier: GPL-3.0-or-later

// Package route holds the route table entry of the /api routes and the wrappers every
// request goes through: recover, request ID, scope, rate limit and audit. It reads the
// caller (Principal) that the authentication of internal/web has put in the context, and
// never imports internal/web.
package route

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/audit"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Route is one entry of the route table of ADR 0005 §3.2: the scope a token needs for an
// /api route, its audit action and fields, and its handler.
type Route struct {
	Pattern string
	Need    store.Scope
	Action  string   // the audit action of an unsafe method, dotted by object; empty for reads
	Audit   []string // the JSON body fields the audit log may record (nil: none)
	Fn      func(http.ResponseWriter, *http.Request) error
}

// Wrapper is one step of the request path.
type Wrapper func(http.Handler) http.Handler

// Chain applies the wrappers to h, the first one outermost. The request path uses one
// fixed order: recover, request ID, auth, scope, rate limit, audit.
func Chain(h http.Handler, wrappers ...Wrapper) http.Handler {
	for i := len(wrappers) - 1; i >= 0; i-- {
		h = wrappers[i](h)
	}
	return h
}

// Guard is what the wrappers need from the server.
type Guard struct {
	Log     *slog.Logger
	Now     func() time.Time
	Limiter *Limiter
	// Record appends one audit row for r. For a refusal action is empty and the route's
	// action is looked up.
	Record func(r *http.Request, pattern, action string, args json.RawMessage, result, detail string)
	// Classes returns the rate buckets a request r to pattern draws from; nil (or no
	// class) refuses every token call (fail closed). It may read r's body only through
	// BufferBody, so the handler still gets all of it.
	Classes func(pattern string, r *http.Request) []RateClass
	// Need returns the scope a request to rt needs when it depends on the request; nil:
	// rt.Need.
	Need func(rt Route, r *http.Request) store.Scope
}

// Handle adapts a handler that returns an error: the error goes through Fail.
func (g *Guard) Handle(fn func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			Fail(g.Log, w, r, err)
		}
	})
}

// Recover turns a handler panic into the generic 500 of Fail (with the request ID) and
// logs it with the stack. It sits outside WithRequestID, so the ID is read back from the
// response header that WithRequestID has already set.
func (g *Guard) Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer g.recovered(w, r)
		next.ServeHTTP(w, r)
	})
}

// recovered is Recover's deferred call: it must be the deferred function itself for
// recover to see the panic.
func (g *Guard) recovered(w http.ResponseWriter, r *http.Request) {
	p := recover()
	if p == nil {
		return
	}
	if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(p)
	}
	id := w.Header().Get("X-Request-Id")
	g.Log.Error("http handler panicked", "method", r.Method, "path", r.URL.Path,
		"request_id", id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
	rr := r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
	Fail(g.Log, w, rr, fmt.Errorf("handler panicked: %v", p))
}

// Scope refuses (403, audited as denied) a token whose scope is below what the route
// needs. Sessions and mode none are admin and pass.
func (g *Guard) Scope(rt Route) Wrapper {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			need := rt.Need
			if g.Need != nil {
				need = g.Need(rt, r)
			}
			if g.ScopeAllowed(w, r, rt.Pattern, need) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// RateLimit answers 429 when the token is over its limit (ratelimit.go). It runs after
// Scope: a refused scope costs no token, an allowed call draws from the bucket.
func (g *Guard) RateLimit(rt Route) Wrapper {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if g.RateLimited(w, r, rt.Pattern) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Audit records an unsafe request in the audit log once the handler has answered.
func (g *Guard) Audit(rt Route) Wrapper {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			body := BufferBody(r)
			rec := &AuditWriter{ResponseWriter: w, Status: http.StatusOK}
			next.ServeHTTP(rec, r)
			var in map[string]any
			if len(body) > MaxBody || json.Unmarshal(body, &in) != nil {
				in = nil
			}
			result, detail := "ok", ""
			if rec.Status >= 400 {
				result = "error"
				var eb ErrBody
				_ = json.Unmarshal(rec.errBody.Bytes(), &eb)
				detail = strings.Join(strings.Fields(eb.Error), " ")
			}
			g.Record(r, rt.Pattern, rt.Action, audit.Args(rt.Audit, in), result, detail)
		})
	}
}

// ScopeAllowed reports whether the request may reach a route that needs need. Sessions and
// mode none are admin and pass; a token passes when its scope includes need. Anything
// else (no principal, an unknown kind, a token of a lower or zero scope) is refused: 403,
// audited as denied, and false.
func (g *Guard) ScopeAllowed(w http.ResponseWriter, r *http.Request, pattern string, need store.Scope) bool {
	p := PrincipalOf(r)
	var detail, msg string
	switch {
	case p == nil:
		detail, msg = "no principal, needs "+string(need), "not authenticated; "+pattern+" needs "+string(need)
	case p.Via == "session" || p.Via == "none":
		return true
	case p.Via == "token":
		if p.Scope.Includes(need) {
			return true
		}
		detail, msg = "scope "+string(p.Scope)+", needs "+string(need), "this token's scope is "+string(p.Scope)+"; "+pattern+" needs "+string(need)
	default:
		detail, msg = "unknown principal "+strconv.Quote(p.Via)+", needs "+string(need), "unknown caller; "+pattern+" needs "+string(need)
	}
	g.Record(r, pattern, "", nil, "denied", detail)
	WriteJSON(w, http.StatusForbidden, ErrBody{Error: msg})
	return false
}

// RateLimited answers 429 with Retry-After when the token behind r is over its limit and
// reports true. Only tokens are limited: sessions are people.
func (g *Guard) RateLimited(w http.ResponseWriter, r *http.Request, pattern string) bool {
	p := PrincipalOf(r)
	if p == nil || p.Via != "token" {
		return false
	}
	var classes []RateClass
	if g.Classes != nil {
		classes = g.Classes(pattern, r)
	}
	ok, class, wait, audit := g.Limiter.Allow(p.User, classes, g.Now())
	if ok {
		return false
	}
	if audit {
		g.Record(r, pattern, "", nil, "limited", class.String()+" limit")
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	WriteJSON(w, http.StatusTooManyRequests, ErrBody{Error: "rate limit: retry in " + strconv.Itoa(int(math.Ceil(wait.Seconds()))) + "s"})
	return true
}

// BufferBody reads up to MaxBody+1 bytes of the body for the audit args and hands the
// handler the same stream (buffer, then the rest), so its own limit and errors stay as
// they were.
func BufferBody(r *http.Request) []byte {
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	return body
}

// AuditWriter captures the status (default 200) and a bounded copy of an error body.
type AuditWriter struct {
	http.ResponseWriter
	Status int
	// Refused is why a form save was refused (validation failed, nothing stored) although the
	// answer is not an error status; "" when it was not.
	Refused string
	errBody bytes.Buffer
}

// WriteHeader records the status and passes it on.
func (a *AuditWriter) WriteHeader(code int) {
	a.Status = code
	a.ResponseWriter.WriteHeader(code)
}

// Write keeps a bounded copy of an error body and passes b on.
func (a *AuditWriter) Write(b []byte) (int, error) {
	if a.Status >= 400 && a.errBody.Len() < 4096 {
		a.errBody.Write(b)
	}
	return a.ResponseWriter.Write(b)
}

// Unwrap returns the wrapped writer (for http.ResponseController).
func (a *AuditWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }
