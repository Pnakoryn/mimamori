// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

// TestScanRunWithSeriesIDsScansOnlyThoseSeries: a KindScan run with SeriesIDs re-reads only
// that series' folder; files of another series are left alone until a whole-library scan.
func TestScanRunWithSeriesIDsScansOnlyThoseSeries(t *testing.T) {
	e := newEnv(t, true)
	frieren := filepath.Join(e.root, "Sousou no Frieren")
	writeFile(t, filepath.Join(frieren, "[SubsPlease] Sousou no Frieren - 01 (1080p).mkv"))
	if res := e.run(KindSync); res.Err != nil {
		t.Fatal(res.Err)
	}
	if res := e.run(KindScan); res.Err != nil {
		t.Fatal(res.Err)
	}
	newBocchi := "Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - 06 (1080p).mkv"
	newFrieren := "Sousou no Frieren/[SubsPlease] Sousou no Frieren - 02 (1080p).mkv"
	writeFile(t, filepath.Join(e.root, filepath.FromSlash(newBocchi)))
	writeFile(t, filepath.Join(e.root, filepath.FromSlash(newFrieren)))

	res := e.run(KindScan, func(o *Options) { o.SeriesIDs = []int64{130003} })
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if got := stepStatus(res)["scan"]; got != StatusOK {
		t.Fatalf("scan step = %q, want ok (%+v)", got, res.Stats.Steps)
	}
	var sum string
	for _, st := range res.Stats.Steps {
		if st.Name == "scan" {
			sum = st.Summary
		}
	}
	if want := "6 files, 6 present, 0 unknown"; sum != want {
		t.Fatalf("summary = %q, want %q", sum, want)
	}
	paths := e.filePaths()
	if !slices.Contains(paths, newBocchi) {
		t.Fatalf("the series' new file was not scanned: %v", paths)
	}
	if slices.Contains(paths, newFrieren) {
		t.Fatalf("another series' folder was re-read: %v", paths)
	}

	if res := e.run(KindScan); res.Err != nil {
		t.Fatal(res.Err)
	}
	if paths := e.filePaths(); !slices.Contains(paths, newFrieren) {
		t.Fatalf("a scan without SeriesIDs did not scan the whole library: %v", paths)
	}
}

func (e *env) filePaths() []string {
	e.t.Helper()
	fs, err := e.st.ListLocalFiles(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		out = append(out, f.Path)
	}
	return out
}
