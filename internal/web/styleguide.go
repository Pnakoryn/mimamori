// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client/transmission"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// styleguidePage is GET /styleguide: every design token and every component in every state, the
// reference to look at after a CSS change (docs/UI.md). Routed in the dev build only (Options.Dev).
func (s *Server) styleguidePage(w http.ResponseWriter, r *http.Request) error {
	css, err := uiFS.ReadFile("ui/static/app.css")
	if err != nil {
		return err
	}
	tokens, err := styleguideTokens(css)
	if err != nil {
		return err
	}
	states := []string{epPresent, epInFlight, epWanted, epRemoved, epSkipped, epBlocked, epUnavailable}
	// The tape: a run of episodes on disk, so the group of ten and the quiet grey show, then every state.
	tape := append(slices.Repeat([]string{epPresent}, 11), states...)
	week, statuses := styleguideWeek(), styleguideStatuses(s.now())
	s.render(w, r, http.StatusOK, "styleguide", "Styleguide", "", struct {
		Tokens                    map[string][]styleguideToken
		States, Tape, BadgeStates []string
		Week, Month               calendarData
		Statuses                  []statusData
		CondRow                   condRow
		Integration               *integrationForm
	}{tokens, states, tape, badgeStates, week, styleguideMonth(), statuses, styleguideCondRow(), s.styleguideIntegration()})
	return nil
}

// styleguideIntegration is the generic integration form of Transmission after a refused save:
// an address that is not http(s) is marked.
func (s *Server) styleguideIntegration() *integrationForm {
	d, _ := s.reg().Describe(provider.Instance{Kind: provider.KindClient, Type: transmission.Type})
	vals := url.Values{"url": {"ftp://10.0.0.7:9091"}, "username": {"admin"}}
	_, errs := d.ParseFields(vals)
	return &integrationForm{Anchor: "sg-integration", Kind: d.Kind, Type: d.Type, Title: d.DisplayName,
		Fields: typedFieldValues(d, vals), Creds: formCredentials(d), Errs: formErrs(errs).finish(), Open: true}
}

// styleguideCondRow is a filled condition row: size per episode is less than 50MiB.
func styleguideCondRow() condRow {
	row := blankCondRow()
	row.Field, row.Op, row.Value = "release.size_per_episode", "lt", "50MiB"
	return row
}

// styleguideRoutes is GET /styleguide/routes (dev build only): the GET patterns of the UI's route
// table, one per line. `make ui-check` (tools/ui-check) derives the pages it checks from it, so a
// new page cannot be missed.
func (s *Server) styleguideRoutes(w http.ResponseWriter, _ *http.Request) error {
	var b strings.Builder
	for _, p := range s.uiPatterns {
		if strings.HasPrefix(p, "GET ") {
			b.WriteString(p + "\n")
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err := io.WriteString(w, b.String())
	return err
}

// styleguideWeek is the next 7 days for the week guide: today first with the "now" line between
// two slots, a slot in every state, a title too long for its column, a day with five entries (so
// "1 more" shows) and days without an episode.
func styleguideWeek() calendarData {
	start := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC) // today, a Sunday
	d := calendarData{Now: start.Add(14*time.Hour + 20*time.Minute), Start: start, End: start.AddDate(0, 0, 6),
		Next: start.AddDate(0, 0, 7), StartLayout: "2 Jan"}
	for i := range 7 {
		d.Days = append(d.Days, calendarDay{Date: start.AddDate(0, 0, i), Today: i == 0})
	}
	for i, e := range []struct {
		day, hour    int
		title, state string
	}{
		{0, 13, "Bocchi the Rock!", string(store.EpisodeOnDisk)},
		{0, 15, "Dandadan", "upcoming"},
		{1, 12, "Dungeon Meshi", string(store.EpisodeOnDisk)},
		{1, 14, "Kusuriya no Hitorigoto", string(store.EpisodeWanted)},
		{1, 16, "Spy x Family", string(store.EpisodeUpgrading)},
		{1, 17, "Chi. Chikyuu no Undou ni Tsuite", string(store.EpisodeDownloading)},
		{1, 23, "Sousou no Frieren", "upcoming"},
		{3, 16, "Tensei Shitara Dainana Ouji Datta node, Kimama ni Majutsu wo Kiwamemasu", string(store.EpisodeWanted)},
		{3, 18, "Re:Zero kara Hajimeru Isekai Seikatsu", string(store.EpisodeDownloading)},
		{5, 16, "Kaijuu 8-gou", string(store.EpisodeSkipped)},
		{5, 17, "Chainsaw Man", string(store.EpisodeBlocked)},
	} {
		day := &d.Days[e.day]
		// Every slot links to the series the demo data has (make dev).
		day.Entries = append(day.Entries, calendarEntry{SeriesID: 154587, Title: e.title, Episode: i + 3, State: e.state,
			At: day.Date.Add(time.Duration(e.hour)*time.Hour + 30*time.Minute)})
	}
	d.Days[0].NowAt = 1 // Bocchi has aired, Dandadan has not
	return d
}

// styleguideMonth is one row of the calendar's month view (December 2026): a day outside the month,
// a past day, today, a day with five entries (so "2 more" shows), empty days, and the legend of the
// states shown.
func styleguideMonth() calendarData {
	start := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC) // a Monday, outside December
	today := start.AddDate(0, 0, 2)
	d := calendarData{Now: today.Add(14 * time.Hour), Start: start, End: start.AddDate(0, 0, 6), Month: true, MonthLimit: monthLimit}
	for i := range 7 {
		day := start.AddDate(0, 0, i)
		d.Days = append(d.Days, calendarDay{Date: day, Today: day.Equal(today), Past: day.Before(today), Out: day.Month() != time.December})
	}
	for i, e := range []struct {
		day, hour    int
		title, state string
	}{
		{0, 15, "Dandadan", string(store.EpisodeOnDisk)},
		{1, 12, "Dungeon Meshi", string(store.EpisodeOnDisk)},
		{1, 14, "Kusuriya no Hitorigoto", string(store.EpisodeWanted)},
		{2, 13, "Bocchi the Rock!", string(store.EpisodeDownloading)},
		{2, 18, "Sousou no Frieren", "upcoming"},
		{3, 12, "Spy x Family", "upcoming"},
		{3, 14, "Tensei Shitara Dainana Ouji Datta node, Kimama ni Majutsu wo Kiwamemasu", "upcoming"},
		{3, 16, "Kaijuu 8-gou", "upcoming"},
		{3, 17, "Chainsaw Man", "upcoming"},
		{3, 23, "Re:Zero kara Hajimeru Isekai Seikatsu", "upcoming"},
	} {
		day := &d.Days[e.day]
		day.Entries = append(day.Entries, calendarEntry{SeriesID: 154587, Title: e.title, Episode: i + 3, State: e.state,
			At: day.Date.Add(time.Duration(e.hour)*time.Hour + 30*time.Minute)})
	}
	return d
}

// styleguideStatuses are the status block's states: all fine, warnings, one failed check.
func styleguideStatuses(now time.Time) []statusData {
	ended := now.Add(-12 * time.Minute)
	ok := api.RunView{ID: 412, Kind: string(orchestrator.KindRun), Status: "ok", FinishedAt: &ended}
	next := now.Add(18 * time.Minute)
	fail := doctorRow{Result: doctor.Result{Name: "qbittorrent", Status: doctor.Fail,
		Hint: "Check the address and the login under Settings, Download client.", Link: overviewPath}}
	return []statusData{
		{ID: "sg-status-fine", Run: &ok, At: ended, NextAt: next, HasNext: true, Known: true},
		{ID: "sg-status-warn", Run: &ok, At: ended, NextAt: next, HasNext: true, Known: true, Warns: 2},
		{ID: "sg-status-fail", Run: &ok, At: ended, NextAt: next, HasNext: true, Known: true, Fails: []doctorRow{fail}},
	}
}

// badgeStates are the state words the templates hand to the template function `tone`: of a
// download, a run and its steps, an approval, a decision, a doctor check, an upgrade and an
// episode (the ledger's words and the tape's). The styleguide shows each in its tone.
var badgeStates = []string{
	"queued", "downloading", "completed", "stalled", "failed", "removed", // store.DownloadState
	"ok", "running", "degraded", "skipped", // runs and their steps
	"pending", "approved", "rejected", "expired", // store.ApprovalStatus
	"picked",                       // decisions, beside rejected and skipped
	"pass", "warn", "fail", "skip", // doctor.Status
	"replaced", "cancelled", // store.UpgradeState
	"wanted", "on_disk", "upgrading", "watched", "acquired_removed", "blocked", // store.EpisodeState
	epPresent, epInFlight, epUnavailable, // the tape's own words
	connNotSetUp, connConfigure, connWorking, connFailing, connRestart, // connection cards
}
