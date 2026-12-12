// SPDX-License-Identifier: GPL-3.0-or-later

package manual

import (
	"time"

	"github.com/Pnakoryn/mimamori/internal/dispatch"
)

// PickBody is one release of a preview.
type PickBody struct {
	InfoHash   string   `json:"infohash"`
	Title      string   `json:"title"`
	Group      string   `json:"group,omitempty"`
	Resolution int      `json:"resolution,omitempty"`
	Size       int64    `json:"size"`
	Seeders    int      `json:"seeders"`
	Episodes   []int    `json:"episodes"`
	Ranges     string   `json:"episode_ranges"`
	Release    string   `json:"release_episodes,omitempty"` // all the release holds, when more than episodes
	Confidence float64  `json:"confidence"`
	Reasons    []string `json:"reasons"`
	Held       []int    `json:"held_episodes"`
}

// PlanBody is the preview of a grab as the API and MCP answer it.
type PlanBody struct {
	PreviewID    string     `json:"preview_id"`
	ExpiresAt    time.Time  `json:"expires_at"`
	SeriesID     int64      `json:"series_id"`
	SeriesTitle  string     `json:"series_title"`
	Mode         string     `json:"mode"`
	Would        string     `json:"would"`
	Picks        []PickBody `json:"picks"`
	Uncovered    []int      `json:"uncovered_episodes"`
	UncoveredWhy string     `json:"uncovered_why,omitempty"`
	TotalSize    int64      `json:"total_size"`
	NeedsConfirm bool       `json:"needs_confirm"`
}

// GrabItem is the outcome of one pick of a grab.
type GrabItem struct {
	InfoHash   string          `json:"infohash"`
	Title      string          `json:"title"`
	Action     dispatch.Action `json:"action,omitempty"`
	ApprovalID int64           `json:"approval_id,omitempty"`
	Episodes   []int           `json:"episodes"`
	Release    string          `json:"release_episodes,omitempty"` // all the release holds, when more than episodes
	Error      string          `json:"error,omitempty"`
}

// GrabBody is what a grab of a preview did.
type GrabBody struct {
	SeriesID    int64      `json:"series_id"`
	SeriesTitle string     `json:"series_title"`
	Mode        string     `json:"mode"`
	Results     []GrabItem `json:"results"`
}
