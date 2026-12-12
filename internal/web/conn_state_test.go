// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/doctor"
)

// qbitEnv is newEnv with a qBittorrent that has an address and a password, whose test
// answers with status.
func qbitEnv(t *testing.T, status doctor.Status) *env {
	t.Helper()
	e := newEnv(t)
	e.cfg.QBittorrent.URL = "http://10.0.0.50:8080"
	e.cfg.QBittorrent.Username = "admin"
	e.cfg.QBittorrent.Password = "secret"
	e.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: status, Detail: "connection refused",
			Hint: "Nothing answers at http://10.0.0.50:8080."}}}
	}
	return e
}

// cacheDoctor puts a doctor report with the results in the cache, a minute after the tests of
// the cards (all at testNow).
func cacheDoctor(e *env, results ...doctor.Result) {
	e.srv.health = &healthCache{at: testNow.Add(time.Minute), rep: &doctor.Report{Results: results}}
}

const (
	badgeFailing = `<span class="badge bad">failing</span>`
	badgeWorking = `<span class="badge ok">working</span>`
	badgeConfig  = `<span class="badge ">configured</span>`
)

func TestClientBadgeFollowsTheLastTest(t *testing.T) {
	t.Parallel()
	e := qbitEnv(t, doctor.Fail)
	if b := mainOf(t, e.page("GET", clientPath, nil, 200).Body.String()); !strings.Contains(b, "qBittorrent "+badgeConfig) {
		t.Errorf("an untested client:\n%s", b)
	}
	e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200)
	for _, page := range []string{clientPath, "/setup?step=3"} {
		if b := mainOf(t, e.page("GET", page, nil, 200).Body.String()); !strings.Contains(b, "qBittorrent "+badgeFailing) ||
			strings.Contains(b, ">ready<") {
			t.Errorf("%s after a failed test:\n%s", page, b)
		}
	}

	// The cached doctor report is newer than the card's test: it decides.
	cacheDoctor(e, doctor.Result{Name: "qbittorrent login", Status: doctor.Pass, Detail: "logged in"})
	if b := mainOf(t, e.page("GET", clientPath, nil, 200).Body.String()); !strings.Contains(b, "qBittorrent "+badgeWorking) {
		t.Errorf("after a passing doctor run:\n%s", b)
	}
}

func TestListBadgeFollowsTheLastTest(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	ctx := context.Background()
	// A token stored without a check: set up, never tested.
	if err := anilist.SaveStoredToken(ctx, e.vault, anilist.StoredToken{AccessToken: "tok", SavedAt: testNow, UserName: "me", UserID: 1}, "test"); err != nil {
		t.Fatal(err)
	}
	if b := mainOf(t, e.page("GET", "/settings/lists", nil, 200).Body.String()); !strings.Contains(b, "AniList "+badgeConfig) {
		t.Errorf("an untested account:\n%s", b)
	}
	f.users["tok"] = "me"
	e.page("POST", "/settings/connections/test/anilist", url.Values{}, 200)
	if b := mainOf(t, e.page("GET", "/settings/lists", nil, 200).Body.String()); !strings.Contains(b, "AniList "+badgeWorking) {
		t.Errorf("a passing account:\n%s", b)
	}
	// AniList rejects the token in the doctor's run: the card says failing, not connected.
	cacheDoctor(e, doctor.Result{Name: "anilist token", Status: doctor.Fail, Detail: "401 Invalid token"})
	if b := mainOf(t, e.page("GET", "/settings/lists", nil, 200).Body.String()); !strings.Contains(b, "AniList "+badgeFailing) {
		t.Errorf("a rejected token:\n%s", b)
	}
}

func TestSourceWithoutATestSaysNotTested(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	b := e.page("POST", "/settings/connections/sources/animetosho", url.Values{"enabled": {"1"}}, 200).Body.String()
	if !strings.Contains(b, "Not tested: this connection has no test") || strings.Contains(b, "The test passed") {
		t.Errorf("AnimeTosho's test result:\n%s", mainOf(t, b))
	}
}

// A download client whose test failed keeps step 3 open: no Continue, and finishing is
// refused naming the client step. Once its test passed, step 3 continues and step 6 finishes
// without a warning; a later failure warns on step 6 but does not block finishing.
func TestFinishStepWarnsAboutAFailingClient(t *testing.T) {
	t.Parallel()
	const cont = "Continue with the library folder</a>"
	status := doctor.Fail
	e := qbitEnv(t, doctor.Fail)
	e.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: status, Detail: "connection refused",
			Hint: "Nothing answers at http://10.0.0.50:8080."}}}
	}
	readyWizard(t, e)
	e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200)
	if b := mainOf(t, e.page("GET", "/setup?step=3", nil, 200).Body.String()); strings.Contains(b, cont) || !strings.Contains(b, `id="setup-wait"`) {
		t.Errorf("step 3 with a failing client offers Continue:\n%s", b)
	}
	b := mainOf(t, e.page("POST", "/setup/6", url.Values{}, http.StatusConflict).Body.String())
	if !strings.Contains(b, "Still missing: a download client") || !strings.Contains(b, `href="/setup?step=3">a download client</a>`) ||
		!strings.Contains(b, `type="submit" disabled>Finish setup</button>`) {
		t.Errorf("finishing with a failing client:\n%s", b)
	}

	// A passing test: step 3 continues, step 6 has no warning and Finish setup.
	status = doctor.Pass
	e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200)
	if b := mainOf(t, e.page("GET", "/setup?step=3", nil, 200).Body.String()); !strings.Contains(b, `<a class="btn primary" href="/setup?step=4" data-continue>`+cont) {
		t.Errorf("step 3 with a working client offers no Continue:\n%s", b)
	}
	if b := mainOf(t, e.page("GET", "/setup?step=6", nil, 200).Body.String()); strings.Contains(b, "setup-client-warn") ||
		!strings.Contains(b, `type="submit">Finish setup</button>`) {
		t.Errorf("step 6 with a working client:\n%s", b)
	}

	// It fails later: step 6 warns, finishing stays possible.
	status = doctor.Fail
	e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200)
	b = mainOf(t, e.page("GET", "/setup?step=6", nil, 200).Body.String())
	warn := b[strings.Index(b, `id="setup-client-warn"`)+1:]
	if !strings.Contains(b, `id="setup-client-warn"`) || !strings.Contains(warn, "qBittorrent: its last test failed") ||
		!strings.Contains(warn, "Nothing answers at http://10.0.0.50:8080.") || !strings.Contains(b, `type="submit">Finish setup</button>`) {
		t.Errorf("step 6 with a client that failed after passing:\n%s", b)
	}
}

func TestAutoModeConfirmationNamesTheClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Client = map[string]any{"type": embedded.Type}
	if loc := e.post("/settings/mode", url.Values{"mode": {"auto"}}); !strings.Contains(loc, "built-in+client") {
		t.Errorf("mode switch message %q", loc)
	}
}
