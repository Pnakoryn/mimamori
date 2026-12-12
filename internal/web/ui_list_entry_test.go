// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestListEntryPanel(t *testing.T) {
	t.Parallel()
	a, _ := doneEnv(t)
	sess := uiSession(a)
	if err := a.st.UpsertSeries(context.Background(), store.Series{ID: 3, TitleRomaji: "Loose Show", Monitored: true}); err != nil {
		t.Fatal(err)
	}

	body := a.do("GET", "/series/2", "", sess).Body.String()
	main := mainOf(t, body)
	for _, want := range []string{`id="your-list"`, `action="/series/2/list"`, `<option value="CURRENT" selected>`, `value="5"`, `max="12"`, "Score (0–10)", "Blank keeps the current score."} {
		if !strings.Contains(main, want) {
			t.Errorf("panel misses %q", want)
		}
	}
	eps, list, dl := strings.Index(main, `id="episodes"`), strings.Index(main, `id="your-list"`), strings.Index(main, `id="download"`)
	if eps < 0 || eps >= list || list >= dl {
		t.Errorf("order: episodes %d, your-list %d, download %d", eps, list, dl)
	}
	if strings.Contains(main, "Dry run is on: nothing is written") || strings.Contains(main, `value="plus1" disabled`) {
		t.Error("dry run note or disabled button outside dry run")
	}

	if b := mainOf(t, a.do("GET", "/series/3", "", sess).Body.String()); strings.Contains(b, `id="your-list"`) {
		t.Error("panel on a series that is not on the list")
	}
}

func TestListEntrySave(t *testing.T) {
	t.Parallel()
	a, list := doneEnv(t)
	sess := uiSession(a)

	rec := a.uiPost("/series/2/list", url.Values{"status": {"PAUSED"}, "progress": {"7"}, "score": {""}}, sess)
	a.want(rec, 303)
	if loc := rec.Header().Get("Location"); loc != "/series/2#your-list" {
		t.Errorf("redirect %q", loc)
	}
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusPaused || us[0].Progress == nil || *us[0].Progress != 7 || us[0].Score != nil {
		t.Errorf("updates %+v", us)
	}
}

func TestListEntryPlusOne(t *testing.T) {
	t.Parallel()
	a, list := doneEnv(t)
	sess := uiSession(a)
	// The typed values are ignored: +1 goes from the stored progress (5).
	a.want(a.uiPost("/series/2/list", url.Values{"status": {"DROPPED"}, "progress": {"9"}, "action": {"plus1"}}, sess), 303)
	us := list.updates()
	if len(us) != 1 || us[0].Status != animelist.StatusCurrent || us[0].Progress == nil || *us[0].Progress != 6 {
		t.Errorf("updates %+v", us)
	}
}

func TestListEntryRefusedScore(t *testing.T) {
	t.Parallel()
	a, list := doneEnv(t)
	sess := uiSession(a)
	rec := a.uiPost("/series/2/list", url.Values{"status": {"PAUSED"}, "progress": {"7"}, "score": {"11"}}, sess)
	a.want(rec, 200)
	b := rec.Body.String()
	for _, want := range []string{`id="err-score"`, `value="11"`, "0 to 10", `<option value="PAUSED" selected>`, `value="7"`} {
		if !strings.Contains(b, want) {
			t.Errorf("refused form misses %q", want)
		}
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("refused form wrote %d updates", n)
	}
}

func TestListEntryDryRun(t *testing.T) {
	t.Parallel()
	a, list := completeEnv(t, config.ModeDryRun)
	if err := a.st.SetSettingJSON(context.Background(), setup.Setting, a.now); err != nil {
		t.Fatal(err)
	}
	b := mainOf(t, a.do("GET", "/series/2", "", uiSession(a)).Body.String())
	if !strings.Contains(b, "Dry run is on: nothing is written to AniList.") || strings.Count(b, `type="submit" disabled`) != 1 || !strings.Contains(b, `value="plus1" disabled`) {
		t.Errorf("dry run panel: %s", b)
	}
	if n := len(list.updates()); n != 0 {
		t.Fatalf("dry run wrote %d updates", n)
	}
}
