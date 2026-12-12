// SPDX-License-Identifier: GPL-3.0-or-later

// Package api holds the handlers of the JSON API under /api (docs/API.md): they read the
// request, call the domain packages and, through Backend, the views internal/web keeps for
// the UI and MCP, and write the JSON answer. internal/web keeps the route table (scope,
// audit fields) and mounts the handlers behind the wrappers of internal/web/route. It
// never imports internal/web.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Runner is the part of the pipeline the handlers use.
type Runner interface {
	// Busy reports whether a run is in progress.
	Busy() bool
	// Reload brings the recognition engine up to date after aliases or pins changed.
	Reload(ctx context.Context) error
}

// Deps is what the handlers use.
type Deps struct {
	// Version is reported by GET /api/status and the OpenAPI description.
	Version string
	Store   *store.Store
	Log     *slog.Logger
	Now     func() time.Time
	// Base is the configuration the server was started with (the config file).
	Base *config.Config
	// Config is the configuration in effect (file plus stored settings).
	Config func(ctx context.Context) *config.Config
	// Wanted is the wanted calculator with the gates in effect.
	Wanted func(ctx context.Context) *wanted.Calculator
	// Runner may be nil: aliases and pins then need no reload and runs answer 503.
	Runner Runner
	// Client is used to remove downloads and to approve picks; may be nil.
	Client client.DownloadClient
	// Manual is the manual search and grab; nil: the search routes answer 503.
	Manual *manual.Service
	// Syncer writes follows to the list instances; nil: the follow routes answer 503.
	Syncer *listsync.Syncer
	// Next returns the due times of the scheduled jobs; may be nil.
	Next func() map[orchestrator.Kind]time.Time
	// Doctor runs the setup checks of GET /api/doctor.
	Doctor func(ctx context.Context) *doctor.Report
	// Restart starts a restart of the service; nil: POST /api/restart answers 503.
	// StoredListen returns the listen address the config file holds now; nil: the
	// address in force is the stored one.
	Restart      func()
	StoredListen func() (string, error)
	// GenerateToken makes a new API token and its stored hash. Nil refuses to create one.
	GenerateToken func() (token, hash string, err error)
	// Ops lists the operations of the OpenAPI description (the route table).
	Ops func() []Op
	// Backend is what internal/web answers for the handlers.
	Backend Backend
}

// API is the set of /api handlers. Its methods are the Fn of the route table entries; a
// nil *API is enough to take them as method values.
type API struct {
	Deps
}

// New returns the handlers over d.
func New(d Deps) *API { return &API{Deps: d} }

// ErrNoRunner answers when the process runs no pipeline.
var ErrNoRunner = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "the pipeline is not running in this process"}

// ErrNoManual answers when the process has no manual search.
var ErrNoManual = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "manual search is not available in this process"}

// ErrNoLists answers when the process has no list Syncer to write through.
var ErrNoLists = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "No list account is connected. Connect one under Settings, Lists."}

// ErrNoClient answers when no download client is set up (none, or one without a URL).
var ErrNoClient = &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "No download client is configured. Set one up under Settings, Download client."}

// ErrListLogin answers when the list account's login is missing, expired or revoked.
var ErrListLogin = &route.HTTPError{Status: http.StatusConflict, Msg: "The list account is not connected, or the list site no longer accepts its login (expired or revoked). Connect it again under Settings, Lists."}

// --- request helpers ---

func badRequest(format string, a ...any) error { return route.BadRequest(format, a...) }

func conflict(format string, a ...any) error { return route.Conflict(format, a...) }

// Decode reads a JSON body into v, rejecting unknown fields. The body must be declared JSON
// (or carry no Content-Type, as from curl or a script): a browser sends text/plain and form
// types cross-site without a preflight, so those answer 415.
func Decode(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
			return &route.HTTPError{Status: http.StatusUnsupportedMediaType, Msg: "the body must be JSON (Content-Type: application/json), not " + strconv.Quote(ct)}
		}
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, route.MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return badRequest("invalid JSON body: %v", err)
	}
	if dec.More() {
		return badRequest("invalid JSON body: trailing data")
	}
	return nil
}

// PathID reads the {id} path value, a positive integer.
func PathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("%q is not a valid id", r.PathValue("id"))
	}
	return id, nil
}

// QueryInt reads a non-negative integer query parameter; def when it is absent.
func QueryInt(r *http.Request, name string, def int) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, badRequest("%s: %q is not a non-negative integer", name, v)
	}
	return n, nil
}

// QueryBool reads a boolean query parameter; false when it is absent.
func QueryBool(r *http.Request, name string) (bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, badRequest("%s: %q is not a boolean", name, v)
	}
	return b, nil
}

// SeriesID reads {id} and checks that the series exists.
func SeriesID(r *http.Request, st *store.Store) (int64, error) {
	id, err := PathID(r)
	if err != nil {
		return 0, err
	}
	if _, err := st.GetSeries(r.Context(), id); err != nil {
		return 0, err
	}
	return id, nil
}

func (a *API) seriesID(r *http.Request) (int64, error) { return SeriesID(r, a.Store) }

// DomainErr maps the typed errors of the domain packages (follow, manual, settings) to
// statuses: a request the caller can correct is a bad request, one the state does not
// allow a conflict. Other errors pass through.
func DomainErr(err error) error {
	var (
		fi *follow.InvalidError
		si *settings.InvalidError
		mi *manual.InvalidError
		mc *manual.ConflictError
		wi *watchdone.InvalidError
		wc *watchdone.ConflictError
	)
	switch {
	case errors.As(err, &wi):
		return badRequest("%s", wi.Msg)
	case errors.As(err, &wc):
		return conflict("%s", wc.Msg)
	case errors.As(err, &fi):
		return badRequest("%s", fi.Msg)
	case errors.As(err, &si):
		return badRequest("%s", si.Msg)
	case errors.As(err, &mi):
		return badRequest("%s", mi.Msg)
	case errors.As(err, &mc):
		return conflict("%s", mc.Msg)
	}
	return err
}

// --- collaborators ---

// reload tells the running pipeline about changed aliases or pins.
func (a *API) reload(ctx context.Context) error {
	if a.Runner == nil {
		return nil
	}
	return a.Runner.Reload(ctx)
}

// editor is the recognition editor of aliases and pins.
func (a *API) editor() *recognition.Editor { return &recognition.Editor{Store: a.Store} }

// settingsWriter writes the runtime settings.
func (a *API) settingsWriter() *settings.Writer {
	return &settings.Writer{Store: a.Store, Base: a.Base, Effective: a.Config}
}

// approvals is the service that decides queue entries.
func (a *API) approvals() *approval.Service {
	return &approval.Service{Store: a.Store, Client: a.Client, Config: a.Config, Log: a.Log, Now: a.Now}
}

// dryRun reports whether runs are dry runs right now.
func (a *API) dryRun(ctx context.Context) bool { return a.Config(ctx).DryRun() }
