// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// quiet makes the seeded series need nothing: nothing is monitored, so no series is missing a folder.
func (e *env) quiet() {
	e.t.Helper()
	for _, id := range []int64{130003, 154587} {
		if err := e.st.SetSeriesMonitored(context.Background(), id, false); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) dashboard() string {
	e.t.Helper()
	return e.page("GET", "/", nil, 200).Body.String()
}

func TestDashboardNothingNeedsYou(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	body := e.dashboard()
	for _, want := range []string{`hx-get="/ui/health?first=1"`, `hx-get="/ui/live"`, "Check now", "next check <b>in 1h 0m</b>", "Downloading now", "Recently finished"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{`id="needs-you"`, "Nothing needs you", `id="agent-actions"`, `id="runs"`, `id="unidentified"`, `id="other-conflicts"`} {
		if strings.Contains(body, gone) {
			t.Errorf("unexpected %q", gone)
		}
	}
}

func TestDashboardNeedsYou(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	ctx := context.Background()
	e.approveMode()
	e.queue(2)
	seedDuplicate(t, e)
	if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Mystery Show", Method: store.FolderNone, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	e.cfg.LibraryRoot = t.TempDir()
	e.cfg.MinFreeSpace = 1 << 60
	body := e.dashboard()
	if !strings.Contains(body, `id="needs-you"`) {
		t.Error("no needs-you section")
	}
	for _, want := range []string{"Awaiting approval", "Review the queue", "ID conflicts", "on hold", "Unmapped folders", "Mystery Show"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Nothing needs you") {
		t.Error("says nothing needs you")
	}
	// The free space is only measured on Linux (internal/diskspace).
	if runtime.GOOS == "linux" && !strings.Contains(body, "Low disk space") {
		t.Error("no low disk space warning")
	}
}

func TestDashboardSeriesAttention(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.dashboard()
	for _, want := range []string{"Series needing attention", "no library folder is mapped"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestDashboardActivity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	fin := testNow.Add(-2 * time.Hour)
	for _, d := range []store.Download{
		{InfoHash: "bb", SeriesID: ptr(int64(130003)), EpFrom: ptr(1), EpTo: ptr(2), State: store.DownloadCompleted, AddedAt: testNow.Add(-5 * time.Hour), FinishedAt: &fin},
		{InfoHash: "cc", SeriesID: ptr(int64(154587)), EpFrom: ptr(4), EpTo: ptr(4), State: store.DownloadFailed, AddedAt: testNow.Add(-time.Hour)},
		{InfoHash: "DD", SeriesID: ptr(int64(154587)), EpFrom: ptr(5), EpTo: ptr(5), State: store.DownloadDownloading, AddedAt: testNow},
	} {
		if err := e.st.UpsertDownload(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// The client type does not matter: progress comes from its torrent list.
	// The progress is fetched in the background, never on the request: refresh it here.
	e.dl.list = []client.Torrent{{Hash: "dd", Progress: 0.42, ETA: 90 * time.Minute}}
	e.srv.refreshProgress(ctx)
	body := e.page("GET", "/ui/live", nil, 200).Body.String()
	for _, want := range []string{"Sousou no Frieren", "ep 5", `value="42"`, "42%", "1h 30m left",
		"downloaded", "eps 1–2"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	// A failed download is in "Needs you", not in the list of finished ones.
	if n := strings.Count(body, `id="feed-`); n != 1 {
		t.Errorf("%d feed rows, want only the completed download", n)
	}
	// A client that cannot be listed leaves the bar out, not the download.
	e.dl.list = nil
	e.srv.refreshProgress(ctx)
	body = e.page("GET", "/ui/live", nil, 200).Body.String()
	if strings.Contains(body, "<progress") || !strings.Contains(body, "ep 5") {
		t.Errorf("without progress:\n%s", body)
	}
}

// health sets the doctor's results, drops the cached report and returns GET /ui/health.
func (e *env) health(results ...doctor.Result) string {
	e.t.Helper()
	e.srv.o.Doctor = func(context.Context) *doctor.Report { return &doctor.Report{Results: results} }
	e.srv.health = nil
	return e.page("GET", "/ui/health", nil, 200).Body.String()
}

// finishRun records a run of the kind that ended 5 minutes ago and returns its id.
func (e *env) finishRun(kind string, st orchestrator.Stats, runErr string) int64 {
	e.t.Helper()
	ctx := context.Background()
	id, err := e.st.StartRun(ctx, kind, false, testNow.Add(-10*time.Minute))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.FinishRun(ctx, id, testNow.Add(-5*time.Minute), st, runErr); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// The status block: status by exception. One quiet line when all is well, an alert only
// for a problem the owner fixes, and the run facts only as "last check" and "next check".
func TestDashboardHealth(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	pass := doctor.Result{Name: "config", Status: doctor.Pass, Detail: "ok"}
	id := e.finishRun("run", orchestrator.Stats{Picks: 3, Added: 2}, "")
	e.approveMode()
	e.queue(2)

	// All fine.
	b := e.health(pass)
	for _, want := range []string{`id="status"`, "All fine", "last check", fmt.Sprintf(`<a id="status-run" href="/runs/%d"`, id),
		`title="2026-10-19 11:55 UTC"`, "next check <b>in 1h 0m</b>"} {
		if !strings.Contains(b, want) {
			t.Errorf("all fine: missing %q in %s", want, b)
		}
	}
	for _, gone := range []string{`class="alert`, "Everything is healthy", "Last run", "picked", "await approval", "Open the doctor", "hx-swap-oob"} {
		if strings.Contains(b, gone) {
			t.Errorf("all fine: unexpected %q in %s", gone, b)
		}
	}

	// One failed check: an alert naming it, with its hint and the way to fix it, never the raw detail.
	b = e.health(pass, doctor.Result{Name: "qbittorrent", Status: doctor.Fail, Detail: "dial tcp 127.0.0.1:8080: connect: connection refused",
		Hint: "Start it or fix the address."})
	if n := strings.Count(b, `class="alert bad"`); n != 1 {
		t.Errorf("one failure: %d bad alerts, want 1: %s", n, b)
	}
	for _, want := range []string{"<strong>qbittorrent</strong> is not working. Start it or fix the address.",
		`<a id="status-fix-0" href="/settings">Fix it in Settings</a>`, `<a id="status-doctor" href="/doctor">All checks</a>`} {
		if !strings.Contains(b, want) {
			t.Errorf("one failure: missing %q in %s", want, b)
		}
	}
	if strings.Contains(b, "connection refused") || strings.Contains(b, "All fine") {
		t.Errorf("one failure: the detail or \"All fine\" is shown: %s", b)
	}

	// A hint that names a Settings page links there; a result without a hint says only the first sentence.
	b = e.health(doctor.Result{Name: "nyaa", Status: doctor.Fail, Detail: "timeout"},
		doctor.Result{Name: "anilist", Status: doctor.Fail, Detail: "401", Hint: "Set the token under Settings, Lists."},
		doctor.Result{Name: "library", Status: doctor.Warn, Detail: "slow"})
	for _, want := range []string{"2 things are not working:", "<strong>nyaa</strong> is not working. <a", "<strong>anilist</strong>",
		`id="status-fix-1"`} {
		if !strings.Contains(b, want) {
			t.Errorf("two failures: missing %q in %s", want, b)
		}
	}
	if n := strings.Count(b, `href="/doctor"`); n != 1 {
		t.Errorf("two failures: %d links to the doctor, want 1: %s", n, b)
	}
	if strings.Contains(b, "warning") || strings.Contains(b, "All fine") {
		t.Errorf("two failures: the line has a verdict: %s", b)
	}

	// Warnings only; a removed option is a "Needs you" item and not counted.
	b = e.health(pass, doctor.Result{Name: "library", Status: doctor.Warn, Detail: "slow"},
		doctor.Result{Name: "removed option", Status: doctor.Warn, Detail: "x"})
	if !strings.Contains(b, `<a id="status-doctor" href="/doctor">1 warning</a>`) || strings.Contains(b, `class="alert`) || strings.Contains(b, "All fine") {
		t.Errorf("warning: %s", b)
	}

	// The newest run failed.
	id = e.finishRun("feeds", orchestrator.Stats{}, "nyaa.si: timeout")
	b = e.health(pass)
	if !strings.Contains(b, `class="alert bad"`) || !strings.Contains(b, "The last check failed") ||
		!strings.Contains(b, fmt.Sprintf(`href="/runs/%d">See what happened</a>`, id)) || strings.Contains(b, "All fine") {
		t.Errorf("failed run: %s", b)
	}

	// A running check.
	if _, err := e.st.StartRun(context.Background(), "run", false, testNow.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if b = e.health(pass); !strings.Contains(b, "checking now") || !strings.Contains(b, "running</span>") || strings.Contains(b, "last check") {
		t.Errorf("running: %s", b)
	}

	// The report is reused, so polling does not probe the connections again.
	calls := 0
	e.srv.o.Doctor = func(context.Context) *doctor.Report { calls++; return &doctor.Report{} }
	e.srv.health = nil
	e.page("GET", "/ui/health", nil, 200)
	e.page("GET", "/ui/health", nil, 200)
	if calls != 1 {
		t.Errorf("doctor ran %d times", calls)
	}
}

func TestDashboardAttentionLinksToFix(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Frieren", Method: store.FolderNone,
		Confidence: 0.7, Candidates: []int64{154587, 999}, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Frieren/01.mkv", Version: 1, Status: store.FileUnknown,
		ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if body := e.dashboard(); !strings.Contains(body, `href="/series/154587/fix"`) {
		t.Errorf("no link to the guided fix:\n%s", body)
	}
}

func TestDashboardHasNoAiringNextOrSecondNextCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	body := e.dashboard()
	live := e.page("GET", "/ui/live", nil, 200).Body.String()
	for name, b := range map[string]string{"/": body, "/ui/live": live} {
		// Split so that a search for the removed text finds nothing.
		if strings.Contains(b, "Airing"+" next") || strings.Contains(b, `id="airing`+`-next"`) {
			t.Errorf("%s: the panel of the next episodes is back", name)
		}
	}
	if n := strings.Count(strings.ToLower(body), "next check"); n != 1 {
		t.Errorf("next check occurs %d times on the dashboard, want 1 (the status line)", n)
	}
	// The status line refreshes from /ui/health: /ui/live carries no copy of it.
	if strings.Contains(strings.ToLower(live), "next check") || strings.Contains(live, "hx-swap-oob") || strings.Contains(live, `id="status"`) {
		t.Errorf("/ui/live carries the status line:\n%s", live)
	}
}

// The page renders the status block from the cached doctor report without running the doctor, and
// the block asks /ui/health for a fresh one. Without a report the line says it is checking.
func TestDashboardRunLine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	calls := 0
	e.srv.o.Doctor = func(context.Context) *doctor.Report { calls++; return &doctor.Report{} }
	e.srv.health = nil
	body := e.dashboard()
	if calls != 0 {
		t.Errorf("the page ran the doctor %d times", calls)
	}
	for _, want := range []string{`<div id="status" hx-get="/ui/health?first=1" hx-trigger="load, every 60s, refresh" hx-swap="outerHTML">`,
		`<p class="runline">`, "Checking the connections…", "no check yet", "next check <b>in 1h 0m</b>"} {
		if !strings.Contains(body, want) {
			t.Errorf("before a report: missing %q", want)
		}
	}
	for _, gone := range []string{"All fine", "monitored ·", "wanted episodes", `id="health"`, `id="run-line"`} {
		if strings.Contains(body, gone) {
			t.Errorf("before a report: unexpected %q", gone)
		}
	}
	// Head, status block, then the rest of the page.
	if title, status, week := strings.Index(body, "<h1>Dashboard</h1>"), strings.Index(body, `id="status"`), strings.Index(body, `id="week"`); title >= status || status >= week {
		t.Errorf("order: title %d, status %d, week %d", title, status, week)
	}

	// The answer of /ui/health replaces the block, so it must not ask again on load: it would
	// replace itself without end. It asks again after 60 s.
	if b := e.page("GET", "/ui/health", nil, 200).Body.String(); !strings.Contains(b, `<div id="status" hx-get="/ui/health" hx-trigger="every 60s, refresh" hx-swap="outerHTML">`) {
		t.Errorf("/ui/health: the block must refresh every 60 s and not on load: %s", b)
	}

	// A cached report is used whatever its age, still without running the doctor.
	e.srv.health.at = testNow.Add(-time.Hour)
	if body = e.dashboard(); calls != 1 || !strings.Contains(body, "All fine") || strings.Contains(body, "Checking the connections") {
		t.Errorf("cached report: doctor ran %d times, want 1", calls)
	}

	// Dry run: the banner says so; the line stays "All fine" without a dry badge.
	e.cfg.Mode = config.ModeDryRun
	e.finishRun("run", orchestrator.Stats{}, "")
	if b := e.health(); !strings.Contains(b, "All fine") || strings.Contains(b, ">dry<") || strings.Contains(b, `class="alert`) {
		t.Errorf("dry run: %s", b)
	}
	// Low disk space: the banner says why; the line has no verdict and there is no alert of its own.
	// The free space is only measured on Linux (internal/diskspace).
	e.cfg.LibraryRoot, e.cfg.MinFreeSpace = t.TempDir(), 1<<60
	if b := e.health(); runtime.GOOS == "linux" && (strings.Contains(b, "All fine") || strings.Contains(b, `role="alert"`) || !strings.Contains(b, "last check")) {
		t.Errorf("low space: %s", b)
	}
	e.cfg.MinFreeSpace = 0
	if live := e.page("GET", "/ui/live", nil, 200).Body.String(); strings.Contains(live, "hx-swap-oob") {
		t.Errorf("/ui/live swaps out of band:\n%s", live)
	}
	if b := e.page("GET", "/settings", nil, 200).Body.String(); !strings.Contains(b, `<a href="/doctor">Run all checks</a>`) {
		t.Error("Connections does not link the doctor")
	}
}

// airs adds a monitored series whose only episode airs at the given time.
func (e *env) airs(id int64, title string, at time.Time) {
	e.t.Helper()
	if err := e.st.UpsertSeries(context.Background(), store.Series{ID: id, TitleRomaji: title, AiringStatus: "RELEASING", Episodes: ptr(1),
		NextAiringEp: ptr(1), NextAiringAt: &at, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		e.t.Fatal(err)
	}
}

// The live block is replaced every 5 s; htmx restores the focus only to an element whose id
// survives the swap, so every link has one, built from the data and unique on the page.
func TestDashboardLiveLinksKeepIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	e.srv.now = func() time.Time { return now }
	e.airs(900, "Tomorrow Show", now.Add(24*time.Hour))
	fin := now.Add(-2 * time.Hour)
	for _, d := range []store.Download{
		{InfoHash: "bb", SeriesID: ptr(int64(130003)), EpFrom: ptr(1), State: store.DownloadCompleted, AddedAt: now.Add(-5 * time.Hour), FinishedAt: &fin},
		{InfoHash: "dd", SeriesID: ptr(int64(154587)), EpFrom: ptr(5), State: store.DownloadDownloading, AddedAt: now},
	} {
		if err := e.st.UpsertDownload(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	tag := regexp.MustCompile(`<(?:a|button)\b[^>]*>`)
	idOf := regexp.MustCompile(`\bid="([^"]+)"`)
	render := func() []string {
		t.Helper()
		var ids []string
		for _, m := range tag.FindAllString(e.page("GET", "/ui/live", nil, 200).Body.String(), -1) {
			sub := idOf.FindStringSubmatch(m)
			if sub == nil {
				t.Errorf("no id: %s", m)
				continue
			}
			ids = append(ids, sub[1])
		}
		return ids
	}
	first, second := render(), render()
	if len(first) < 2 { // download, feed
		t.Errorf("ids %v: want at least 2 links", first)
	}
	seen := map[string]bool{}
	for _, id := range first {
		if seen[id] {
			t.Errorf("id %q occurs twice in %v", id, first)
		}
		seen[id] = true
	}
	if !slices.Equal(first, second) {
		t.Errorf("ids differ between renders: %v, %v", first, second)
	}
}

// guideDays returns the week guide of the dashboard and its seven day columns, each from the rest
// of its class attribute on (`" aria-current="date">…` or ` empty">…`).
func (e *env) guideDays() (guide string, days []string) {
	e.t.Helper()
	body := e.dashboard()
	i := strings.Index(body, `<section class="guide" id="week">`)
	if i < 0 {
		e.t.Fatalf("no week guide in\n%s", body)
	}
	guide = body[i : i+strings.Index(body[i:], "</section>")]
	days = strings.Split(guide, `<li class="guide-day`)[1:]
	if len(days) != 7 {
		e.t.Fatalf("%d day columns, want 7 in\n%s", len(days), guide)
	}
	return guide, days
}

// guideSunday is the clock of the week guide tests: a Sunday, 12:00 UTC.
var guideSunday = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// The week guide shows today and the six days after it: on a Sunday the Sunday is the first column,
// the Saturday before is gone and the Wednesday after is there. Today is marked once, the "now" line
// sits after the episode that airs exactly now, an empty day is blank, and the scroll container is
// one a keyboard and a screen reader reach.
func TestDashboardWeekGuide(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	now := guideSunday
	e.srv.now = func() time.Time { return now }
	long := "Tensei Shitara Dainana Ouji Datta node, Kimama ni Majutsu wo Kiwamemasu"
	e.airs(901, "Saturday Show", time.Date(2026, 11, 28, 15, 30, 0, 0, time.UTC))
	e.airs(902, "Now Show", now)
	e.airs(903, "Later Show", now.Add(3*time.Hour))
	e.airs(904, long, time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)) // Wednesday
	e.airs(905, "Week After Show", time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC))

	guide, days := e.guideDays()
	for _, want := range []string{
		`<div class="guide-scroll" role="region" aria-labelledby="week-title" tabindex="0">`,
		`<h2 id="week-title">Next 7 days <span class="muted small">29 Nov – 5 Dec, times in UTC</span></h2>`,
		`<h3>Sun 29 <span class="guide-today">today</span></h3>`, `<h3>Wed 2</h3>`, `<h3>Sat 5</h3>`,
		`<p class="guide-now" aria-hidden="true">now 12:00</p>`, `href="/calendar"`,
		`<a class="slot unavailable" href="/series/904" title="` + long + `">`, `<span class="slot-when">16:00 · Ep 1</span>`,
		`<span class="slot-title">` + long + `</span>`,
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("missing %q in\n%s", want, guide)
		}
	}
	for _, gone := range []string{"Saturday Show", "Week After Show", "This week", ">nothing<"} {
		if strings.Contains(guide, gone) {
			t.Errorf("unexpected %q in the guide", gone)
		}
	}
	if n := strings.Count(e.dashboard(), `aria-current="date"`); n != 1 {
		t.Errorf("%d elements with aria-current=\"date\", want 1", n)
	}
	for i, day := range days {
		tag, _, _ := strings.Cut(day, ">")
		if today := strings.Contains(tag, `aria-current="date"`); today != (i == 0) {
			t.Errorf("day %d: aria-current = %v", i, today)
		}
		if has := strings.Contains(day, "guide-now"); has != (i == 0) {
			t.Errorf("day %d: \"now\" line = %v", i, has)
		}
		slots := strings.Count(day, `<a class="slot`)
		if want := []int{2, 0, 0, 1, 0, 0, 0}[i]; slots != want {
			t.Errorf("day %d: %d slots, want %d", i, slots, want)
		}
		empty := strings.HasPrefix(tag, ` empty"`)
		if empty != (slots == 0) || strings.Contains(day, `<span class="sr-only">Nothing airs`) != (slots == 0) {
			t.Errorf("day %d: class empty = %v with %d slots in\n%s", i, empty, slots, day)
		}
	}
	// The episode that airs exactly now has aired: it is wanted and above the line; the later one is below.
	today := days[0]
	nowShow, line, later := strings.Index(today, "Now Show"), strings.Index(today, "guide-now"), strings.Index(today, "Later Show")
	if nowShow < 0 || nowShow >= line || line >= later {
		t.Errorf("today: Now Show %d, line %d, Later Show %d in\n%s", nowShow, line, later, today)
	}

	// "Needs you" (the seeded series have no folder) comes before the guide, the live block after it.
	body := e.dashboard()
	needs, week, live := strings.Index(body, `id="needs-you"`), strings.Index(body, `id="week"`), strings.Index(body, `id="live"`)
	if needs < 0 || needs >= week || week >= live {
		t.Errorf("order: needs-you %d, week %d, live %d", needs, week, live)
	}
	for _, id := range []string{`id="week"`, `id="week-title"`} {
		if n := strings.Count(body, id); n != 1 {
			t.Errorf("%s is on the page %d times", id, n)
		}
	}
	// The live partial leaves the guide alone.
	if live := e.page("GET", "/ui/live", nil, 200).Body.String(); strings.Contains(live, "guide") {
		t.Error("the live partial carries the week guide")
	}
	css := readUI(t, "static/app.css")
	if !strings.Contains(css, ".guide-scroll { overflow-x: auto;") {
		t.Error("app.css: .guide-scroll does not scroll sideways by itself")
	}
}

// Each slot says its state in the owner's words beside the icon, in the box of that state; the
// engine's words stay out of the guide.
func TestDashboardWeekGuideStates(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return guideSunday }
	aired := guideSunday.Add(-2 * time.Hour)
	e.airs(911, "Disk Show", aired)
	e.airs(912, "Flight Show", aired)
	e.airs(913, "Wanted Show", aired)
	e.airs(914, "Future Show", guideSunday.Add(24*time.Hour))
	if err := e.st.ApplyEpisodeTransitions(context.Background(), []store.EpisodeTransition{
		{SeriesID: 911, Episode: 1, To: store.EpisodeOnDisk, Actor: "dispatch", At: aired},
		{SeriesID: 912, Episode: 1, To: store.EpisodeDownloading, Actor: "dispatch", At: aired},
	}); err != nil {
		t.Fatal(err)
	}
	guide, _ := e.guideDays()
	for id, c := range map[string][2]string{
		"911": {"present", "downloaded"}, "912": {"in_flight", "downloading"},
		"913": {"wanted", "wanted"}, "914": {"unavailable", "not aired yet"},
	} {
		re := regexp.MustCompile(`<a class="slot ` + c[0] + `" href="/series/` + id + `"[^>]*>(?s:.*?)<span class="slot-state"><svg[^>]*>.*?</svg>` + c[1] + `</span>\s*</a>`)
		if !re.MatchString(guide) {
			t.Errorf("series %s: no %s slot that says %q in\n%s", id, c[0], c[1], guide)
		}
	}
	for _, gone := range []string{"upcoming", "on disk", "queued"} {
		if strings.Contains(guide, gone) {
			t.Errorf("the engine's word %q is in the guide", gone)
		}
	}
}

// A day shows its first four entries by air time and links to the calendar for the rest; a day with
// four has no such link.
func TestDashboardWeekGuideCap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return guideSunday }
	monday, tuesday := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := range 6 {
		e.airs(int64(920+i), fmt.Sprintf("Monday %c", 'A'+i), monday.Add(time.Duration(i)*time.Hour))
	}
	for i := range 4 {
		e.airs(int64(930+i), fmt.Sprintf("Tuesday %c", 'A'+i), tuesday.Add(time.Duration(i)*time.Hour))
	}
	_, days := e.guideDays()
	mon, tue := days[1], days[2]
	if n := strings.Count(mon, `<a class="slot`); n != 4 {
		t.Errorf("Monday: %d slots, want 4", n)
	}
	if strings.Contains(mon, "Monday E") || strings.Contains(mon, "Monday F") || !strings.Contains(mon, "Monday D") {
		t.Errorf("Monday does not show its first four entries:\n%s", mon)
	}
	if !strings.Contains(mon, `<a class="small" href="/calendar?week=2026-11-30#day-2026-11-30">2 more</a>`) {
		t.Errorf("Monday: no link to the 2 more in\n%s", mon)
	}
	if n := strings.Count(tue, `<a class="slot`); n != 4 || strings.Contains(tue, "more</a>") {
		t.Errorf("Tuesday: %d slots or a \"more\" link in\n%s", n, tue)
	}
}

// Today is the first column whatever the time: the line is under the last episode of a day whose
// episodes have all aired, and alone on a day without one, which says so to a screen reader.
func TestDashboardWeekGuideEdges(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		now           time.Time
		show          time.Time
		lineAfterSlot bool
	}{
		{"all aired", time.Date(2026, 11, 29, 23, 59, 59, 0, time.UTC), time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC), true},
		{"empty today", time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.srv.now = func() time.Time { return c.now }
			e.airs(901, "The Show", c.show)
			guide, days := e.guideDays()
			if n := strings.Count(guide, `aria-current="date"`); n != 1 {
				t.Errorf("%d days marked as today, want 1", n)
			}
			if n := strings.Count(guide, "guide-now"); n != 1 {
				t.Errorf("%d \"now\" lines, want 1", n)
			}
			day := days[0]
			if tag, _, _ := strings.Cut(day, ">"); !strings.Contains(tag, `aria-current="date"`) || !strings.Contains(day, `Sun 29 <span class="guide-today">today</span>`) {
				t.Errorf("the first day is not today:\n%s", day)
			}
			line, slot := strings.Index(day, "guide-now"), strings.Index(day, "The Show")
			if line < 0 || (slot >= 0 && slot < line) != c.lineAfterSlot {
				t.Errorf("line %d, slot %d in\n%s", line, slot, day)
			}
			if empty := slot < 0; empty != strings.HasPrefix(day, ` empty" aria-current="date">`) ||
				empty != strings.Contains(day, `<span class="sr-only">Nothing airs today</span>`) {
				t.Errorf("today without an episode is not marked empty:\n%s", day)
			}
		})
	}
}

// Seven days without an episode show the empty state instead of seven empty columns.
func TestDashboardWeekGuideEmpty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.airs(901, "Later Show", testNow.Add(8*24*time.Hour))
	body := e.dashboard()
	for _, want := range []string{`<section class="guide" id="week">`, `<div class="empty"><strong>Nothing airs in the next 7 days.</strong>`,
		"No monitored series has a dated episode in the next 7 days.", `<a class="btn" href="/calendar">Open the calendar</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{"guide-scroll", "guide-day", "guide-now", `aria-current="date"`} {
		if strings.Contains(body, gone) {
			t.Errorf("unexpected %q", gone)
		}
	}
}

func TestDiagnosticsConflictsPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	if _, err := e.st.RecordIDConflict(context.Background(), store.IDConflict{Kind: store.ConflictTaken, Namespace: "anilist",
		ExternalID: "154587", SeriesID: 130003, OtherSeriesID: 154587, Source: "list:mal", Detail: "sources disagree"}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/diagnostics/conflicts", nil, 200).Body.String()
	for _, want := range []string{`id="other-conflicts"`, "sources disagree", "/dismiss"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(e.dashboard(), "sources disagree") {
		t.Error("non-holding conflict on the dashboard")
	}
}

// The status block that /ui/health replaces carries no live role: the page has one empty
// live region outside it, which only the answer to the page's first request fills, once.
func TestStatusAnnouncedOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	fail := doctor.Result{Name: "qbittorrent", Status: doctor.Fail, Detail: "refused"}
	e.health(fail, doctor.Result{Name: "jellyfin", Status: doctor.Fail, Detail: "refused"})
	e.finishRun("run", orchestrator.Stats{}, "boom")
	refresh := e.page("GET", "/ui/health", nil, 200).Body.String()
	for _, gone := range []string{`role="alert"`, `role="status"`, "aria-live", "hx-swap-oob", "status-say"} {
		if strings.Contains(refresh, gone) {
			t.Errorf("refresh: unexpected %q in %s", gone, refresh)
		}
	}
	if !strings.Contains(refresh, `class="alert bad"`) || !strings.Contains(refresh, `class="runline"`) {
		t.Errorf("refresh: the failures lost their look: %s", refresh)
	}

	first := e.page("GET", "/ui/health?first=1", nil, 200).Body.String()
	// innerHTML, not "true" (outerHTML): the region in the page since load stays and only its
	// text changes; a new node that already holds the text is not reliably announced.
	want := `<p id="status-say" class="sr-only" role="status" hx-swap-oob="innerHTML">2 things are not working: qbittorrent, jellyfin. The last check failed.</p>`
	if !strings.Contains(first, want) || strings.Contains(first, `hx-swap-oob="true"`) {
		t.Errorf("first: missing %q in %s", want, first)
	}
	if block, _, _ := strings.Cut(first, `id="status-say"`); strings.Contains(block, `role="`) {
		t.Errorf("first: the block has a live role: %s", block)
	}

	body := e.dashboard()
	if n := strings.Count(body, `id="status-say"`); n != 1 {
		t.Fatalf("dashboard: %d status-say, want 1", n)
	}
	if !strings.Contains(body, `<p id="status-say" class="sr-only" role="status"></p>`) {
		t.Errorf("dashboard: status-say is not an empty status region")
	}
	start := strings.Index(body, `<div id="status"`)
	end := start + strings.Index(body[start:], `class="runline"`)
	end += strings.Index(body[end:], "</div>")
	if say := strings.Index(body, `id="status-say"`); start < 0 || say < end {
		t.Errorf("dashboard: status-say at %d is inside #status (%d to %d)", say, start, end)
	}

	// Nothing wrong: the first answer leaves the region alone.
	e.srv.o.Doctor = func(context.Context) *doctor.Report { return &doctor.Report{} }
	e.srv.health = nil
	e.finishRun("run", orchestrator.Stats{}, "")
	if b := e.page("GET", "/ui/health?first=1", nil, 200).Body.String(); strings.Contains(b, "hx-swap-oob") {
		t.Errorf("all fine: first answer fills the region: %s", b)
	}
}

// TestLivePollInterval: the live block asks again every 60 s when idle and every 15 s
// while something downloads; static/poll.js sends the poll, not htmx's "every".
func TestLivePollInterval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	page := e.page("GET", "/", nil, 200).Body.String()
	if !strings.Contains(page, `hx-trigger="poll"`) || !strings.Contains(page, "/static/poll.js") || strings.Contains(page, "every 5s") {
		t.Errorf("dashboard does not poll through poll.js:\n%s", page)
	}
	if b := e.page("GET", "/ui/live", nil, 200).Body.String(); !strings.Contains(b, `data-poll="60"`) {
		t.Errorf("idle: no 60 s interval:\n%s", b)
	}
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "dd", SeriesID: ptr(int64(154587)),
		State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if b := e.page("GET", "/ui/live", nil, 200).Body.String(); !strings.Contains(b, `data-poll="15"`) {
		t.Errorf("downloading: no 15 s interval:\n%s", b)
	}
}
