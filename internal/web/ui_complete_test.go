// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/watchsync"
)

// doneEnv is completeEnv on an instance that is set up, so the Overview is not the wizard.
func doneEnv(t *testing.T) (*authEnv, *scoredList) {
	t.Helper()
	a, l := completeEnv(t, config.ModeAuto)
	if err := a.st.SetSettingJSON(context.Background(), setup.Setting, a.now); err != nil {
		t.Fatal(err)
	}
	return a, l
}

func TestFinishedWatchingCard(t *testing.T) {
	t.Parallel()
	a, _ := doneEnv(t)
	sess := uiSession(a)
	rec := a.do("GET", "/", "", sess)
	a.want(rec, 200)
	body := rec.Body.String()
	for _, want := range []string{"Finished watching", "Done Show", "Watched 12 of 12", `max="10"`, "Score (0–10)", "Mark completed", "Not now", "Leave empty to keep your current score."} {
		if !strings.Contains(body, want) {
			t.Errorf("overview misses %q", want)
		}
	}
	if strings.Contains(body, "/series/2/complete") {
		t.Error("an unfinished series is offered")
	}

	// The series page: a banner for the candidate only.
	if b := a.do("GET", "/series/1", "", sess).Body.String(); !strings.Contains(b, `id="finished-watching"`) {
		t.Error("no banner on the candidate")
	}
	if b := a.do("GET", "/series/2", "", sess).Body.String(); strings.Contains(b, `id="finished-watching"`) {
		t.Error("banner on a series that is not finished")
	}

	a.srv.o.Syncer = nil
	if b := a.do("GET", "/", "", sess).Body.String(); strings.Contains(b, "Finished watching") {
		t.Error("card without a candidate")
	}
}

func TestCompleteForm(t *testing.T) {
	t.Parallel()
	a, list := doneEnv(t)
	sess := uiSession(a)

	rec := a.uiPost("/series/1/complete", url.Values{"score": {"11"}, "from": {"series"}}, sess)
	a.want(rec, 200)
	b := rec.Body.String()
	if !strings.Contains(b, `id="err-score"`) || !strings.Contains(b, `value="11"`) {
		t.Errorf("refused score not shown with its error: %s", b)
	}
	rec = a.uiPost("/series/1/complete", url.Values{"score": {"abc"}}, sess)
	a.want(rec, 200)
	// The dashboard shows the refused score again, with its error and the attributes that
	// name it, each separated from the one before by a space.
	if b := rec.Body.String(); !strings.Contains(b, `id="err-score"`) || !strings.Contains(b, `value="abc" aria-invalid="true" aria-describedby="err-score">`) {
		t.Errorf("no error for a non-number: %s", b)
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("refused forms wrote %d updates", n)
	}

	rec = a.uiPost("/series/1/complete", url.Values{"score": {"8"}, "from": {"series"}}, sess)
	a.want(rec, 303)
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil || u.Path != "/series/1" || u.Query().Get("msg") != "Done Show marked completed on AniList." {
		t.Errorf("redirect %q", loc)
	}
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusCompleted || us[0].Score == nil || *us[0].Score != 8 {
		t.Errorf("updates %+v", us)
	}
}

func TestCompleteDismissForm(t *testing.T) {
	t.Parallel()
	a, _ := doneEnv(t)
	sess := uiSession(a)
	rec := a.uiPost("/series/1/complete/dismiss", url.Values{}, sess)
	a.want(rec, 303)
	u, _ := url.Parse(rec.Header().Get("Location"))
	if u.Path != "/" || u.Query().Get("msg") != "Hidden until you watch more." {
		t.Errorf("redirect %q", rec.Header().Get("Location"))
	}
	if b := a.do("GET", "/", "", sess).Body.String(); strings.Contains(b, "Finished watching") {
		t.Error("the card is still there")
	}
}

func TestSeriesSyncLine(t *testing.T) {
	t.Parallel()
	a, _ := doneEnv(t)
	sess := uiSession(a)
	a.srv.o.Instances = func(context.Context) []provider.Instance {
		return []provider.Instance{{Kind: provider.KindMediaServer, Name: "jellyfin", Type: "jellyfin", Settings: map[string]any{"user": "alice"}}}
	}
	const line = "Progress synced from Jellyfin (user alice)"
	if b := a.do("GET", "/series/1?tab=details", "", sess).Body.String(); strings.Contains(b, line) {
		t.Error("sync line before the first sync")
	}
	if err := a.st.SetSettingJSON(context.Background(), watchsync.LastCheckedSetting, a.now.Add(-5*60*1e9).UTC().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}
	if b := a.do("GET", "/series/1?tab=details", "", sess).Body.String(); !strings.Contains(b, line+", last checked") {
		t.Error("no sync line")
	}
	// No line for a blank user or for an instance that is not a media server.
	for name, inst := range map[string]provider.Instance{
		"blank user":       {Kind: provider.KindMediaServer, Name: "jellyfin", Type: "jellyfin", Settings: map[string]any{"user": "  "}},
		"not media server": {Kind: provider.KindList, Name: "anilist", Type: "anilist", Settings: map[string]any{"user": "alice"}},
	} {
		a.srv.o.Instances = func(context.Context) []provider.Instance { return []provider.Instance{inst} }
		if b := a.do("GET", "/series/1?tab=details", "", sess).Body.String(); strings.Contains(b, "Progress synced from") {
			t.Errorf("%s: sync line shown", name)
		}
	}
}

func TestScoreInput(t *testing.T) {
	t.Parallel()
	for format, want := range map[string][3]string{
		"POINT_10_DECIMAL": {"Score (0–10)", "10", "0.1"},
		"POINT_10":         {"Score (0–10)", "10", "1"},
		"POINT_100":        {"Score (0–100)", "100", "1"},
		"":                 {"Score", "", "1"},
	} {
		l, m, s := scoreInput(format)
		if got := [3]string{l, m, s}; got != want {
			t.Errorf("%q: %v, want %v", format, got, want)
		}
	}
}
