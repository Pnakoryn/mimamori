// SPDX-License-Identifier: GPL-3.0-or-later

package web

// The scope matrix of ADR 0005 §3.2: the scope a token needs for every route. It is the
// specification of the route table, written before it and pinned by hash in the issue that
// added it, so change it only together with the ADR.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// scopeRow is one route: its pattern as registered, a concrete request for it, and the
// scope a token needs. noCall marks routes whose handler would contact the outside world
// or start real work once allowed; only their refusal is exercised.
type scopeRow struct {
	pattern string // "METHOD /path/{wildcard}" as given to the mux
	target  string // a concrete path (+ query) for the request
	need    store.Scope
	noCall  bool
}

// The IDs in targets do not exist, so an allowed request ends in the handler's 404 or 400
// and changes nothing.
var apiScopeMatrix = []scopeRow{
	{"POST /api/auth/logout", "/api/auth/logout", store.ScopeRead, false},
	{"GET /api/auth/session", "/api/auth/session", store.ScopeRead, false},
	{"GET /api/status", "/api/status", store.ScopeRead, false},
	{"GET /api/doctor", "/api/doctor", store.ScopeRead, true},
	{"GET /api/catalog/search", "/api/catalog/search?q=x", store.ScopeRead, true},
	{"GET /api/wanted", "/api/wanted", store.ScopeRead, false},
	{"GET /api/calendar", "/api/calendar", store.ScopeRead, false},
	{"GET /api/explain", "/api/explain?series=999999", store.ScopeRead, false},
	{"GET /api/openapi.json", "/api/openapi.json", store.ScopeRead, false},

	{"GET /api/series", "/api/series", store.ScopeRead, false},
	{"GET /api/series/{id}", "/api/series/999999", store.ScopeRead, false},
	{"PATCH /api/series/{id}", "/api/series/999999", store.ScopeAct, false},
	{"POST /api/series/{id}/redownload", "/api/series/999999/redownload", store.ScopeAct, false},
	{"POST /api/series/{id}/skip", "/api/series/999999/skip", store.ScopeAct, false},
	{"POST /api/series/{id}/block", "/api/series/999999/block", store.ScopeAct, false},
	{"PUT /api/series/{id}/group-lock", "/api/series/999999/group-lock", store.ScopeAdmin, false},
	{"DELETE /api/series/{id}/group-lock", "/api/series/999999/group-lock", store.ScopeAdmin, false},
	{"POST /api/series/{id}/keep", "/api/series/999999/keep", store.ScopeAct, false},
	{"POST /api/series/{id}/unkeep", "/api/series/999999/unkeep", store.ScopeAct, false},
	{"POST /api/ignore/{action}", "/api/ignore/skip", store.ScopeAct, false},
	{"POST /api/series/{id}/confirm-removal", "/api/series/999999/confirm-removal", store.ScopeAct, false},

	{"GET /api/library", "/api/library", store.ScopeRead, false},
	{"GET /api/library/problems", "/api/library/problems", store.ScopeRead, false},
	{"GET /api/series/{id}/search", "/api/series/999999/search", store.ScopeRead, false},
	{"POST /api/series/{id}/search", "/api/series/999999/search", store.ScopeAct, true},
	{"POST /api/series/{id}/grab", "/api/series/999999/grab", store.ScopeAct, false},
	{"POST /api/series/{id}/plan", "/api/series/999999/plan", store.ScopeAct, true},
	{"POST /api/grab", "/api/grab", store.ScopeAct, false},

	{"GET /api/series/{id}/aliases", "/api/series/999999/aliases", store.ScopeRead, false},
	{"POST /api/series/{id}/aliases", "/api/series/999999/aliases", store.ScopeAct, false},
	{"DELETE /api/series/{id}/aliases", "/api/series/999999/aliases", store.ScopeAct, false},
	{"GET /api/series/{id}/ids", "/api/series/999999/ids", store.ScopeRead, false},
	{"DELETE /api/series/{id}/ids/{namespace}/{external_id}", "/api/series/999999/ids/anilist/1", store.ScopeAct, false},
	{"POST /api/series/{id}/merge", "/api/series/999999/merge", store.ScopeAct, false},
	{"GET /api/conflicts", "/api/conflicts", store.ScopeRead, false},
	{"POST /api/conflicts/{id}/merge", "/api/conflicts/999999/merge", store.ScopeAct, false},
	{"POST /api/conflicts/{id}/dismiss", "/api/conflicts/999999/dismiss", store.ScopeAct, false},
	{"GET /api/series/{id}/pins", "/api/series/999999/pins", store.ScopeRead, false},
	{"POST /api/series/{id}/pins", "/api/series/999999/pins", store.ScopeAct, false},
	{"DELETE /api/series/{id}/pins", "/api/series/999999/pins", store.ScopeAct, false},
	{"GET /api/series/{id}/blocked", "/api/series/999999/blocked", store.ScopeRead, false},
	{"DELETE /api/series/{id}/blocked/{infohash}", "/api/series/999999/blocked/abc", store.ScopeAct, false},
	{"DELETE /api/series/{id}/blocked", "/api/series/999999/blocked", store.ScopeAct, false},

	{"POST /api/runs", "/api/runs", store.ScopeAct, true},
	{"GET /api/runs", "/api/runs", store.ScopeRead, false},
	{"GET /api/runs/{id}", "/api/runs/999999", store.ScopeRead, false},
	{"GET /api/downloads", "/api/downloads", store.ScopeRead, false},
	{"DELETE /api/downloads/{id}", "/api/downloads/999999", store.ScopeAct, false},
	{"POST /api/downloads/{id}/remove", "/api/downloads/999999/remove", store.ScopeAct, false},

	{"GET /api/approvals", "/api/approvals", store.ScopeRead, false},
	{"POST /api/approvals/approve-all", "/api/approvals/approve-all", store.ScopeAct, false},
	{"POST /api/approvals/reject-all", "/api/approvals/reject-all", store.ScopeAct, false},
	{"POST /api/approvals/{id}/approve", "/api/approvals/999999/approve", store.ScopeAct, false},
	{"POST /api/approvals/{id}/reject", "/api/approvals/999999/reject", store.ScopeAct, false},

	{"GET /api/gates", "/api/gates", store.ScopeRead, false},
	{"PUT /api/gates", "/api/gates", store.ScopeAdmin, false},
	{"DELETE /api/gates", "/api/gates", store.ScopeAdmin, false},
	{"GET /api/settings", "/api/settings", store.ScopeRead, false},
	{"PUT /api/settings", "/api/settings", store.ScopeAdmin, false},
	{"POST /api/restart", "/api/restart", store.ScopeAdmin, false},
	{"PUT /api/mode", "/api/mode", store.ScopeAdmin, false},
	{"PUT /api/presets/download", "/api/presets/download", store.ScopeAdmin, false},
	{"PUT /api/presets/quality", "/api/presets/quality", store.ScopeAdmin, false},
	{"GET /api/rules", "/api/rules", store.ScopeRead, false},
	{"GET /api/rules/fields", "/api/rules/fields", store.ScopeRead, false},
	{"POST /api/rules", "/api/rules", store.ScopeAdmin, false},
	{"PUT /api/rules/{id}", "/api/rules/999999", store.ScopeAdmin, false},
	{"DELETE /api/rules/{id}", "/api/rules/999999", store.ScopeAdmin, false},
	{"GET /api/groups", "/api/groups", store.ScopeRead, false},
	{"PUT /api/groups", "/api/groups", store.ScopeAdmin, false},
	{"GET /api/media", "/api/media", store.ScopeRead, false},
	{"PUT /api/media", "/api/media", store.ScopeAdmin, false},

	{"GET /api/credentials", "/api/credentials", store.ScopeAdmin, false},
	{"PATCH /api/credentials", "/api/credentials", store.ScopeAdmin, false},
	{"PUT /api/credentials/{key}", "/api/credentials/no.such.key", store.ScopeAdmin, false},
	{"DELETE /api/credentials/{key}", "/api/credentials/no.such.key", store.ScopeAdmin, false},
	{"POST /api/credentials/test/{group}", "/api/credentials/test/nosuchgroup", store.ScopeAdmin, true},

	// API tokens: listed, created and revoked by an admin only.
	{"GET /api/audit", "/api/audit", store.ScopeAdmin, false},
	{"GET /api/tokens", "/api/tokens", store.ScopeAdmin, false},
	{"POST /api/tokens", "/api/tokens", store.ScopeAdmin, false},
	{"DELETE /api/tokens/{name}", "/api/tokens/no-such-token", store.ScopeAdmin, false},

	// Following.
	{"GET /api/lists", "/api/lists", store.ScopeRead, false},
	{"PUT /api/lists/follow-target", "/api/lists/follow-target", store.ScopeAdmin, false},
	{"POST /api/follow", "/api/follow", store.ScopeAct, true},
	{"POST /api/series/{id}/unfollow", "/api/series/999999/unfollow", store.ScopeAct, false},

	// Finished watching.
	{"POST /api/series/{id}/complete", "/api/series/999999/complete", store.ScopeAct, false},
	{"POST /api/series/{id}/complete/dismiss", "/api/series/999999/complete/dismiss", store.ScopeAct, false},
	{"POST /api/series/{id}/list", "/api/series/999999/list", store.ScopeAct, false},

	// The debug API.
	{"GET /api/debug/plan", "/api/debug/plan", store.ScopeRead, false},
	{"POST /api/debug/plan", "/api/debug/plan", store.ScopeAct, false},
	{"GET /api/debug/decisions", "/api/debug/decisions", store.ScopeRead, false},
	{"POST /api/debug/canary", "/api/debug/canary", store.ScopeAdmin, false},
	{"/api/debug/", "/api/debug/nosuch", store.ScopeRead, false},
}

// uiScopeSamples are pages and forms outside /api: a token needs admin for every one.
var uiScopeSamples = []struct{ method, target string }{
	{"GET", "/"},
	{"GET", "/series"},
	{"GET", "/series/999999"},
	{"GET", "/approvals"},
	{"GET", "/ui/live"},
	{"POST", "/series/999999/monitor"},
	{"POST", "/folders/add-library"},
	{"POST", "/folders/files"},
	{"POST", "/approvals/approve-all"},
	{"POST", "/series/999999/group-lock"},
	{"POST", "/series/999999/group-unlock"},
	{"POST", "/series/999999/show-mapping"},
	{"POST", "/series/999999/show-mapping/reset"},
	{"POST", "/settings/lists/sync"},
	{"POST", "/series/999999/scan"},
}

var allScopes = []store.Scope{store.ScopeRead, store.ScopeAct, store.ScopeAdmin}

// scopeTokens creates one token per scope and returns their Bearer headers by scope.
func scopeTokens(t *testing.T, a *authEnv) map[store.Scope]reqOpt {
	t.Helper()
	out := map[store.Scope]reqOpt{}
	for _, sc := range allScopes {
		tok, hash, err := GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.st.CreateAPIToken(context.Background(), "matrix-"+string(sc), hash, sc, a.now); err != nil {
			t.Fatal(err)
		}
		out[sc] = header("Authorization", "Bearer "+tok)
	}
	return out
}

func methodOf(pattern string) string {
	if m, _, ok := strings.Cut(pattern, " "); ok {
		return m
	}
	return "GET"
}

// TestScopeMatrix sends every route of the matrix with a read, an act and an admin token:
// a token below the route's scope gets 403 with the documented message, one at or above it
// gets past the check.
func TestScopeMatrix(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	for _, row := range apiScopeMatrix {
		method := methodOf(row.pattern)
		for _, sc := range allScopes {
			allowed := sc.Includes(row.need)
			if allowed && row.noCall {
				continue
			}
			t.Run(fmt.Sprintf("%s/%s", row.pattern, sc), func(t *testing.T) {
				rec := a.do(method, row.target, "", tokens[sc])
				if !allowed {
					want := fmt.Sprintf("this token's scope is %s; %s needs %s", sc, row.pattern, row.need)
					if rec.Code != 403 || errorOf(t, rec.Body.String()) != want {
						t.Errorf("%s %s with %s: %d %s, want 403 %q", method, row.target, sc, rec.Code, rec.Body.String(), want)
					}
					return
				}
				if rec.Code == 403 || rec.Code == 401 {
					t.Errorf("%s %s with %s: %d %s, want past the scope check", method, row.target, sc, rec.Code, rec.Body.String())
				}
			})
		}
	}
}

// TestScopeDeleteFiles: removing a download is act, but deleting its files is admin, for
// every spelling of true the handler accepts (strconv.ParseBool), not only "true".
func TestScopeDeleteFiles(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	for _, v := range []string{"true", "1", "t", "T", "TRUE", "True"} {
		target := "/api/downloads/999999?delete_files=" + v
		for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
			rec := a.do("DELETE", target, "", tokens[sc])
			if rec.Code != 403 || !strings.Contains(errorOf(t, rec.Body.String()), "needs admin") {
				t.Errorf("delete_files=%s with %s: %d %s, want 403 needing admin", v, sc, rec.Code, rec.Body.String())
			}
		}
		if rec := a.do("DELETE", target, "", tokens[store.ScopeAdmin]); rec.Code == 403 {
			t.Errorf("delete_files=%s with admin: %d %s", v, rec.Code, rec.Body.String())
		}
	}
	for _, v := range []string{"false", "0"} {
		if rec := a.do("DELETE", "/api/downloads/999999?delete_files="+v, "", tokens[store.ScopeAct]); rec.Code == 403 {
			t.Errorf("delete_files=%s with act: %d %s", v, rec.Code, rec.Body.String())
		}
	}
}

// TestScopeUI: pages and forms need admin for a token; a browser session is unaffected.
func TestScopeUI(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	for _, u := range uiScopeSamples {
		for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
			rec := a.do(u.method, u.target, "", tokens[sc])
			if rec.Code != 403 || !strings.Contains(rec.Body.String(), "needs admin") {
				t.Errorf("%s %s with %s: %d, want 403 needing admin", u.method, u.target, sc, rec.Code)
			}
		}
		if rec := a.do(u.method, u.target, "", tokens[store.ScopeAdmin]); rec.Code == 403 || rec.Code == 401 {
			t.Errorf("%s %s with admin: %d", u.method, u.target, rec.Code)
		}
	}
	c, _ := a.login()
	if rec := a.do("GET", "/series", "", cookie(c)); rec.Code != 200 {
		t.Errorf("GET /series with a session: %d", rec.Code)
	}
}

// TestScopePublic: the public routes need no token at all.
func TestScopePublic(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	if rec := a.do("GET", "/healthz", ""); rec.Code != 200 {
		t.Errorf("/healthz: %d", rec.Code)
	}
	if rec := a.do("POST", "/api/auth/login", `{"password":"wrong"}`); rec.Code == 403 || rec.Code == 401 && strings.Contains(rec.Body.String(), "scope") {
		t.Errorf("login: %d %s", rec.Code, rec.Body.String())
	}
}

// TestScopeTableComplete: the route table (Server.routeScopes) and the matrix name the same
// routes with the same scopes, so a route added without a matrix row fails here.
func TestScopeTableComplete(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	table := a.srv.routeScopes()
	var missing, extra, differ []string
	for _, row := range apiScopeMatrix {
		got, ok := table[row.pattern]
		switch {
		case !ok:
			missing = append(missing, row.pattern)
		case got != row.need:
			differ = append(differ, fmt.Sprintf("%s: table %q, matrix %q", row.pattern, got, row.need))
		}
	}
	for pattern := range table {
		if !slices.ContainsFunc(apiScopeMatrix, func(r scopeRow) bool { return r.pattern == pattern }) {
			extra = append(extra, pattern)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	if len(missing)+len(extra)+len(differ) > 0 {
		t.Errorf("route table and matrix differ:\n  not in table: %v\n  not in matrix: %v\n  other scope: %v", missing, extra, differ)
	}
	for pattern, sc := range table {
		if !store.ScopeAdmin.Includes(sc) {
			t.Errorf("%s has no valid scope (%q)", pattern, sc)
		}
	}
}

// errorOf returns the "error" field of a JSON error body, or the body itself.
func errorOf(t *testing.T, body string) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error == "" {
		return body
	}
	return e.Error
}
