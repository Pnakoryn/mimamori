// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// panelHTML is the markup of the element with the id (a section or div), up to the end of its
// first closing tag of the same name that follows the alert: enough to tell what is inside.
func panelHTML(t *testing.T, body, id string) string {
	t.Helper()
	m := regexp.MustCompile(`<(section|div|details)\b[^>]*\sid="` + regexp.QuoteMeta(id) + `"[^>]*>`).FindStringIndex(body)
	if m == nil {
		t.Fatalf("no panel %q in the page", id)
	}
	return body[m[1]:]
}

// mainHead is what main holds before its content: the top flash lives here.
func mainHead(body string) string {
	_, rest, _ := strings.Cut(body, `<main id="main"`)
	head, _, _ := strings.Cut(rest, "<h1")
	return head
}

// TestFlashInPanel: after a valid save the redirect lands on the panel and the message is the
// first thing inside it, not at the top of main.
func TestFlashInPanel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := newAdapterEnv(t)
	lib, dl := t.TempDir(), t.TempDir()
	e.cfg.LibraryRoot = t.TempDir()
	if _, err := e.st.CreateAPIToken(t.Context(), "alpha", "hash-alpha", store.ScopeRead, testNow); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, target string
		form         url.Values
		panel        string
		env          *env
	}{
		{"credential", "/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}}, "c-sources-idx", a.env},
		{"notify", "/settings/connections/notify-events", url.Values{"on_added": {"1"}}, "c-notify", e},
		{"subsplease", "/settings/connections/sources/subsplease", url.Values{"enabled": {"1"}}, "c-sources-subsplease", e},
		{"folders", "/settings/folders", url.Values{"library_root": {lib}, "download_dir": {dl}}, "folders", e},
		{"quality language", "/settings/quality/language", url.Values{"language": {"dub"}}, "language", e},
		{"quality custom language", "/settings/quality/language", customLanguage(), "language", e},
		{"upgrades", "/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"1080p"}, "cutoff_group_rank": {"2"}}, "upgrades", e},
		{"backup", "/settings/backup", url.Values{"interval": {"24h"}, "keep": {"3"}}, "backup", e},
		{"token revoke", "/settings/tokens/revoke", url.Values{"name": {"alpha"}}, "tokens", e},
		{"series folder", "/series/154587/folder", url.Values{"custom": {"Frieren (2023)"}, "action": {"map"}}, "folder", e},
	} {
		t.Run(c.name, func(t *testing.T) {
			loc := c.env.post(c.target, c.form)
			if !strings.HasSuffix(loc, "#"+c.panel) {
				t.Fatalf("Location %q does not end in #%s", loc, c.panel)
			}
			body := c.env.page("GET", strings.SplitN(loc, "#", 2)[0], nil, 200).Body.String()
			in := panelHTML(t, body, c.panel)
			if !strings.HasPrefix(in, `<p class="alert ok" role="status">`) {
				t.Errorf("the message is not the first child of #%s: %.200s", c.panel, in)
			}
			if strings.Contains(mainHead(body), `class="alert`) {
				t.Errorf("the message is also at the top of main")
			}
		})
	}
}

func TestFlashAtFallbackAndEscape(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings?msg=x&at=nonexistent", nil, 200).Body.String()
	if !strings.Contains(mainHead(body), `class="alert ok"`) {
		t.Error("an unknown panel id does not fall back to the top flash")
	}
	evil := "<script>alert(1)</script>"
	body = e.page("GET", "/settings?msg=x&at="+url.QueryEscape(evil), nil, 200).Body.String()
	if strings.Contains(body, evil) || strings.Contains(body, "alert(1)") {
		t.Error("the at value is reflected")
	}
	if !strings.Contains(mainHead(body), `class="alert ok"`) {
		t.Error("no top flash for a hostile at value")
	}
}

func TestFlashAtErrorTone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/system?err=no&at=backup", nil, 200).Body.String()
	if in := panelHTML(t, body, "backup"); !strings.HasPrefix(in, `<p class="alert bad" role="alert">`) {
		t.Errorf("error not first in the panel: %.200s", in)
	}
}

// A refused Tuning save lands on the first wrong field.
func TestTuningRefusalAutofocus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := validSettings()
	f.Set("anilist_sync", "soon")
	f.Set("track", "never")
	body := e.page("POST", "/settings", f, 200).Body.String()
	var focused []string
	for _, in := range regexp.MustCompile(`<input[^>]*>`).FindAllString(body, -1) {
		if strings.Contains(in, " autofocus") {
			focused = append(focused, in)
		}
	}
	if len(focused) != 1 || !strings.Contains(focused[0], `name="anilist_sync"`) {
		t.Errorf("autofocus on %v, want only anilist_sync", focused)
	}
}
