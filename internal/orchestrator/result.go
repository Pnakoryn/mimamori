// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/planner"
)

// Step statuses.
const (
	StatusOK       = "ok"
	StatusDegraded = "degraded" // failed; the run went on with stored data
	StatusFailed   = "failed"   // failed; the run stopped
	StatusSkipped  = "skipped"
)

// Step is one timed pipeline step.
type Step struct {
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	Duration time.Duration `json:"-"`
	Summary  string        `json:"summary,omitempty"`
	Error    string        `json:"error,omitempty"`
}

// MarshalJSON stores the duration in milliseconds.
func (s Step) MarshalJSON() ([]byte, error) {
	type plain Step
	return json.Marshal(struct {
		plain
		Millis int64 `json:"ms"`
	}{plain(s), s.Duration.Milliseconds()})
}

// Stats are what a run did; they are stored as runs.stats_json.
type Stats struct {
	Steps []Step `json:"steps"`

	SeriesAdded       int `json:"series_added"`
	SeriesUpdated     int `json:"series_updated"`
	SeriesUnmonitored int `json:"series_unmonitored"`
	// Archived counts the series folders moved to archive_root by the sync step.
	Archived int `json:"archived,omitempty"`

	FilesScanned int `json:"files_scanned"`
	FilesPresent int `json:"files_present"`
	FilesUnknown int `json:"files_unknown"`

	SeriesWanted   int `json:"series_wanted"`
	EpisodesWanted int `json:"episodes_wanted"`
	// SeriesAttention counts series left out of planning because the library may hold
	// their episodes in files the scan could not place.
	SeriesAttention int `json:"series_attention,omitempty"`
	// LibraryProblems counts the library problems: a missing mount, or removals held back.
	LibraryProblems int `json:"library_problems,omitempty"`
	// EpisodesHeld counts the missing episodes the download gates kept out.
	EpisodesHeld int `json:"episodes_held,omitempty"`

	Queries      int `json:"queries"`
	ReleasesSeen int `json:"releases_seen"` // results of all queries together
	Candidates   int `json:"candidates"`    // releases of wanted series that were evaluated
	Picks        int `json:"picks"`
	Unresolved   int `json:"unresolved"` // series with wanted episodes no pick covers
	// PicksCapped counts the picks the run caps held back for a later run.
	PicksCapped int `json:"picks_capped,omitempty"`

	Added          int `json:"added"`
	Adopted        int `json:"adopted"`
	WouldAdd       int `json:"would_add"`
	DispatchFailed int `json:"dispatch_failed"`
	// Queued counts the picks put in the approval queue (mode "approve"); ApprovalsPending
	// is the queue's length after the run and ApprovalsExpired the picks that expired.
	Queued           int `json:"queued,omitempty"`
	ApprovalsPending int `json:"approvals_pending,omitempty"`
	ApprovalsExpired int `json:"approvals_expired,omitempty"`

	Completed    int `json:"completed"`
	Stalled      int `json:"stalled"`
	Failed       int `json:"failed"`
	Vanished     int `json:"vanished"`
	TrackAdopted int `json:"track_adopted"`
	// Upgraded and UpgradesFailed count the quality upgrades tracking settled (§4.2.13).
	Upgraded       int `json:"upgraded,omitempty"`
	UpgradesFailed int `json:"upgrades_failed,omitempty"`

	// LedgerChanges counts the episode ledger transitions of the run (scan, tracking, the
	// reconciliation before wanted, dispatch).
	LedgerChanges int `json:"ledger_changes,omitempty"`

	// Errors are problems the run went on despite besides degraded steps (whose error is
	// in Steps): source failures, a stale anime-relations copy, picks that could not be
	// added, rescans that will be retried.
	Errors []string `json:"errors,omitempty"`
}

// Result is the outcome of a run.
type Result struct {
	RunID  int64 // zero for a tracking run that changed nothing (not recorded)
	Kind   Kind
	DryRun bool
	// Queue is mode "approve": the run queued its picks instead of adding them.
	Queue    bool
	Started  time.Time
	Finished time.Time
	Stats    Stats
	// Err ended the run early.
	Err error

	Sync     *listsync.Result
	Plan     *planner.Plan
	Dispatch *dispatch.Report
	Track    *dispatch.TrackReport
}

// eventful reports whether tracking changed anything worth a history row.
func (r *Result) eventful() bool {
	s := r.Stats
	if s.Completed+s.Stalled+s.Failed+s.Vanished+s.TrackAdopted+s.Upgraded+s.UpgradesFailed > 0 || len(s.Errors) > 0 {
		return true
	}
	for _, st := range s.Steps {
		if st.Status != StatusOK && st.Status != StatusSkipped {
			return true
		}
	}
	return false
}

// WriteSteps prints one line per step with its status, duration and summary, then the
// problems the run went on despite.
func (r *Result) WriteSteps(w io.Writer) error {
	var b strings.Builder
	mode := ""
	if r.DryRun {
		mode = ", dry run"
	} else if r.Queue {
		mode = ", approve mode"
	}
	fmt.Fprintf(&b, "Run %d (%s%s)\n", r.RunID, r.Kind, mode)
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	for _, s := range r.Stats.Steps {
		took := ""
		if s.Status != StatusSkipped {
			took = s.Duration.Round(time.Millisecond).String()
		}
		text := s.Summary
		if s.Error != "" {
			text = strings.TrimSpace(s.Error + "; " + s.Summary)
			text = strings.TrimSuffix(text, ";")
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", s.Name, s.Status, took, text)
	}
	_ = tw.Flush()
	for _, e := range r.Stats.Errors {
		fmt.Fprintf(&b, "  ! %s\n", e)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
