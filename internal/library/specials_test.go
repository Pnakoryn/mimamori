// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// specialPaths are real specials next to a TV series; the entries of the specials
// themselves are left out of the catalog, so the scan can only keep them as extras.
var specialPaths = []string{
	"Go-toubun no Hanayome (2019)/Season 01/[SubsPlease] Go-toubun no Hanayome (01-12) [Batch]/[SubsPlease] Go-toubun no Hanayome - 01 (720p) [AAAAAAAA].mkv",
	"Go-toubun no Hanayome (2019)/Season 00/[SubsPlease] Go-toubun no Hanayome Specials (01-04) (720p) [Batch]/[SubsPlease] Go-toubun no Hanayome Specials - 03 (720p) [536E03AA].mkv",
	"Kaijuu 8-gou (2024)/Season 01/[Sokudo] Kaijuu 8-gou - S02 [1080p AV1][Dual Audio]/[Sokudo] Kaijuu 8-gou - S00E01 [1080p AV1][Dual Audio].mkv",
	"Yahari Ore no Seishun Love Come wa Machigatteiru (2013)/Season 00/[smol] Yahari Ore no Seishun Love Come wa Machigatteiru. - S00E03 (BD 1080p HEVC Opus) [7B1938BF].mkv",
	"[Oshi no Ko] (2023)/Season 01/[Erai-raws] Oshi no Ko - 01 ~ 11 [1080p][HEVC][Multiple Subtitle]/[Erai-raws] Oshi no Ko - 07_5 [1080p][HEVC][FAF908CA].mkv",
}

const (
	goToubunSpecial = 163327
	kaijuuSpecial1  = 179999
	kaijuuSpecial2  = 204431
	kaijuuSpecial3  = 186300
	kaijuuMovie     = 179998
)

// A special-marked file that names another franchise is not an extra of the folder's series.
func TestSpecialOfAnotherFranchiseStaysUnknown(t *testing.T) {
	root := t.TempDir()
	const p = "Go-toubun no Hanayome (2019)/Season 01/[Sokudo] Kaijuu 8-gou - S00E99 [1080p AV1].mkv"
	touch(t, root, "Go-toubun no Hanayome (2019)/Season 01/[G] Go-toubun no Hanayome - 05.mkv", "")
	touch(t, root, p, "")
	_, sc := newFixture(t, root, goToubunSpecial)
	rep, err := sc.Scan(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := fileByPath(rep, p)
	if !ok {
		t.Fatalf("%s: not scanned", p)
	}
	if f.Status != store.FileUnknown || strings.HasPrefix(f.Reason, specialReason) {
		t.Errorf("status %s, reason %q: want unknown, not an extra of the folder's series", f.Status, f.Reason)
	}
}

func TestSpecialsOfTheFolderSeriesAreExtras(t *testing.T) {
	root := t.TempDir()
	for _, p := range specialPaths {
		touch(t, root, p, "")
	}
	touch(t, root, "Go-toubun no Hanayome (2019)/Season 01/[G] Go-toubun no Hanayome - 05.mkv", "")
	touch(t, root, "Kaijuu 8-gou (2024)/Season 01/[G] Kaijuu 8-gou - 05.mkv", "")
	st, sc := newFixture(t, root, goToubunSpecial, 177191, kaijuuSpecial1, kaijuuSpecial2, kaijuuSpecial3, kaijuuMovie)
	rep, err := sc.Scan(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range specialPaths[1:] {
		f, ok := fileByPath(rep, p)
		if !ok {
			t.Fatalf("%s: not scanned", p)
		}
		if f.Status != store.FileIgnored || !strings.HasPrefix(f.Reason, "a special of ") || f.Suggestion == nil {
			t.Errorf("%s: status %s, reason %q, suggestion %v", p, f.Status, f.Reason, f.Suggestion)
		}
	}
	for _, p := range []string{specialPaths[0],
		"Go-toubun no Hanayome (2019)/Season 01/[G] Go-toubun no Hanayome - 05.mkv",
		"Kaijuu 8-gou (2024)/Season 01/[G] Kaijuu 8-gou - 05.mkv"} {
		if f, _ := fileByPath(rep, p); f.Status != store.FilePresent {
			t.Errorf("%s: status %s (%s), want present", p, f.Status, f.Reason)
		}
	}

	// The special's own entry arrives: the next scan places the file there.
	rep, err = newScanner(t, st, root, goToubunSpecial, 177191, kaijuuSpecial2, kaijuuSpecial3, kaijuuMovie).Scan(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := fileByPath(rep, specialPaths[2])
	if f.Status != store.FilePresent || f.SeriesID == nil || *f.SeriesID != kaijuuSpecial1 {
		t.Errorf("with the special's entry: status %s series %v (%s)", f.Status, f.SeriesID, f.Reason)
	}
}

// keepSpecial ties a special to the folder's franchise, not only to the folder's own series:
// Yahari's later-season folder holds a special that the name guesses as the first season.
func TestKeepSpecialSameFranchise(t *testing.T) {
	const first, later, other = 14813, 20698, goToubunSpecial
	_, sc := newFixture(t, t.TempDir())
	run, err := sc.begin(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	info := &release.Info{Type: release.TypeSpecial}
	for _, c := range []struct {
		name  string
		guess int64
		want  bool
	}{{"first season of the folder's later season", first, true}, {"folder's own series", later, true}, {"another franchise", other, false}} {
		f := &store.LocalFile{}
		got := run.keepSpecial(f, info, folderCtx{series: later}, recognition.Match{SeriesID: c.guess, Identified: true})
		if got != c.want || (got && (f.Status != store.FileIgnored || f.Suggestion == nil || *f.Suggestion != c.guess)) {
			t.Errorf("%s: kept %v (%s, %v), want %v", c.name, got, f.Status, f.Suggestion, c.want)
		}
	}
}

// Dorohedoro is not in the fixture catalog: its OVA sits next to a tracked TV entry.
func TestSpecialOVAOfAnAddedSeries(t *testing.T) {
	const id = 114745
	root := t.TempDir()
	const p = "Dorohedoro (2020)/Season 00/[Group] Dorohedoro - OVA 01 [1080p].mkv"
	touch(t, root, "Dorohedoro (2020)/Season 01/[Group] Dorohedoro - 05 [1080p].mkv", "")
	touch(t, root, p, "")
	st, _ := newFixture(t, root)
	eps, year := 12, 2020
	err := st.WithTx(t.Context(), func(tx *store.Tx) error {
		if err := tx.UpsertSeries(t.Context(), store.Series{ID: id, TitleRomaji: "Dorohedoro", Format: "TV", Episodes: &eps,
			SeasonYear: &year, ListStatus: "CURRENT", Monitored: true}); err != nil {
			return err
		}
		return tx.ReplaceTitles(t.Context(), id, store.TitleMain,
			[]store.SeriesTitle{{Title: "Dorohedoro", Normalized: recognition.Normalize("Dorohedoro", recognition.LevelFull)}})
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := newScanner(t, st, root).Scan(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := fileByPath(rep, p)
	if !ok {
		t.Fatalf("%s: not scanned", p)
	}
	if f.Status != store.FileIgnored || !strings.HasPrefix(f.Reason, specialReason) {
		t.Errorf("status %s, reason %q: want an extra of Dorohedoro", f.Status, f.Reason)
	}
}
