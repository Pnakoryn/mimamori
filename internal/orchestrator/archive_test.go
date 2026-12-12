// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/mediaserver/mediaservertest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const bocchiID, frierenID = 130003, 154587

// archiveEnv is an env whose Bocchi is COMPLETED and has a folder in the library, with an
// archive root and a media server.
func archiveEnv(t *testing.T, dryRun bool) (*env, *mediaservertest.Fake, string) {
	t.Helper()
	e := newEnv(t, dryRun)
	arch := t.TempDir()
	e.cfg.ArchiveRoot = arch
	e.al.completed = []int64{bocchiID}
	ms := mediaservertest.NewFake()
	e.orc.d.MediaServers = []mediaserver.Server{ms}
	ctx := context.Background()
	for _, s := range testSeries {
		if err := e.st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	folder := "Bocchi the Rock!"
	if err := e.st.SetSeriesFolder(ctx, bocchiID, &folder, false); err != nil {
		t.Fatal(err)
	}
	return e, ms, arch
}

func (e *env) series(id int64) store.Series {
	e.t.Helper()
	s, err := e.st.GetSeries(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestSyncArchivesCompletedSeries(t *testing.T) {
	e, ms, arch := archiveEnv(t, false)
	res := e.run(KindSync)
	if res.Stats.Archived != 1 {
		t.Fatalf("archived %d, stats %+v", res.Stats.Archived, res.Stats)
	}
	if _, err := os.Stat(filepath.Join(arch, "Bocchi the Rock!")); err != nil {
		t.Errorf("not in the archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Bocchi the Rock!")); !os.IsNotExist(err) {
		t.Errorf("library folder still there: %v", err)
	}
	if s := e.series(bocchiID); s.ArchivedAt == nil {
		t.Errorf("series not archived: %+v", s)
	}
	if s := e.series(frierenID); s.ArchivedAt != nil || s.ArchiveNote != "" {
		t.Errorf("the CURRENT series was touched: %+v", s)
	}
	if got := ms.Refreshed(); len(got) != 1 {
		t.Errorf("refreshed %v, want one", got)
	}
	rows, err := e.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "series.archive"})
	if err != nil || len(rows) != 1 {
		t.Errorf("audit %v (%v)", rows, err)
	}
}

// seed puts a finished torrent into the fake client.
func (e *env) seed(hash string) {
	e.dl.torrents[hash] = client.Torrent{Hash: hash, Name: hash, State: client.StateCompleted, Progress: 1,
		Tags: []string{client.Tag}}
}

func TestArchiveIgnoresCompletedRowsLeftTheClient(t *testing.T) {
	e, _, arch := archiveEnv(t, false)
	ctx := context.Background()
	sid := int64(bocchiID)
	folder := filepath.Join(e.root, "Bocchi the Rock!")
	for _, h := range []string{"gone", "seeding"} {
		row := store.Download{InfoHash: h, SeriesID: &sid, SavePath: folder, State: store.DownloadCompleted}
		if err := e.st.UpsertDownload(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	e.seed("seeding")
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchivedAt != nil || s.ArchiveNote != "waiting for 1 torrents" {
		t.Fatalf("a seeding torrent must block: %+v", s)
	}
	rows, err := e.st.ListDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.InfoHash == "gone" && r.State != store.DownloadRemoved || r.InfoHash == "seeding" && r.State != store.DownloadCompleted {
			t.Errorf("row %+v", r)
		}
	}
	delete(e.dl.torrents, "seeding")
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchivedAt == nil {
		t.Errorf("not archived after every torrent left: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(arch, "Bocchi the Rock!")); err != nil {
		t.Errorf("not in the archive: %v", err)
	}
}

func TestArchiveWaitsForTorrents(t *testing.T) {
	e, ms, arch := archiveEnv(t, false)
	ctx := context.Background()
	sid := int64(bocchiID)
	row := store.Download{InfoHash: "abc", SeriesID: &sid, SavePath: filepath.Join(e.root, "Bocchi the Rock!"),
		State: store.DownloadCompleted}
	if err := e.st.UpsertDownload(ctx, row); err != nil {
		t.Fatal(err)
	}
	e.seed("abc")
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchivedAt != nil || s.ArchiveNote != "waiting for 1 torrents" {
		t.Fatalf("series %+v", s)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Bocchi the Rock!")); err != nil {
		t.Errorf("folder moved: %v", err)
	}
	if len(ms.Refreshed()) != 0 {
		t.Error("refreshed without a move")
	}
	row.State = store.DownloadRemoved
	if err := e.st.UpsertDownload(ctx, row); err != nil {
		t.Fatal(err)
	}
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchivedAt == nil {
		t.Errorf("not archived after the torrent left: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(arch, "Bocchi the Rock!")); err != nil {
		t.Errorf("not in the archive: %v", err)
	}
}

func TestArchiveDryRunMovesNothing(t *testing.T) {
	e, ms, arch := archiveEnv(t, true)
	e.run(KindSync)
	if _, err := os.Stat(filepath.Join(e.root, "Bocchi the Rock!")); err != nil {
		t.Errorf("folder moved in a dry run: %v", err)
	}
	if ents, _ := os.ReadDir(arch); len(ents) != 0 {
		t.Errorf("archive holds %v", ents)
	}
	if s := e.series(bocchiID); s.ArchivedAt != nil {
		t.Errorf("archived in a dry run: %+v", s)
	}
	if len(ms.Refreshed()) != 0 {
		t.Error("refreshed in a dry run")
	}
}

func TestArchiveOffMakesNoCompletedCall(t *testing.T) {
	e, _, _ := archiveEnv(t, false)
	e.cfg.ArchiveRoot = ""
	e.run(KindSync)
	if e.al.completedCalls != 0 {
		t.Errorf("Completed called %d times with archive_root empty", e.al.completedCalls)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Bocchi the Rock!")); err != nil {
		t.Errorf("folder moved: %v", err)
	}
}

func TestArchiveCompletedErrorKeepsSync(t *testing.T) {
	e, ms, _ := archiveEnv(t, false)
	e.al.completedErr = os.ErrDeadlineExceeded
	res := e.run(KindSync)
	if res.Err != nil || res.Stats.Archived != 0 {
		t.Fatalf("err %v, stats %+v", res.Err, res.Stats)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Bocchi the Rock!")); err != nil {
		t.Errorf("folder moved: %v", err)
	}
	if len(ms.Refreshed()) != 0 {
		t.Error("refreshed")
	}
}

func TestArchiveWaitsForOtherSeriesTorrents(t *testing.T) {
	e, _, _ := archiveEnv(t, false)
	other := int64(frierenID)
	for _, sid := range []*int64{&other, nil} { // another series, then a row without a series
		row := store.Download{InfoHash: "xyz", SeriesID: sid, SavePath: filepath.Join(e.root, "Bocchi the Rock!", "S1"),
			State: store.DownloadCompleted}
		if err := e.st.UpsertDownload(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		e.seed("xyz")
		e.run(KindSync)
		if s := e.series(bocchiID); s.ArchivedAt != nil || s.ArchiveNote != "waiting for 1 torrents" {
			t.Fatalf("series %+v", s)
		}
	}
}

func TestArchiveDryRunWritesNoNote(t *testing.T) {
	e, _, _ := archiveEnv(t, true)
	sid := int64(bocchiID)
	row := store.Download{InfoHash: "abc", SeriesID: &sid, SavePath: filepath.Join(e.root, "Bocchi the Rock!"),
		State: store.DownloadCompleted}
	if err := e.st.UpsertDownload(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchiveNote != "" {
		t.Errorf("note written in a dry run: %q", s.ArchiveNote)
	}
}

func TestArchiveClearsNoteWhenNoLongerCompleted(t *testing.T) {
	e, _, _ := archiveEnv(t, false)
	if err := e.st.SetSeriesArchiveNote(context.Background(), bocchiID, "waiting for 1 torrents"); err != nil {
		t.Fatal(err)
	}
	e.al.completed = nil
	e.run(KindSync)
	if s := e.series(bocchiID); s.ArchiveNote != "" {
		t.Errorf("stale note kept: %q", s.ArchiveNote)
	}
}

func TestFranchiseFetchErrorKeepsSync(t *testing.T) {
	e := newEnv(t, true)
	var logs bytes.Buffer
	calls := 0
	e.orc.d.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.orc.d.FetchMedia = func(context.Context, []int64) ([]anilist.Media, error) {
		calls++
		return nil, errors.New("anilist down")
	}
	ctx := context.Background()
	for _, s := range testSeries {
		if err := e.st.UpsertSeries(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	err := e.st.WithTx(ctx, func(tx *store.Tx) error {
		return tx.ReplaceRelations(ctx, bocchiID, []store.Relation{{Namespace: "anilist", RelatedID: "999", RelationType: "PREQUEL"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	res := e.run(KindSync)
	if res.Err != nil || calls != 1 || !strings.Contains(logs.String(), "franchise: resolve failed") {
		t.Fatalf("err %v, calls %d, log %s", res.Err, calls, logs.String())
	}
	if m := e.series(frierenID).ShowMapping; m.Title == "" { // Derive ran after the failed fetch
		t.Errorf("no show mapping derived: %+v", m)
	}
}

// listArchiveEnv is an env with an archive root whose list is a real listsync.Syncer over a
// fake AniList account holding Frieren in status st. After the first sync Frieren has a
// folder with one file in the library.
func listArchiveEnv(t *testing.T, st animelist.Status) (*env, *animelisttest.Fake, *listsync.Syncer, string) {
	t.Helper()
	e := newEnv(t, false)
	arch := t.TempDir()
	e.cfg.ArchiveRoot = arch
	acc, entries := animelisttest.Sample()
	frieren := entries[0]
	frieren.Status = st
	fake := animelisttest.NewFake(acc, frieren)
	ls := listsync.New(fake, []string{"CURRENT", "REPEATING", "PLANNING"})
	e.orc.d.List = ls
	if res := e.run(KindSync); res.Err != nil {
		t.Fatal(res.Err)
	}
	folder := "Frieren"
	writeFile(t, filepath.Join(e.root, folder, "[SubsPlease] Sousou no Frieren - 01 (1080p).mkv"))
	if err := e.st.SetSeriesFolder(context.Background(), frierenID, &folder, false); err != nil {
		t.Fatal(err)
	}
	return e, fake, ls, arch
}

// A series already COMPLETED when it first entered the catalog (every status is synced)
// is never archived automatically.
func TestArchiveSkipsSeriesFinishedBeforeTracked(t *testing.T) {
	e, _, _, arch := listArchiveEnv(t, animelist.StatusCompleted)
	e.run(KindSync)
	s := e.series(frierenID)
	if s.ArchivedAt != nil || s.ArchiveNote != "finished before it was tracked: not archived automatically" {
		t.Fatalf("series %+v", s)
	}
	if _, err := os.Stat(filepath.Join(e.root, "Frieren")); err != nil {
		t.Errorf("folder moved: %v", err)
	}
	if ents, _ := os.ReadDir(arch); len(ents) != 0 {
		t.Errorf("archive holds %v", ents)
	}
}

// A series the app saw as CURRENT and that a later sync finds COMPLETED is archived.
func TestArchiveSeriesCompletedWhileTracked(t *testing.T) {
	e, fake, _, arch := listArchiveEnv(t, animelist.StatusCurrent)
	id := provider.ExternalID{Namespace: provider.NSAniList, ID: "154587"}
	if err := fake.SetProgress(context.Background(), id, 28, animelist.StatusCompleted); err != nil {
		t.Fatal(err)
	}
	if res := e.run(KindSync); res.Stats.Archived != 1 {
		t.Fatalf("archived %d, series %+v", res.Stats.Archived, e.series(frierenID))
	}
	if _, err := os.Stat(filepath.Join(arch, "Frieren")); err != nil {
		t.Errorf("not in the archive: %v", err)
	}
}

// A series completed in the app (watchdone, RecordEntry) is archived on the next sync.
func TestArchiveSeriesCompletedInTheApp(t *testing.T) {
	e, fake, ls, arch := listArchiveEnv(t, animelist.StatusCurrent)
	ctx := context.Background()
	id := provider.ExternalID{Namespace: provider.NSAniList, ID: "154587"}
	if err := fake.SetProgress(ctx, id, 28, animelist.StatusCompleted); err != nil {
		t.Fatal(err)
	}
	if err := ls.RecordEntry(ctx, e.st, store.ListEntry{SeriesID: frierenID, Instance: fake.Name(), Status: "COMPLETED", Progress: 28}); err != nil {
		t.Fatal(err)
	}
	if s := e.series(frierenID); s.Monitored || s.ListStatus != "COMPLETED" {
		t.Fatalf("after RecordEntry: %+v", s)
	}
	if res := e.run(KindSync); res.Stats.Archived != 1 {
		t.Fatalf("archived %d, series %+v", res.Stats.Archived, e.series(frierenID))
	}
	if _, err := os.Stat(filepath.Join(arch, "Frieren")); err != nil {
		t.Errorf("not in the archive: %v", err)
	}
}
