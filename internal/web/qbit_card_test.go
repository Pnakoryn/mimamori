// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/url"
	"strings"
	"testing"
)

func qbitCardForm() url.Values {
	return url.Values{
		"qbittorrent_url": {"http://10.0.0.50:8080"}, "qbittorrent_username": {"admin"},
		"qbittorrent_password": {"hunter2"}, "qbittorrent_category": {"shows"},
		"path_local": {"/data/anime", ""}, "path_remote": {"/downloads/anime", ""},
	}
}

func TestQBitCardSaveStoresAndTests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	loc := e.post("/settings/connections/qbittorrent", qbitCardForm())
	if !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-qbittorrent") || !strings.Contains(loc, "Saved") {
		t.Errorf("a saved card redirects to %q", loc)
	}
	// The card it comes back to shows the test the save ran.
	page, _, _ := strings.Cut(loc, "#")
	body := e.page("GET", page, nil, 200).Body.String()
	eff := e.srv.effective(t.Context())
	if eff.QBittorrent.URL != "http://10.0.0.50:8080" || eff.QBittorrent.Username != "admin" || eff.QBittorrent.Category != "shows" {
		t.Errorf("settings not stored: %+v", eff.QBittorrent)
	}
	if len(eff.QBittorrent.PathMap) != 1 || eff.QBittorrent.PathMap[0].Remote != "/downloads/anime" {
		t.Errorf("path_map: %+v", eff.QBittorrent.PathMap)
	}
	if pwStored(e) != "hunter2" {
		t.Error("password not stored")
	}
	if !strings.Contains(body, "<summary>All checks</summary>") {
		t.Error("no test result rendered")
	}
	if strings.Contains(body, "qbittorrent.category and qbittorrent.path_map settings") {
		t.Error("the replaced hint is still there")
	}
}

// A password the card cannot store (here: set in the config file) is rejected before
// anything is stored, so the other fields stay as they were and no test runs.
func TestQBitCardRejectedPasswordStoresNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Config.QBittorrent.Password = "from-the-file"
	body := e.page("POST", "/settings/connections/qbittorrent", qbitCardForm(), 200).Body.String()
	if !strings.Contains(body, "cannot be changed here") {
		t.Errorf("no conflict message: %s", body)
	}
	if eff := e.srv.effective(t.Context()); eff.QBittorrent.Category == "shows" || len(eff.QBittorrent.PathMap) > 0 {
		t.Error("settings stored although the password was rejected")
	}
	if strings.Contains(body, "<summary>All checks</summary>") {
		t.Error("a test ran although nothing was saved")
	}
}

func TestQBitCardRejectsInvalid(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(url.Values){
		"url":      func(f url.Values) { f.Set("qbittorrent_url", "not a url") },
		"half row": func(f url.Values) { f.Set("path_remote", "") },
	} {
		e := newEnv(t)
		f := qbitCardForm()
		mut(f)
		body := e.page("POST", "/settings/connections/qbittorrent", f, 200).Body.String()
		if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `aria-invalid="true"`) || !strings.Contains(body, "admin") {
			t.Errorf("%s: no alert, no marked field or values lost", name)
		}
		if !strings.Contains(body, "<h1>Download client</h1>") {
			t.Errorf("%s: the refused card is not on the Download client page", name)
		}
		if eff := e.srv.effective(t.Context()); eff.QBittorrent.Category == "shows" || len(eff.QBittorrent.PathMap) > 0 {
			t.Errorf("%s: stored despite the error", name)
		}
		if pwStored(e) != "" {
			t.Errorf("%s: password stored", name)
		}
	}
}

func pwStored(e *env) string {
	v, _ := e.srv.o.Secrets.Get(e.t.Context(), qbitPasswordKey)
	return v
}
