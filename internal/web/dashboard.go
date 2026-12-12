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

	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The dashboard answers three questions (docs/adr/0004-ui-tiers.md): does anything need
// me, what happened and what happens next, is everything healthy. The first is rendered with
// the page, the second refreshes with htmx every few seconds (/ui/live), the third loads
// after the page because the doctor talks to the network (/ui/health).

const (
	feedRows = 8
	// healthTTL is how long the health line reuses a doctor report. Polling the dashboard must
	// not become a probe of AniList, nyaa.si and the download client.
	healthTTL = 2 * time.Minute
	// healthTimeout bounds one health check that no request waits on.
	healthTimeout = 30 * time.Second
	// progressTimeout bounds the download client's torrent list for the progress bars.
	progressTimeout = 3 * time.Second
)

// epLabel names the episodes of a download: "ep 5", "eps 5–6", "" when unknown; for a
// download planned for fewer episodes than the release holds, those and the release's
// ("eps 4–5 of 1–28").
func epLabel(dl store.Download) string {
	from, to := dl.EpFrom, dl.EpTo
	if more := api.ReleaseMore(dl.Episodes, from, to); more != "" {
		return "eps " + strings.ReplaceAll(library.FormatRanges(dl.Episodes), "-", "–") + " of " + strings.ReplaceAll(more, "-", "–")
	}
	switch {
	case from == nil:
		return ""
	case to == nil || *to == *from:
		return fmt.Sprintf("ep %d", *from)
	}
	return fmt.Sprintf("eps %d–%d", *from, *to)
}

// activeDownload is a download in flight with the client's view of its progress.
type activeDownload struct {
	api.DownloadView
	Eps         string
	HasProgress bool
	Percent     int
	ETA         string
	// Cover is the cover URL of the series, "" without one.
	Cover string
}

// feedItem is one entry of the activity feed: a download that finished or failed.
type feedItem struct {
	ID          int64 // the download: gives the row's link a stable id
	SeriesID    *int64
	SeriesTitle string
	Eps         string
	State       string
	At          time.Time
	Cover       string
}

// fillDownloads sets the active downloads and the activity feed of d from the download archive.
func (s *Server) fillDownloads(ctx context.Context, d *liveData, rows liveRows) {
	dls := rows.downloads
	var progress map[string]activeDownload
	for i := len(dls) - 1; i >= 0; i-- { // newest first
		dl := dls[i]
		title, cover := "", ""
		if dl.SeriesID != nil {
			title, cover = rows.titles[*dl.SeriesID], rows.covers[*dl.SeriesID]
		}
		switch dl.State {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
			if progress == nil {
				progress = s.progressOf(ctx)
			}
			a := progress[strings.ToLower(dl.InfoHash)]
			a.DownloadView = api.DownloadView{ID: dl.ID, InfoHash: dl.InfoHash, SeriesID: dl.SeriesID, SeriesTitle: title,
				EpFrom: dl.EpFrom, EpTo: dl.EpTo, State: string(dl.State), AddedAt: dl.AddedAt, StalledSince: dl.StalledSince}
			a.Eps = epLabel(dl)
			a.Cover = cover
			d.Downloads = append(d.Downloads, a)
		case store.DownloadCompleted: // failed ones are in "Needs you"
			at := dl.AddedAt
			if dl.FinishedAt != nil {
				at = *dl.FinishedAt
			}
			d.Feed = append(d.Feed, feedItem{ID: dl.ID, SeriesID: dl.SeriesID, SeriesTitle: title, Eps: epLabel(dl),
				State: string(dl.State), At: at, Cover: cover})
		default:
			// Removed downloads are not shown.
		}
	}
	sort.SliceStable(d.Feed, func(i, j int) bool { return d.Feed[i].At.After(d.Feed[j].At) })
	d.Feed = d.Feed[:min(len(d.Feed), feedRows)]
}

// nextCheck returns the earliest scheduled job; ok is false when nothing is scheduled.
func nextCheck(next []nextRun) (t time.Time, ok bool) {
	for _, n := range next {
		if !ok || n.At.Before(t) {
			t, ok = n.At, true
		}
	}
	return t, ok
}

// statusData is the status block under the dashboard's title: status by exception. An
// alert for each problem the owner fixes (a failed doctor check, a failed run), then one quiet
// line: the verdict, when the last check ran and when the next one is due.
type statusData struct {
	// ID is the id of the block and the prefix of the ids of its links; only "status", the
	// dashboard's, refreshes from /ui/health.
	ID string
	// Fresh marks the answer of /ui/health: its doctor report is at most healthTTL old, so the
	// block waits 60 s before it asks again. The page's block (not Fresh) also asks on load.
	Fresh bool
	// Say marks the answer to the page's first /ui/health request (?first=1) while something is
	// not working: it also fills the live region #status-say, once per page load.
	Say bool
	// Run is the newest run of any kind, nil before the first one.
	Run *api.RunView
	// At is when Run ended, or when it started while it is running.
	At      time.Time
	NextAt  time.Time
	HasNext bool
	// Known is whether a doctor report is known; without one the verdict says it is checking.
	Known bool
	// Fails are the failed checks of the doctor report; Warns counts its warnings, without the
	// removed options (they are "Needs you" items of their own).
	Fails []doctorRow
	Warns int
	// Space is set while the disk is low: the banner of every page says why.
	Space string
}

// RunFailed reports whether the newest run failed.
func (d statusData) RunFailed() bool { return d.Run != nil && d.Run.Status == "failed" }

// Alerted reports whether the line goes without a verdict: an alert above it or the low-space
// banner already says what is wrong.
func (d statusData) Alerted() bool { return len(d.Fails) > 0 || d.RunFailed() || d.Space != "" }

// statusData gathers the status block; rep is the doctor report, nil while none is known.
func (s *Server) statusData(ctx context.Context, rep *doctor.Report) (statusData, error) {
	d := statusData{ID: "status", Space: s.lowSpace(ctx)}
	d.NextAt, d.HasNext = nextCheck(s.nextRuns())
	if rep != nil {
		d.Known = true
		for _, r := range doctorRows(rep.Results) {
			switch {
			case r.Status == doctor.Fail:
				// Fixed on the Settings page the hint names, else on Connections.
				if r.Link == "" {
					r.Link = overviewPath
				}
				d.Fails = append(d.Fails, r)
			case r.Status == doctor.Warn && !strings.HasPrefix(r.Name, "removed "):
				d.Warns++
			}
		}
	}
	runs, err := s.o.Store.ListRuns(ctx, 1)
	if err != nil || len(runs) == 0 {
		return d, err
	}
	v := api.NewRunView(runs[0])
	d.Run, d.At = &v, v.StartedAt
	if v.FinishedAt != nil {
		d.At = *v.FinishedAt
	}
	return d, nil
}

// lowSpace is the reason the disk is low, "" while it is not.
func (s *Server) lowSpace(ctx context.Context) string {
	if st := diskguard.New(s.effective(ctx), s.o.Store, nil).Status(); st.Low {
		return st.Reason()
	}
	return ""
}

// nextRuns are the scheduled jobs.
func (s *Server) nextRuns() []nextRun {
	var next []nextRun
	if s.o.Next != nil {
		for k, t := range s.o.Next() {
			next = append(next, nextRun{string(k), t})
		}
	}
	return next
}

// --- health ---

type healthCache struct {
	at  time.Time
	gen uint64 // the store's write generation after the doctor ran
	rep *doctor.Report
}

// doctorReport runs the doctor, or returns the report of the last two minutes.
func (s *Server) doctorReport(ctx context.Context) *doctor.Report {
	return s.doctorReportIf(ctx, func(*healthCache) bool { return true })
}

// doctorReportIf is doctorReport that also runs the doctor when reuse rejects the last report.
func (s *Server) doctorReportIf(ctx context.Context, reuse func(*healthCache) bool) *doctor.Report {
	// healthMu is held only to read and store s.health; one run at a time, the others wait for it.
	for {
		s.healthMu.Lock()
		if c := s.health; c != nil && s.now().Sub(c.at) < healthTTL && reuse(c) {
			s.healthMu.Unlock()
			return c.rep
		}
		if run := s.healthRun; run != nil {
			last := s.health
			s.healthMu.Unlock()
			select {
			case <-run:
			case <-ctx.Done():
				if last != nil {
					return last.rep
				}
				return nil
			}
			s.healthMu.Lock()
			c := s.health
			s.healthMu.Unlock()
			if c != nil {
				return c.rep
			}
			continue
		}
		run := make(chan struct{})
		s.healthRun = run
		s.healthMu.Unlock()
		return s.runDoctorOnce(ctx, run)
	}
}

// runDoctorOnce runs the doctor without healthMu, stores its report and closes run.
func (s *Server) runDoctorOnce(ctx context.Context, run chan struct{}) *doctor.Report {
	// Detached from the request: one caller's abort must not become the cached answer for the
	// dashboard and the doctor tool.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healthTimeout)
	defer cancel()
	defer func() {
		s.healthMu.Lock()
		s.healthRun = nil
		s.healthMu.Unlock()
		close(run)
	}()
	var rep *doctor.Report
	if s.o.Doctor != nil {
		rep = s.o.Doctor(ctx)
	} else {
		rep = doctor.Run(ctx, doctor.Options{Config: s.o.Config, Store: s.o.Store, AniListURL: s.o.AniListURL, HTTP: s.o.HTTP})
	}
	s.healthMu.Lock()
	s.health = &healthCache{at: s.now(), gen: s.o.Store.Generation(), rep: rep}
	s.healthMu.Unlock()
	return rep
}

// cachedReport returns the last doctor report whatever its age, nil before the first; it never
// runs the doctor, so the dashboard renders without waiting on the network.
func (s *Server) cachedReport() *doctor.Report {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.health == nil {
		return nil
	}
	return s.health.rep
}

// healthPartial is GET /ui/health: the dashboard's status block, with a doctor report at most
// healthTTL old. The page's first request (?first=1) also says what is not working, through
// the live region outside the block; the refreshes every 60 s do not, so it is said once.
func (s *Server) healthPartial(w http.ResponseWriter, r *http.Request) error {
	d, err := s.statusData(r.Context(), s.doctorReport(r.Context()))
	if err != nil {
		return err
	}
	d.Fresh = true
	d.Say = r.URL.Query().Has("first") && (len(d.Fails) > 0 || d.RunFailed())
	s.renderBlock(w, r, http.StatusOK, "dashboard", "statuspartial", "Dashboard", "dashboard", d)
	return nil
}

// importNotice is the dashboard notice about the one-time import of the config file's
// settings (docs/adr/0006-simple-to-run.md §4).
type importNotice struct {
	N      int
	Source string
}

// importNotice returns the notice while the import stored settings, the owner has not
// dismissed it and the config file or the environment still sets one of them; nil otherwise.
func (s *Server) importNotice(ctx context.Context) (*importNotice, error) {
	m, ok, err := settings.Imported(ctx, s.o.Store)
	if err != nil || !ok || m.Dismissed || len(m.Keys) == 0 {
		return nil, err
	}
	if !slices.ContainsFunc(settings.Ignored(s.o.Config.Loaded()), func(k string) bool { return slices.Contains(m.Keys, k) }) {
		return nil, nil
	}
	src := m.Source
	if src == "env" {
		src = "the environment"
	}
	return &importNotice{N: len(m.Keys), Source: src}, nil
}

// formImportDismiss hides the notice about the import.
func (s *Server) formImportDismiss(w http.ResponseWriter, r *http.Request) error {
	if err := settings.Dismiss(r.Context(), s.o.Store); err != nil {
		return err
	}
	redirect(w, r, "/", "", "")
	return nil
}
