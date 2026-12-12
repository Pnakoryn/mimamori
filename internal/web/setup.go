// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The first-run wizard (docs/adr/0004-ui-tiers.md §5): one step per request, plain forms that
// post and redirect, htmx only for the in-place connection tests. Every step saves through
// the code of the Settings pages, so the wizard stores nothing in a way of its own. It stays
// reachable after the instance is set up ("Run the setup again").

// SetupCodeFile is the file in data_dir that holds the one-time setup code.
const SetupCodeFile = "setup-code"

// setupSteps are the wizard's steps: the forms of the Settings pages in a fixed order,
// each passing on a passed test, then a first preview. The first four cover what makes an
// instance ready.
var setupSteps = []struct {
	N     int
	Title string
	// Needs is the piece of wizardStatus's Missing the step completes ("" for the last one).
	Needs string
}{
	{1, "Admin and address", setup.Admin},
	{2, "Your list", setup.List},
	{3, "Download client", setup.Client},
	{4, "Library", setup.Library},
	{5, "What to download", wizardDownloads},
	{6, "First preview", ""},
}

// wizardDownloads is the piece of wizardStatus's Missing for step 5 until it was saved; it is
// the wizard's own, setup.Status never holds it.
const wizardDownloads = "downloads"

// missingWords says in plain words what a wizardStatus Missing entry stands for.
var missingWords = map[string]string{
	setup.Admin:     "an admin password",
	setup.List:      "your anime list",
	setup.Client:    "a download client",
	setup.Library:   "the library folder",
	wizardDownloads: "what to download",
}

// --- readiness ---

func (s *Server) setupStatus(ctx context.Context) (setup.Status, error) {
	return s.setup.Status(context.WithoutCancel(ctx))
}

// requireSetup answers 409 "not set up" while the instance has never been ready.
func (s *Server) requireSetup(ctx context.Context) error {
	st, err := s.setupStatus(ctx)
	if err != nil {
		return err
	}
	if st.Complete {
		return nil
	}
	return conflict("not set up: finish the setup first (missing: %s)", strings.Join(st.Missing, ", "))
}

// --- the setup code ---

// needsPassword reports whether auth.mode is "password" and no admin password is set: the
// state in which only the wizard's first step is public.
func (s *Server) needsPassword(ctx context.Context) bool {
	if s.auth.Mode() != config.AuthPassword {
		return false
	}
	_, err := s.o.Store.AdminPasswordHash(ctx)
	return errors.Is(err, store.ErrNotFound)
}

// setupPath reports whether r is the wizard's first page or its step-1 post, the only pages
// that answer without a session while no admin password is set.
func setupPath(r *http.Request) bool {
	switch r.URL.Path {
	case "/setup":
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	case "/setup/1":
		return r.Method == http.MethodPost
	}
	return false
}

// announceSetupCode makes sure a setup code exists and says where to find it: in a WARN log
// line and, when out is not nil (the start of serve), on out as well (ADR 0006 §2).
func (s *Server) announceSetupCode(out io.Writer) {
	code, file, err := s.ensureSetupCode()
	if err != nil {
		s.log.Error("cannot create the setup code", "err", err)
		return
	}
	msg := fmt.Sprintf("no admin password is set: open %s/setup and enter the setup code %s (also in %s) to set it",
		s.hostForLog(), code, file)
	s.log.Warn(msg)
	if out != nil {
		_, _ = fmt.Fprintln(out, msg)
	}
}

func (s *Server) hostForLog() string {
	if s.o.Config.BaseURL != "" {
		return strings.TrimRight(s.o.Config.BaseURL, "/")
	}
	return "http://" + s.o.Config.Listen
}

// ensureSetupCode returns the current setup code, creating it and its file when needed.
func (s *Server) ensureSetupCode() (code, file string, err error) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupCode != "" && s.setupCodeExp.IsZero() { // a reset code never serves the wizard
		return s.setupCode, s.setupCodeF, nil
	}
	return s.newSetupCode(time.Time{}, time.Time{})
}

// newSetupCode makes a fresh setup code, writes its file and keeps it with the time it was
// made and its end (both zero for the wizard's code, which lasts until it is used). The
// caller holds setupMu.
func (s *Server) newSetupCode(made, exp time.Time) (code, file string, err error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	code = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)[:12] // 12 x 5 bits = 60 bits
	file = filepath.Join(s.o.Config.DataDir, SetupCodeFile)
	if s.o.Config.DataDir != "" {
		if err := writePrivateFile(file, code); err != nil {
			return "", "", err
		}
	}
	s.setupCode, s.setupCodeF, s.setupCodeAt, s.setupCodeExp = code, file, made, exp
	return code, file, nil
}

// writePrivateFile replaces file with a new one of mode 0600 holding code (the setup code,
// the login-required marker). The old file is removed first: a file left by an earlier
// start keeps its mode when written over, and O_EXCL does not follow a symlink planted in its place.
func writePrivateFile(file, code string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: setup code file inside the configured data_dir
	if err != nil {
		return err
	}
	if _, err := f.WriteString(code + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// removeOldSetupCode deletes a code file left by an earlier start: once a password exists the
// code is void and a start makes none (ADR 0006 §2).
func (s *Server) removeOldSetupCode() {
	if s.o.Config.DataDir == "" {
		return
	}
	if err := os.Remove(filepath.Join(s.o.Config.DataDir, SetupCodeFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.log.Warn("cannot remove the old setup code file", "err", err)
	}
}

// dropSetupCode forgets the code once it has been used.
func (s *Server) dropSetupCode() {
	if s.setupCodeF != "" {
		_ = os.Remove(s.setupCodeF)
	}
	s.setupCode, s.setupCodeF, s.setupCodeAt, s.setupCodeExp = "", "", time.Time{}, time.Time{}
}

func normalizeCode(c string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(c)))
}

// --- page data ---

type setupStepView struct {
	N       int
	Title   string
	Current bool
	// Done is true when the step's part of the setup is in place.
	Done bool
}

// clientChoice is one download client step 3 offers.
type clientChoice struct {
	Type, Title, Note string
	Selected          bool
}

type setupData struct {
	Step     int
	Steps    []setupStepView
	Status   setup.Status
	Complete bool // the instance has been ready before: the wizard is a revisit
	// StepDone says the shown step passes (wizardStatus): its Continue is offered only then.
	StepDone bool
	// Errs are the errors of a refused step 1 by field name; the forms of steps 4 and 5 keep
	// their own (Folders, Presets, Mode).
	Errs formErrs
	// Step 1
	AuthMode     string
	NeedPassword bool
	// SetupCode is shown again only to the request that just gave the right code.
	SetupCode string
	Base      baseURLView
	// Step 3
	Clients []clientChoice
	// Chosen is the type of the client picked in the step; Stored says it is the client in force.
	Chosen string
	Stored bool
	// BuiltIn: the built-in client is chosen and in force, nothing to connect to.
	BuiltIn bool
	// BuiltInCard links to the built-in client's card on Connections, which holds its form.
	BuiltInCard string
	// Cards are the connection cards the step shows, as its Settings page does: step 2's list
	// cards (AniList's with its connect and paste forms), step 3's card of the chosen client.
	Cards []connCard
	// Step 4: the Folders form of Settings, Library.
	Folders foldersView
	// Step 5: the presets and the mode choice of Settings, What to download.
	Presets presetsView
	Mode    modeSwitch
	// Step 6: Preview is the preview as /plan shows it; CanFinish says "Finish setup" is
	// offered: no step is open and a preview finished without an error (or none can run in
	// this process). Open are the steps still missing (setupFinish refuses as well).
	Preview       planPageData
	PreviewPassed bool
	CanFinish     bool
	Open          []openStep
	// Server is the restart state; step 6 offers the Restart button while Server.Pending is
	// not empty (a restart setting such as the client changed since start).
	Server serverView
	// ClientPending: the download client is one of the pending settings.
	ClientPending bool
	// Restarting is set once "Finish setup" started a restart (nil otherwise).
	Restarting *setupRestart
	// ClientWarn is the download client whose last test failed after an earlier one passed,
	// nil when it works or step 3 is still open (Open says so then). Finishing stays possible.
	ClientWarn *clientCheck
}

// openStep is a required step whose piece is still missing, for the links on step 6.
type openStep struct {
	N     int
	Words string
}

// openSteps are the required steps st still misses, in the wizard's order.
func openSteps(st setup.Status) []openStep {
	var out []openStep
	for _, p := range setupSteps {
		if p.Needs != "" && slices.Contains(st.Missing, p.Needs) {
			out = append(out, openStep{N: p.N, Words: missingWords[p.Needs]})
		}
	}
	return out
}

// libraryPreview is the read-only summary of the library folder.
type libraryPreview struct {
	Folders int      // sub-folders of the library folder (one per series)
	Files   int      // video files below it
	AtLeast bool     // the walk stopped at its limit
	Sample  []string // some folder names
	Err     string
}

// setupStepViews are the steps for the page of step current, st the wizardStatus: a step is
// done once it passes. Step 6 is the end of the wizard, never "done" before it.
func setupStepViews(st setup.Status, current int) []setupStepView {
	out := make([]setupStepView, 0, len(setupSteps))
	for _, p := range setupSteps {
		out = append(out, setupStepView{N: p.N, Title: p.Title, Current: p.N == current,
			Done: p.Needs != "" && !slices.Contains(st.Missing, p.Needs)})
	}
	return out
}

// firstOpenStep is the first step whose piece is missing, or 1.
func firstOpenStep(st setup.Status) int {
	for _, p := range setupSteps {
		for _, m := range st.Missing {
			if p.Needs != "" && m == p.Needs {
				return p.N
			}
		}
	}
	return 1
}

func (s *Server) setupPageData(r *http.Request, step int, test *doctor.GroupReport) (setupData, error) {
	ctx := r.Context()
	st, err := s.wizardStatus(ctx)
	if err != nil {
		return setupData{}, err
	}
	latched, _ := s.setup.Latched(ctx)
	eff := s.effective(ctx)
	d := setupData{Step: step, Status: st, Complete: latched, Steps: setupStepViews(st, step), AuthMode: s.auth.Mode()}
	d.StepDone = d.Steps[step-1].Done
	switch step {
	case 1:
		d.NeedPassword = s.needsPassword(ctx)
		base, src, suggest, err := s.baseURLState(r)
		if err != nil {
			return d, err
		}
		d.Base = baseURLView{URL: base, Source: src, Suggest: suggest}
	case 2:
		if d.Cards, err = s.listStepCards(r, test); err != nil {
			return d, err
		}
	case 3:
		if err := s.clientStepData(r, &d, eff, test); err != nil {
			return d, err
		}
	case 4:
		if d.Folders, err = s.foldersCard(r); err != nil {
			return d, err
		}
		d.Folders.Action, d.Folders.SaveLabel = "/setup/4", "Save and continue"
		if root := eff.LibraryRoot; setup.LibraryReadable(root) {
			d.Folders.Preview = previewLibrary(root, config.VideoExtensions())
		}
	case 5:
		cfg, _, err := s.globalGates(ctx)
		if err != nil {
			return d, err
		}
		d.Presets = s.buildPresets(ctx, cfg)
		mode, err := s.wizardMode(ctx)
		if err != nil {
			return d, err
		}
		d.Mode = wizardModeSwitch(mode)
	case 6:
		d.Open = openSteps(st)
		d.Preview = s.planPageData(ctx)
		d.Preview.Setup = true
		d.PreviewPassed = d.Preview.Job.previewPassed()
		// Without the pipeline in this process no preview can run: that must not lock the
		// owner out of finishing.
		d.CanFinish = len(d.Open) == 0 && (d.PreviewPassed || !d.Preview.CanRun)
		d.Server = s.serverState(eff)
		d.ClientPending = slices.ContainsFunc(d.Server.Pending, func(k string) bool {
			return k == "client" || strings.HasPrefix(k, "client.")
		})
		if c := s.configuredClient(ctx, false); c.Warn() && !slices.Contains(st.Missing, setup.Client) {
			d.ClientWarn = &c
		}
	}
	return d, nil
}

// listStepCards are step 2's cards, the list cards of Settings, Lists: AniList's with its
// connect and paste forms, and those of the other lists configured (the frozen ones stay on the
// Lists page). Their forms come back to the step; a card without a form of its own has one
// Save, which tests as well (setupCard). test is the result of the last test, shown on its card.
func (s *Server) listStepCards(r *http.Request, test *doctor.GroupReport) ([]connCard, error) {
	secs, err := s.connectionCards(r, test, "/setup?step=2")
	if err != nil {
		return nil, err
	}
	var out []connCard
	for _, sec := range secs {
		for _, c := range sec.Cards {
			if !sec.Collapsed && c.Kind == provider.KindList {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// wizardMode is the mode step 5 preselects: approve, the recommended start, also over the dry
// run of a fresh install's defaults; only a dry run chosen before (a stored mode) stays.
func (s *Server) wizardMode(ctx context.Context) (string, error) {
	stored, err := settings.Stored(ctx, s.o.Store, "mode")
	if err != nil {
		return "", err
	}
	if len(stored) > 0 && s.effective(ctx).EffectiveMode() == config.ModeDryRun {
		return config.ModeDryRun, nil
	}
	return config.ModeApprove, nil
}

// wizardModeSwitch is step 5's mode choice: approve or dry run (automatic mode is switched on
// under Settings, What to download, once the picks are trusted), checked selected.
func wizardModeSwitch(checked string) modeSwitch {
	return newModeSwitch(checked, "", config.ModeApprove, config.ModeApprove, config.ModeDryRun)
}

const (
	previewMaxFiles = 20000
	previewTimeout  = 3 * time.Second
	previewSample   = 8
)

// previewLibrary counts the series folders and video files below root without touching the
// store: matching the folders to the list needs the first sync, which a run does.
func previewLibrary(root string, exts []string) *libraryPreview {
	p := &libraryPreview{}
	want := map[string]bool{}
	for _, e := range exts {
		want["."+strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		p.Err = err.Error()
		return p
	}
	deadline := time.Now().Add(previewTimeout)
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			p.Folders++
			names = append(names, e.Name())
		}
	}
	errStop := errors.New("stop")
	err = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable sub-folder does not stop the preview
		}
		if !e.IsDir() && want[strings.ToLower(filepath.Ext(path))] {
			p.Files++
		}
		if p.Files >= previewMaxFiles || time.Now().After(deadline) {
			p.AtLeast = true
			return errStop
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		p.Err = err.Error()
	}
	sort.Strings(names)
	p.Sample = names[:min(len(names), previewSample)]
	return p
}

// --- handlers ---

// setupPage shows one step of the wizard (?step=N); without it the first step that still
// misses something.
func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	step, err := strconv.Atoi(r.URL.Query().Get("step"))
	if route.PrincipalOf(r) == nil {
		step = 1 // no password yet: only the first step is public
	} else if err != nil || step < 1 || step > len(setupSteps) {
		st, err := s.wizardStatus(ctx)
		if err != nil {
			return err
		}
		step = firstOpenStep(st)
	}
	return s.renderSetup(w, r, http.StatusOK, step, nil)
}

func (s *Server) renderSetup(w http.ResponseWriter, r *http.Request, status, step int, test *doctor.GroupReport) error {
	if step == 1 && s.needsPassword(r.Context()) {
		s.announceSetupCode(nil) // the code may not exist yet (tests, a restart)
	}
	d, err := s.setupPageData(r, step, test)
	if err != nil {
		return err
	}
	s.showSetup(w, r, status, d)
	return nil
}

// showSetup renders a step of the wizard.
func (s *Server) showSetup(w http.ResponseWriter, r *http.Request, status int, d setupData) {
	nav := "setup"
	if route.PrincipalOf(r) == nil {
		nav = "login" // no session yet: no navigation
	}
	s.render(w, r, status, "setup", "Setup: "+setupSteps[d.Step-1].Title, nav, d)
}

// setupStepOf reads the {step} of a route.
func setupStepOf(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("step"))
	if err != nil || n < 1 || n > len(setupSteps) {
		return 0, &route.HTTPError{Status: http.StatusNotFound, Msg: "no such setup step"}
	}
	return n, nil
}

// setupBack sends the browser back to a step with a message.
func setupBack(w http.ResponseWriter, r *http.Request, step int, msg, errMsg string) {
	redirect(w, r, "/setup?step="+strconv.Itoa(step), msg, errMsg)
}

// setupNext sends the browser to the step after step.
func setupNext(w http.ResponseWriter, r *http.Request, step int, msg string) {
	if step >= len(setupSteps) {
		redirect(w, r, "/", msg, "")
		return
	}
	setupBack(w, r, step+1, msg, "")
}

// setupSave handles the post of a step.
func (s *Server) setupSave(w http.ResponseWriter, r *http.Request) error {
	step, err := setupStepOf(r)
	if err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	switch step {
	case 1:
		return s.setupAdmin(w, r)
	case 3:
		return s.setupClient(w, r)
	case 4:
		if err := s.setupLibrary(r); err != nil {
			return s.refuseStep(w, r, step, err)
		}
		setupNext(w, r, step, "")
		return nil
	case 5:
		return s.setupDownloads(w, r)
	case 6:
		return s.setupFinish(w, r)
	}
	// Step 2 has no form of its own: its cards save (AniList's on /settings/anilist).
	return &route.HTTPError{Status: http.StatusNotFound, Msg: "step 2 saves on its cards"}
}

// setupAdmin is step 1: the first admin password (authorised by the setup code) and the address.
func (s *Server) setupAdmin(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if !sameOrigin(r) {
		return &route.HTTPError{Status: http.StatusForbidden, Msg: "cross-origin request refused"}
	}
	// Without a principal the request came in while no password existed (withAuth): it may
	// only set the first one. setFirstPassword checks under setupMu that none is set yet and
	// answers 409 otherwise, so a request that raced the password writes nothing.
	if route.PrincipalOf(r) == nil {
		csrf, err := s.setFirstPassword(w, r)
		if err != nil {
			return s.refuseStep(w, r, 1, err)
		}
		// The browser is signed in now: a page below needs the new session's CSRF token.
		r = r.WithContext(route.WithPrincipal(ctx, &route.Principal{Via: "session", User: "admin", CSRF: csrf, Scope: store.ScopeAdmin}))
	}
	if raw, ok := r.PostForm["base_url"]; ok {
		if err := s.saveBaseURL(ctx, raw[0]); err != nil {
			return s.refuseStep(w, r, 1, err)
		}
	}
	setupNext(w, r, 1, "")
	return nil
}

// passwordRefusal is a refused first password that belongs to one field of step 1. Status is
// the answer's; CodeOK says the setup code was right, so the page may show it again.
type passwordRefusal struct {
	Status     int
	Field, Msg string
	CodeOK     bool
}

func (p *passwordRefusal) Error() string { return p.Msg }

// refuseStep answers a step's refusal: a user error below 500 shows the step again with what
// was typed and the error at its field (docs/UI.md, Form errors); anything else is returned.
// Passwords and tokens never come back, the setup code only after a right one.
func (s *Server) refuseStep(w http.ResponseWriter, r *http.Request, step int, err error) error {
	var pr *passwordRefusal
	var he *route.HTTPError
	if !errors.As(err, &pr) && (!errors.As(err, &he) || he.Status >= 500) {
		return err
	}
	d, err := s.setupPageData(r, step, nil)
	if err != nil {
		return err
	}
	if step == 4 && he != nil {
		// The Folders form: what was typed stays, the refusal goes to its field.
		f := &d.Folders
		f.Library, f.Download, f.Archive = r.PostFormValue("library_root"), r.PostFormValue("download_dir"), r.PostFormValue("archive_root")
		f.Errs, f.Preview, d.StepDone = folderErrs(he.Msg), nil, false
		status := http.StatusOK
		if he.Status != http.StatusBadRequest {
			status = he.Status
		}
		s.showSetup(w, r, status, d)
		return nil
	}
	status, errs := http.StatusOK, formErrs{}
	switch {
	case pr != nil:
		status = pr.Status
		errs.add(pr.Field, pr.Msg)
		if pr.CodeOK {
			d.SetupCode = r.PostFormValue("setup_code")
		}
	case step == 1 && he.Status == http.StatusBadRequest:
		errs.add("base_url", "An address looks like http://host:8080.")
		// This request set the first password before the address was refused: say so, or
		// "Not saved" would stand above "the password is already set".
		if r.PostFormValue("password") != "" && !s.needsPassword(r.Context()) {
			errs.add("", "The password is set and you are logged in. The address was not saved.")
			errs.partial()
		}
	default: // a lockout or a conflict: nothing in the form to fix
		status = he.Status
		errs.add("", he.Msg)
	}
	if step == 1 {
		d.Base.Typed = strings.TrimSpace(r.PostFormValue("base_url"))
	}
	if d.Errs = errs; errs[""] == "" {
		d.Errs = errs.finish()
	}
	s.showSetup(w, r, status, d)
	return nil
}

// setFirstPassword checks the setup code, stores the password and signs the browser in; it
// returns the new session's CSRF token.
func (s *Server) setFirstPassword(w http.ResponseWriter, r *http.Request) (string, error) {
	ctx := r.Context()
	ip := clientIP(r)
	if wait := s.auth.limit.retryAfter(ip, s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		return "", &route.HTTPError{Status: http.StatusTooManyRequests, Msg: "too many failed attempts; try again later"}
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if !s.needsPassword(ctx) { // somebody else was first
		return "", &route.HTTPError{Status: http.StatusConflict, Msg: "an admin password has been set meanwhile; log in instead"}
	}
	if s.setupCode == "" || !s.setupCodeExp.IsZero() { // a reset code never sets the first password
		return "", &route.HTTPError{Status: http.StatusConflict, Msg: "there is no setup code; restart the service to get one"}
	}
	got := normalizeCode(r.PostFormValue("setup_code"))
	if len(got) > 64 || subtle.ConstantTimeCompare([]byte(got), []byte(s.setupCode)) != 1 {
		s.auth.limit.fail(ip, s.now())
		s.log.Warn("wrong setup code", "ip", ip)
		return "", &passwordRefusal{Status: http.StatusForbidden, Field: "setup_code",
			Msg: "That setup code is not right. It is in the service's log and in the file " + SetupCodeFile + " in its data folder."}
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("password_again") {
		return "", &passwordRefusal{Status: http.StatusOK, Field: "password_again", Msg: "The two passwords differ.", CodeOK: true}
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return "", &passwordRefusal{Status: http.StatusOK, Field: "password", Msg: err.Error(), CodeOK: true}
	}
	if err := s.o.Store.SetAdminPasswordHash(ctx, hash, s.now()); err != nil {
		return "", err
	}
	s.auth.limit.reset(ip)
	s.dropSetupCode()
	s.log.Info("admin password set through the setup wizard", "ip", ip)
	csrf, _, err := s.createSession(w, r)
	return csrf, err
}

// setupClient is step 3: the choice of the download client. Choosing stores the `client`
// setting: the built-in client's table, or none for qBittorrent (its [qbittorrent] section is
// the client then). The answer is the step again: the built-in client needs nothing more; an
// external one is set up on its card, which the step shows below the choice.
func (s *Server) setupClient(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	eff := s.effective(ctx)
	cur := adapters.ConfiguredClient(eff)
	typ := r.PostFormValue("client")
	if !slices.ContainsFunc(s.clientChoices(cur.Type, ""), func(c clientChoice) bool { return c.Type == typ }) {
		setupBack(w, r, 3, "", "Choose one of the download clients.")
		return nil
	}
	msg := ""
	if cur.Type != typ {
		// Refused while downloads run in the client in force.
		busy, err := s.clientSwitchRefusal(ctx, typ)
		if err != nil {
			return err
		}
		if busy != nil {
			setupBack(w, r, 3, "", busy.Error())
			return nil
		}
		if err := s.storeClientType(ctx, typ); err != nil {
			setupBack(w, r, 3, "", err.Error())
			return nil
		}
		s.log.Info("download client chosen in the setup wizard", "client", typ, "by", route.Actor(ctx))
		if config.SettingNeedsRestart("client") {
			msg = "Saved. The new download client starts with the restart when you finish the setup."
		}
	}
	// The step again with the choice and its card: "Continue with the library folder" is the
	// one way on. The radio group posts here on change (htmx picks out the step).
	redirect(w, r, "/setup?step=3&client="+url.QueryEscape(typ), msg, "")
	return nil
}

// clientChoices are the download clients step 3 offers, the built-in one first and then
// qBittorrent: the core ones (docs/adr/0006-simple-to-run.md §6), plus the client in force
// when it is a frozen one. chosen is marked selected.
func (s *Server) clientChoices(active, chosen string) []clientChoice {
	var out []clientChoice
	for _, d := range s.reg().Descriptors() {
		if d.Kind != provider.KindClient || (d.Frozen && d.Type != active) {
			continue
		}
		c := clientChoice{Type: d.Type, Title: d.DisplayName, Selected: d.Type == chosen}
		switch d.Type {
		case embedded.Type:
			c.Title = "Built-in client"
			c.Note = "recommended for a fresh install: it downloads inside this service, nothing to connect to"
		case qbittorrent.Type:
			c.Title = "qBittorrent"
			c.Note = "a qBittorrent you already run, reached through its web interface"
		default:
			if d.Frozen {
				c.Note = "in use; its card is under Settings, Download client, " + moreIntegrationsTitle
			}
		}
		out = append(out, c)
	}
	rank := func(t string) int {
		switch t {
		case embedded.Type:
			return 0
		case qbittorrent.Type:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b clientChoice) int { return rank(a.Type) - rank(b.Type) })
	return out
}

// chosenClient is the client step 3 shows as picked: the one just chosen (?client=), else the
// one in force once one was configured, else the built-in client (a fresh install).
func (s *Server) chosenClient(r *http.Request, eff *config.Config) string {
	cur := adapters.ConfiguredClient(eff)
	if t := r.FormValue("client"); t != "" {
		for _, c := range s.clientChoices(cur.Type, "") {
			if c.Type == t {
				return t
			}
		}
	}
	if _, ok, _ := adapters.ParseClient(eff); ok || eff.QBittorrent.URL != "" {
		return cur.Type
	}
	return embedded.Type
}

// clientStepData fills in step 3: the choice, and the card of the chosen external client
// once it is the client in force (the download-client card of Connections for qBittorrent).
func (s *Server) clientStepData(r *http.Request, d *setupData, eff *config.Config, test *doctor.GroupReport) error {
	cur := adapters.ConfiguredClient(eff)
	d.Chosen = s.chosenClient(r, eff)
	d.Clients = s.clientChoices(cur.Type, d.Chosen)
	d.Stored = d.Chosen == cur.Type
	d.BuiltIn = d.Stored && d.Chosen == embedded.Type
	if !d.Stored {
		return nil
	}
	group := s.clientGroup(r.Context(), cur)
	if d.BuiltIn {
		d.BuiltInCard = connLink(group)
		return nil
	}
	if test == nil {
		test = s.lastTest(r.Context(), group) // a card saved from here redirects back: show its test
	}
	secs, err := s.connectionCards(r, test, "/setup?step=3")
	if err != nil {
		return err
	}
	for _, sec := range secs {
		for _, c := range sec.Cards {
			if !sec.Collapsed && c.Kind == provider.KindClient && c.Group == group { // a frozen client's card stays in Connections
				d.Cards = append(d.Cards, c)
			}
		}
	}
	return nil
}

// clientTestedSetting holds the type of the download client whose connection test passed
// last: until one has, step 3 is not done for an external client.
const clientTestedSetting = "setup.client_tested"

// clientGroup is the credential group of an instance (a client's, a list's), the one its card
// and test use.
func (s *Server) clientGroup(ctx context.Context, inst provider.Instance) string {
	if desc, ok := s.reg().Describe(inst); ok {
		cat := s.catalog(ctx)
		for _, c := range desc.Credentials {
			if f, ok := cat.Lookup(provider.SecretName(inst, c.Key)); ok {
				return f.Group
			}
		}
	}
	return provider.ConfigSection(inst.Kind) + "." + inst.Name
}

// noteClientTest records a passed test of the download client in force.
func (s *Server) noteClientTest(ctx context.Context, group string, rep *doctor.Report) {
	if rep == nil || rep.Failed() {
		return
	}
	inst := adapters.ConfiguredClient(s.effective(ctx))
	if group != s.clientGroup(ctx, inst) {
		return
	}
	if err := s.o.Store.SetSettingJSON(context.WithoutCancel(ctx), clientTestedSetting, inst.Type); err != nil {
		s.log.Warn("recording the client test", "err", err)
	}
}

// wizardStatus is the setup status as the wizard's steps pass it: what is in place now
// (setup.Live: a revisit after the latch shows what broke since), and on top of it a list whose
// last connection test passed (step 2), a passed test of an external download client (step 3;
// the built-in one needs none), a library folder this service can read and write (step 4), and
// step 5 saved. Each step's Continue, and Finish, wait for these.
func (s *Server) wizardStatus(ctx context.Context) (setup.Status, error) {
	st, err := s.setup.Live(context.WithoutCancel(ctx))
	if err != nil {
		return st, err
	}
	missing := func(piece string) bool { return slices.Contains(st.Missing, piece) }
	add := func(piece string) { st.Missing = append(slices.Clone(st.Missing), piece) }
	if !missing(setup.List) && !s.listPassed(ctx) {
		add(setup.List)
	}
	eff := s.effective(ctx)
	if inst := adapters.ConfiguredClient(eff); !missing(setup.Client) && inst.Type != embedded.Type {
		var tested string
		if err := s.o.Store.GetSettingJSON(ctx, clientTestedSetting, &tested); err != nil && !errors.Is(err, store.ErrNotFound) {
			return st, err
		}
		if tested != inst.Type {
			add(setup.Client)
		}
	}
	if !missing(setup.Library) && setup.CheckFolder(eff.LibraryRoot) != nil {
		add(setup.Library)
	}
	saved, err := s.downloadsSaved(ctx)
	if err != nil {
		return st, err
	}
	if !saved {
		add(wizardDownloads)
	}
	slices.SortStableFunc(st.Missing, func(a, b string) int { return pieceRank(a) - pieceRank(b) })
	st.Complete = len(st.Missing) == 0
	return st, nil
}

// listPassed reports whether a list's last connection test passed: its card on Settings,
// Lists says "working" (conn_state.go). Saving the AniList card checks its token, a list card
// in the wizard tests on its Save.
func (s *Server) listPassed(ctx context.Context) bool {
	for _, inst := range s.instances(ctx) {
		if inst.Kind == provider.KindList && testedState(s.lastTest(ctx, s.clientGroup(ctx, inst))) == connWorking {
			return true
		}
	}
	return false
}

// downloadsSaved reports whether step 5 was saved: its gates are stored, or the wizard stored
// that its form was saved (with the defaults there is nothing else to store).
func (s *Server) downloadsSaved(ctx context.Context) (bool, error) {
	_, ownGates, err := s.globalGates(ctx)
	if err != nil {
		return false, err
	}
	var savedAt time.Time
	err = s.o.Store.GetSettingJSON(ctx, setupDownloadsSetting, &savedAt)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	return len(ownGates) > 0 || err == nil, nil
}

// pieceRank orders the setup.Status.Missing entries like the wizard's steps.
func pieceRank(m string) int {
	for _, p := range setupSteps {
		if p.Needs == m {
			return p.N
		}
	}
	return len(setupSteps) + 1
}

// setupLibrary is step 4: the Folders form of Settings, Library. The library folder is always
// checked; the download and archive folders only when the form holds them.
func (s *Server) setupLibrary(r *http.Request) error {
	vals := map[string]string{"library_root": r.PostFormValue("library_root")}
	for _, f := range folderSettings {
		if r.PostForm.Has(f.key) {
			vals[f.key] = r.PostFormValue(f.key)
		}
	}
	return s.saveFolders(r.Context(), vals)
}

// folderSettings are the folder settings saveFolders stores, with their names in messages.
var folderSettings = []struct{ key, label string }{
	{"library_root", "Library folder"},
	{"download_dir", "Download folder"},
	{"archive_root", "Archive folder"},
}

// saveFolders validates and stores the folder settings in vals (library_root, download_dir,
// archive_root):
// each folder must exist and be readable and writable (setup.CheckFolder); the rules of
// internal/config (absolute paths, the download folder outside the library) apply when they
// are stored. Nothing is stored unless all of it holds. The library folder is required, an
// empty download or archive folder clears it.
func (s *Server) saveFolders(ctx context.Context, vals map[string]string) error {
	texts := make(map[string]string, len(vals))
	for _, f := range folderSettings {
		raw, ok := vals[f.key]
		if !ok {
			continue
		}
		p := strings.TrimSpace(raw)
		texts[f.key] = p
		switch {
		case p == "" && f.key == "library_root":
			return badRequest("Enter the folder that holds one sub-folder per series.")
		case p == "" || !filepath.IsAbs(p):
			continue // cleared, or not absolute: internal/config reports that below
		}
		if err := setup.CheckFolder(p); err != nil {
			return badRequest("%s: %v.", f.label, err)
		}
	}
	if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, texts); err != nil {
		return badRequest("%v", err)
	}
	s.log.Info("folders set through the web UI", "by", route.Actor(ctx))
	return nil
}

// setupDownloadsSetting records when step 5 was saved, so the step list marks it done.
const setupDownloadsSetting = "setup.downloads_saved_at"

// setupDownloads is step 5: what to download and the mode, the forms of Settings, What to
// download (the presets and cap, approve or dry run). Nothing is stored unless all of it holds.
func (s *Server) setupDownloads(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	preset, perDay, mode := r.PostFormValue("preset"), strings.TrimSpace(r.PostFormValue("per_day")), r.PostFormValue("mode")
	if mode != "" && mode != config.ModeApprove && mode != config.ModeDryRun {
		d, err := s.setupPageData(r, 5, nil)
		if err != nil {
			return err
		}
		d.Presets.keep(preset, perDay, nil)
		d.Mode.Errs = formErrs{"mode": "Choose approve or dry run. Automatic mode is under Settings, What to download."}
		s.showSetup(w, r, http.StatusOK, d)
		return nil
	}
	errs, err := s.saveDownloads(ctx, preset, perDay)
	if err != nil {
		return err
	}
	if errs == nil {
		if mode != "" {
			if err := s.setMode(ctx, mode); err != nil {
				return err
			}
			s.log.Info("mode set through the setup wizard", "mode", mode)
		}
		if err := s.o.Store.SetSettingJSON(ctx, setupDownloadsSetting, s.now().UTC()); err != nil {
			return err
		}
		redirect(w, r, "/setup?step=6", "", "")
		return nil
	}
	d, err := s.setupPageData(r, 5, nil)
	if err != nil {
		return err
	}
	d.Presets.keep(preset, perDay, errs)
	if mode != "" {
		d.Mode = wizardModeSwitch(mode)
	}
	s.showSetup(w, r, http.StatusOK, d)
	return nil
}

// setupFinish is step 6: the check that every step passed and that a first preview finished
// without an error. Until then it refuses with 409 and changes nothing (the disabled button is
// the UI's side of it; this is the check).
func (s *Server) setupFinish(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	st, err := s.wizardStatus(ctx)
	if err != nil {
		return err
	}
	if open := openSteps(st); len(open) > 0 || !st.Complete {
		words := make([]string, 0, len(open))
		for _, o := range open {
			words = append(words, o.Words)
		}
		msg := "Finish the missing steps first."
		if len(words) > 0 {
			msg = "Almost there. Still missing: " + strings.Join(words, ", ") + "."
		}
		return s.renderSetup(w, withFlash(r, "err", msg), http.StatusConflict, 6, nil)
	}
	if s.o.Runner != nil && !s.planStatus().previewPassed() {
		return s.renderSetup(w, withFlash(r, "err", "Run a first preview: Finish setup is offered once one has finished without an error."),
			http.StatusConflict, 6, nil)
	}
	// The wizard checks what is in place now; the readiness latches here at the latest.
	if _, err := s.setupStatus(ctx); err != nil {
		return err
	}
	mode := s.effective(ctx).EffectiveMode()
	msg := "Setup is done. The first check starts within a minute."
	if mode == config.ModeApprove {
		msg += " Picks wait in the approval queue until you approve them."
	}
	// A setting that waits for a restart (the download client chosen in step 3) comes into
	// force now: the service restarts, and the page goes on to the dashboard once it answers.
	if v := s.serverState(s.effective(ctx)); len(v.Pending) > 0 && v.CanRestart {
		if err := s.restAPI().RestartCheck(ctx); err != nil {
			s.log.Warn("no restart after the setup wizard", "err", err)
			redirect(w, r, "/", msg, "The service could not restart ("+err.Error()+"); the pending changes wait for a restart.")
			return nil
		}
		next := url.URL{Path: "/", RawQuery: url.Values{"msg": {msg}}.Encode()}
		d, err := s.setupPageData(r, 6, nil)
		if err != nil {
			return err
		}
		d.Restarting = &setupRestart{Next: next.String(), NewListen: v.NewListen}
		s.log.Info("restarting after the setup wizard", "pending", strings.Join(v.Pending, ", "), "by", route.Actor(ctx))
		s.showSetup(w, r, http.StatusOK, d)
		s.o.Restart()
		return nil
	}
	redirect(w, r, "/", msg, "")
	return nil
}

// setupRestart is step 6 after "Finish setup" started a restart: restart.js waits for the
// service and then opens Next (at NewListen when the listen address changes).
type setupRestart struct {
	Next, NewListen string
}

// setupCard is the one Save of a connection card a wizard step embeds: the credentials typed
// into it are checked, then stored, then the card's connection is tested and the step shown
// with the result on the card. Fields left empty keep their value.
func (s *Server) setupCard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	step, err := setupStepOf(r)
	if err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("%v", err)
	}
	group := r.PostFormValue("group")
	if group == secrets.GroupQBittorrent && step == 3 {
		// The qBittorrent card has its own form: saved there, it answers inside the wizard.
		r.PostForm.Set("return", "/setup?step=3")
		return s.formQBitCard(w, r)
	}
	secs, err := s.connectionCards(r, nil, "/setup?step="+strconv.Itoa(step))
	if err != nil {
		return err
	}
	var card *connCard
	for _, sec := range secs {
		for i, c := range sec.Cards {
			if !sec.Collapsed && c.Group == group && c.Save != "" {
				card = &sec.Cards[i]
			}
		}
	}
	if card == nil {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "no such card"}
	}
	fail := func(err error) error {
		var he *route.HTTPError
		if errors.As(err, &he) && he.Status < 500 {
			return s.renderSetup(w, withFlash(r, "err", he.Msg), he.Status, step, nil)
		}
		return err
	}
	if err := s.storeCardFields(r, card); err != nil {
		return fail(err)
	}
	if !card.CanTest {
		setupBack(w, r, step, "Saved.", "")
		return nil
	}
	rep, err := s.testCredentials(ctx, group)
	if err != nil {
		return fail(err)
	}
	return s.renderSetup(w, r, http.StatusOK, step, &doctor.GroupReport{Group: group, Failed: rep.Failed(), Results: rep.Results})
}
