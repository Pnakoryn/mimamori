// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "time"

// CalendarItem is one episode of the calendar.
type CalendarItem struct {
	Date     string    `json:"date"` // the UTC day, YYYY-MM-DD
	At       time.Time `json:"at"`
	SeriesID int64     `json:"series_id"`
	Series   string    `json:"series"`
	Episode  int       `json:"episode"`
	// State is the ledger state, or "upcoming" for an episode that has not aired.
	State string `json:"state"`
	// Source says where At comes from: airs, projected, released or estimated.
	Source string `json:"source"`
}

// ExplainGate is a gate that holds the episode back.
type ExplainGate struct {
	Gate   string `json:"gate,omitempty"`
	Reason string `json:"reason"`
}

// ExplainDecision is one decision of the log about a release.
type ExplainDecision struct {
	RunID    int64    `json:"run_id"`
	InfoHash string   `json:"infohash"`
	Release  string   `json:"release,omitempty"`
	Verdict  string   `json:"verdict"`
	Reasons  []string `json:"reasons"`
}

// Explanation says why an episode is or is not downloaded.
type Explanation struct {
	SeriesID int64  `json:"series_id"`
	Series   string `json:"series"`
	Episode  int    `json:"episode,omitempty"`
	// State is the ledger state of the episode ("none" when it has no row).
	State string `json:"state,omitempty"`
	// Summary is the answer in plain sentences.
	Summary string        `json:"summary"`
	Gates   []ExplainGate `json:"gates"`
	// Decisions are the decisions about releases that cover the episode, the picked one
	// first, then by rank; one page of TotalDecisions, NextCursor fetches the next.
	Decisions      []ExplainDecision `json:"decisions"`
	TotalDecisions int               `json:"total_decisions"`
	NextCursor     string            `json:"next_cursor,omitempty"`
}
