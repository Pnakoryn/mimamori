// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// collect is a webhook endpoint that records the bodies it receives.
func collect(t *testing.T) (url string, bodies func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, string(b))
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
}

func enableAll() map[notify.Kind]bool {
	return map[notify.Kind]bool{notify.Added: true, notify.Completed: true, notify.Failed: true,
		notify.Stalled: true, notify.Attention: true, notify.Unidentified: true, notify.TokenExpiry: true}
}

func countKind(bodies []string, kind string) int {
	n := 0
	for _, b := range bodies {
		if strings.Contains(b, `"event":"`+kind+`"`) {
			n++
		}
	}
	return n
}

func TestRunNotifiesAddedDownloads(t *testing.T) {
	url, got := collect(t)
	e := newEnv(t, false)
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll()}, notify.NewWebhook(url, "", nil))
	e.run(KindRun)
	e.orc.Close(5 * time.Second)
	if n := countKind(got(), "added"); n != 11 {
		t.Errorf("%d added notifications, want 11: %v", n, got())
	}
}

// A series with only an English title is named by it, not by an empty romaji title.
func TestNotificationNamesSeriesWithoutRomaji(t *testing.T) {
	ctx := context.Background()
	url, got := collect(t)
	e := newEnv(t, false)
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll()}, notify.NewWebhook(url, "", nil))
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 9100, TitleEnglish: "English Only", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	sid := int64(9100)
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "eng1", SeriesID: &sid, State: store.DownloadCompleted}); err != nil {
		t.Fatal(err)
	}
	r := &runner{o: e.orc, cfg: e.cfg}
	r.notifyDownloads(ctx, notify.Completed, "Download complete", "done", []string{"eng1"})
	e.orc.Close(5 * time.Second)
	if b := got(); len(b) != 1 || !strings.Contains(b[0], `"title":"Download complete: English Only"`) {
		t.Errorf("notification: %v", b)
	}
}

// The approval notification names a series without a romaji title by its English title, in
// the message lines (the title is the release's).
func TestApprovalNotificationNamesSeriesWithoutRomaji(t *testing.T) {
	ctx := context.Background()
	url, got := collect(t)
	e := newEnv(t, false)
	on := enableAll()
	on[notify.Approval] = true
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: on}, notify.NewWebhook(url, "", nil))
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 9100, TitleEnglish: "English Only", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	id, err := e.st.InsertApproval(ctx, store.Approval{SeriesID: 9100, InfoHash: "eng1", Title: "[Grp] English Only - 01", Episodes: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{o: e.orc, cfg: e.cfg}
	r.notifyApprovals(ctx, &dispatch.Report{Entries: []dispatch.Entry{{Action: dispatch.ActionQueued, ApprovalID: id}}})
	e.orc.Close(5 * time.Second)
	b := got()
	if len(b) != 1 || !strings.Contains(b[0], `"message":"English Only`) || strings.Contains(b[0], "series 9100") {
		t.Errorf("notification: %v", b)
	}
}

// The planner giving up on episodes is announced once per series and episode range.
func TestGaveUpNotifiedOncePerRange(t *testing.T) {
	ctx := context.Background()
	url, got := collect(t)
	e := newEnv(t, true)
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll(), Cache: e.st}, notify.NewWebhook(url, "", nil))
	r := &runner{o: e.orc, cfg: e.cfg, dry: true, res: &Result{}}
	for _, eps := range [][]int{{5}, {5}, {5, 6}} {
		r.res.Plan = &planner.Plan{GaveUp: []planner.GaveUp{{SeriesID: 9100, SeriesTitle: "Some Show", Episodes: eps}}}
		r.notify(ctx)
	}
	e.orc.Close(5 * time.Second)
	var gave []string
	for _, b := range got() {
		if strings.Contains(b, "Gave up: Some Show") {
			gave = append(gave, b)
		}
	}
	if len(gave) != 2 || !strings.Contains(gave[0], `"event":"attention"`) ||
		!strings.Contains(gave[0], "No release of episodes 5 downloaded after 3 tries") ||
		!strings.Contains(gave[1], "episodes 5-6") {
		t.Errorf("gave-up notifications: %v", gave)
	}
}

func TestDryRunSendsNoDownloadNotifications(t *testing.T) {
	url, got := collect(t)
	e := newEnv(t, true)
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll()}, notify.NewWebhook(url, "", nil))
	e.run(KindRun)
	e.orc.Close(5 * time.Second)
	if countKind(got(), "added")+countKind(got(), "completed") != 0 {
		t.Errorf("dry run notified: %v", got())
	}
}

func TestTokenExpiryNotification(t *testing.T) {
	for _, tc := range []struct {
		name string
		exp  time.Duration
		want bool
	}{{"soon", 10 * 24 * time.Hour, true}, {"expired", -time.Hour, true}, {"far", 60 * 24 * time.Hour, false}} {
		t.Run(tc.name, func(t *testing.T) {
			url, got := collect(t)
			e := newEnv(t, true)
			e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll()}, notify.NewWebhook(url, "", nil))
			e.orc.d.TokenExpiry = func(context.Context) (time.Time, bool) { return testNow.Add(tc.exp), true }
			e.run(KindSync)
			e.orc.Close(5 * time.Second)
			if sent := countKind(got(), "token_expiry") == 1; sent != tc.want {
				t.Errorf("sent %v, want %v: %v", sent, tc.want, got())
			}
		})
	}
}

// The token reminder names the page that renews the token, never a command, and links it
// when base_url is set.
func TestTokenExpiryNotificationLinksLists(t *testing.T) {
	for _, base := range []string{"", "https://anime.lan/"} {
		t.Run("base="+base, func(t *testing.T) {
			e := newEnv(t, true)
			e.cfg.BaseURL = base
			rec := &recorder{}
			mgr := notify.NewManager(notify.Options{Enabled: enableAll()}, rec)
			e.orc = New(e.cfg, Deps{Store: e.st, List: e.al, Source: e.src, Client: e.dl, Notify: mgr,
				Now: func() time.Time { return testNow }})
			e.orc.d.TokenExpiry = func(context.Context) (time.Time, bool) { return testNow.Add(24 * time.Hour), true }
			e.run(KindSync)
			mgr.Close(5 * time.Second)
			var ev *notify.Event
			for i := range rec.events {
				if rec.events[i].Kind == notify.TokenExpiry {
					ev = &rec.events[i]
				}
			}
			if ev == nil {
				t.Fatalf("no token expiry event in %+v", rec.events)
			}
			if strings.Contains(ev.Message, "mimamori ") || !strings.Contains(ev.Message, "Settings, Lists, AniList") {
				t.Errorf("message %q", ev.Message)
			}
			const page = "https://anime.lan/settings/lists#c-anilist"
			if base == "" {
				if ev.Click != "" || len(ev.Actions) != 0 {
					t.Errorf("without base_url: click %q, actions %+v", ev.Click, ev.Actions)
				}
				return
			}
			if ev.Click != page || len(ev.Actions) != 1 || ev.Actions[0].URL != page || ev.Actions[0].Label != "Open Lists" {
				t.Errorf("with base_url: click %q, actions %+v", ev.Click, ev.Actions)
			}
		})
	}
}

func TestMissingMountIsNotified(t *testing.T) {
	url, got := collect(t)
	e := newEnv(t, true)
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: enableAll()}, notify.NewWebhook(url, "", nil))
	e.run(KindRun) // fills the inventory
	if err := os.RemoveAll(e.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.root, 0o755); err != nil {
		t.Fatal(err)
	}
	res := e.run(KindRun)
	e.orc.Close(5 * time.Second)
	if res.Stats.LibraryProblems != 1 {
		t.Errorf("%d library problems, want 1", res.Stats.LibraryProblems)
	}
	n := 0
	for _, b := range got() {
		if strings.Contains(b, "Library problem") && strings.Contains(b, "is empty but") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d library problem notifications, want 1: %v", n, got())
	}
}

func TestGroupWaitNotification(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		late   time.Duration
		others []string
		off    bool
		unmon  bool
		want   int
	}{
		{"late", 25 * time.Hour, []string{"Beta", "Alpha"}, false, false, 1},
		{"not late enough", 23 * time.Hour, []string{"Alpha"}, false, false, 0},
		{"no other group", 25 * time.Hour, nil, false, false, 0},
		{"switch off", 25 * time.Hour, []string{"Alpha"}, true, false, 0},
		{"unmonitored", 25 * time.Hour, []string{"Alpha"}, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, got := collect(t)
			e := newEnv(t, true)
			en := enableAll()
			en[notify.GroupWait] = !tc.off
			cache := e.st
			e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: en, Cache: cache}, notify.NewWebhook(url, "", nil))
			aired := testNow.Add(-tc.late)
			ep, next := 5, 6
			s := store.Series{ID: 9001, TitleRomaji: "Late Show", Monitored: !tc.unmon, NextAiringEp: &ep, NextAiringAt: &aired}
			if err := e.st.UpsertSeries(ctx, s); err != nil {
				t.Fatal(err)
			}
			s.NextAiringEp, s.NextAiringAt = &next, nil // AniList moved on: episode 5 is the last aired
			if err := e.st.UpsertSeries(ctx, s); err != nil {
				t.Fatal(err)
			}
			if _, err := e.st.LockGroupIfUnset(ctx, 9001, "Locked", store.LockOriginManual, testNow); err != nil {
				t.Fatal(err)
			}
			for i, g := range tc.others {
				hash := fmt.Sprintf("hash%d", i)
				if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: hash, Source: "x", Title: "t"}, testNow); err != nil {
					t.Fatal(err)
				}
				id, from := int64(9001), 5
				if err := e.st.SetReleaseMatch(ctx, hash, store.ReleaseMatch{SeriesID: &id, EpFrom: &from, EpTo: &from,
					Parsed: map[string]string{"Group": g}}); err != nil {
					t.Fatal(err)
				}
			}
			r := &runner{o: e.orc, cfg: e.cfg}
			r.notifyGroupWait(ctx)
			r.notifyGroupWait(ctx) // the second run sends nothing more
			e.orc.Close(5 * time.Second)
			if n := countKind(got(), "group_wait"); n != tc.want {
				t.Fatalf("%d group_wait events, want %d: %v", n, tc.want, got())
			}
			if tc.want == 1 {
				b := got()[0]
				for _, w := range []string{"Waiting for Locked: Late Show ep 5",
					"Other groups have it: Alpha, Beta. Remove or change the lock on the series page."} {
					if !strings.Contains(b, w) {
						t.Errorf("body lacks %q: %s", w, b)
					}
				}
			}
		})
	}
}

func TestProblemNotificationOncePerOutage(t *testing.T) {
	url, got := collect(t)
	e := newEnv(t, false)
	en := enableAll()
	en[notify.Problem] = true
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: en, Cache: e.st}, notify.NewWebhook(url, "", nil))
	count := func(s string) int {
		n := 0
		for _, b := range got() {
			if strings.Contains(b, s) {
				n++
			}
		}
		return n
	}
	run := func() {
		_, _ = e.orc.Run(context.Background(), OptionsFor(KindRun))
		e.orc.Close(5 * time.Second)
	}
	e.dl.listErr = errors.New("connection refused")
	run()
	if n := count("Problem: the track step"); n != 1 {
		t.Fatalf("first failing run sent %d problem events: %v", n, got())
	}
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: en, Cache: e.st}, notify.NewWebhook(url, "", nil))
	run()
	if n := count("Problem: the track step"); n != 1 {
		t.Errorf("second identical run sent again: %d", n)
	}
	e.dl.listErr = nil
	e.orc.d.Notify = notify.NewManager(notify.Options{Enabled: en, Cache: e.st}, notify.NewWebhook(url, "", nil))
	run()
	if n := count("Recovered: the track step"); n != 1 {
		t.Errorf("recovery events = %d, want 1: %v", n, got())
	}
}
