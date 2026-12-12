// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

// Package demo is the demo data of `make dev`: a catalogue that shows every state of the UI,
// written through the store's API, and the stand-ins that keep a demo instance from talking to
// any outside service. Every file carries the build tag `dev`, so no normal build contains it.
package demo

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Setting is the settings key that marks a database as the demo: when it was seeded.
const Setting = "dev.demo_seeded_at"

const week = 7 * 24 * time.Hour

// coverURL stands for where a demo cover came from: the store keeps a cover file only next to
// the URL it was fetched from. It is no URL, so nothing can fetch it.
const coverURL = "demo:generated"

// SeededAt returns when the database was seeded; ok is false for a database that is not the demo.
func SeededAt(ctx context.Context, st *store.Store) (at time.Time, ok bool, err error) {
	err = st.GetSettingJSON(ctx, Setting, &at)
	if errors.Is(err, store.ErrNotFound) {
		return at, false, nil
	}
	return at, err == nil, err
}

// WeekStart is the Monday 00:00 UTC of the week of t: the week the calendar shows.
func WeekStart(t time.Time) time.Time {
	t = t.UTC()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

// hash is the info hash of a demo release: stable for a series and episode.
func hash(series int64, ep int, salt string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d/%d/%s", series, ep, salt))
	return hex.EncodeToString(sum[:20])
}

// releaseName is a release-style file name; ep 0 is a movie.
func releaseName(group, title string, ep, width int, h string) string {
	tag := strings.ToUpper(h[:8])
	if ep == 0 {
		return fmt.Sprintf("[%s] %s (BD 1080p) [%s].mkv", group, title, tag)
	}
	return fmt.Sprintf("[%s] %s - %0*d (1080p) [%s].mkv", group, title, width, ep, tag)
}

// showOf returns the catalogue entry with the given ID (the tables only name ones that exist).
func showOf(id int64) show {
	return shows[slices.IndexFunc(shows, func(s show) bool { return s.ID == id })]
}

// release is the name of the release of one episode by the series' own group (SubsPlease for
// a series without files), under the folder's spelling of the title: that one is a valid file name.
func (s show) release(ep int) string {
	group, title, width := cmp.Or(s.Group, "SubsPlease"), cmp.Or(s.Folder, s.Title), 2
	if s.Episodes > 99 {
		width = 3
	}
	if s.Format == "MOVIE" {
		ep = 0
	}
	return releaseName(group, title, ep, width, hash(s.ID, ep, "file"))
}

// series returns the catalogue row of s with the airing times of the week of now.
func (s show) series(now time.Time) store.Series {
	out := store.Series{ID: s.ID, TitleRomaji: s.Title, TitleEnglish: s.English, Format: s.Format, AiringStatus: "FINISHED",
		Episodes: &s.Episodes, SeasonYear: &s.Year, ListStatus: s.List, Progress: s.Progress, Monitored: !s.Unmonitored, UpdatedAt: now,
		CoverURL: coverURL}
	switch {
	case s.NotYet:
		first, at := 1, WeekStart(now).Add(3*week+17*time.Hour)
		out.AiringStatus, out.NextAiringEp, out.NextAiringAt = "NOT_YET_RELEASED", &first, &at
	case s.Day > 0:
		slot := WeekStart(now).Add(time.Duration(s.Day-1)*24*time.Hour + time.Duration(s.Hour)*time.Hour)
		next, nextEp := slot, s.Aired+1
		if !slot.After(now) {
			next = slot.Add(week)
		}
		out.AiringStatus, out.NextAiringEp, out.NextAiringAt = "RELEASING", &nextEp, &next
	}
	return out
}

// Seed writes the demo catalogue into an empty database: series with covers, the files of
// the library under cfg.LibraryRoot (empty, with release-style names) and what the real scan
// makes of them, downloads, the episode ledger, approvals, runs with decisions and activity
// rows. It marks the instance as set up and as the demo, with made-up credentials in vault so
// that the connections read as configured. A database that has a series is left alone (seeded
// is false), so it never runs twice.
func Seed(ctx context.Context, st *store.Store, vault *secrets.Vault, cfg *config.Config, now time.Time) (seeded bool, err error) {
	if all, err := st.ListSeries(ctx); err != nil || len(all) > 0 {
		return false, err
	}
	covers := filepath.Join(cfg.DataDir, "covers")
	if err := os.MkdirAll(covers, 0o755); err != nil { //nolint:gosec // covers are public images
		return false, err
	}
	for _, s := range shows {
		if err := seedShow(ctx, st, s, covers, cfg.LibraryRoot, now); err != nil {
			return false, fmt.Errorf("demo: %s: %w", s.Title, err)
		}
	}
	if err := touch(filepath.Join(cfg.LibraryRoot, unmappedFolder, releaseName("Judas", unmappedFolder, 1, 2, hash(0, 1, "file")))); err != nil {
		return false, err
	}
	if err := scan(ctx, st, cfg.LibraryRoot); err != nil {
		return false, err
	}
	if err := seedDownloads(ctx, st, cfg.LibraryRoot, now); err != nil {
		return false, err
	}
	if _, err := ledger.Reconcile(ctx, st, now); err != nil {
		return false, err
	}
	for _, m := range marks {
		set := ledger.Skip
		if m.Block {
			set = ledger.Block
		}
		if _, err := set(ctx, st, m.Series, []int{m.Ep}, m.Reason, now); err != nil {
			return false, err
		}
	}
	if err := seedRuns(ctx, st, now); err != nil {
		return false, err
	}
	for _, e := range events {
		if err := st.RecordAudit(ctx, store.AuditEntry{At: now.Add(-time.Duration(e.HoursAgo) * time.Hour), Actor: e.Actor, Via: e.Via,
			Action: e.Action, Target: e.Target, Args: json.RawMessage(e.Args), Result: e.Result}); err != nil {
			return false, err
		}
	}
	// The global group priority list the approval reasons refer to (series 0).
	groups := []string{"SubsPlease", "Judas", "Erai-raws", "MTBB"}
	if err := st.WithTx(ctx, func(tx *store.Tx) error { return tx.ReplaceGroupPriority(ctx, 0, groups) }); err != nil {
		return false, err
	}
	// The connections: an AniList sign-in and a qBittorrent password (its address is stored by
	// scripts/dev-settings.sh). Neither is real, and Offline keeps both from being tried.
	expires := now.AddDate(0, 11, 0).UTC()
	if err := anilist.SaveStoredToken(ctx, vault, anilist.StoredToken{AccessToken: "demo", SavedAt: now.UTC(), ExpiresAt: &expires,
		UserID: 1, UserName: "demo"}, "demo"); err != nil {
		return false, err
	}
	if err := vault.Set(ctx, "qbittorrent.password", "demo", "demo"); err != nil {
		return false, err
	}
	// The notice about the settings imported from the config file is `make dev`'s own doing
	// (a database nothing was imported into has none).
	if err := settings.Dismiss(ctx, st); err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	// Set up: the latch the setup check reads (setup.Checker.Latched).
	if err := st.SetSettingJSON(ctx, setup.Setting, now.UTC()); err != nil {
		return false, err
	}
	return true, st.SetSettingJSON(ctx, Setting, now.UTC())
}

// seedShow writes one series: the row, its titles, its AniList ID, its cover and its files.
func seedShow(ctx context.Context, st *store.Store, s show, covers, root string, now time.Time) error {
	row := s.series(now)
	if s.Day > 0 {
		// The store takes the last aired episode from the sync before: write that state first.
		before, ep, at := row, s.Aired, row.NextAiringAt.Add(-week)
		before.NextAiringEp, before.NextAiringAt = &ep, &at
		if err := st.UpsertSeries(ctx, before); err != nil {
			return err
		}
	}
	if err := st.UpsertSeries(ctx, row); err != nil {
		return err
	}
	for _, title := range []string{s.Title, s.English} {
		if title == "" {
			continue
		}
		if err := st.UpsertTitle(ctx, store.SeriesTitle{SeriesID: s.ID, Title: title, Kind: store.TitleMain,
			Normalized: recognition.Normalize(title, recognition.LevelFull)}); err != nil {
			return err
		}
	}
	id := strconv.FormatInt(s.ID, 10)
	if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "anilist", ID: id, SeriesID: s.ID, Source: "list", Entry: true, UpdatedAt: now}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(covers, id+".png"), Cover(s.Title), 0o644); err != nil { //nolint:gosec // covers are public images
		return err
	}
	if err := st.SetSeriesCoverFile(ctx, s.ID, coverURL, id+".png"); err != nil {
		return err
	}
	for ep := 1; ep <= s.Disk; ep++ {
		if err := touch(filepath.Join(root, s.Folder, s.release(ep))); err != nil {
			return err
		}
	}
	return nil
}

// touch creates an empty file and its folder.
func touch(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// scan runs the library scan of the service over root, with the embedded anime-relations
// table (the service would refresh it from the network first).
func scan(ctx context.Context, st *store.Store, root string) error {
	catalog, err := recognition.LoadCatalog(ctx, st)
	if err != nil {
		return err
	}
	eng := recognition.NewEngine(recognition.Options{Relations: relations.NewManager(st)}, catalog...)
	_, err = library.New(st, eng, library.Options{Root: root, VideoExtensions: config.VideoExtensions()}).Scan(ctx, true)
	return err
}

func seedDownloads(ctx context.Context, st *store.Store, root string, now time.Time) error {
	for _, d := range downloads {
		s, h := showOf(d.Series), hash(d.Series, d.Ep, "download")
		added := now.Add(-time.Duration(d.AgoMin) * time.Minute)
		if err := st.UpsertRelease(ctx, store.Release{InfoHash: h, Source: "nyaa", Title: s.release(d.Ep), Size: 1400 << 20,
			Seeders: 240, Trusted: true, PubDate: &added}, added); err != nil {
			return err
		}
		row := store.Download{InfoHash: h, SeriesID: &d.Series, EpFrom: &d.Ep, EpTo: &d.Ep, ClientID: h,
			SavePath: filepath.Join(root, s.Folder), State: d.State, AddedAt: added, Error: d.Error}
		switch d.State {
		case store.DownloadCompleted, store.DownloadFailed:
			done := added.Add(20 * time.Minute)
			row.FinishedAt = &done
		case store.DownloadStalled:
			since := added.Add(2 * time.Hour)
			row.StalledSince = &since
		default:
			// Queued and downloading rows have no end and no stall.
		}
		if err := st.UpsertDownload(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// seedRuns writes the runs with their decisions, then the approval queue (its picks belong to
// the last run).
func seedRuns(ctx context.Context, st *store.Store, now time.Time) error {
	var last int64
	for _, r := range runs {
		start := now.Add(-time.Duration(r.HoursAgo) * time.Hour)
		id, err := st.StartRun(ctx, r.Kind, true, start)
		if err != nil {
			return err
		}
		took := time.Duration(r.Secs) * time.Second
		stats := orchestrator.Stats{Steps: []orchestrator.Step{{Name: r.Kind, Status: "ok", Duration: took, Summary: "14 series"}}}
		if r.Error != "" {
			stats.Steps[0] = orchestrator.Step{Name: r.Kind, Status: "failed", Duration: took, Error: r.Error}
		}
		var ds []store.Decision
		for i, v := range r.Verdicts {
			h := hash(v.Series, i, v.Title)
			if err := st.UpsertRelease(ctx, store.Release{InfoHash: h, Source: "nyaa", Title: v.Title, Size: 1400 << 20, Seeders: 240}, start); err != nil {
				return err
			}
			d := store.Decision{RunID: id, InfoHash: h, Verdict: v.Verdict, Reasons: v.Reasons}
			if v.Series != 0 {
				d.SeriesID = &v.Series
			}
			ds = append(ds, d)
			stats.Candidates++
			if v.Verdict == store.VerdictPicked {
				stats.Picks++
				stats.WouldAdd++
			}
		}
		if len(ds) > 0 {
			stats.Steps = []orchestrator.Step{
				{Name: "sync", Status: "ok", Duration: took / 8, Summary: "14 series"},
				{Name: "scan", Status: "ok", Duration: took / 8, Summary: "205 files"},
				{Name: "plan", Status: "ok", Duration: took * 3 / 4, Summary: fmt.Sprintf("%d picks", stats.Picks)}}
			stats.SeriesWanted, stats.EpisodesWanted, stats.Queries, stats.ReleasesSeen = 4, 6, 1+len(ds)/3, 75+12*len(ds)
			last = id // the queued picks belong to the latest run that decided something
		}
		if err := st.SaveDecisions(ctx, ds); err != nil {
			return err
		}
		if err := st.FinishRun(ctx, id, start.Add(took), stats, r.Error); err != nil {
			return err
		}
	}
	for i, p := range picks {
		s, h := showOf(p.Series), hash(p.Series, p.Ep, "pick")
		a := store.Approval{SeriesID: p.Series, InfoHash: h, Title: releaseName(p.Group, cmp.Or(s.Folder, s.Title), p.Ep, 2, h), Source: "nyaa", Group: p.Group,
			Size: p.SizeMB << 20, Seeders: p.Seeders, Episodes: []int{p.Ep}, EpFrom: &p.Ep, EpTo: &p.Ep, Reasons: p.Reasons, RunID: last,
			Status: store.ApprovalPending, CreatedAt: now.Add(-time.Duration(5*60-i) * time.Minute), ExpiresAt: now.Add(week), CreatedBy: "run"}
		id, err := st.InsertApproval(ctx, a)
		if err != nil {
			return err
		}
		if p.Status != store.ApprovalPending {
			if _, err := st.DecideApproval(ctx, id, p.Status, "admin", now.Add(-4*time.Hour)); err != nil {
				return err
			}
		}
	}
	return nil
}
