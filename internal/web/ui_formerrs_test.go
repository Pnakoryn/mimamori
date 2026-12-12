// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"io/fs"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/gates"
)

// wantFieldError checks that body shows an error next to field: an element with id
// "err-<field>" that has text, which the field's aria-describedby names.
func wantFieldError(t *testing.T, body, field string) {
	t.Helper()
	id := "err-" + field
	m := regexp.MustCompile(`id="` + regexp.QuoteMeta(id) + `">([^<]+)<`).FindStringSubmatch(body)
	if m == nil || strings.TrimSpace(m[1]) == "" {
		t.Errorf("%s: no error text in an element with id %q", field, id)
	}
	if !strings.Contains(body, `aria-describedby="`+id+`"`) || !strings.Contains(body, `aria-invalid="true"`) {
		t.Errorf("%s: no aria-describedby/aria-invalid for %q", field, id)
	}
	// A page may hold several inputs of that name (one per card): one of them names the error.
	named := regexp.MustCompile(`<(?:input|select|textarea)[^>]*name="`+regexp.QuoteMeta(field)+`"[^>]*>`).FindAllString(body, -1)
	if len(named) > 0 && !slices.ContainsFunc(named, func(in string) bool {
		return strings.Contains(in, `type="radio"`) || strings.Contains(in, `aria-describedby="`+id+`"`)
	}) {
		t.Errorf("%s: no input names its error: %s", field, named[0])
	}
}

func wantEchoed(t *testing.T, body string, values ...string) {
	t.Helper()
	for _, v := range values {
		if !strings.Contains(body, v) {
			t.Errorf("the form does not show %q again", v)
		}
	}
}

func TestGatesFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := gatesForm(e.cfg.Gates)
	f.Set("air_date.days", "17")
	f.Set("look_ahead.enabled", "1")
	// The daily limit is edited on What to download and the gates page does not send it,
	// so the bad value goes into the per-run cap.
	f.Set("run_caps.per_run", "many")
	body := e.page("POST", "/settings/gates", f, 200).Body.String()
	wantFieldError(t, body, "run_caps.per_run")
	wantEchoed(t, body, `value="17"`, `value="many"`, `name="look_ahead.enabled" value="1" checked`)
	// A number the gates package refuses.
	f.Set("run_caps.per_run", "9")
	f.Set("look_ahead.max", "0")
	body = e.page("POST", "/settings/gates", f, 200).Body.String()
	wantFieldError(t, body, "look_ahead.max")
	wantEchoed(t, body, `value="17"`, `value="9"`)
}

// A refused save marks every wrong field at once and keeps showing the stored values as the
// ones in force.
func TestGatesRefusedSaveShowsWhatIsInForce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	stored := e.cfg.Gates.AirDate.Days
	f := gatesForm(e.cfg.Gates)
	f.Set("air_date.enabled", "1")
	f.Set("air_date.days", "-3")
	f.Set("look_ahead.max", "x")
	body := e.page("POST", "/settings/gates", f, 200).Body.String()
	wantFieldError(t, body, "air_date.days")
	wantFieldError(t, body, "look_ahead.max")
	for _, field := range []string{"air_date.days", "look_ahead.max"} {
		in := regexp.MustCompile(`<input[^>]*name="` + regexp.QuoteMeta(field) + `"[^>]*>`).FindString(body)
		if !strings.Contains(in, `aria-invalid="true"`) {
			t.Errorf("%s is not marked: %s", field, in)
		}
	}
	_, main, _ := strings.Cut(body, "<main")
	outside := regexp.MustCompile(`<input[^>]*>`).ReplaceAllString(main, "")
	if strings.Contains(outside, "-3") {
		t.Error("the page presents the refused -3 outside of the form fields")
	}
	if !strings.Contains(outside, strconv.Itoa(stored)+" days") {
		t.Errorf("the state does not show the stored %d days", stored)
	}
	got := e.page("GET", "/settings/gates", nil, 200).Body.String()
	wantEchoed(t, got, `name="air_date.days" value="`+strconv.Itoa(stored)+`"`,
		`name="look_ahead.max" value="`+strconv.Itoa(e.cfg.Gates.LookAhead.Max)+`"`)
}

func TestAdvancedFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v := validSettings()
	v.Set("track", "banana")
	v.Set("backfill", "9h")
	body := e.page("POST", "/settings", v, 200).Body.String()
	wantFieldError(t, body, "track")
	wantEchoed(t, body, `value="banana"`, `value="9h"`, `value="2h"`, `value="20m"`)
	// The stall timeout's form is on What to download.
	body = e.page("POST", "/settings/downloads/timing", url.Values{"wanted_grace": {"12h"}, "stall_timeout": {"0s"}, "expire": {"7d"}}, 200).Body.String()
	wantFieldError(t, body, "stall_timeout")
	wantEchoed(t, body, `value="0s"`, `value="12h"`)
}

func TestRuleFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, tc := range map[string]struct {
		form  url.Values
		field string
	}{
		"name":   {ruleForm(" ", "discard", [3]string{"release.title", "contains", "x"}), "name"},
		"action": {ruleForm("x", "destroy", [3]string{"release.title", "contains", "x"}), "action"},
		"scope": {func() url.Values {
			v := ruleForm("x", "discard", [3]string{"release.title", "contains", "x"})
			v.Set("scope", "frieren")
			return v
		}(), "scope"},
		"conditions": {ruleForm("x", "discard", [3]string{"release.title", "regex", "("}), "conditions"},
	} {
		body := e.page("POST", "/rules", tc.form, 200).Body.String()
		wantFieldError(t, body, tc.field)
		for _, v := range []string{tc.form.Get("cond_value")} {
			wantEchoed(t, body, `value="`+v+`"`)
		}
		if n := tc.form.Get("name"); strings.TrimSpace(n) != "" {
			wantEchoed(t, body, `value="`+n+`"`)
		}
		if tc.field != "scope" {
			wantEchoed(t, body, `value="`+tc.form.Get("scope")+`"`)
		}
	}
	// A second error does not hide the first.
	v := ruleForm("", "discard", [3]string{"release.title", "contains", "x"})
	v["scope"] = []string{"frieren", "130003"}
	body := e.page("POST", "/rules", v, 200).Body.String()
	wantFieldError(t, body, "name")
	wantFieldError(t, body, "scope")
	// The scope is a series picker: the valid choice (Bocchi) stays selected.
	wantEchoed(t, body, `value="130003" selected`)
}

func TestDownloadsFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/settings/downloads", url.Values{"preset": {gates.DownloadNewOnly}, "per_day": {"many"}}, 200).Body.String()
	wantFieldError(t, body, "per_day")
	// Attributes stay apart: `required` and `aria-invalid` must not merge into one name.
	if !strings.Contains(body, ` required aria-invalid="true"`) || strings.Contains(body, "requiredaria") {
		t.Error("required and aria-invalid are not separate attributes")
	}
	wantEchoed(t, body, `value="many"`, `value="`+gates.DownloadNewOnly+`" checked`)
	body = e.page("POST", "/settings/downloads", url.Values{"preset": {"bogus"}, "per_day": {"7"}}, 200).Body.String()
	wantFieldError(t, body, "preset")
	wantEchoed(t, body, `value="7"`)
}

func TestFormScriptsAreLoaded(t *testing.T) {
	t.Parallel()
	base, err := fs.ReadFile(uiFS, "ui/templates/_base.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "/static/submit.js") {
		t.Error("_base.html does not load submit.js")
	}
	files, err := fs.Glob(uiFS, "ui/templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		b, _ := fs.ReadFile(uiFS, f)
		if !strings.Contains(string(b), `template "settingsnav"`) && !strings.HasSuffix(f, "/rule_edit.html") {
			continue
		}
		n++
		if !strings.Contains(string(b), "/static/unsaved.js") {
			t.Errorf("%s does not load unsaved.js", f)
		}
	}
	if n < 8 {
		t.Errorf("found only %d Settings templates", n)
	}
}

// TestSubmitScriptBusyText: a working button says what it does. submit.js builds the busy
// text from the button's label and maps "Save" and "Save …" to "Saving…"; "Saving…" is
// not the default for every button.
func TestSubmitScriptBusyText(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(uiFS, "ui/static/submit.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	if strings.Contains(js, `|| "Saving…"`) {
		t.Error(`submit.js still falls back to "Saving…" for every button`)
	}
	for _, want := range []string{`busyText(`, `label + "…"`, `label === "Save" || label.indexOf("Save ") === 0`} {
		if !strings.Contains(js, want) {
			t.Errorf("submit.js lacks %q", want)
		}
	}
}

// TestSaveButtonsBusyText: the script's rule covers every Save button of the UI pages, so no
// template sets data-busy="Saving…"; a button with another label never says "Saving…".
func TestSaveButtonsBusyText(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.Handler()
	btnRe := regexp.MustCompile(`(?s)<button\b([^>]*)>(.*?)</button>`)
	check := func(where, body string) {
		for _, m := range btnRe.FindAllStringSubmatch(body, -1) {
			label := strings.TrimSpace(stripTag.ReplaceAllString(m[2], ""))
			if strings.Contains(m[1], `data-busy="Saving…"`) && label != "Save" && !strings.HasPrefix(label, "Save ") {
				t.Errorf("%s: button %q says \"Saving…\" while it works", where, label)
			}
		}
	}
	pages := 0
	for _, p := range e.srv.uiPatterns {
		method, path, _ := strings.Cut(p, " ")
		if method != "GET" || strings.Contains(path, "{") && !strings.Contains(path, "{id}") {
			continue
		}
		path = strings.ReplaceAll(path, "{id}", "130003")
		rec := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", path, nil))
		if rec.Code != 200 {
			continue
		}
		pages++
		check(path, rec.Body.String())
	}
	if pages < 10 {
		t.Errorf("rendered only %d pages", pages)
	}
	files, err := fs.Glob(uiFS, "ui/templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, _ := fs.ReadFile(uiFS, f)
		check(f, string(b))
	}
}

// wantNoSettingKeys checks that the page shows no setting key as the start of an error.
func wantNoSettingKeys(t *testing.T, body string) {
	t.Helper()
	for _, k := range []string{"base_url:", "qbittorrent_url:", "url:", "upgrades.", "organise.", "backup.", "anilist.client", "anilist.token", "qbittorrent.url", "qbittorrent.password"} {
		if strings.Contains(body, k) {
			t.Errorf("the page shows the setting key %q", k)
		}
	}
}

// wantFormAlert checks that body has the form-level error text in an element with role="alert".
func wantFormAlert(t *testing.T, body, text string) {
	t.Helper()
	if !regexp.MustCompile(`role="alert">[^<]*(?:<[^>]*>)*[^<]*` + regexp.QuoteMeta(text)).MatchString(body) {
		t.Errorf("no role=alert element holds %q", text)
	}
}

func wantNoAPIWords(t *testing.T, body string) {
	t.Helper()
	for _, w := range []string{"episodes:", "folder_path", "series_ids"} {
		if strings.Contains(body, w) {
			t.Errorf("the page shows %q", w)
		}
	}
}

func TestBaseURLFormFieldError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/settings/base-url", url.Values{"base_url": {"10.0.0.5"}, "return": {systemPath}}, 200).Body.String()
	wantFieldError(t, body, "base_url")
	wantEchoed(t, body, `value="10.0.0.5"`)
	wantNoSettingKeys(t, body)
	if loc := e.post("/settings/base-url", url.Values{"base_url": {"http://10.0.0.5:8085"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("valid address: redirect %q", loc)
	}
	if got := e.srv.effective(t.Context()).BaseURL; got != "http://10.0.0.5:8085" {
		t.Errorf("base_url %q", got)
	}
}

func TestAniListCardFormFieldError(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	const leak = "leaked-token-value"
	body := e.page("POST", "/settings/anilist", url.Values{"anilist_client_id": {"4711"}, "anilist_client_secret": {"leaked-secret"}, "anilist_token": {leak}}, 200).Body.String()
	wantFieldError(t, body, "anilist_token")
	wantEchoed(t, body, `value="4711"`)
	wantNoSettingKeys(t, body)
	if strings.Contains(body, leak) || strings.Contains(body, "leaked-secret") {
		t.Error("a secret was written back into the page")
	}
	if got := e.srv.effective(t.Context()).AniList.ClientID; got == "4711" {
		t.Error("the client id was stored although the token was refused")
	}
	// A client id and nothing else is saved and redirects.
	if loc := e.post("/settings/anilist", url.Values{"anilist_client_id": {"4711"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("valid save: redirect %q", loc)
	}
	if got := e.srv.effective(t.Context()).AniList.ClientID; got != "4711" {
		t.Errorf("client id %q", got)
	}
}

func TestMediaFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bad := customLanguage()
	bad.Set("dub", "avoid")
	bad.Set("codecs", "divx")
	bad.Set("bit_depths", "ten")
	bad.Set("sources", "vhs")
	body := e.page("POST", "/settings/quality/language", bad, 200).Body.String()
	for _, f := range []string{"codecs", "bit_depths", "sources"} {
		wantFieldError(t, body, f)
	}
	wantEchoed(t, body, `value="divx"`, `value="ten"`, `value="vhs"`, `<option value="avoid" selected>`)
	if mc, _ := e.srv.mediaConfig(t.Context()); !mc.Global.IsZero() {
		t.Errorf("stored despite the errors: %+v", mc.Global)
	}
	good := customLanguage()
	good.Set("codecs", "hevc")
	if loc := e.post("/settings/quality/language", good); !strings.Contains(loc, "msg=") {
		t.Errorf("valid save: redirect %q", loc)
	}
	if mc, _ := e.srv.mediaConfig(t.Context()); len(mc.Global.Codecs) != 1 || mc.Global.Codecs[0] != "hevc" {
		t.Errorf("stored %+v", mc.Global)
	}
}

func TestQBitCardFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := qbitCardForm()
	f.Set("qbittorrent_url", "not a url")
	f.Set("qbittorrent_password", "leaked-password")
	f.Set("path_remote", "") // the first row has one side only
	body := e.page("POST", "/settings/connections/qbittorrent", f, 200).Body.String()
	wantFieldError(t, body, "qbittorrent_url")
	wantFieldError(t, body, "path_map")
	wantEchoed(t, body, `value="not a url"`, `value="admin"`, `value="shows"`, `value="/data/anime"`)
	wantNoSettingKeys(t, body)
	if strings.Contains(body, "leaked-password") {
		t.Error("the password was written back into the page")
	}
	if pwStored(e) != "" {
		t.Error("password stored despite the errors")
	}
	if loc := e.post("/settings/connections/qbittorrent", qbitCardForm()); !strings.HasPrefix(loc, clientPath+"?") || pwStored(e) != "hunter2" {
		t.Error("a valid save was refused or did not store")
	}
}

func TestTorznabFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const leak = "leaked-api-key"
	before := len(e.srv.effective(t.Context()).Sources) // the implicit SubsPlease entry
	body := e.page("POST", torznabPath, url.Values{"name": {"idx"}, "url": {"not a url"}, "categories": {"anime"}, "api_key": {leak}}, 200).Body.String()
	wantFieldError(t, body, "url")
	wantEchoed(t, body, `value="idx"`, `value="not a url"`, `value="anime"`)
	wantNoSettingKeys(t, body)
	if strings.Contains(body, leak) {
		t.Error("the API key was written back into the page")
	}
	body = e.page("POST", torznabPath, url.Values{"name": {"idx"}, "url": {"http://10.0.0.5:9696/1/api"}, "categories": {"anime"}}, 200).Body.String()
	wantFieldError(t, body, "categories")
	if len(e.srv.effective(t.Context()).Sources) != before {
		t.Error("stored despite the errors")
	}
	e.page("POST", torznabPath, url.Values{"name": {"idx"}, "url": {"http://10.0.0.5:9696/1/api"}}, 200)
	if n := len(e.srv.effective(t.Context()).Sources); n != before+2 { // the implicit SubsPlease entry joins
		t.Errorf("a valid add was not stored: %d sources", n)
	}
	// The same name again is refused at the name field of the add form.
	body = e.page("POST", torznabPath, url.Values{"name": {"idx"}, "url": {"http://10.0.0.5:9696/1/api"}}, 200).Body.String()
	wantFieldError(t, body, "name")
}

// A refused edit of one of two instances marks the field in that instance's own form.
func TestTorznabFieldErrorIsInTheEditedForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, n := range []string{"alpha", "beta"} {
		e.page("POST", torznabPath, url.Values{"name": {n}, "url": {"http://10.0.0.5:9696/" + n + "/api"}}, 200)
	}
	body := e.page("POST", torznabPath, url.Values{"orig": {"beta"}, "url": {"not a url"}}, 200).Body.String()
	forms := strings.Split(body, "<form")
	n := 0
	for _, f := range forms {
		form, _, _ := strings.Cut(f, "</form>")
		marked := strings.Contains(form, `aria-invalid="true"`)
		switch {
		case strings.Contains(form, `name="orig" value="beta"`) && strings.Contains(form, `name="url"`):
			n++
			if !marked {
				t.Error("the edited instance's form has no marked field")
			}
		case marked && strings.Contains(form, `name="orig" value="alpha"`):
			t.Error("the other instance's form is marked")
		}
	}
	if n != 1 {
		t.Errorf("found %d edit forms of beta", n)
	}
}

// An instance that is gone has no form to mark: the refusal stays visible as an alert.
func TestTorznabRefusalWithoutFormStaysVisible(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", torznabPath, url.Values{"orig": {"ghost"}, "url": {"http://10.0.0.5:9696/api"}}, 400).Body.String()
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "ghost") {
		t.Errorf("no alert for an unknown instance:\n%s", body)
	}
}

func TestAdvancedCardsFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Two wrong fields of one card are both marked, the other cards show nothing.
	body := e.page("POST", "/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"banana"}, "cutoff_group_rank": {"x"}}, 200).Body.String()
	wantFieldError(t, body, "cutoff_resolution")
	wantFieldError(t, body, "cutoff_group_rank")
	wantEchoed(t, body, `value="banana"`, `value="x"`)
	wantNoSettingKeys(t, body)
	if n := strings.Count(body, `aria-invalid="true"`); n != 2 {
		t.Errorf("%d fields marked, want 2", n)
	}

	body = e.page("POST", "/settings/organise", url.Values{"mode": {"sideways"}, "template": {"a/b"}}, 200).Body.String()
	wantFieldError(t, body, "mode")
	wantFieldError(t, body, "template")
	wantEchoed(t, body, `value="a/b"`)
	wantNoSettingKeys(t, body)
	// The template's own reason is shown, not one piece of advice for every mistake.
	for tmpl, reason := range map[string]string{
		"{title}.{ext}":         "needs {episode}",
		"{title} {foo}.{ext}":   "unknown placeholder {foo}",
		"{title} {episode}.{ex": "unclosed { in the template.",
	} {
		body = e.page("POST", "/settings/organise", url.Values{"mode": {"copy"}, "template": {tmpl}}, 200).Body.String()
		wantFieldError(t, body, "template")
		if !strings.Contains(body, reason) {
			t.Errorf("template %q: the message lacks %q", tmpl, reason)
		}
		if strings.Contains(body, "template &#34;") {
			t.Errorf("template %q: the message quotes the template", tmpl)
		}
	}

	body = e.page("POST", "/settings/backup", url.Values{"enabled": {"1"}, "interval": {"soon"}, "keep": {"0"}, "dir": {"backups"}}, 200).Body.String()
	for _, f := range []string{"interval", "keep", "dir"} {
		wantFieldError(t, body, f)
	}
	wantEchoed(t, body, `value="soon"`, `value="0"`, `value="backups"`, `name="enabled" value="1" checked`)
	wantNoSettingKeys(t, body)

	for path, form := range map[string]url.Values{
		"/settings/upgrades": {"cutoff_resolution": {"720p"}, "cutoff_group_rank": {"2"}},
		"/settings/organise": {"mode": {"copy"}, "template": {"{title} - S{season:02}E{episode:02}.{ext}"}},
		"/settings/backup":   {"interval": {"12h"}, "keep": {"3"}, "dir": {"/srv/bk"}},
	} {
		e.post(path, form)
	}
	eff := e.srv.effective(t.Context())
	if eff.Upgrades.CutoffResolution != "720p" || eff.Organise.Mode != "copy" || eff.Backup.Dir != "/srv/bk" {
		t.Errorf("valid saves not stored: %+v %+v %+v", eff.Upgrades, eff.Organise, eff.Backup)
	}
}

func TestSeriesIgnoreFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"abc"}, "reason": {"filler"}, "scope": {"all"}}, 200).Body.String()
	wantFieldError(t, body, "episodes")
	wantEchoed(t, body, `value="abc"`, `value="filler"`, `name="scope" value="all" checked`, "Write episode numbers or ranges, for example 3 or 5-8.", `<details id="ignore" open>`)
	wantNoAPIWords(t, body)
}

func TestSeriesShowMappingFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/series/130003/show-mapping", url.Values{"title": {"Bocchi Two"}, "season": {"xx"}, "offset": {"3"}}, 200).Body.String()
	wantFieldError(t, body, "season")
	wantEchoed(t, body, `value="Bocchi Two"`, `value="xx"`, `value="3"`, "The season is a number; leave it empty for a movie.")
	wantNoAPIWords(t, body)
	// A valid save still redirects and stores.
	e.page("POST", "/series/130003/show-mapping", url.Values{"title": {"Bocchi Two"}, "season": {"2"}}, 303)
}

func TestFixFolderFormFieldErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.LibraryRoot = t.TempDir()
	body := e.page("POST", "/series/130003/fix", url.Values{"problem": {"folder"}, "action": {"map"}, "custom": {"../outside"}}, 200).Body.String()
	wantFieldError(t, body, "custom")
	wantEchoed(t, body, `value="../outside"`, "The folder must be inside the library folder.")
	wantFormAlert(t, body, "Not saved")
	wantNoAPIWords(t, body)
}

func TestBulkIgnoreFormErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	list := "/series?status=all&view=table"
	body := e.page("POST", "/ignore", url.Values{"action": {"skip"}, "back": {list}, "reason": {"not now"}}, 200).Body.String()
	wantFormAlert(t, body, "Tick at least one series.")
	wantEchoed(t, body, `value="not now"`, `name="back" value="/series?status=all&amp;view=table"`)
	// The alert is inside the bulk form.
	_, form, _ := strings.Cut(body, `id="bulk"`)
	if form, _, ok := strings.Cut(form, "</form>"); !ok || !strings.Contains(form, `role="alert"`) {
		t.Error("the error is not inside the bulk form")
	}
	wantNoAPIWords(t, body)
}
