// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/template/parse"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The web UI: server-rendered pages (html/template) with htmx for the live refresh only.
// Every action is a plain HTML form that posts and redirects, so the pages work without
// JavaScript. All routes sit behind the authentication of auth.go; forms carry the
// session's CSRF token as the csrf_token field.

// ui/min holds the minified copies of the stylesheet and the scripts of ui/static: edit
// ui/static, then `go generate ./internal/web` (part of `make build`); TestMinifiedAssetsFresh
// fails when they differ.
//
//go:generate go run ./assetmin/gen ui/static ui/min
//go:embed ui/templates/*.html ui/static/* ui/min/*.css ui/min/*.js
var uiFS embed.FS

// navItem is an entry of the navigation bar.
type navItem struct {
	Key, Label, Href string
}

var navItems = []navItem{
	{"dashboard", "Dashboard", "/"},
	{"series", "Series", "/series"},
	{"transfers", "Downloads", downloadListPath},
	{"calendar", "Calendar", "/calendar"},
	{"season", "Season", "/season"},
	{"approvals", "Approvals", "/approvals"},
	{"settings", "Settings", "/settings"},
}

// navKey maps the key a page renders with to the main navigation entry it belongs under:
// the pages behind the Settings tabs all sit under Settings, and the diagnostics pages
// under none. The setup wizard is its own page, so it highlights nothing (docs/adr/0004-ui-tiers.md §2, §4).
func navKey(nav string) string {
	switch nav {
	case "gates", "downloads", "groups", "rules", "quality", "system", "lists", "client", "sources", "library", "notifications":
		return "settings"
	}
	return nav
}

// page is what every template receives next to its own data.
type page struct {
	Title   string
	Nav     string
	Data    any
	CSRF    string
	User    string
	CanOut  bool // the request has a session that can be ended
	Msg     string
	Err     string
	DryRun  bool
	Mode    string // the run mode in force
	Pending int    // picks waiting in the approval queue
	Version string
	Items   []navItem
	Asset   string // cache-busting suffix of the asset URLs
	Space   string // why new downloads are paused for free space; empty when they are not
	Measure bool   // settings pages and the setup wizard: main is capped at a readable width
	Placed  bool   // the flash is shown inside a panel of the page: not at the top of main
	HTMX    bool   // the page has hx- attributes and loads htmx (htmxPages)
	// Restart is the notice under the Settings tabs (pages under Settings only; nil elsewhere).
	Restart *restartNotice
}

type uiTemplates map[string]*template.Template

// stateIcon is the name of the sprite icon of an episode state; the word beside it is stateWord.
func stateIcon(state string) string {
	switch state {
	case epPresent:
		return "check"
	case epInFlight:
		return "down"
	case epWanted:
		return "want"
	case epRemoved:
		return "x"
	case epBlocked:
		return "block"
	case epSkipped:
		return "skip"
	}
	return "clock"
}

// The tones of a badge, an alert and a calendar entry (docs/UI.md); toneNeutral is no class at all.
const (
	toneNeutral  = ""
	toneOK       = "ok"
	toneWarn     = "warn"
	toneBad      = "bad"
	toneInfo     = "info"
	toneInFlight = "inflight"
	toneWanted   = "wanted"
)

// stateTone maps a state word (of a download, a run or its steps, an approval, a decision, a
// doctor check, an episode) to the tone it is drawn in. The template keeps the word and writes
// class="badge {{tone .State}}". A tone names itself; a state it does not know is neutral, and
// so is an episode on disk: it is the normal case, and only the exceptions carry colour.
func stateTone(state string) string {
	switch state {
	case toneOK, "pass", "picked", "completed", "approved", "replaced", connWorking:
		return toneOK
	case toneWarn, "stalled", "degraded", connNotSetUp, connRestart:
		return toneWarn
	case toneBad, "fail", "failed", "rejected", connFailing:
		return toneBad
	case toneInfo, "running", "pending":
		return toneInfo
	case toneInFlight, "downloading", "queued", epInFlight:
		return toneInFlight
	case toneWanted:
		return toneWanted
	}
	return toneNeutral
}

// toneIcon is the sprite icon that says a tone without its colour, "" for the neutral tone.
func toneIcon(tone string) string {
	switch tone {
	case toneOK:
		return "check"
	case toneWarn:
		return "warn"
	case toneBad:
		return "x"
	case toneInfo:
		return "info"
	case toneInFlight:
		return "down"
	case toneWanted:
		return "want"
	}
	return ""
}

// iconHTML references the icon `i-<name>` of the sprite ui/static/icons.svg. The icon is
// decoration: the text beside it, or an sr-only word, carries the meaning.
func iconHTML(name, asset string) template.HTML {
	return template.HTML(`<svg class="i" viewBox="0 0 16 16" aria-hidden="true"><use href="/static/icons.svg` + //nolint:gosec // both parts are escaped
		asset + `#i-` + template.HTMLEscapeString(name) + `"/></svg>`)
}

// assetSuffix is the cache-busting query of the asset URLs: a new version fetches them again.
func (s *Server) assetSuffix() string { return "?v=" + url.QueryEscape(s.o.Version) }

// serverFuncs are the template funcs that depend on the server: its clock and its version.
func serverFuncs(asset, coversDir string, now func() time.Time) template.FuncMap {
	return template.FuncMap{
		"seasonCards":  func(c []seasonCard, back, csrf string) seasonCards { return seasonCards{c, back, csrf} },
		"anilistCover": func(id int64) string { return anilistCoverPath(coversDir, id) },
		// toneIcon is the icon of a tone, nothing for the neutral one.
		"toneIcon": func(tone string) template.HTML {
			if name := toneIcon(tone); name != "" {
				return iconHTML(name, asset)
			}
			return ""
		},
		"icon":  func(name string) template.HTML { return iconHTML(name, asset) },
		"asset": func() string { return asset }, // the ?v= suffix, for templates whose dot is no page
		"ago":   func(t time.Time) string { return agoString(now(), t) },
		"until": func(t time.Time) string { return untilString(now(), t) },
		"siteName": func(ns string) string {
			if n, ok := siteNames[ns]; ok {
				return n
			}
			return ns
		},
	}
}

// The parsed pages, shared by every Server: parsing them is costly (tens of MB of
// allocations), so it happens once per process. masterPages is never executed: each Server
// clones a page from it and binds its own serverFuncs (pageTemplate).
var (
	masterOnce  sync.Once
	masterPages uiTemplates
	masterHTMX  map[string]bool
)

func loadMasterPages() {
	masterPages = parseTemplates(serverFuncs("", "", time.Now))
	masterHTMX = htmxPages(masterPages)
}

// pageTemplate is the page name bound to this server's funcs, cloned from the shared parse on
// its first use.
func (s *Server) pageTemplate(name string) (*template.Template, error) {
	masterOnce.Do(loadMasterPages)
	s.tplMu.Lock()
	defer s.tplMu.Unlock()
	if t, ok := s.tpl[name]; ok {
		return t, nil
	}
	m, ok := masterPages[name]
	if !ok {
		return nil, fmt.Errorf("web: no page template %q", name)
	}
	t, err := m.Clone()
	if err != nil {
		return nil, err
	}
	t.Funcs(serverFuncs(s.assetSuffix(), s.coversDir(), s.now))
	if s.tpl == nil {
		s.tpl = uiTemplates{}
	}
	s.tpl[name] = t
	return t, nil
}

// parseTemplates parses every page with the shared partials.
func parseTemplates(server template.FuncMap) uiTemplates {
	funcs := template.FuncMap{
		"stateIcon": stateIcon,
		// tone takes any state type whose underlying type is a string (doctor.Status, store.DownloadState).
		"tone":          func(state any) string { return stateTone(fmt.Sprint(state)) },
		"ts":            func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
		"pct":           func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
		"base":          path.Base,
		"size":          sizeString,
		"rate":          func(bps float64) string { return sizeString(int64(bps)) + "/s" },
		"cover":         coverPath,
		"seriesRef":     func(id int64) string { return fmt.Sprintf("/series/%d", id) },
		"organiseModes": func() []string { return organiseModes },
		"join":          strings.Join,
		"fielderr":      fielderr,
		"fieldattr":     fieldattr,
		// firstErr is the first of fields (in page order) that has an error; focus marks that
		// input autofocus, so the browser scrolls to a page re-rendered after a refused save.
		"firstErr": func(e formErrs, fields ...string) string {
			for _, f := range fields {
				if e[f] != "" {
					return f
				}
			}
			return ""
		},
		"focus": func(first, field string) template.HTMLAttr {
			if first != "" && first == field {
				return " autofocus"
			}
			return ""
		},
		// list takes only strings (the "emptyhelp" arguments): a link shown only when .X holds is
		// (or (and .X "/href") ""), which gives "" and so no link otherwise.
		"list": func(v ...string) []string { return v },
		// checks is a connection test's report as the template "checks" shows it.
		"checks": func(rs []doctor.Result) checksView { return checksOf(rs, "The test passed.", false) },
		"ranges": library.FormatRanges,
		"has":    slices.Contains[[]string, string],
		"inc":    func(i int) int { return i + 1 },
		// groupSlug is the id part of a release group: group-<slug>, group-<slug>-up.
		"groupSlug": groupSlug,
		// withCSRF hands the page's CSRF token to the partial "downloadtable".
		"withCSRF": func(t downloadTable, csrf string) downloadTable { t.CSRF = csrf; return t },
		"deref": func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		},
		"initial": func(t string) string {
			for _, r := range t {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
		"listStatus": listStatusLabel,
		// settingsGroups and settingsTab draw the Settings tabs ("settingsnav", settings_tabs.go).
		"settingsGroups": settingsGroups,
		"settingsTab":    settingsTabKey,
		"derefInt": func(p *int) int {
			if p == nil {
				return 0
			}
			return *p
		},
		"derefStr": func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		},
		"dur": func(a time.Time, b *time.Time) string {
			if b == nil {
				return "…"
			}
			return b.Sub(a).Round(time.Second).String()
		},
		"res": func(r int) string {
			if r <= 0 {
				return "?"
			}
			return fmt.Sprintf("%dp", r)
		},
		"stateWord": func(state string) string {
			switch state {
			case epPresent:
				return "downloaded"
			case epInFlight:
				return "downloading"
			case epWanted:
				return "missing"
			case epRemoved:
				return "deleted"
			case epBlocked:
				return "never download"
			case epSkipped:
				return "skipped"
			case epUnavailable:
				return "not aired yet"
			}
			return state
		},
	}
	maps.Copy(funcs, server)
	out := uiTemplates{}
	pages, err := fs.Glob(uiFS, "ui/templates/*.html")
	if err != nil {
		panic(err)
	}
	for _, f := range pages {
		name := strings.TrimSuffix(path.Base(f), ".html")
		if strings.HasPrefix(name, "_") {
			continue
		}
		// Each page is parsed with the _*.html partials plus its own file, so a
		// define in a page's file is invisible to other pages: shared partials go in _*.html.
		t := template.Must(template.New(name).Funcs(funcs).ParseFS(uiFS, "ui/templates/_*.html", f))
		out[name] = t
	}
	return out
}

// htmxPages says which pages load htmx: those whose page template, or a template it
// calls, holds an hx- attribute. The other pages never run it, so they do not fetch its 51 KB.
func htmxPages(tpl uiTemplates) map[string]bool {
	out := make(map[string]bool, len(tpl))
	for name, t := range tpl {
		out[name] = usesHTMX(t, "base", map[string]bool{})
	}
	return out
}

// usesHTMX reports whether the template called name in t, or one it calls, has "hx-" in its text.
func usesHTMX(t *template.Template, name string, seen map[string]bool) bool {
	if seen[name] {
		return false
	}
	seen[name] = true
	d := t.Lookup(name)
	if d == nil || d.Tree == nil {
		return false
	}
	var walk func(n parse.Node) bool
	walk = func(n parse.Node) bool {
		switch n := n.(type) {
		case *parse.TextNode:
			return bytes.Contains(n.Text, []byte("hx-"))
		case *parse.TemplateNode:
			return usesHTMX(t, n.Name, seen)
		case *parse.ListNode:
			if n == nil {
				return false
			}
			return slices.ContainsFunc(n.Nodes, walk)
		case *parse.IfNode:
			return walk(n.List) || walk(n.ElseList)
		case *parse.RangeNode:
			return walk(n.List) || walk(n.ElseList)
		case *parse.WithNode:
			return walk(n.List) || walk(n.ElseList)
		}
		return false
	}
	return walk(d.Tree.Root)
}

func agoString(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	if d < 0 {
		return untilString(now, t)
	}
	return durString(d) + " ago"
}

func untilString(now, t time.Time) string {
	d := t.Sub(now)
	if d < 0 {
		return durString(-d) + " ago"
	}
	return "in " + durString(d)
}

func durString(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "moments"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func sizeString(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// render writes the page built from the template named name ("dashboard", ...) with data.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name, title, nav string, data any) {
	s.renderBlock(w, r, status, name, "base", title, nav, data)
}

// renderBlock is render with the template block to execute (fragments for htmx).
func (s *Server) renderBlock(w http.ResponseWriter, r *http.Request, status int, name, block, title, nav string, data any) {
	eff := s.effective(r.Context())
	pg := page{Title: title, Nav: navKey(nav), Data: data, DryRun: eff.DryRun(), Mode: eff.EffectiveMode(), Version: s.o.Version,
		Items: navItems, Asset: s.assetSuffix(), HTMX: s.htmx[name]}
	pg.Measure = pg.Nav == "settings" || name == "setup" || name == "pick"
	if st := diskguard.New(eff, s.o.Store, nil).Status(); st.Low {
		pg.Space = st.Reason()
	}
	if nav != "login" && nav != "link" {
		pg.Pending, _ = s.o.Store.CountPendingApprovals(r.Context())
	}
	if p := route.PrincipalOf(r); p != nil {
		pg.CSRF, pg.User, pg.CanOut = p.CSRF, p.User, p.Via == "session"
	}
	if pg.Nav == "settings" {
		pg.Restart = s.restartNoticeFor(eff, name, pg.CSRF)
	}
	q := r.URL.Query()
	pg.Msg, pg.Err = q.Get("msg"), q.Get("err")
	if status < 400 {
		markRefused(w, data)
	}
	var buf bytes.Buffer
	exec := func() bool {
		buf.Reset()
		t, err := s.pageTemplate(name)
		if err == nil {
			err = t.ExecuteTemplate(&buf, block, pg)
		}
		if err != nil {
			s.log.Error("render page", "page", name, "err", err)
			http.Error(w, "internal error rendering the page", http.StatusInternalServerError)
			return false
		}
		return true
	}
	// A message that names a panel (at) is shown inside it; when no panel of this page has
	// that id, the page is rendered again with the flash at the top.
	if at := q.Get("at"); at != "" && (pg.Msg != "" || pg.Err != "") {
		pg.Placed = true
		if !exec() {
			return
		}
		if out, ok := placeFlash(buf.String(), at, flashHTML(pg.Msg, pg.Err, pg.Asset)); ok {
			buf.Reset()
			buf.WriteString(out)
		} else {
			pg.Placed = false
			if !exec() {
				return
			}
		}
	} else if !exec() {
		return
	}
	// A page that shows a secret stays out of every cache, the back/forward cache too: the link
	// page carries the link's token, a form with a password field a credential being typed, and a
	// handler that set Cache-Control itself (the new API token) knows best. Every other page is
	// revalidated (no-cache), which keeps it in the back/forward cache.
	cc := "no-cache"
	if nav == "link" || bytes.Contains(buf.Bytes(), []byte(`type="password"`)) {
		cc = "no-store"
	}
	setUIHeaders(w, cc)
	// A page the browser may keep carries an ETag of its body, so revalidating an unchanged
	// page (an htmx poll above all: /ui/live, /ui/health) costs a 304 instead of the body. The
	// body, not the write generation alone, is hashed: it holds relative times ("5m ago") and
	// the progress, which change without a write.
	if cc == "no-cache" && status == http.StatusOK && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		sum := sha256.Sum256(buf.Bytes())
		tag := hex.EncodeToString(sum[:12])
		if len(buf.Bytes()) >= minGzip && acceptsGzip(r) {
			tag += "-gz" // writeHTML sends the gzip encoding: another representation
		}
		tag = `"` + tag + `"`
		w.Header().Set("ETag", tag)
		if etagMatch(r.Header.Get("If-None-Match"), tag) {
			w.Header().Add("Vary", "Accept-Encoding")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeHTML(w, r, status, buf.Bytes())
}

// etagMatch reports whether an If-None-Match header names tag (weak comparison, RFC 9110 §13.1.2).
func etagMatch(header, tag string) bool {
	for t := range strings.SplitSeq(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == tag || t == "*" {
			return true
		}
	}
	return false
}

// setUIHeaders sets the headers of every HTML response: cacheControl unless the handler set
// one already. The CSP allows nothing but our own scripts, styles and images: no web font.
func setUIHeaders(w http.ResponseWriter, cacheControl string) {
	h := w.Header()
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", cacheControl)
	}
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
		"connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
}

// uiFail renders an error as a page.
func (s *Server) uiFail(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := http.StatusInternalServerError, err.Error()
	var he *route.HTTPError
	switch {
	case errors.As(err, &he):
		status = he.Status
	case errors.Is(err, store.ErrNotFound):
		status, msg = http.StatusNotFound, "This page does not exist."
		if strings.HasPrefix(r.URL.Path, "/series/") {
			msg = "Series not found."
		}
	default:
		s.log.Error("ui request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	s.render(w, r, status, "error", http.StatusText(status), "", errorPage{Status: status, Message: msg})
}

// errorPage is the data of the error page. Back and BackLabel link to where the user came
// from; without them the page links to the dashboard.
type errorPage struct {
	Status          int
	Message         string
	Back, BackLabel string
}

var formErrsType = reflect.TypeFor[formErrs]()

// markRefused records on the audit writer of w that a form save was refused when the page data
// holds form errors (docs/UI.md, Form errors), so the audit log says "refused", not "ok".
func markRefused(w http.ResponseWriter, data any) {
	var aw *route.AuditWriter
	for rw := w; aw == nil; {
		switch x := rw.(type) {
		case *route.AuditWriter:
			aw = x
		case interface{ Unwrap() http.ResponseWriter }:
			rw = x.Unwrap()
		default:
			return
		}
	}
	if errs := findFormErrs(reflect.ValueOf(data), 8); len(errs) > 0 && errs[storedKey] == "" {
		reason := errs[""]
		if reason == "" {
			for _, k := range slices.Sorted(maps.Keys(errs)) {
				reason = k + ": " + errs[k]
				break
			}
		}
		aw.Refused = reason
	}
}

// findFormErrs looks for a non-empty formErrs in the exported fields, slice elements and map
// values of v, down to depth levels.
func findFormErrs(v reflect.Value, depth int) formErrs {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Type() == formErrsType {
		if e, ok := v.Interface().(formErrs); ok && len(e) > 0 {
			return e
		}
		return nil
	}
	if depth == 0 {
		return nil
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				if e := findFormErrs(v.Field(i), depth-1); e != nil {
					return e
				}
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if e := findFormErrs(v.Index(i), depth-1); e != nil {
				return e
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if e := findFormErrs(it.Value(), depth-1); e != nil {
				return e
			}
		}
	default:
	}
	return nil
}

// postedBack is the return address a form posted in its back field when it is a path on this
// server, else def (the handler's default page).
func postedBack(r *http.Request, def string) string {
	if b := r.PostFormValue("back"); localPath(b) {
		return b
	}
	return def
}

// redirect answers a form post with a 303 to target, carrying a message in the query.
func redirect(w http.ResponseWriter, r *http.Request, target, msg, errMsg string) {
	redirectTo(w, r, target, msg, errMsg, false)
}

// redirectAt is redirect for a message that belongs to a panel: the fragment of target is the
// id of the panel, and the message is shown inside it (at in the query) instead of at the top.
func redirectAt(w http.ResponseWriter, r *http.Request, target, msg, errMsg string) {
	redirectTo(w, r, target, msg, errMsg, true)
}

func redirectTo(w http.ResponseWriter, r *http.Request, target, msg, errMsg string, panel bool) {
	u, err := url.Parse(target)
	if err != nil {
		u = &url.URL{Path: "/"}
	}
	q := u.Query()
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	if panel && u.Fragment != "" {
		q.Set("at", u.Fragment)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther) //nolint:gosec // G710: target is a page the handler chose or a posted back field checked by localPath
}

// flashHTML is the alert of a message (and of an error) shown inside a panel.
func flashHTML(msg, errMsg, asset string) string {
	var b strings.Builder
	if msg != "" {
		b.WriteString(`<p class="alert ok" role="status">` + string(iconHTML("check", asset)) + template.HTMLEscapeString(msg) + `</p>`)
	}
	if errMsg != "" {
		b.WriteString(`<p class="alert bad" role="alert">` + string(iconHTML("x", asset)) + template.HTMLEscapeString(errMsg) + `</p>`)
	}
	return b.String()
}

// placeFlash puts alert as the first child of the section, div or details with the id at in
// the rendered page; false when the page renders no such panel. at is only compared with
// the ids in the page, never written out.
func placeFlash(page, at, alert string) (string, bool) {
	re, err := regexp.Compile(`<(section|div|details)\b[^>]*\sid="` + regexp.QuoteMeta(at) + `"[^>]*>`)
	if err != nil {
		return page, false
	}
	loc := re.FindStringSubmatchIndex(page)
	if loc == nil {
		return page, false
	}
	pos := loc[1]
	if page[loc[2]:loc[3]] == "details" { // after the summary, which has to stay the first child
		i := strings.Index(page[pos:], "</summary>")
		if i < 0 {
			return page, false
		}
		pos += i + len("</summary>")
	}
	return page[:pos] + alert + page[pos:], true
}

// registerUI adds the UI routes to mux.
func (s *Server) registerUI(mux *http.ServeMux) {
	masterOnce.Do(loadMasterPages)
	s.htmx = masterHTMX
	s.uiPatterns = nil
	h := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		s.uiPatterns = append(s.uiPatterns, pattern)
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.serveUI(w, r, pattern, fn)
		})
	}
	files, err := loadStatic()
	if err != nil {
		panic("web: reading the embedded static files: " + err.Error()) // embedded at build time
	}
	mux.HandleFunc("GET /static/", s.serveStatic(files))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/favicon.svg", http.StatusMovedPermanently)
	})

	h("GET /login", s.loginPage)
	h("POST /login", s.loginForm)
	h("GET /login/reset", s.resetPage)
	h("POST /login/reset/code", s.resetCodeForm)
	h("POST /login/reset", s.resetForm)
	h("POST /logout", s.logoutForm)

	h("GET /setup", s.setupPage)
	h("POST /setup/{step}", s.setupSave)
	h("POST /setup/{step}/card", s.setupCard)

	h("GET /{$}", s.dashboardPage)
	h("GET /ui/live", s.livePartial)
	h("GET /ui/health", s.healthPartial)

	h("GET /calendar", s.calendarPage)
	h("GET /season", s.seasonPage)
	h("GET /series", s.seriesListPage)
	h("GET /series/{id}", s.seriesPage)
	h("POST /series/{id}/monitor", s.formMonitor)
	h("POST /series/{id}/complete", s.formComplete)
	h("POST /series/{id}/complete/dismiss", s.formCompleteDismiss)
	h("POST /series/{id}/follow", s.formFollow)
	h("POST /series/{id}/list", s.formListEntry)
	h("POST /series/{id}/unfollow", s.formUnfollow)
	h("POST /follow", s.formFollow)
	h("POST "+connectionsPath+"/follow-target", s.formFollowTarget)
	h("POST /series/{id}/ids/detach", s.formDetachID)
	h("POST /conflicts/{id}/merge", s.formMergeConflict)
	h("POST /conflicts/{id}/dismiss", s.formDismissConflict)
	h("POST /series/{id}/redownload", s.formRedownload)
	h("POST /series/{id}/fetch-missing", s.formFetchMissing)
	h("POST /series/{id}/ignore", s.formIgnoreSeries)
	h("POST /ignore", s.formIgnoreBulk)
	h("POST /series/{id}/confirm-removal", s.formConfirmRemoval)
	h("POST /series/{id}/group-lock", s.formGroupLock)
	h("POST /series/{id}/group-unlock", s.formGroupUnlock)
	h("POST /series/{id}/show-mapping", s.formShowMapping)
	h("POST /series/{id}/show-mapping/reset", s.formShowMappingReset)
	h("POST /series/{id}/aliases", s.formAddAlias)
	h("POST /series/{id}/aliases/delete", s.formDeleteAlias)
	h("GET /series/{id}/search", s.searchPage)
	h("POST /series/{id}/search", s.formSearch)
	h("POST /series/{id}/grab", s.formGrab)
	h("POST /series/{id}/retry", s.formRetry)
	h("POST /series/{id}/search/pin", s.formSearchPin)
	h("POST /series/{id}/pins", s.formAddPin)
	h("POST /series/{id}/pins/delete", s.formDeletePin)
	h("POST /series/{id}/blocked/delete", s.formUnblock)
	h("POST /series/{id}/blocked/clear", s.formClearBlocked)
	h("POST /series/{id}/folder", s.formFolder)
	h("POST /series/{id}/scan", s.formScanSeries)
	h("GET /series/{id}/fix", s.fixPage)
	h("POST /series/{id}/fix", s.formFix)
	h("POST /series/{id}/gates", s.formSeriesGates)

	h("GET /covers/{id}", s.coverPage)
	h("GET /covers/anilist/{id}", s.anilistCoverPage)

	h("GET /folders", s.foldersPage)
	h("POST /folders/map", s.formMapFolder)
	h("POST /folders/add-library", s.formAddLibraryFolder)
	h("POST /folders/ignore", s.formIgnoreFolder)
	h("POST /folders/unignore", s.formUnignoreFolder)
	h("POST /folders/scan", s.formScanLibrary)
	h("POST /folders/files", s.formFileChoices)
	h("GET /releases/pin", s.pinReleasePage)
	h("POST /releases/pin", s.formPinRelease)

	h("GET /approvals", s.approvalsPage)
	h("POST /approvals/approve-all", s.formApproveAll)
	h("POST /approvals/reject-all", s.formRejectAll)
	h("POST /approvals/{id}/approve", s.formApprove)
	h("POST /approvals/{id}/reject", s.formReject)
	h("GET "+approval.LinkPath+"{token}", s.linkPage)
	h("POST "+approval.LinkPath+"{token}", s.linkDecide)

	h("GET /torrents", s.torrentsPage)
	h("GET "+downloadListPath, s.downloadListPage)
	h("POST "+downloadListPath+"/{id}/remove", s.formRemoveDownload)
	h("GET /runs", s.runsPage)
	h("GET /runs/{id}", s.runPage)
	h("GET /decisions", s.decisionsPage)

	h("GET /plan", s.planPage)
	h("GET /plan/panel", s.planPanel)
	h("POST /plan/preview", s.planPreview)
	h("POST /plan/run", s.planRun)
	h("GET /doctor", s.doctorPage)

	if s.o.Dev {
		h("GET /styleguide", s.styleguidePage)
		h("GET /styleguide/routes", s.styleguideRoutes)
	}
	h("GET /diagnostics", s.diagnosticsHub)
	h("GET /diagnostics/activity", s.activityPage)
	h("GET /diagnostics/unidentified", s.unidentifiedPage)
	h("GET /diagnostics/conflicts", s.conflictsPage)
	h("POST /settings/import/dismiss", s.formImportDismiss)
	h("POST /settings/tokens", s.formTokens)
	h("POST /settings/tokens/revoke", s.formTokenRevoke)
	h("GET "+systemPath, s.systemPage)
	h("GET "+overviewPath, s.connectionsPage)
	h("GET "+clientPath, s.clientPage)
	h("GET "+listsPath, s.listsPage)
	h("POST "+listsPath, s.formLists)
	h("POST "+listsPath+"/sync", s.formListsSync)
	h("GET "+sourcesPagePath, s.sourcesPage)
	h("GET "+libraryPath, s.libraryPage)
	h("POST "+libraryPath, s.formLibrary)
	h("GET "+notificationsPath, s.notificationsPage)
	h("POST "+connectionsPath+"/test/{group}", s.formConnectionTest)
	h("POST /settings", s.formSettings)
	h("POST /settings/reset", s.formSettingsReset)
	h("POST /settings/upgrades", s.formUpgrades)
	h("POST /settings/organise", s.formOrganise)
	h("POST /settings/backup", s.formBackup)
	h("POST /settings/backup/now", s.formBackupNow)
	h("POST /settings/password", s.formPassword)
	h("POST /settings/auth", s.formAuth)
	h("POST /settings/login", s.formLoginOn)
	h("POST /settings/agent", s.formAgent)
	h("POST "+connectionsPath+"/notify-events", s.formNotifyEvents)
	h("GET /settings/downloads", s.downloadsPage)
	h("POST /settings/downloads", s.formDownloads)
	h("POST /settings/downloads/expire", s.formDownloadsExpire)
	h("POST /settings/downloads/timing", s.formDownloadsTiming)
	h("GET /settings/gates", s.gatesPage)
	h("POST /settings/gates", s.formGates)
	h("POST /settings/gates/reset", s.formGatesReset)
	h("POST /settings/mode", s.formMode)
	h("POST /settings/credentials/connection", s.formConnection)
	h("POST /settings/connections/qbittorrent", s.formQBitCard)
	h("POST /settings/connections/jellyfin", s.formJellyfinCard)
	h("POST "+builtinPath, s.formBuiltinCard)
	h("POST "+clientSwitchPath, s.formClientSwitch)
	h("POST /settings/connections/jellyfin/remove", s.formJellyfinRemove)
	h("POST "+integrationsPath, s.formIntegrationAdd)
	h("POST "+integrationsPath+"/{group}", s.formIntegrationEdit)
	h("POST "+integrationsPath+"/{group}/remove", s.formIntegrationRemove)
	h("POST "+sourcesPath+"nyaa", s.formSourcesNyaa)
	h("POST "+sourcesPath+"subsplease", s.formSourcesSubsPlease)
	h("POST "+sourcesPath+"animetosho", s.formSourcesAnimeTosho)
	h("POST "+sourcesPath+"torznab", s.formSourcesTorznab)
	h("POST /settings/folders", s.formFolders)
	h("POST /settings/credentials/{key}", s.formCredential)
	h("POST /settings/credentials/{key}/clear", s.formCredentialClear)
	h("POST /settings/credentials/{key}/oauth/start", s.formOAuthStart)
	h("POST /settings/credentials/{key}/oauth/paste", s.formOAuthPaste)
	h("POST /settings/credentials/{key}/oauth/password", s.formOAuthPassword)
	h("POST /settings/credentials/{key}/oauth/refresh", s.formOAuthRefresh)
	h("GET "+oauthCallbackPath, s.oauthCallback)
	h("POST /settings/base-url", s.formBaseURL)
	h("POST /settings/anilist", s.formAniListSave)
	h("POST /settings/anilist/disconnect", s.formAniListDisconnect)
	h("POST /settings/anilist/connect", s.formAniListConnect)
	h("GET "+anilist.CallbackPath, s.anilistCallback)

	h("GET /settings/quality", s.qualityPage)
	h("POST /settings/quality/preset", s.formQualityPreset)
	h("POST /settings/quality/language", s.formQualityLanguage)

	h("GET /rules", s.rulesPage)
	h("GET /rules/new", s.ruleNewPage)
	h("POST /rules", s.formRuleCreate)
	h("GET /rules/{id}", s.ruleEditPage)
	h("POST /rules/{id}", s.formRuleUpdate)
	h("POST /rules/{id}/enable", s.formRuleEnable)
	h("POST /rules/{id}/move", s.formRuleMove)
	h("POST /rules/{id}/delete", s.formRuleDelete)

	h("GET /groups", s.groupsPage)
	// The simple list on Settings > Quality posts to these four (with its own back address),
	// so they stay in the default tier.
	h("POST /groups/add", s.formGroupAdd)
	h("POST /groups/remove", s.formGroupRemove)
	h("POST /groups/move", s.formGroupMove)
	h("POST /groups/order", s.formGroupOrder)
	h("POST /groups/clear", s.formGroupClear)
}

// --- login ---

type loginData struct {
	Mode string
	// Next is the page the login returns to (a local path, "" for the dashboard).
	Next string
	Errs formErrs
}

// loginNext is the local path p, else "".
func loginNext(p string) string {
	if localPath(p) {
		return p
	}
	return ""
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) error {
	if s.auth.Mode() != config.AuthPassword {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return nil
	}
	if s.needsPassword(r.Context()) { // the first password is set in the wizard
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return nil
	}
	s.render(w, r, http.StatusOK, "login", "Log in", "login", loginData{Mode: s.auth.Mode(), Next: loginNext(r.URL.Query().Get("next"))})
	return nil
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) error {
	if s.needsPassword(r.Context()) {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return nil
	}
	if _, _, err := s.startSession(w, r); err != nil {
		status, msg := http.StatusInternalServerError, "login failed"
		var he *route.HTTPError
		if errors.As(err, &he) {
			status, msg = he.Status, he.Msg
		} else {
			s.log.Error("login failed", "err", err)
		}
		d := loginData{Mode: s.auth.Mode(), Next: loginNext(r.PostFormValue("next"))}
		if status == http.StatusUnauthorized { // the wrong password belongs to its field
			d.Errs = formErrs{"password": "Wrong password."}
			s.render(w, r, status, "login", "Log in", "login", d)
			return nil
		}
		r2 := r.Clone(r.Context())
		q := r2.URL.Query()
		q.Set("err", msg)
		r2.URL.RawQuery = q.Encode()
		s.render(w, r2, status, "login", "Log in", "login", d)
		return nil
	}
	next := loginNext(r.PostFormValue("next"))
	if next == "" {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // G710: next is checked by localPath
	return nil
}

func (s *Server) logoutForm(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := s.o.Store.DeleteSession(r.Context(), HashToken(c.Value)); err != nil {
			return err
		}
	}
	http.SetCookie(w, s.sessionCookie(r, "", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
	return nil
}

// siteNames are the proper names of the external ID namespaces the mapping knows.
var siteNames = map[string]string{"anilist": "AniList", "mal": "MyAnimeList", "kitsu": "Kitsu", "anidb": "AniDB"}
