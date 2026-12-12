// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The airing calendar shows the episodes of the monitored series around today with
// their ledger state. It reads only what the database holds: the next airing episode the
// metadata sync stored on each series, and the upload times of the releases seen so far. No
// request leaves the server for it.

const (
	weekly = 7 * 24 * time.Hour
)

// calendarEntry is one episode on the calendar.
type calendarEntry struct {
	SeriesID int64
	Title    string
	Episode  int
	At       time.Time
	// Basis says where At comes from: "airs" (the metadata's next airing episode),
	// "projected" (a week after the previous one), "released" (the first release seen),
	// "estimated" (a week before the next airing episode, no release seen yet).
	Basis string
	// State is the ledger state, or "upcoming" for an episode that has not aired and has no row.
	State string
	// Group is the release group the planner would pick, GroupLocked whether the series is
	// locked to it. Empty when the series has neither a lock nor a group priority.
	Group       string
	GroupLocked bool
}

// Detail is what the calendar page knows about the entry beyond its slot, parts joined by " · ":
// the planned group and whether the date is an estimate. "" when there is neither.
func (c calendarEntry) Detail() string { return c.DetailFor(false) }

// Estimated says the entry's date is a projection or an estimate.
func (c calendarEntry) Estimated() bool { return c.Basis == "projected" || c.Basis == "estimated" }

// DetailFor is Detail, leaving out "estimated date" when the period's heading says it for all
// entries (allEstimated).
func (c calendarEntry) DetailFor(allEstimated bool) string {
	var parts []string
	if g := c.PlannedGroup(); g != "" {
		parts = append(parts, g)
	}
	if c.Estimated() && !allEstimated {
		parts = append(parts, "estimated date")
	}
	return strings.Join(parts, " · ")
}

// Label is the state in the owner's words, for the web only: the REST API and the agent tools
// keep the State values.
func (c calendarEntry) Label() string {
	switch c.State {
	case string(ledger.OnDisk):
		return "downloaded"
	case string(ledger.Upgrading):
		return "downloaded, upgrading"
	case "upcoming":
		return "not aired yet"
	}
	return strings.ReplaceAll(c.State, "_", " ")
}

// Kind is the state as the episode tape names it (docs/UI.md): it is the class of the entry's
// slot and picks its icon. A state the tape has no name for is "": a plain slot without an icon.
func (c calendarEntry) Kind() string {
	if c.State == "upcoming" {
		return epUnavailable
	}
	switch store.EpisodeState(c.State) {
	case store.EpisodeOnDisk, store.EpisodeUpgrading:
		return epPresent
	case store.EpisodeDownloading:
		return epInFlight
	case store.EpisodeWanted:
		return epWanted
	case store.EpisodeSkipped:
		return epSkipped
	case store.EpisodeBlocked:
		return epBlocked
	case store.EpisodeAcquiredRemoved:
		return epRemoved
	default:
		return ""
	}
}

// calendarDay groups the entries of one UTC day.
type calendarDay struct {
	Date  time.Time
	Today bool
	// Past says the day is before today, Out that it is outside the shown month (month view).
	Past, Out bool
	Entries   []calendarEntry
	// NowAt is where the week guide draws its "now" line on today: before the entry with this
	// index, which is the first one that has not aired; after the last one when it is len(Entries).
	NowAt int
}

// Shown is the entries the week guide draws on the day: the first limit by air time, all of them
// when limit is 0.
func (d calendarDay) Shown(limit int) []calendarEntry {
	if limit > 0 && len(d.Entries) > limit {
		return d.Entries[:limit]
	}
	return d.Entries
}

// More is the number of entries Shown leaves out.
func (d calendarDay) More(limit int) int { return len(d.Entries) - len(d.Shown(limit)) }

// guideView is the argument of the partial "guidedays": the days, the render time for the "now"
// line, the most entries a day shows (0: all), and whether it is the calendar page (Page: each day
// has its id "day-YYYY-MM-DD" and each entry its Detail line).
type guideView struct {
	Days  []calendarDay
	Now   time.Time
	Limit int
	Page  bool
	// AllEstimated: every entry of the days is estimated, which the period's heading says once.
	AllEstimated bool
}

// Guide is the days for the partial "guidedays", each showing at most limit entries (0: all).
func (d calendarData) Guide(limit int) guideView {
	return guideView{Days: d.Days, Now: d.Now, Limit: limit}
}

// PageGuide is the days for the partial "guidedays" on the calendar page: all entries, with ids and details.
func (d calendarData) PageGuide() guideView {
	return guideView{Days: d.Days, Now: d.Now, Page: true, AllEstimated: d.AllEstimated()}
}

// AllEstimated is true when the period has entries and every one has an estimated date.
func (d calendarData) AllEstimated() bool {
	n := 0
	for _, day := range d.Days {
		if day.Out {
			continue
		}
		for _, e := range day.Entries {
			if !e.Estimated() {
				return false
			}
			n++
		}
	}
	return n > 0
}

// monthLimit is the most entries a cell of the month view shows; a link to its week has the rest.
const monthLimit = 3

type calendarData struct {
	// Now is the time the week was built at (UTC).
	Now  time.Time
	Days []calendarDay
	// Start and End are the first and last day of the shown days; Prev and Next the
	// Monday dates of the neighbouring weeks (the guide and the week view).
	Start, End, Prev, Next time.Time
	// StartLayout formats Start: the month when the week crosses one, the year too when it
	// crosses a year.
	StartLayout string
	// Series is the number of monitored series without any dated episode in the window.
	Quiet int
	// Notice is a form error: the requested week was refused.
	Notice string

	// The calendar page: the view (Month or the week), the period in words, its unit ("week",
	// "month"), the links of the period row and the view tabs, and whether the period is the
	// current one.
	Month                     bool
	Period, Unit              string
	PrevURL, NextURL, ThisURL string
	WeekURL, MonthURL         string
	Current                   bool
	MonthLimit                int
}

// Weekdays are the column heads of the month view.
func (calendarData) Weekdays() []string {
	return []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
}

// Legend is one entry per state the month view shows (the first of each, in the tape's order of
// kinds), for the legend under the grid: there the slots carry the state word only for a screen reader.
func (d calendarData) Legend() []calendarEntry {
	order := []string{epPresent, epInFlight, epWanted, epRemoved, epSkipped, epBlocked, epUnavailable, ""}
	var out []calendarEntry
	for _, day := range d.Days {
		for _, e := range day.Shown(d.MonthLimit) {
			if !slices.ContainsFunc(out, func(o calendarEntry) bool { return o.Label() == e.Label() }) {
				out = append(out, e)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return slices.Index(order, out[i].Kind()) < slices.Index(order, out[j].Kind())
	})
	return out
}

// calendarEntries returns the episodes of the monitored series that fall into [from, to],
// by time, and the number of monitored series without any dated episode in the window.
func (s *Server) calendarEntries(ctx context.Context, from, to time.Time) (entries []calendarEntry, quiet int, err error) {
	now := s.now().UTC()
	series, err := s.o.Store.ListSeries(ctx)
	if err != nil {
		return nil, 0, err
	}
	states, err := ledger.Load(ctx, s.o.Store)
	if err != nil {
		return nil, 0, err
	}
	locks, err := s.o.Store.GroupLocks(ctx)
	if err != nil {
		return nil, 0, err
	}
	times, err := orchestrator.ScheduleTimes(ctx, s.o.Store)
	if err != nil {
		return nil, 0, err
	}
	prio, err := s.o.Store.ListGroupPriority(ctx)
	if err != nil {
		return nil, 0, err
	}
	for _, sr := range series {
		if !sr.Monitored {
			continue
		}
		before := len(entries)
		group, isLocked := plannedGroup(sr.ID, locks, prio)
		adjust := scheduleAdjust(group, isLocked, times[sr.ID])
		for _, e := range s.seriesCalendar(ctx, sr, from, to, now, states[sr.ID], adjust) {
			e.Group, e.GroupLocked = group, isLocked
			entries = append(entries, e)
		}
		if len(entries) == before {
			quiet++
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].At.Equal(entries[j].At) {
			return entries[i].At.Before(entries[j].At)
		}
		return strings.ToLower(entries[i].Title) < strings.ToLower(entries[j].Title)
	})
	return entries, quiet, nil
}

// plannedGroup is the release group a series is planned with: its lock, else the top of its
// group priority (its own list, then the global one), else "".
func plannedGroup(id int64, locks map[int64]store.GroupLock, prio []store.GroupPriority) (group string, locked bool) {
	if l, ok := locks[id]; ok && l.Origin != store.LockOriginUnlocked && l.Group != "" {
		return l.Group, true
	}
	for _, scope := range []int64{id, 0} {
		for _, g := range prio {
			if g.SeriesID == scope {
				return g.Group, false
			}
		}
	}
	return "", false
}

// scheduleAdjust moves an AniList airing time onto SubsPlease's schedule (weekday and time of
// day, UTC) for a series locked to SubsPlease: the nearest such instant. It is nil otherwise.
func scheduleAdjust(group string, locked bool, t orchestrator.ScheduleTime) func(time.Time) time.Time {
	if !locked || !strings.EqualFold(group, "SubsPlease") {
		return nil
	}
	clock, err := time.Parse("15:04", t.Time)
	if err != nil {
		return nil
	}
	wd, hasWd := -1, false
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(d.String(), t.Weekday) {
			wd, hasWd = int(d), true
		}
	}
	return func(at time.Time) time.Time {
		at = at.UTC()
		day := time.Date(at.Year(), at.Month(), at.Day(), clock.Hour(), clock.Minute(), 0, 0, time.UTC)
		if !hasWd {
			return day
		}
		best := day
		for k := -3; k <= 3; k++ {
			c := day.AddDate(0, 0, k)
			if int(c.Weekday()) != wd {
				continue
			}
			if c.Sub(at).Abs() < best.Sub(at).Abs() || int(best.Weekday()) != wd {
				best = c
			}
		}
		return best
	}
}

// PlannedGroup is the group in words: "SubsPlease (locked)", the top group, or "".
func (c calendarEntry) PlannedGroup() string {
	if c.Group != "" && c.GroupLocked {
		return c.Group + " (locked)"
	}
	return c.Group
}

// weekStart is the Monday 00:00 UTC of the week containing t.
func weekStart(t time.Time) time.Time {
	d := dayStart(t)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

// dayStart is 00:00 UTC of the day containing t.
func dayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Empty reports whether no episode falls into the week.
func (d calendarData) Empty() bool {
	return !slices.ContainsFunc(d.Days, func(day calendarDay) bool { return len(day.Entries) > 0 })
}

// monthStart is the 1st 00:00 UTC of the month containing t.
func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// calendarPage is GET /calendar: a week from Monday (?week=YYYY-MM-DD, any day of it), or with
// ?view=month a month (?month=YYYY-MM) from the Monday on or before its 1st to the Sunday on or
// after its last day. A period more than api.CalendarMaxYears from today is refused with a notice;
// one that does not parse is the current one.
func (s *Server) calendarPage(w http.ResponseWriter, r *http.Request) error {
	now := s.now().UTC()
	tooFar := func(t time.Time) bool {
		return t.After(now.AddDate(api.CalendarMaxYears, 0, 0)) || t.Before(now.AddDate(-api.CalendarMaxYears, 0, 0))
	}
	q := r.URL.Query()
	var notice string
	if q.Get("view") == "month" {
		first := monthStart(now)
		if m, err := time.Parse("2006-01", q.Get("month")); err == nil {
			if tooFar(m) {
				notice = fmt.Sprintf("The month %s is more than %d years from today; showing the current month.", m.Format("2006-01"), api.CalendarMaxYears)
			} else {
				first = m
			}
		}
		start := weekStart(first)
		next := first.AddDate(0, 1, 0)
		end := weekStart(next.AddDate(0, 0, -1)).AddDate(0, 0, 7) // the Monday after the Sunday on or after the last day
		d, err := s.calendarDays(r.Context(), start, int(end.Sub(start)/(24*time.Hour)))
		if err != nil {
			return err
		}
		for i := range d.Days {
			d.Days[i].Out = d.Days[i].Date.Month() != first.Month()
		}
		d.Month, d.Unit, d.Period, d.MonthLimit = true, "month", first.Format("January 2006"), monthLimit
		d.Current = first.Equal(monthStart(now))
		d.PrevURL = monthURL(first.AddDate(0, -1, 0), now)
		d.NextURL = monthURL(next, now)
		d.ThisURL, d.MonthURL = "/calendar?view=month", monthURL(first, now)
		d.WeekURL = "/calendar"
		if !d.Current {
			d.WeekURL = "/calendar?week=" + first.Format(time.DateOnly)
		}
		d.Notice = notice
		s.render(w, r, http.StatusOK, "calendar", "Calendar", "calendar", d)
		return nil
	}
	start := weekStart(now)
	if t, err := time.Parse(time.DateOnly, q.Get("week")); err == nil {
		if tooFar(t) {
			notice = fmt.Sprintf("The week %s is more than %d years from today; showing the current week.", t.Format(time.DateOnly), api.CalendarMaxYears)
		} else {
			start = weekStart(t)
		}
	}
	d, err := s.calendarDays(r.Context(), start, 7)
	if err != nil {
		return err
	}
	d.Unit, d.Period = "week", start.Format(d.StartLayout)+" – "+d.End.Format("2 Jan 2006")
	d.Current = start.Equal(weekStart(now))
	d.PrevURL = "/calendar?week=" + d.Prev.Format(time.DateOnly)
	d.NextURL = "/calendar?week=" + d.Next.Format(time.DateOnly)
	d.ThisURL = "/calendar#day-" + dayStart(now).Format(time.DateOnly)
	d.WeekURL = "/calendar"
	if !d.Current {
		d.WeekURL = "/calendar?week=" + start.Format(time.DateOnly)
	}
	// The current week leads to the current month, also when its Monday lies in the month before.
	d.MonthURL = "/calendar?view=month"
	if !d.Current {
		d.MonthURL = monthURL(start, now)
	}
	d.Notice = notice
	s.render(w, r, http.StatusOK, "calendar", "Calendar", "calendar", d)
	return nil
}

// monthURL is the month view of the month containing t: without the month when it is the current one.
func monthURL(t, now time.Time) string {
	if monthStart(t).Equal(monthStart(now)) {
		return "/calendar?view=month"
	}
	return "/calendar?view=month&month=" + t.Format("2006-01")
}

// calendarDays is n days from the day start (00:00 UTC): the calendar page shows the week from a
// Monday, the dashboard's week guide today and the six days after it.
func (s *Server) calendarDays(ctx context.Context, start time.Time, n int) (calendarData, error) {
	now := s.now().UTC()
	today := dayStart(now)
	end := start.AddDate(0, 0, n)
	entries, quiet, err := s.calendarEntries(ctx, start, end.Add(-time.Second))
	if err != nil {
		return calendarData{}, err
	}
	d := calendarData{Now: now, Quiet: quiet, Start: start, End: end.AddDate(0, 0, -1), Prev: start.AddDate(0, 0, -n), Next: end,
		StartLayout: "2"}
	switch {
	case start.Year() != d.End.Year():
		d.StartLayout = "2 Jan 2006"
	case start.Month() != d.End.Month():
		d.StartLayout = "2 Jan"
	}
	for i := range n {
		day := start.AddDate(0, 0, i)
		d.Days = append(d.Days, calendarDay{Date: day, Today: day.Equal(today), Past: day.Before(today)})
	}
	for _, e := range entries {
		i := int(e.At.UTC().Sub(start) / (24 * time.Hour))
		if i >= 0 && i < n {
			d.Days[i].Entries = append(d.Days[i].Entries, e)
			if !e.At.After(now) {
				d.Days[i].NowAt++ // entries come sorted by time
			}
		}
	}
	return d, nil
}

// seriesCalendar returns the episodes of one series that fall into [from, to].
func (s *Server) seriesCalendar(ctx context.Context, sr store.Series, from, to, now time.Time, rows map[int]store.EpisodeRecord, adjust func(time.Time) time.Time) []calendarEntry {
	title := api.DisplayTitle(api.SeriesView{TitleRomaji: sr.TitleRomaji, TitleEnglish: sr.TitleEnglish, TitleNative: sr.TitleNative})
	byEp := map[int]calendarEntry{}
	add := func(ep int, at time.Time, basis string) {
		if adjust != nil && basis != "released" {
			at = adjust(at)
		}
		if ep < 1 || at.Before(from) || at.After(to) {
			return
		}
		if sr.Episodes != nil && *sr.Episodes > 0 && ep > *sr.Episodes {
			return
		}
		if _, dup := byEp[ep]; dup {
			return
		}
		state := "upcoming"
		if rec, ok := rows[ep]; ok {
			state = string(rec.State)
		} else if !at.After(now) {
			state = string(ledger.Wanted) // an episode without a row behaves like a wanted one
		}
		byEp[ep] = calendarEntry{SeriesID: sr.ID, Title: title, Episode: ep, At: at.UTC(), Basis: basis, State: state}
	}
	seen, _ := s.o.Store.EpisodeFirstSeen(ctx, sr.ID)
	for ep, at := range seen {
		add(ep, at, "released")
	}
	if sr.NextAiringEp != nil && sr.NextAiringAt != nil {
		next, at := *sr.NextAiringEp, sr.NextAiringAt.UTC()
		for k := 0; ; k++ {
			t := at.Add(time.Duration(k) * weekly)
			// t.Before(at): the duration overflowed (after about 292 years).
			if t.After(to) || t.Before(at) || ctx.Err() != nil {
				break
			}
			basis := "airs"
			if k > 0 {
				basis = "projected"
			}
			add(next+k, t, basis)
		}
		add(next-1, at.Add(-weekly), "estimated")
	}
	out := make([]calendarEntry, 0, len(byEp))
	for _, e := range byEp {
		out = append(out, e)
	}
	return out
}
