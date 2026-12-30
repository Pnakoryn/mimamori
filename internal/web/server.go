// SPDX-License-Identifier: GPL-3.0-or-later

// Package web serves the JSON API of docs/API.md and the web UI (ui.go): a thin layer over the store, the wanted
// calculator, the orchestrator and the recognition editor, behind the authentication of auth.go.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/mcp"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Runner runs the pipeline (*orchestrator.Orchestrator).
type Runner interface {
	Run(ctx context.Context, opts orchestrator.Options) (*orchestrator.Result, error)
	// Busy reports whether a run is in progress.
	Busy() bool
	// Reload brings the recognition engine up to date after aliases or pins changed.
	Reload(ctx context.Context) error
}

// Options are the collaborators of a Server.
type Options struct {
	Config *config.Config
	Store  *store.Store
	// Secrets is the secret store of the credentials page and the AniList connect; nil
	// leaves credentials to the configuration.
	Secrets *secrets.Vault
	// Adapters are the compiled-in adapters whose credentials the credentials page renders;
	// nil uses adapters.Builtin(). Instances returns the configured adapter instances; nil
	// uses adapters.Instances of the effective configuration.
	Adapters  *adapters.Registries
	Instances func(ctx context.Context) []provider.Instance
	// Syncer syncs the list instances into the catalog (*listsync.Syncer); the follow and
	// unfollow routes write through it. nil: those routes answer 503.
	Syncer *listsync.Syncer
	// Runner may be nil: triggering runs and previews then answer 503.
	Runner Runner
	// Manual is the manual search and grab of the series page (*orchestrator.Orchestrator.Manual);
	// nil: the search routes answer 503.
	Manual *manual.Service
	// Client is used to remove downloads; may be nil (only the record is changed).
	Client client.DownloadClient
	// Next returns the due times of the scheduled jobs (*orchestrator.Scheduler.Next); may be nil.
	Next func() map[orchestrator.Kind]time.Time
	// Stalled reports whether the scheduler is stuck: GET /healthz then answers 503. nil: never.
	Stalled func() bool
	// Doctor runs the setup checks; nil uses doctor.Run with the server's config and store.
	Doctor func(ctx context.Context) *doctor.Report
	// QBitTest runs the qBittorrent connection test of the settings page; nil uses doctor.Run
	// restricted to the qBittorrent checks.
	QBitTest func(ctx context.Context) *doctor.Report
	// AniListURL and HTTP are the GraphQL endpoint and HTTP client used to check AniList tokens
	// (tests); zero values select the production endpoint and a default client.
	AniListURL string
	HTTP       *http.Client
	// AniListTokenURL overrides the OAuth token endpoint (tests).
	AniListTokenURL string
	Log             *slog.Logger
	// Stdout, when set, also gets the setup code announced at the start of ServeListener.
	Stdout io.Writer
	Now    func() time.Time
	// Version is reported by /api/status.
	Version string
	// Dev routes the pages of the dev build (`make dev`, build tag `dev`): /styleguide. A
	// normal build never sets it.
	Dev bool
	// Canary tunes the waiting of the download canary (tests); zero values pick the defaults.
	Canary dispatch.CanaryOptions
	// Restart starts a restart of the service (cmdServe's cancel path); nil: POST /api/restart
	// answers 503. StoredListen returns the listen address the config file holds now; nil: the
	// address in force is the stored one.
	Restart      func()
	StoredListen func() (string, error)
}

// Server is the HTTP API.
type Server struct {
	o    Options
	ed   *recognition.Editor
	log  *slog.Logger
	now  func() time.Time
	auth *authState
	// tpl holds the pages cloned so far from the shared parse (pageTemplate), under tplMu.
	tpl   uiTemplates
	tplMu sync.Mutex
	htmx  map[string]bool // the pages that load htmx (htmxPages)

	handlerOnce sync.Once
	handler     http.Handler

	previews manual.Previews // the grab previews of /api/series/{id}/plan (grab_plan.go)
	limiter  route.Limiter   // the per-token rate limit of /api and /mcp (route/ratelimit.go)

	mu     sync.Mutex
	ctx    context.Context // lifetime of runs started through the API
	runsWG sync.WaitGroup

	planMu  sync.Mutex // guards planJob and planSeq
	planJob *planJob
	planSeq int64

	canaryMu sync.Mutex // one download canary at a time

	coverFetching atomic.Bool // a season cover fetch is running (ui_season.go)

	mux        *http.ServeMux // the routes of the last Handler, for the pattern of a refused request
	uiPatterns []string       // the patterns the UI's h registered, for the completeness test

	healthMu  sync.Mutex // guards health, the doctor report behind the dashboard's health line
	health    *healthCache
	healthRun chan struct{} // non-nil while a doctor run is in flight; closed when it ends

	views    viewCache     // the computed views by write generation (viewcache.go)
	progress progressCache // the download client's progress, fetched in the background

	testsMu sync.Mutex          // guards tests
	tests   map[string]connTest // the last connection test of each credential group (conn_state.go)

	builtin adapters.Registries
	flows   oauth.Flows // OAuth browser flows that wait for their redirect

	setup        *setup.Checker // whether the instance is set up (setup.go)
	setupMu      sync.Mutex     // guards setupCode and serialises the first password, a reset and the switch to a login
	setupCode    string         // the one-time code that authorises the first password or a reset
	setupCodeF   string         // the file that holds it
	setupCodeAt  time.Time      // when a reset code was made; zero for the wizard's code (reset.go)
	setupCodeExp time.Time      // when a reset code stops working; zero for the wizard's code

	backupBusy sync.Mutex // held while "Back up now" runs; a second one is refused (ui_maintenance.go)
}

// New returns a Server.
func New(o Options) *Server {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Server{o: o, ed: &recognition.Editor{Store: o.Store}, log: o.Log, now: o.Now, ctx: context.Background(),
		auth: newAuthState(o.Config.Auth, o.Config.DataDir, o.Log), builtin: adapters.Builtin(), flows: oauth.Flows{Now: o.Now},
		setup: &setup.Checker{Config: o.Config, Store: o.Store, Secrets: o.Secrets, Registries: o.Adapters, Now: o.Now}}
}

// deleteDownloadRoute is the one route whose scope depends on the request: removing a
// download is act, deleting its files is admin.
const deleteDownloadRoute = "DELETE /api/downloads/{id}"

// apiRoutes is the route table of ADR 0005 §3.2: the scope a token needs for each /api
// route. Public routes (GET /healthz, POST /api/auth/login) are not
// here: they need no token. It is the only place a route is written (scope, audit and
// handler): Handler() and routeScopes both range over it, and a route missing here gets the zero Scope, which no token
// includes (fail closed; TestScopeTableComplete names it). DELETE /api/downloads/{id} is
// act, raised to admin when delete_files is true by queryBool, the parser the handler uses.
//
// apiRoutes returns the table; handlers are those of internal/web/api over s (restAPI),
// except the session routes of auth.go. A zero Server is enough to read patterns, scopes
// and audit fields.
func (s *Server) apiRoutes() []route.Route {
	a := s.restAPI()
	return []route.Route{
		{Pattern: "POST /api/auth/logout", Need: store.ScopeRead, Action: "auth.logout", Fn: s.logout},
		{Pattern: "GET /api/auth/session", Need: store.ScopeRead, Fn: s.authSession},
		{Pattern: "GET /api/status", Need: store.ScopeRead, Fn: a.Status},
		{Pattern: "GET /api/doctor", Need: store.ScopeRead, Fn: a.Doctor},
		{Pattern: "GET /api/openapi.json", Need: store.ScopeRead, Fn: a.OpenAPI},

		// The read routes of the MCP read tools.
		{Pattern: "GET /api/catalog/search", Need: store.ScopeRead, Fn: a.GetCatalogSearch},
		{Pattern: "GET /api/wanted", Need: store.ScopeRead, Fn: a.GetWanted},
		{Pattern: "GET /api/calendar", Need: store.ScopeRead, Fn: a.GetCalendar},
		{Pattern: "GET /api/explain", Need: store.ScopeRead, Fn: a.GetExplain},

		{Pattern: "GET /api/series", Need: store.ScopeRead, Fn: a.ListSeries},
		{Pattern: "GET /api/series/{id}", Need: store.ScopeRead, Fn: a.GetSeries},
		{Pattern: "PATCH /api/series/{id}", Need: store.ScopeAct, Action: "series.patch", Audit: []string{"monitored", "policy", "download", "folder_locked"}, Fn: a.PatchSeries},
		{Pattern: "POST /api/series/{id}/redownload", Need: store.ScopeAct, Action: "series.redownload", Audit: []string{"episodes", "range", "replace"}, Fn: a.IgnoreSeries(api.ActRedownload)},
		{Pattern: "POST /api/series/{id}/skip", Need: store.ScopeAct, Action: "series.skip", Fn: a.IgnoreSeries(api.ActSkip)},
		{Pattern: "POST /api/series/{id}/block", Need: store.ScopeAct, Action: "series.block", Fn: a.IgnoreSeries(api.ActBlock)},
		{Pattern: "PUT /api/series/{id}/group-lock", Need: store.ScopeAdmin, Action: "series.group_lock", Audit: []string{"group"}, Fn: a.PutGroupLock},
		{Pattern: "DELETE /api/series/{id}/group-lock", Need: store.ScopeAdmin, Action: "series.group_unlock", Fn: a.DeleteGroupLock},
		{Pattern: "POST /api/series/{id}/keep", Need: store.ScopeAct, Action: "series.keep", Fn: a.KeepSeries(true)},
		{Pattern: "POST /api/series/{id}/unkeep", Need: store.ScopeAct, Action: "series.unkeep", Fn: a.KeepSeries(false)},
		{Pattern: "POST /api/ignore/{action}", Need: store.ScopeAct, Action: "series.ignore_bulk", Fn: a.IgnoreBulk},
		{Pattern: "POST /api/series/{id}/confirm-removal", Need: store.ScopeAct, Action: "series.confirm_removal", Fn: a.ConfirmRemoval},
		{Pattern: "GET /api/library", Need: store.ScopeRead, Fn: a.GetLibrary},
		{Pattern: "GET /api/library/problems", Need: store.ScopeRead, Fn: a.LibraryProblems},
		{Pattern: "GET /api/series/{id}/search", Need: store.ScopeRead, Fn: a.GetSearch},
		{Pattern: "POST /api/series/{id}/search", Need: store.ScopeAct, Action: "series.search", Fn: a.PostSearch},
		{Pattern: "POST /api/series/{id}/grab", Need: store.ScopeAct, Action: "series.grab", Fn: a.PostGrab},
		{Pattern: "POST /api/series/{id}/plan", Need: store.ScopeAct, Action: "series.plan", Audit: []string{"episodes", "range", "infohash"}, Fn: a.PostSeriesPlan},
		{Pattern: "POST /api/grab", Need: store.ScopeAct, Action: "grab", Audit: []string{"preview_id", "confirm", "only"}, Fn: a.PostGrabPreview},
		{Pattern: "GET /api/series/{id}/aliases", Need: store.ScopeRead, Fn: a.ListAliases},
		{Pattern: "POST /api/series/{id}/aliases", Need: store.ScopeAct, Action: "alias.add", Fn: a.AddAlias},
		{Pattern: "DELETE /api/series/{id}/aliases", Need: store.ScopeAct, Action: "alias.delete", Fn: a.DeleteAlias},
		{Pattern: "GET /api/series/{id}/ids", Need: store.ScopeRead, Fn: a.ListExternalIDs},
		{Pattern: "DELETE /api/series/{id}/ids/{namespace}/{external_id}", Need: store.ScopeAct, Action: "external_id.detach", Fn: a.DetachExternalID},
		{Pattern: "POST /api/series/{id}/merge", Need: store.ScopeAct, Action: "series.merge", Fn: a.MergeSeries},
		{Pattern: "GET /api/conflicts", Need: store.ScopeRead, Fn: a.ListConflicts},
		{Pattern: "POST /api/conflicts/{id}/merge", Need: store.ScopeAct, Action: "conflict.merge", Fn: a.MergeConflict},
		{Pattern: "POST /api/conflicts/{id}/dismiss", Need: store.ScopeAct, Action: "conflict.dismiss", Fn: a.DismissConflict},
		{Pattern: "GET /api/series/{id}/pins", Need: store.ScopeRead, Fn: a.ListPins},
		{Pattern: "POST /api/series/{id}/pins", Need: store.ScopeAct, Action: "pin.add", Fn: a.AddPin},
		{Pattern: "DELETE /api/series/{id}/pins", Need: store.ScopeAct, Action: "pin.delete", Fn: a.DeletePin},
		{Pattern: "GET /api/series/{id}/blocked", Need: store.ScopeRead, Fn: a.ListBlocked},
		{Pattern: "DELETE /api/series/{id}/blocked/{infohash}", Need: store.ScopeAct, Action: "release.unblock", Fn: a.UnblockRelease},
		{Pattern: "DELETE /api/series/{id}/blocked", Need: store.ScopeAct, Action: "release.unblock_all", Fn: a.ClearBlocked},

		{Pattern: "POST /api/runs", Need: store.ScopeAct, Action: "run.start", Fn: a.StartRun},
		{Pattern: "GET /api/runs", Need: store.ScopeRead, Fn: a.ListRuns},
		{Pattern: "GET /api/runs/{id}", Need: store.ScopeRead, Fn: a.GetRun},
		{Pattern: "GET /api/downloads", Need: store.ScopeRead, Fn: a.ListDownloads},
		{Pattern: deleteDownloadRoute, Need: store.ScopeAct, Action: "download.delete", Fn: a.DeleteDownload},
		{Pattern: "POST /api/downloads/{id}/remove", Need: store.ScopeAct, Action: "download.remove", Fn: a.RemoveDownload},

		{Pattern: "GET /api/approvals", Need: store.ScopeRead, Fn: a.GetApprovals},
		{Pattern: "POST /api/approvals/approve-all", Need: store.ScopeAct, Action: "approval.approve_all", Fn: a.ApproveAll},
		{Pattern: "POST /api/approvals/reject-all", Need: store.ScopeAct, Action: "approval.reject_all", Audit: []string{"mode"}, Fn: a.RejectAll},
		{Pattern: "POST /api/approvals/{id}/approve", Need: store.ScopeAct, Action: "approval.approve", Fn: a.ApproveOne},
		{Pattern: "POST /api/approvals/{id}/reject", Need: store.ScopeAct, Action: "approval.reject", Audit: []string{"mode"}, Fn: a.RejectOne},

		{Pattern: "GET /api/gates", Need: store.ScopeRead, Fn: a.GetGates},
		{Pattern: "POST /api/restart", Need: store.ScopeAdmin, Action: "service.restart", Fn: a.PostRestart},
		{Pattern: "PUT /api/gates", Need: store.ScopeAdmin, Action: "gates.set", Fn: a.PutGates},
		{Pattern: "DELETE /api/gates", Need: store.ScopeAdmin, Action: "gates.clear", Fn: a.DeleteGates},
		{Pattern: "GET /api/settings", Need: store.ScopeRead, Fn: a.GetSettings},
		{Pattern: "PUT /api/settings", Need: store.ScopeAdmin, Action: "settings.set", Fn: a.PutSettings},
		{Pattern: "PUT /api/mode", Need: store.ScopeAdmin, Action: "settings.mode", Audit: []string{"mode", "confirm"}, Fn: a.PutMode},
		{Pattern: "PUT /api/presets/download", Need: store.ScopeAdmin, Action: "settings.downloads", Audit: []string{"preset", "per_day"}, Fn: a.PutDownloadPreset},
		{Pattern: "PUT /api/presets/quality", Need: store.ScopeAdmin, Action: "quality.preset", Audit: []string{"preset", "confirm"}, Fn: a.PutQualityPreset},
		{Pattern: "GET /api/rules", Need: store.ScopeRead, Fn: a.ListRules},
		{Pattern: "GET /api/rules/fields", Need: store.ScopeRead, Fn: a.RuleFields},
		{Pattern: "POST /api/rules", Need: store.ScopeAdmin, Action: "rule.create", Fn: a.CreateRule},
		{Pattern: "PUT /api/rules/{id}", Need: store.ScopeAdmin, Action: "rule.update", Fn: a.UpdateRule},
		{Pattern: "DELETE /api/rules/{id}", Need: store.ScopeAdmin, Action: "rule.delete", Fn: a.DeleteRule},
		{Pattern: "GET /api/groups", Need: store.ScopeRead, Fn: a.GetGroups},
		{Pattern: "PUT /api/groups", Need: store.ScopeAdmin, Action: "groups.set", Fn: a.PutGroups},
		{Pattern: "GET /api/media", Need: store.ScopeRead, Fn: a.GetMedia},
		{Pattern: "PUT /api/media", Need: store.ScopeAdmin, Action: "media.set", Fn: a.PutMedia},
		{Pattern: "GET /api/credentials", Need: store.ScopeAdmin, Fn: a.GetCredentials},
		{Pattern: "PATCH /api/credentials", Need: store.ScopeAdmin, Action: "credential.set", Fn: a.PatchCredentials},
		{Pattern: "PUT /api/credentials/{key}", Need: store.ScopeAdmin, Action: "credential.put", Fn: a.PutCredential},
		{Pattern: "DELETE /api/credentials/{key}", Need: store.ScopeAdmin, Action: "credential.clear", Fn: a.DeleteCredential},
		{Pattern: "POST /api/credentials/test/{group}", Need: store.ScopeAdmin, Action: "credential.test", Fn: a.PostCredentialTest},

		// API tokens: listed, created and revoked by an admin only.
		{Pattern: "GET /api/audit", Need: store.ScopeAdmin, Fn: a.GetAudit},
		{Pattern: "GET /api/tokens", Need: store.ScopeAdmin, Fn: a.GetTokens},
		{Pattern: "POST /api/tokens", Need: store.ScopeAdmin, Action: "token.create", Fn: a.PostTokens},
		{Pattern: "DELETE /api/tokens/{name}", Need: store.ScopeAdmin, Action: "token.revoke", Fn: a.DeleteToken},

		// Following: the lists are read, the follow target is admin, following acts.
		{Pattern: "GET /api/lists", Need: store.ScopeRead, Fn: a.GetLists},
		{Pattern: "PUT /api/lists/follow-target", Need: store.ScopeAdmin, Action: "list.follow_target", Fn: a.PutFollowTarget},
		{Pattern: "POST /api/follow", Need: store.ScopeAct, Action: "series.follow", Audit: []string{"anilist_id", "status", "account", "download", "check_now"}, Fn: a.PostFollow},
		{Pattern: "POST /api/series/{id}/unfollow", Need: store.ScopeAct, Action: "series.unfollow", Fn: a.PostUnfollow},
		// Finished watching: mark a series completed on AniList, or hide the prompt.
		{Pattern: "POST /api/series/{id}/complete", Need: store.ScopeAct, Action: "series.complete", Audit: []string{"score"}, Fn: a.PostComplete},
		{Pattern: "POST /api/series/{id}/complete/dismiss", Need: store.ScopeAct, Action: "series.complete_dismiss", Fn: a.PostCompleteDismiss},
		// List entry edit: status, progress and score on the AniList follow target.
		{Pattern: "POST /api/series/{id}/list", Need: store.ScopeAct, Action: "series.list_edit", Audit: []string{"status", "progress", "score"}, Fn: a.PostListEntry},
	}
}

// Handler returns the routes. The handler is built once: later calls return it again.
func (s *Server) Handler() http.Handler {
	s.handlerOnce.Do(func() { s.handler = s.buildHandler() })
	return s.handler
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	// Public routes (publicPath) are registered without a scope: they need no token.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.healthz(w, r); err != nil {
			s.fail(w, r, err)
		}
	})
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if err := s.login(w, r); err != nil {
			s.fail(w, r, err)
		}
	})
	// Every scoped route comes from the table, behind its scope, rate limit and audit.
	g := s.guard()
	for _, rt := range s.apiRoutes() {
		mux.Handle(rt.Pattern, route.Chain(g.Handle(rt.Fn), g.Scope(rt), g.RateLimit(rt), g.Audit(rt)))
	}

	s.registerDebug(mux, g)
	s.mux = mux
	s.registerUI(mux)

	// Requests the mux does not route answer with JSON errors too.
	notFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		probe := &statusProbe{header: http.Header{}}
		mux.ServeHTTP(probe, r) // the mux's own 404 or 405 (with its Allow header)
		if allow := probe.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		msg := "no such endpoint"
		if probe.status == http.StatusMethodNotAllowed {
			msg = "method not allowed"
		}
		route.WriteJSON(w, probe.status, route.ErrBody{Error: msg})
	})
	// /mcp has its own bearer-token authentication in every auth mode (internal/web/mcp): it never
	// goes through withAuth, which would let a session or mode none in.
	mcpH := s.mcpHandler()
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == mcp.Path {
			mcpH.ServeHTTP(w, r)
			return
		}
		notFound.ServeHTTP(w, r)
	})
	return route.Chain(root, g.Recover, route.WithRequestID, skipMCP(s.withAuth))
}

// guard returns the wrappers' view of s. It reads s.log and s.now when it is built.
func (s *Server) guard() *route.Guard {
	return &route.Guard{Log: s.log, Now: s.now, Limiter: &s.limiter, Record: s.recordAudit,
		Classes: apiRateClasses, Need: routeNeed}
}

// routeNeed is the scope a request to rt needs: the table's, raised to admin for
// DELETE /api/downloads/{id} when delete_files is true by queryBool, the parser the
// handler uses.
func routeNeed(rt route.Route, r *http.Request) store.Scope {
	if rt.Pattern == deleteDownloadRoute {
		if b, err := api.QueryBool(r, "delete_files"); err == nil && b {
			return store.ScopeAdmin
		}
	}
	return rt.Need
}

// fail answers err through route.Fail with the server's log.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	route.Fail(s.log, w, r, err)
}

// skipMCP leaves /mcp out of a wrapper: it has its own bearer-token authentication in
// every auth mode (internal/web/mcp) and must never go through withAuth.
func skipMCP(w route.Wrapper) route.Wrapper {
	return func(next http.Handler) http.Handler {
		wrapped := w(next)
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == mcp.Path {
				next.ServeHTTP(rw, r)
				return
			}
			wrapped.ServeHTTP(rw, r)
		})
	}
}

// auditTarget names the object a request acts on, from its path values.
func auditTarget(r *http.Request, pattern string) string {
	if k := r.PathValue("key"); k != "" {
		return "credential:" + k
	}
	if n := r.PathValue("name"); n != "" {
		return "token:" + n
	}
	id := r.PathValue("id")
	if id == "" {
		return ""
	}
	path := pattern[strings.Index(pattern, " ")+1:]
	for prefix, obj := range map[string]string{"/api/series/": "series", "/api/approvals/": "approval",
		"/api/rules/": "rule", "/api/conflicts/": "conflict", "/api/downloads/": "download",
		"/series/": "series", "/approvals/": "approval", "/rules/": "rule", "/conflicts/": "conflict",
		downloadListPath + "/": "download"} {
		if strings.HasPrefix(path, prefix) {
			return obj + ":" + id
		}
	}
	return ""
}

// recordAudit appends one audit row. It never fails the request: a store error is logged.
// For a refusal, action is empty and the route's action is looked up.
func (s *Server) recordAudit(r *http.Request, pattern, action string, args json.RawMessage, result, detail string) {
	if action == "" {
		for _, rt := range s.apiRoutes() {
			if rt.Pattern == pattern {
				action = rt.Action
			}
		}
		if action == "" {
			action = debugAction(pattern)
		}
		if action == "" {
			action = strings.ToLower(pattern)
		}
	}
	s.writeAudit(r, "api", "", action, auditTarget(r, pattern), args, result, detail)
}

// writeAudit appends one audit row for r. An empty actor is the principal's name, or
// "anonymous" without one.
func (s *Server) writeAudit(r *http.Request, via, actor, action, target string, args json.RawMessage, result, detail string) {
	byToken := via == "mcp" // an MCP call always carries a token, and r is nil
	var p *route.Principal
	if r != nil {
		p = route.PrincipalOf(r)
	}
	if p != nil {
		byToken = p.Via == "token"
		if actor == "" {
			actor = p.User
		}
	}
	if actor == "" {
		actor = "anonymous"
	}
	e := store.AuditEntry{At: s.now(), Actor: actor, Via: via, Action: action, Target: target,
		Args: args, Result: result, Detail: detail}
	if err := s.o.Store.RecordAudit(s.ctx, e); err != nil {
		s.log.Warn("audit: record failed", "action", action, "err", err)
	}
	// One line per write made with a token (ADR 0005 §6), never the args.
	if byToken {
		s.log.Info("api token write", "actor", actor, "action", action, "target", target, "result", result)
	}
}

// routeScopes maps every route in the table to the scope a token needs for it: the
// /api routes, the debug routes and the /api/debug/ catch-all. Public routes (healthz,
// login) are not in it.
func (s *Server) routeScopes() map[string]store.Scope {
	out := map[string]store.Scope{}
	for _, r := range s.apiRoutes() {
		out[r.Pattern] = r.Need
	}
	for _, d := range debugRoutes {
		out[d.method+" "+debugPrefix+d.path] = d.need
	}
	out[debugPrefix] = store.ScopeRead
	return out
}

// statusProbe captures the status and headers of a response and drops the body.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header  { return p.header }
func (p *statusProbe) WriteHeader(code int) { p.status = code }
func (p *statusProbe) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = http.StatusOK
	}
	return len(b), nil
}

// Serve listens on addr and serves until ctx ends, then shuts down and waits for the
// runs started through the API. Runs started through the API stop with ctx.
func (s *Server) Serve(ctx context.Context, addr string) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// readTimeout bounds reading a whole request, body included: far more than the largest form
// the UI posts needs, so a client cannot hold a request open. It does not cut a long
// answer (a doctor run, an MCP call): net/http clears the read deadline once the body is
// read (TestReadTimeoutSparesLongHandlers).
const readTimeout = 60 * time.Second

// httpServer is the http.Server ServeListener runs.
func (s *Server) httpServer() *http.Server {
	return &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: readTimeout, IdleTimeout: 2 * time.Minute}
}

// ServeListener serves on ln until ctx ends (see Serve).
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	srv := s.httpServer()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	s.log.Info("http api listening", "addr", ln.Addr().String(), "auth", s.auth.Mode())
	if s.needsPassword(ctx) {
		s.announceSetupCode(s.o.Stdout)
	} else {
		s.removeOldSetupCode()
	}
	if s.auth.Mode() == config.AuthNone {
		s.log.Warn(`auth.mode is "none": the API is open to everyone who can reach it; ` +
			"only use this behind a reverse proxy that authenticates")
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second) // ctx is done: shut down within 5s
	defer cancel()
	err := srv.Shutdown(sctx)
	s.runsWG.Wait()
	if errors.Is(err, context.DeadlineExceeded) {
		_ = srv.Close()
		err = nil
	}
	return err
}

// Wait blocks until the runs started through the API have finished (tests).
func (s *Server) Wait() { s.runsWG.Wait() }

// healthz is public: it says whether the scheduler is stuck and nothing about what it runs.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) error {
	if s.o.Stalled != nil && s.o.Stalled() {
		route.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "stalled"})
		return nil
	}
	route.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	return nil
}

// --- helpers ---

func badRequest(format string, a ...any) error { return route.BadRequest(format, a...) }

func conflict(format string, a ...any) error { return route.Conflict(format, a...) }

// reload tells the running pipeline about changed aliases or pins.
func (s *Server) reload(ctx context.Context) error {
	if s.o.Runner == nil {
		return nil
	}
	return s.o.Runner.Reload(ctx)
}

// seriesID reads {id} and checks that the series exists.
func (s *Server) seriesID(r *http.Request) (int64, error) { return api.SeriesID(r, s.o.Store) }
