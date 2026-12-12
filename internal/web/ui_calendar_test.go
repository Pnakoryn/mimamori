// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func TestCalendarPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	// Frieren: episode 5 airs in two days, episode 4 aired five days ago and was seen then.
	next := testNow.Add(48 * time.Hour)
	fr := store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV", AiringStatus: "RELEASING", Episodes: ptr(6),
		NextAiringEp: ptr(5), NextAiringAt: &next, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}
	if err := e.st.UpsertSeries(ctx, fr); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: evilHash, Source: "nyaa", Title: "[Grp] Frieren - 04",
		PubDate: ptr(testNow.Add(-5 * 24 * time.Hour)), FirstSeen: testNow}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseMatch(ctx, evilHash, store.ReleaseMatch{SeriesID: ptr(int64(154587)),
		EpFrom: ptr(4), EpTo: ptr(4)}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "aa", SeriesID: ptr(int64(154587)), EpFrom: ptr(4), EpTo: ptr(4),
		State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyEpisodeTransitions(ctx, []store.EpisodeTransition{{SeriesID: 154587, Episode: 4,
		To: store.EpisodeDownloading, Actor: "dispatch", At: testNow}}); err != nil {
		t.Fatal(err)
	}
	// An unmonitored series stays off the calendar.
	off := store.Series{ID: 7, TitleRomaji: "Hidden Show", AiringStatus: "RELEASING", NextAiringEp: ptr(1),
		NextAiringAt: &next, ListStatus: "CURRENT", UpdatedAt: testNow}
	if err := e.st.UpsertSeries(ctx, off); err != nil {
		t.Fatal(err)
	}

	// testNow is Monday 2026-10-19: episode 4 (released) is in the week before, 5 in this one.
	body := e.page("GET", "/calendar", nil, 200).Body.String() +
		e.page("GET", "/calendar?week=2026-10-12", nil, 200).Body.String() +
		e.page("GET", "/calendar?week=2026-10-26", nil, 200).Body.String()
	for _, w := range []string{"<h1>Calendar</h1>", `href="/series/154587"`,
		`<a class="slot in_flight" href="/series/154587"`, `<a class="slot unavailable" href="/series/154587"`,
		"dates estimated", `<a href="/calendar"`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q in\n%s", w, body)
		}
	}
	// The slot says its state in words beside the icon: the downloading episode is the in-flight slot,
	// the one that has not aired the dashed one.
	for class, word := range map[string]string{"slot in_flight": "downloading", "slot unavailable": "not aired yet"} {
		re := regexp.MustCompile(`<a class="` + class + `"[^>]*>(?s:.*?)<span class="slot-state"><svg[^>]*>.*?</svg>` + word + `</span>\s*</a>`)
		if !re.MatchString(body) {
			t.Errorf("no %q that says %s in\n%s", class, word, body)
		}
	}
	if strings.Contains(body, "Hidden Show") {
		t.Error("an unmonitored series is on the calendar")
	}
	// Episode 6 is the last: no episode 7 is projected.
	if strings.Contains(body, "Ep 7<") {
		t.Error("projected beyond the episode count")
	}
}

// A week and a month without an entry are the empty state with a link to the next period.
func TestCalendarEmpty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) } // a Wednesday
	week := e.page("GET", "/calendar", nil, 200).Body.String()
	for _, w := range []string{`<div class="empty"><strong>Nothing airs this week.</strong><p>No monitored series has a dated episode in this week.</p><a class="btn" href="/calendar?week=2026-12-07">Next week</a></div>`,
		"Monitored series without a dated episode in this week: 2."} {
		if !strings.Contains(week, w) {
			t.Errorf("empty week misses %q", w)
		}
	}
	if strings.Contains(week, "guide-day") {
		t.Error("an empty week draws its days")
	}
	month := e.page("GET", "/calendar?view=month", nil, 200).Body.String()
	if w := `<div class="empty"><strong>Nothing airs in December 2026.</strong><p>No monitored series has a dated episode in this month.</p><a class="btn" href="/calendar?view=month&amp;month=2027-01">Next month</a></div>`; !strings.Contains(month, w) {
		t.Errorf("empty month misses %q", w)
	}
	if strings.Contains(month, `class="month"`) {
		t.Error("an empty month draws its grid")
	}
}

// calendarSeries stores a monitored series whose next episode airs at at.
func calendarSeries(t *testing.T, e *env, id int64, title string, ep int, at time.Time) {
	t.Helper()
	if err := e.st.UpsertSeries(context.Background(), store.Series{ID: id, TitleRomaji: title, CoverURL: "https://x/y.jpg", AiringStatus: "RELEASING", Episodes: ptr(ep),
		NextAiringEp: ptr(ep), NextAiringAt: &at, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
}

// dayItem is the li of a day with the id day-<date>, up to its closing tag.
func dayItem(t *testing.T, body, date string) string {
	t.Helper()
	m := regexp.MustCompile(`<li class="[^"]*"[^>]* id="day-` + date + `"[^>]*>(?s:.*?)</li>`).FindString(body)
	if m == "" {
		t.Fatalf("no li with id day-%s", date)
	}
	return m
}

// The week view: the guide's seven day columns, past days muted, today marked once, no covers.
func TestCalendarWeek(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.srv.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) }              // a Wednesday
	calendarSeries(t, e, 130003, "Bocchi", 1, time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC))           // Monday
	calendarSeries(t, e, 154587, "Sousou no Frieren", 1, time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)) // Wednesday, aired
	calendarSeries(t, e, 3, "Dandadan", 1, time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC))              // Friday
	if err := e.st.SetSeriesCoverFile(ctx, 154587, "https://x/y.jpg", "154587.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyEpisodeTransitions(ctx, []store.EpisodeTransition{{SeriesID: 130003, Episode: 1,
		To: store.EpisodeOnDisk, Actor: "scan", At: testNow}}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	if n := strings.Count(body, `<li class="guide-day`); n != 7 {
		t.Errorf("days = %d, want 7", n)
	}
	for i := range 7 {
		dayItem(t, body, time.Date(2026, 11, 23+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly))
	}
	for date, want := range map[string]struct{ past, today bool }{
		"2026-11-23": {past: true}, "2026-11-24": {past: true}, "2026-11-25": {today: true}, "2026-11-27": {},
	} {
		li := dayItem(t, body, date)
		if strings.Contains(li, `class="guide-day past`) != want.past {
			t.Errorf("%s: past = %v, want %v: %s", date, !want.past, want.past, li)
		}
		if strings.Contains(li, `aria-current="date"`) != want.today || strings.Contains(li, ">today<") != want.today {
			t.Errorf("%s: today mark, want %v: %s", date, want.today, li)
		}
	}
	for date, slot := range map[string]string{"2026-11-23": `class="slot present"`, "2026-11-25": `class="slot wanted"`, "2026-11-27": `class="slot unavailable"`} {
		if !strings.Contains(dayItem(t, body, date), slot) {
			t.Errorf("%s has no %s", date, slot)
		}
	}
	if n := strings.Count(body, `aria-current="date"`); n != 1 {
		t.Errorf("aria-current=date %d times, want 1", n)
	}
	if !strings.Contains(body, `<a href="/calendar" aria-current="page">Week</a>`) {
		t.Error("the Week tab is not current")
	}
	for _, gone := range []string{"<img", "<details", "Date from", ">This week<"} {
		if strings.Contains(body, gone) {
			t.Errorf("the current week contains %q", gone)
		}
	}
	for _, w := range []string{`href="/calendar?week=2026-11-16">`, "Previous week</a>", `<a class="btn" href="/calendar?week=2026-11-30">Next week`,
		`<h2 id="week-title">23 – 29 Nov 2026</h2>`, "times in UTC"} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	ahead := e.page("GET", "/calendar?week=2026-12-16", nil, 200).Body.String()
	if !strings.Contains(ahead, `<a class="btn" href="/calendar#day-2026-11-25">This week</a>`) || strings.Contains(ahead, `aria-current="date"`) {
		t.Error("three weeks ahead: no This week button, or today marked")
	}
	if g := e.page("GET", "/calendar?week=garbage", nil, 200).Body.String(); g != body {
		t.Error("?week=garbage differs from the default")
	}
	if g := e.page("GET", "/calendar?view=nonsense", nil, 200).Body.String(); g != body {
		t.Error("an unknown view differs from the week")
	}
}

// An entry's muted line: the planned group and "estimated date" for a projected date; nothing for an airing
// date without a group.
func TestCalendarEntryDetail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.srv.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) }
	aired := time.Date(2026, 11, 17, 15, 0, 0, 0, time.UTC) // episode 5, projected to the 24th
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", AiringStatus: "RELEASING", Episodes: ptr(12),
		NextAiringEp: ptr(4), NextAiringAt: &aired, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	calendarSeries(t, e, 130003, "Bocchi", 1, time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)) // airs
	if err := e.st.SetGroupLock(ctx, 154587, "SubsPlease", testNow); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	if li := dayItem(t, body, "2026-11-24"); !strings.Contains(li, `<p class="muted small">SubsPlease (locked) · estimated date</p>`) {
		t.Errorf("the projected entry has no detail line: %s", li)
	}
	if li := dayItem(t, body, "2026-11-26"); strings.Contains(li, `<p class="muted small">`) {
		t.Errorf("an airing entry without a group has a detail line: %s", li)
	}
	if strings.Contains(e.page("GET", "/", nil, 200).Body.String(), "estimated date") {
		t.Error("the dashboard's guide shows the calendar's detail line")
	}
}

// The month view: the weeks of December 2026, today marked, three compact slots a cell and the legend.
func TestCalendarMonth(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.srv.now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) } // a Wednesday
	// Five series air on Friday the 11th; Bocchi aired on the 1st and is on disk.
	for i := range 5 {
		calendarSeries(t, e, int64(10+i), fmt.Sprintf("Show %d", i), 1, time.Date(2026, 12, 11, 10+i, 0, 0, 0, time.UTC))
	}
	calendarSeries(t, e, 130003, "Bocchi", 1, time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC))
	if err := e.st.ApplyEpisodeTransitions(ctx, []store.EpisodeTransition{{SeriesID: 130003, Episode: 1,
		To: store.EpisodeOnDisk, Actor: "scan", At: testNow}}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar?view=month&month=2026-12", nil, 200).Body.String()
	for _, w := range []string{`<h2 id="week-title">December 2026</h2>`, `<a href="/calendar?view=month" aria-current="page">Month</a>`,
		`<a href="/calendar">Week</a>`, `href="/calendar?view=month&amp;month=2026-11">`, "Previous month</a>",
		`<a class="btn" href="/calendar?view=month&amp;month=2027-01">Next month`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(body, ">This month<") {
		t.Error("This month button on the current month")
	}
	grid := regexp.MustCompile(`<ol class="month"(?s:.*?)</ol>`).FindString(body)
	items := regexp.MustCompile(`<li class="([^"]*)" id="day-([0-9-]+)"([^>]*)>`).FindAllStringSubmatch(grid, -1)
	if len(items) != 35 {
		t.Fatalf("month items = %d, want 35", len(items))
	}
	if items[0][2] != "2026-11-30" || !strings.Contains(items[0][1], "out") {
		t.Errorf("first item %q, want 30 November with the class out", items[0][0])
	}
	if items[34][2] != "2027-01-03" {
		t.Errorf("last item %s, want 2027-01-03", items[34][2])
	}
	if items[2][2] != "2026-12-02" || items[2][3] != ` aria-current="date"` || strings.Count(body, `aria-current="date"`) != 1 {
		t.Errorf("today is not the one item with aria-current=date: %q", items[2][0])
	}
	if !strings.Contains(items[1][1], "past") || strings.Contains(items[1][1], "out") {
		t.Errorf("1 December: classes %q, want past and not out", items[1][1])
	}
	if !strings.Contains(body, `<span class="sr-only">Tuesday </span>1<span class="sr-only"> December</span>`) {
		t.Error("the day heading has no full date for a screen reader")
	}
	friday := dayItem(t, body, "2026-12-11")
	if n := strings.Count(friday, `class="slot compact`); n != 3 {
		t.Errorf("the day with five entries shows %d compact slots, want 3", n)
	}
	if !strings.Contains(friday, `<a class="small" href="/calendar?week=2026-12-11#day-2026-12-11">2 more</a>`) {
		t.Errorf("no link to the 2 more entries: %s", friday)
	}
	slots := regexp.MustCompile(`<a class="slot compact ([a-z_]*)"(?s:.*?)</a>`).FindAllStringSubmatch(body, -1)
	if len(slots) != 4 {
		t.Errorf("compact slots = %d, want 4", len(slots))
	}
	for _, s := range slots {
		word := map[string]string{"present": "downloaded", "unavailable": "not aired yet"}[s[1]]
		if word == "" || !strings.Contains(s[0], `<span class="sr-only">`+word+` </span>`) {
			t.Errorf("a compact slot without its state word for a screen reader: %s", s[0])
		}
	}
	legend := regexp.MustCompile(`<ul class="legend month-legend small"(?s:.*?)</ul>`).FindString(body)
	words := regexp.MustCompile(`</span>([^<]+)</li>`).FindAllStringSubmatch(legend, -1)
	if len(words) != 2 || words[0][1] != "downloaded" || words[1][1] != "not aired yet" {
		t.Errorf("legend %q, want downloaded and not aired yet", words)
	}

	if g := e.page("GET", "/calendar?view=month", nil, 200).Body.String(); g != body {
		t.Error("view=month differs from the current month")
	}
	if g := e.page("GET", "/calendar?view=month&month=nonsense", nil, 200).Body.String(); g != body {
		t.Error("an unparsable month differs from the current month")
	}
	far := e.page("GET", fmt.Sprintf("/calendar?view=month&month=%d-01", 2026+api.CalendarMaxYears+1), nil, 200).Body.String()
	if !strings.Contains(far, fmt.Sprintf("The month %d-01 is more than %d years from today; showing the current month.", 2026+api.CalendarMaxYears+1, api.CalendarMaxYears)) ||
		!strings.Contains(far, `<h2 id="week-title">December 2026</h2>`) {
		t.Error("a month beyond the bound is not refused with the notice")
	}
	// Another month: the This month button, and the month's own link in the tab.
	jan := e.page("GET", "/calendar?view=month&month=2027-01", nil, 200).Body.String()
	for _, w := range []string{`<a class="btn" href="/calendar?view=month">This month</a>`, `<a href="/calendar?week=2027-01-01">Week</a>`,
		`<a href="/calendar?view=month&amp;month=2027-01" aria-current="page">Month</a>`} {
		if !strings.Contains(jan, w) {
			t.Errorf("January misses %q", w)
		}
	}
	if strings.Contains(jan, `aria-current="date"`) {
		t.Error("today marked in another month")
	}
	// A month of six weeks (August 2027 starts on a Sunday) and one of four (February 2027 starts on a Monday).
	calendarSeries(t, e, 20, "August Show", 1, time.Date(2027, 8, 15, 12, 0, 0, 0, time.UTC))
	calendarSeries(t, e, 21, "February Show", 1, time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC))
	aug := e.page("GET", "/calendar?view=month&month=2027-08", nil, 200).Body.String()
	if n := strings.Count(aug, `<li class="month-day`); n != 42 {
		t.Errorf("August 2027 has %d cells, want 42", n)
	}
	feb := e.page("GET", "/calendar?view=month&month=2027-02", nil, 200).Body.String() // 1 Feb 2027 is a Monday
	if n := strings.Count(feb, `<li class="month-day`); n != 28 {
		t.Errorf("February 2027 has %d cells, want 28", n)
	}
}

// Switching views keeps the place: the Month tab of a week is the month of its Monday.
func TestCalendarViewTabs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	if body := e.page("GET", "/calendar?week=2027-01-04", nil, 200).Body.String(); !strings.Contains(body, `<a href="/calendar?view=month&amp;month=2027-01">Month</a>`) {
		t.Error("the Month tab of the week of 4 January does not link to January")
	}
	if body := e.page("GET", "/calendar?week=2027-01-06", nil, 200).Body.String(); !strings.Contains(body, `<a href="/calendar?week=2027-01-04" aria-current="page">Week</a>`) {
		t.Error("the Week tab does not keep the shown week")
	}
	if body := e.page("GET", "/calendar?week=2026-12-28", nil, 200).Body.String(); !strings.Contains(body, `<a href="/calendar?view=month">Month</a>`) {
		t.Error("the Month tab of a week whose Monday is in the current month does not link to the current month")
	}
	// The current week starts on Monday 30 November: its Month tab is still the month of today.
	if body := e.page("GET", "/calendar", nil, 200).Body.String(); !strings.Contains(body, `<a href="/calendar?view=month">Month</a>`) {
		t.Error("the Month tab of the current week does not link to the current month")
	}
}

// A day's number in the month grid is a link to its week: it is as large as the smallest click target,
// not the width of one digit.
func TestMonthDayLinkIsATarget(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	if !strings.Contains(css, "\n.month-day h3 a { display: inline-block; min-height: var(--target-min); padding: 0 var(--s2); margin: 0 calc(-1 * var(--s2));") {
		t.Error("the day link of the month grid has no minimum size")
	}
}

// The calendar's CSS: no panel per day, no outline for today, no opacity; up to 62rem of the page column the month is the agenda list.
func TestCalendarDesktopLayout(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	if strings.Contains(css, ".week .day") || strings.Contains(css, ".week {") {
		t.Error("css has a panel per day")
	}
	start, end := strings.Index(css, "/* ---- Slot: one airing"), strings.Index(css, "/* ---- Wide screens")
	if start < 0 || end < start {
		t.Fatalf("no slot block before the wide-screen block (%d, %d)", start, end)
	}
	block := css[start:end]
	if strings.Contains(block, "opacity") {
		t.Error("opacity in the calendar, slot or guide blocks")
	}
	for _, m := range regexp.MustCompile(`([^{};]+)\{([^}]*)\}`).FindAllStringSubmatch(block, -1) {
		if (strings.Contains(m[1], "day") || strings.Contains(m[1], "month")) && strings.Contains(m[2], "outline") {
			t.Errorf("an outline rule for a calendar day: %s", m[0])
		}
	}
	for _, w := range []string{".month-head, .month { display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); }",
		".month-day { min-width: 0; min-height: calc(4 * var(--s6)); }"} {
		if !strings.Contains(css, w) {
			t.Errorf("css misses %q", w)
		}
	}
	var oneCol, outHidden bool
	for _, b := range mediaBlocks(css, "@container page (max-width: 62rem) {") {
		for _, m := range regexp.MustCompile(`([^{};]+)\{([^}]*)\}`).FindAllStringSubmatch(b, -1) {
			sel, decl := strings.TrimSpace(m[1]), m[2]
			if sel == ".month" && strings.Contains(decl, "grid-template-columns: minmax(0, 1fr)") {
				oneCol = true
			}
			if strings.Contains(sel, ".month-day.out") && strings.Contains(decl, "display: none") {
				outHidden = true
			}
		}
	}
	if !oneCol || !outHidden {
		t.Errorf("up to 62rem of the page column: month one column %v, out days hidden %v", oneCol, outHidden)
	}
}

// mediaBlocks is the text of every block of css that opens with head, up to its closing brace.
func mediaBlocks(css, head string) []string {
	var blocks []string
	for rest := css; ; {
		i := strings.Index(rest, head)
		if i < 0 {
			return blocks
		}
		rest = rest[i:]
		depth, end := 0, len(rest)
		for j, r := range rest {
			if r == '{' {
				depth++
			} else if r == '}' {
				if depth--; depth == 0 {
					end = j
					break
				}
			}
		}
		blocks = append(blocks, rest[:end])
		rest = rest[end:]
	}
}

// calendarDays builds n consecutive days from any start day; Past marks the days before the clock's.
func TestCalendarDays(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) } // a Wednesday
	start := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)                                 // a Tuesday
	d, err := e.srv.calendarDays(context.Background(), start, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Days) != 7 || !d.End.Equal(start.AddDate(0, 0, 6)) {
		t.Fatalf("%d days ending %s, want 7 ending 2026-11-30", len(d.Days), d.End)
	}
	for i, day := range d.Days {
		if want := start.AddDate(0, 0, i); !day.Date.Equal(want) {
			t.Errorf("day %d: %s, want %s", i, day.Date, want)
		}
		if day.Past != (i == 0) || day.Today != (i == 1) {
			t.Errorf("day %d: past %v, today %v", i, day.Past, day.Today)
		}
	}
}

// An empty day of the week guide has the class "empty", which is also the empty-state box (dashed border,
// padding, children at their own width): the guide takes that box off again, before the rule that draws the
// rule between two days.
// The month's legend is laid out by its own class. A rule on ".legend li" or "ul.legend" would also hit
// the series page's "left out" list (ul.legend.plain), whose items are sentences with a link in them.
func TestMonthLegendRulesAreScoped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	css := readUI(t, "static/app.css")
	if !strings.Contains(css, "\n.month-legend li { display: inline-flex;") {
		t.Error("no layout rule for the items of .month-legend")
	}
	for _, sel := range []string{"\n.legend li", "\nul.legend", "\n.legend > li"} {
		if strings.Contains(css, sel) {
			t.Errorf("app.css has the unscoped rule %q; it also styles the series page's left-out list", strings.TrimSpace(sel))
		}
	}
	if body := e.page("GET", "/calendar?view=month", nil, 200).Body.String(); strings.Contains(body, `class="month"`) &&
		!strings.Contains(body, `<ul class="legend month-legend small"`) {
		t.Error("the month view's legend lacks the class month-legend")
	}
}

func TestGuideEmptyDayIsNotTheEmptyStateBox(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	reset := strings.Index(css, "\n.guide-day.empty { display: block; justify-items: normal; padding: 0; border: 0; border-radius: 0; }")
	joined := strings.Index(css, "\n.guide-day + .guide-day {")
	if reset < 0 || joined < 0 || reset > joined {
		t.Errorf("no reset of the empty-state box on .guide-day.empty before the rule between days (reset at %d, rule at %d)", reset, joined)
	}
}

// Up to 40rem of the page column the week guide is an agenda list: the box does not scroll sideways and empty days are hidden.
func TestGuidePhoneLayout(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	blocks := mediaBlocks(css, "@container page (max-width: 40rem) {")
	rule := regexp.MustCompile(`([^{};]+)\{([^}]*)\}`)
	hides, scrolls := false, false
	for _, b := range blocks {
		for _, m := range rule.FindAllStringSubmatch(b, -1) {
			sel, decl := m[1], m[2]
			if strings.Contains(sel, ".guide-day.empty") && strings.Contains(decl, "display: none") {
				hides = true
			}
			if strings.Contains(sel, ".guide-scroll") && strings.Contains(decl, "overflow-x: auto") {
				scrolls = true
			}
		}
	}
	if len(blocks) == 0 || !hides {
		t.Errorf("no rule inside a page container max-width: 40rem block hides .guide-day.empty (%d blocks)", len(blocks))
	}
	if scrolls {
		t.Error("a page container max-width: 40rem block leaves overflow-x: auto on .guide-scroll")
	}
	if !strings.Contains(css, ".guide-scroll { overflow-x: visible; }") {
		t.Error("the phone layout does not stop .guide-scroll scrolling sideways")
	}
}

// A week whose entries are all estimated says so once in the heading row, not under each entry.
func TestCalendarAllEstimatedOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) }
	aired := time.Date(2026, 11, 17, 15, 0, 0, 0, time.UTC)
	if err := e.st.UpsertSeries(context.Background(), store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", AiringStatus: "RELEASING",
		Episodes: ptr(12), NextAiringEp: ptr(4), NextAiringAt: &aired, ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	if n := strings.Count(body, "dates estimated"); n != 1 || strings.Contains(body, "estimated date") {
		t.Errorf("want \"dates estimated\" once and no \"estimated date\": %d\n%s", n, mainOf(t, body))
	}
}
