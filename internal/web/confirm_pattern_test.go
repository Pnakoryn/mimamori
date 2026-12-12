// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// button is one <button> of a rendered page: its label, whether it has class danger, and
// the class of the innermost <details> around it ("" outside one, "-" for a plain one).
type button struct {
	text      string
	danger    bool
	inDetails bool
	details   string
}

var (
	tagRe    = regexp.MustCompile(`(?s)<(/?)(details|button)\b([^>]*)>`)
	classRe  = regexp.MustCompile(`class="([^"]*)"`)
	stripTag = regexp.MustCompile(`(?s)<[^>]*>`)
)

func buttonsOf(body string) []button {
	var out []button
	var open []string // classes of the enclosing <details>, innermost last
	for _, m := range tagRe.FindAllStringSubmatchIndex(body, -1) {
		closing, name, attrs := body[m[2]:m[3]] == "/", body[m[4]:m[5]], body[m[6]:m[7]]
		classes := []string(nil)
		if c := classRe.FindStringSubmatch(attrs); c != nil {
			classes = strings.Fields(c[1])
		}
		switch {
		case name == "details" && closing:
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		case name == "details":
			kind := "-"
			for _, k := range []string{"danger", "confirm"} {
				if slices.Contains(classes, k) {
					kind = k
				}
			}
			open = append(open, kind)
		case name == "button" && !closing:
			end := strings.Index(body[m[1]:], "</button>")
			if end < 0 {
				continue
			}
			b := button{text: strings.TrimSpace(stripTag.ReplaceAllString(body[m[1]:m[1]+end], "")), inDetails: len(open) > 0,
				danger: slices.Contains(classes, "danger")}
			if len(open) > 0 {
				b.details = open[len(open)-1]
			}
			out = append(out, b)
		}
	}
	return out
}

// findButton is the first button of bs whose text starts with prefix, or nil.
func findButton(bs []button, prefix string) *button {
	for i := range bs {
		if strings.HasPrefix(bs[i].text, prefix) {
			return &bs[i]
		}
	}
	return nil
}

// wantConfirmed asserts the page has a button whose text starts with prefix, that it is a
// danger button inside a <details class="danger">, and that its text is not a bare verb.
func wantConfirmed(t *testing.T, page, body string, prefixes ...string) {
	t.Helper()
	bs := buttonsOf(body)
	for _, p := range prefixes {
		got := findButton(bs, p)
		switch {
		case got == nil:
			t.Errorf("%s: no button %q", page, p)
		case !got.inDetails:
			t.Errorf("%s: button %q is not inside a <details>", page, got.text)
		case !got.danger:
			t.Errorf("%s: button %q lacks class danger", page, got.text)
		case slices.Contains([]string{"Remove", "Reset", "Submit"}, got.text):
			t.Errorf("%s: button text %q is a bare verb", page, got.text)
		}
	}
}

// wantNeutral asserts the page has a button whose text starts with prefix, inside a
// <details class="confirm"> and without class danger: it adds or previews, it removes nothing.
func wantNeutral(t *testing.T, page, body string, prefixes ...string) {
	t.Helper()
	bs := buttonsOf(body)
	for _, p := range prefixes {
		got := findButton(bs, p)
		switch {
		case got == nil:
			t.Errorf("%s: no button %q", page, p)
		case got.details != "confirm":
			t.Errorf("%s: button %q is not inside a <details class=\"confirm\"> (%q)", page, got.text, got.details)
		case got.danger:
			t.Errorf("%s: button %q is red but removes nothing", page, got.text)
		}
	}
}

func TestConfirmPatternSeriesListApprovalsGates(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series", nil, 200).Body.String()
	wantNeutral(t, "series list", body, "Skip specials of 0 series", "Block specials of 0 series", "Download specials of 0 series again")

	if err := e.st.UpsertSeries(context.Background(), store.Series{ID: 900001, TitleRomaji: "Bocchi OVA", Format: "OVA",
		ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series", nil, 200).Body.String()
	wantNeutral(t, "series list", body, "Skip specials of 1 series", "Block specials of 1 series", "Download specials of 1 series again")

	e.approveMode()
	e.queue(3)
	body = e.page("GET", "/approvals", nil, 200).Body.String()
	wantConfirmed(t, "approvals", body, "Reject 3 queued picks")

	c := e.cfg.Gates
	c.LookAhead.Enabled, c.LookAhead.Max = true, 4
	e.post("/settings/gates", gatesForm(c))
	body = e.page("GET", "/settings/gates", nil, 200).Body.String()
	wantConfirmed(t, "gates", body, "Reset the download gates")
}

func TestConfirmPatternAdvanced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/settings", validSettings())
	body := e.page("GET", "/settings/system", nil, 200).Body.String()
	wantConfirmed(t, "advanced", body, "Reset to the defaults")

	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	a.want(a.do("POST", "/settings/tokens", "csrf_token="+url.QueryEscape(csrf)+"&name=alpha&scope=read",
		header("Content-Type", "application/x-www-form-urlencoded"), cookie(c)), 200)
	body = a.do("GET", "/settings/system", "", cookie(c)).Body.String()
	wantConfirmed(t, "advanced", body, "Revoke token alpha")
}

func TestConfirmPatternSeriesPage(t *testing.T) {
	t.Parallel()
	// Unfollow, after following a show.
	e := followEnv(t, "anilist")
	ctx := context.Background()
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV", ListStatus: "CURRENT", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/series/154587?tab=settings", nil, 200).Body.String()
	wantConfirmed(t, "series (unfollow)", body, "Unfollow this series")

	// Unmap a folder, detach an ID, fetch the missing episodes.
	e = holeEnv(t)
	e.cfg.LibraryRoot = t.TempDir()
	e.post("/folders/map", url.Values{"series": {"130003"}, "folder": {"Bocchi the Rock!"}})
	if err := e.st.PutExternalID(ctx, store.ExternalID{Namespace: "kitsu", ID: "46474", SeriesID: 130003, Source: "offline-db"}); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series/130003", nil, 200).Body.String() + e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	wantConfirmed(t, "series", body, "Forget this folder")
	wantNeutral(t, "series", body, "Download episodes")
	wantConfirmed(t, "series", e.page("GET", "/series/130003?tab=details", nil, 200).Body.String(), "Detach kitsu:46474")
}

func TestConfirmPatternConflicts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedDuplicate(t, e)
	body := e.page("GET", "/", nil, 200).Body.String() + e.page("GET", "/series/154587", nil, 200).Body.String()
	wantConfirmed(t, "conflicts", body, "Merge and delete")
	if _, err := e.st.RecordIDConflict(context.Background(), store.IDConflict{Kind: store.ConflictTaken, Namespace: "anilist",
		ExternalID: "154587", SeriesID: 154587, OtherSeriesID: 130003, Source: "list:mal", Detail: "sources disagree"}); err != nil {
		t.Fatal(err)
	}
	wantConfirmed(t, "other conflicts", e.page("GET", "/diagnostics/conflicts", nil, 200).Body.String(), "Merge and delete")
}

func TestConfirmPatternConnections(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}})
	a.page("POST", torznabPath, url.Values{"name": {"prowlarr"}, "url": {"http://10.0.0.5:9696/1/api"}, "api_key": {"k3y"}}, 200)
	body := a.page("GET", "/settings/sources", nil, 200).Body.String()
	wantConfirmed(t, "connections", body, "Clear Indexer API key", "Remove indexer prowlarr")
}

func TestConfirmPatternGroupsAndSearch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PUT", "/api/groups", `{"series_id":130003,"groups":["ASW","SubsPlease"]}`, 200, nil)
	body := e.page("GET", "/groups?series=130003", nil, 200).Body.String()
	wantConfirmed(t, "groups", body, "Remove this series' 2 groups")

	m := newManualEnv(t)
	if _, err := ledger.Skip(context.Background(), m.st, 130003, []int{3}, "not interested", testNow); err != nil {
		t.Fatal(err)
	}
	m.page("POST", "/series/130003/search", url.Values{}, 303)
	body = m.page("GET", "/series/130003/search", nil, 200).Body.String()
	wantConfirmed(t, "search", body, "Grab anyway")
}

// No template asks for an action with a checkbox that enables a button, or with JS confirm().
func TestNoCheckboxConfirmation(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`<input[^>]*type="checkbox"[^>]*name="confirm"|<input[^>]*name="confirm"[^>]*type="checkbox"`)
	jsConfirm := regexp.MustCompile(`\bconfirm\(`)
	for _, f := range []string{"series.html", "search.html", "series_list.html", "approvals.html", "system.html",
		"gates.html", "groups.html", "conflicts.html", "_connections.html", "confirm_ignore.html", "downloads.html"} {
		src := readUI(t, "templates/"+f)
		if re.MatchString(src) {
			t.Errorf("%s still has a checkbox named confirm", f)
		}
		if jsConfirm.MatchString(src) {
			t.Errorf("%s asks with JS confirm()", f)
		}
	}
}

// What adds or previews is neutral: red stays for what removes.
func TestNeutralConfirmations(t *testing.T) {
	t.Parallel()
	e := holeEnv(t)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, `<details class="confirm" id="fetch-missing"><summary>Download the missing episodes</summary>`) {
		t.Errorf("the missing episodes disclosure is not neutral:\n%s", body)
	}
	body = e.page("GET", "/series", nil, 200).Body.String()
	if !strings.Contains(body, "<details class=\"confirm\">\n  <summary>Specials, OVAs and movies of every series</summary>") {
		t.Errorf("the specials disclosure is not neutral:\n%s", body)
	}
}

// The whole-series confirmation page asks the question with the count and names the verb.
func TestConfirmIgnorePage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "scope": {"all"}}, 200).Body.String()
	m := regexp.MustCompile(`<h1>Skip (\d+) episodes? of 1 series\?</h1>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no h1 asking to skip with the count:\n%s", body)
	}
	if !strings.Contains(body, "<title>"+m[0][4:len(m[0])-5]) {
		t.Errorf("the page title is not the question %q", m[0])
	}
	bs := buttonsOf(body)
	if b := findButton(bs, "Skip "+m[1]+" episode"); b == nil || !b.danger {
		t.Errorf("submit %+v: want a danger button with the count %s", b, m[1])
	}
	for _, bad := range []string{"Yes, skip", "<h1>Confirm</h1>"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page still says %q", bad)
		}
	}
	if !regexp.MustCompile(`<a class="btn" href="[^"]*">Cancel</a>`).MatchString(body) {
		t.Error(`"Cancel" is not an a.btn`)
	}

	body = e.page("POST", "/series/130003/ignore", url.Values{"action": {"redownload"}, "scope": {"all"}}, 200).Body.String()
	if b := findButton(buttonsOf(body), "Download "); b == nil || b.danger || !strings.HasSuffix(b.text, " again") {
		t.Errorf("download again submit %+v: want a default button", b)
	}
}
