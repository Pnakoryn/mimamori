// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// expectation is testdata/layouts/<layout>/expected.json: the inventory a scan of
// <layout>/library must produce against the fixture catalog.
type expectation struct {
	// Folders maps library folders to their series (null: unmapped). Every folder the scan
	// records must be listed.
	Folders map[string]*int64 `json:"folders"`
	// Present maps AniList IDs to the episodes on disk ("1-12, 14").
	Present map[string]string `json:"present"`
	// Unknown and Ignored list the files that must not count, by path.
	Unknown []string `json:"unknown"`
	Ignored []string `json:"ignored"`
	// Untracked are AniList IDs left out of the engine's catalog: entries the user does
	// not list (only the later season of a show is on the list).
	Untracked []int64 `json:"untracked"`
}

// TestLayouts scans every fixture layout and compares the result with its expected
// inventory. Each layout is a real-world way of organising a library (DESIGN §4.2).
func TestLayouts(t *testing.T) {
	dirs, err := os.ReadDir(filepath.Join("testdata", "layouts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		t.Run(d.Name(), func(t *testing.T) {
			dir := filepath.Join("testdata", "layouts", d.Name())
			b, err := os.ReadFile(filepath.Join(dir, "expected.json"))
			if err != nil {
				t.Fatal(err)
			}
			var want expectation
			if err := json.Unmarshal(b, &want); err != nil {
				t.Fatal(err)
			}
			_, sc := newFixture(t, filepath.Join(dir, "library"), want.Untracked...)
			rep, err := sc.Scan(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			checkReport(t, rep, want)
		})
	}
}

func checkReport(t *testing.T, rep *Report, want expectation) {
	t.Helper()
	folders := map[string]*int64{}
	for _, f := range rep.Folders {
		folders[f.Path] = f.SeriesID
	}
	if got, w := fmtFolders(folders), fmtFolders(want.Folders); got != w {
		t.Errorf("folders:\n got %s\nwant %s", got, w)
	}
	present := map[string]string{}
	for id, eps := range BuildInventory(rep.Files) {
		present[strconv.FormatInt(id, 10)] = FormatRanges(eps)
	}
	if !reflect.DeepEqual(present, want.Present) {
		t.Errorf("present:\n got %v\nwant %v", present, want.Present)
	}
	var unknown, ignored []string
	for _, f := range rep.Files {
		switch f.Status {
		case store.FileUnknown:
			unknown = append(unknown, f.Path)
			if f.Reason == "" {
				t.Errorf("%s: unknown without a reason", f.Path)
			}
			if f.SeriesID != nil {
				t.Errorf("%s: unknown but assigned to %d", f.Path, *f.SeriesID)
			}
		case store.FileIgnored:
			ignored = append(ignored, f.Path)
		case store.FilePresent:
			if f.Confidence < 0.8 {
				t.Errorf("%s: present at confidence %.2f", f.Path, f.Confidence)
			}
		}
	}
	if !sameSet(unknown, want.Unknown) {
		t.Errorf("unknown:\n got %q\nwant %q", unknown, want.Unknown)
	}
	if !sameSet(ignored, want.Ignored) {
		t.Errorf("ignored:\n got %q\nwant %q", ignored, want.Ignored)
	}
}

func fmtFolders(m map[string]*int64) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := ""
	for _, k := range keys {
		v := "unmapped"
		if m[k] != nil {
			v = strconv.FormatInt(*m[k], 10)
		}
		out += "\n  " + k + " -> " + v
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	return reflect.DeepEqual(a, b)
}
