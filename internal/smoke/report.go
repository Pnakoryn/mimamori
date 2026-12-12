// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
)

// Status is the outcome of a check.
type Status string

// Check outcomes, best first.
const (
	Pass Status = "pass"
	Skip Status = "skip"
	Warn Status = "warn"
	Fail Status = "fail"
)

func (s Status) rank() int {
	switch s {
	case Pass:
		return 0
	case Skip:
		return 1
	case Warn:
		return 2
	default:
		// Fail and unknown: the worst rank below.
	}
	return 3
}

// worse returns the worse of two outcomes.
func worse(a, b Status) Status {
	if b.rank() > a.rank() {
		return b
	}
	return a
}

// Check is the outcome of one check of the suite.
type Check struct {
	Name    string   `json:"name"`
	Status  Status   `json:"status"`
	Summary string   `json:"summary"`
	Details []string `json:"details"`
	Ms      int64    `json:"ms"`
}

// note adds a detail line and lowers the check's status to s when that is worse.
func (c *Check) note(s Status, format string, args ...any) {
	if c.Status == "" {
		c.Status = Pass
	}
	c.Status = worse(c.Status, s)
	c.Details = append(c.Details, fmt.Sprintf("%s: %s", strings.ToUpper(string(s)), fmt.Sprintf(format, args...)))
}

// Report is the outcome of the suite; it is also the JSON artifact.
type Report struct {
	Instance   string    `json:"instance"`
	AppVersion string    `json:"app_version"`
	Mode       string    `json:"mode"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Status     Status    `json:"status"`
	Checks     []Check   `json:"checks"`
	// Baseline is what the next run compares against; it is written only when nothing failed.
	Baseline *Baseline `json:"baseline,omitempty"`
	// ComparedWith names the baseline this run compared with (nil: none, the first run).
	ComparedWith *BaselineRef `json:"compared_with,omitempty"`
}

// BaselineRef names a baseline by the version that measured it and when.
type BaselineRef struct {
	AppVersion string    `json:"app_version"`
	At         time.Time `json:"at"`
}

// Failed reports whether a check failed.
func (r *Report) Failed() bool { return r.Status == Fail }

// Check returns the named check (nil when there is none).
func (r *Report) Check(name string) *Check {
	for i := range r.Checks {
		if r.Checks[i].Name == name {
			return &r.Checks[i]
		}
	}
	return nil
}

// WriteTable prints the pass/warn/fail table and the details of every check that did not pass.
func (r *Report) WriteTable(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "CHECK\tSTATUS\tTIME\tSUMMARY\n")
	for _, c := range r.Checks {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Name, strings.ToUpper(string(c.Status)),
			(time.Duration(c.Ms) * time.Millisecond).Round(100*time.Millisecond), c.Summary)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, c := range r.Checks {
		if len(c.Details) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(w, "\n%s:\n", c.Name)
		for _, d := range c.Details {
			_, _ = fmt.Fprintf(w, "  %s\n", d)
		}
	}
	if b := r.ComparedWith; b != nil {
		_, _ = fmt.Fprintf(w, "\ncompared with the baseline of %s measured %s\n", b.AppVersion, b.At.UTC().Format(time.RFC3339))
	} else {
		_, _ = fmt.Fprintf(w, "\nno baseline: nothing to compare with\n")
	}
	_, err := fmt.Fprintf(w, "\nsmoke suite %s: %s (%s, mode %s)\n", strings.ToUpper(string(r.Status)), r.Instance, r.AppVersion, r.Mode)
	return err
}

// WriteJSON writes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// Baseline is the state of the last successful run, kept on the runner: the next run
// compares the list, the library and the plan with it.
type Baseline struct {
	Format     int       `json:"format"`
	At         time.Time `json:"at"`
	Instance   string    `json:"instance"`
	AppVersion string    `json:"app_version"`
	// AniListCount is the number of list entries AniList returned (0 when not fetched).
	AniListCount int `json:"anilist_count"`
	// Series are the monitored series of the app.
	Series  []int64 `json:"series"`
	Library Library `json:"library"`
	// Attention are the series that needed attention.
	Attention []int64 `json:"attention"`
	// Present are the episodes on disk by series; PresentTotal is their number.
	Present      map[int64][]int `json:"present"`
	PresentTotal int             `json:"present_total"`
	WantedTotal  int             `json:"wanted_total"`
	// Pages are the median load times (ms) of the pages by path, the series page as /series/{id}.
	Pages map[string]int64 `json:"pages,omitempty"`
}

const baselineFormat = 1

// LoadBaseline reads a baseline file; a missing file is no baseline (nil, nil).
func LoadBaseline(path string) (*Baseline, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: baseline path is the operator's command-line flag
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var bl Baseline
	if err := json.Unmarshal(b, &bl); err != nil {
		return nil, fmt.Errorf("baseline %s: %w", path, err)
	}
	if bl.Format != baselineFormat {
		return nil, fmt.Errorf("baseline %s: format %d, want %d (delete it to start over)", path, bl.Format, baselineFormat)
	}
	return &bl, nil
}

// SaveBaseline writes b to path atomically.
func SaveBaseline(path string, b *Baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".smoke-baseline-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
