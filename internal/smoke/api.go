// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
)

// api talks to the instance's JSON API (docs/API.md) with an API token.
type api struct {
	base  string
	token string
	http  *http.Client
	// wait waits out a Retry-After; nil is sleep. Tests record the waits instead.
	wait func(context.Context, time.Duration) error
}

// apiError is an answer with an unexpected status.
type apiError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// rateRetries is how often do repeats a request the instance answered with 429: the
// outbound routes allow a burst of 3 (internal/web/route), and the suite calls several.
const rateRetries = 3

func (a *api) do(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = b
	}
	for attempt := 0; ; attempt++ {
		wait, err := a.once(ctx, method, path, payload, out)
		if wait == 0 || attempt == rateRetries {
			return err
		}
		pause := a.wait
		if pause == nil {
			pause = sleep
		}
		if err := pause(ctx, wait); err != nil {
			return err
		}
	}
}

// once sends one request. A 429 also returns how long to wait before trying again, from
// Retry-After (1 to 60 seconds, 5 when missing or unreadable).
func (a *api) once(ctx context.Context, method, path string, payload []byte, out any) (time.Duration, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(b))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		ae := &apiError{Method: method, Path: path, Status: resp.StatusCode, Body: msg}
		if resp.StatusCode == http.StatusTooManyRequests {
			return retryAfter(resp.Header.Get("Retry-After")), ae
		}
		return 0, ae
	}
	if out == nil {
		return 0, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return 0, fmt.Errorf("%s %s: decode: %w", method, path, err)
	}
	return 0, nil
}

// retryAfter reads a Retry-After in seconds, kept between 1 and 60; 5 when it is missing
// or not a number.
func retryAfter(h string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil {
		n = 5
	}
	return time.Duration(min(max(n, 1), 60)) * time.Second
}

func (a *api) get(ctx context.Context, path string, out any) error {
	return a.do(ctx, http.MethodGet, path, nil, out)
}

func (a *api) post(ctx context.Context, path string, in, out any) error {
	return a.do(ctx, http.MethodPost, path, in, out)
}

// --- the parts of the API answers the suite reads ---

type statusBody struct {
	Version string               `json:"version"`
	DryRun  bool                 `json:"dry_run"`
	Mode    string               `json:"mode"`
	Running bool                 `json:"running"`
	Next    map[string]time.Time `json:"next_runs"`
}

type doctorResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

type doctorBody struct {
	Failed  bool           `json:"failed"`
	Results []doctorResult `json:"results"`
}

type settingsBody struct {
	DryRun  bool   `json:"dry_run"`
	Mode    string `json:"mode"`
	Ranking struct {
		Criteria []string `json:"criteria"`
	} `json:"ranking"`
	AniListStatuses []string `json:"anilist_statuses"`
}

// Series is an entry of GET /api/series.
type Series struct {
	ID int64 `json:"id"`
	// AniListID is the series' AniList ID; nil from servers that do not report it,
	// whose series ID is the AniList ID.
	AniListID    *int64   `json:"anilist_id"`
	TitleRomaji  string   `json:"title_romaji"`
	TitleEnglish string   `json:"title_english"`
	Format       string   `json:"format"`
	AiringStatus string   `json:"airing_status"`
	Episodes     *int     `json:"episodes"`
	ListStatus   string   `json:"list_status"`
	Progress     int      `json:"progress"`
	FolderPath   *string  `json:"folder_path"`
	Monitored    bool     `json:"monitored"`
	WantedCount  int      `json:"wanted_count"`
	Attention    []string `json:"attention"`
}

// Title is the series' display title.
func (s Series) Title() string {
	if s.TitleEnglish != "" {
		return s.TitleEnglish
	}
	return s.TitleRomaji
}

// Episode is one cell of a series' episode grid.
type Episode struct {
	Episode int    `json:"episode"`
	State   string `json:"state"`
}

// HeldView is an entry of a series' held episodes.
type HeldView struct {
	Gate     string `json:"gate"`
	Reason   string `json:"reason"`
	Episodes []int  `json:"episodes"`
}

// SeriesDetail is GET /api/series/{id}.
type SeriesDetail struct {
	Series
	Grid   []Episode    `json:"episode_grid"`
	Gates  gates.Config `json:"gates"`
	Held   []HeldView   `json:"held"`
	Groups []string     `json:"groups"`
}

// state returns the grid state of episode e ("" when the grid has no such episode).
func (d *SeriesDetail) state(e int) string {
	for _, g := range d.Grid {
		if g.Episode == e {
			return g.State
		}
	}
	return ""
}

// present returns the episodes the grid shows on disk.
func (d *SeriesDetail) present() []int {
	var out []int
	for _, g := range d.Grid {
		if g.State == "present" {
			out = append(out, g.Episode)
		}
	}
	return out
}

// Library is GET /api/library.
type Library struct {
	Files           int      `json:"files"`
	Present         int      `json:"present"`
	Unknown         int      `json:"unknown"`
	Ignored         int      `json:"ignored"`
	IdentifiedRatio float64  `json:"identified_ratio"`
	UnmappedFolders int      `json:"unmapped_folders"`
	Unmapped        []string `json:"unmapped"`
	AttentionSeries int      `json:"attention_series"`
	Problems        int      `json:"problems"`
}

// Step is a pipeline step of a plan.
type Step struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Pick is a pick of a plan.
type Pick struct {
	SeriesID    int64   `json:"series_id"`
	SeriesTitle string  `json:"series_title"`
	Episodes    []int   `json:"episodes"`
	Batch       bool    `json:"batch"`
	Title       string  `json:"title"`
	InfoHash    string  `json:"infohash"`
	Group       string  `json:"group"`
	Resolution  int     `json:"resolution"`
	Size        int64   `json:"size"`
	Confidence  float64 `json:"confidence"`
}

// PlanHeld is an entry of a plan's held episodes.
type PlanHeld struct {
	SeriesID int64  `json:"series_id"`
	Episodes []int  `json:"episodes"`
	Gate     string `json:"gate"`
	Reason   string `json:"reason"`
	Release  string `json:"release,omitempty"`
}

// Query is a search query of a plan.
type Query struct {
	Purpose string `json:"purpose"`
	Text    string `json:"text,omitempty"`
}

// Plan is the result of a plan preview.
type Plan struct {
	RunID   int64      `json:"run_id"`
	DryRun  bool       `json:"dry_run"`
	Steps   []Step     `json:"steps"`
	Picks   []Pick     `json:"picks"`
	Held    []PlanHeld `json:"held"`
	Queries []Query    `json:"queries"`
	Budget  int        `json:"query_budget"`
	Errors  []string   `json:"errors"`
}

// PlanJob is GET/POST /api/debug/plan.
type PlanJob struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	Steps []Step `json:"steps"`
	Plan  *Plan  `json:"plan,omitempty"`
}

// Decision is an entry of GET /api/debug/decisions.
type Decision struct {
	RunID    int64    `json:"run_id"`
	InfoHash string   `json:"infohash"`
	Title    string   `json:"title"`
	SeriesID *int64   `json:"series_id"`
	Verdict  string   `json:"verdict"`
	Reasons  []string `json:"reasons"`
}

type groupsBody struct {
	Global []string            `json:"global"`
	Series map[string][]string `json:"series"`
}

type ruleView struct {
	Enabled bool   `json:"enabled"`
	Action  string `json:"action"`
}

type downloadView struct {
	ID       int64  `json:"id"`
	InfoHash string `json:"infohash"`
	State    string `json:"state"`
}

type approvalView struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

type gatesBody struct {
	Gates gates.Config `json:"gates"`
}

// CanaryCheck and CanaryResult mirror the answer of POST /api/debug/canary.
type CanaryCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// CanaryResult is the answer of POST /api/debug/canary.
type CanaryResult struct {
	Source         string        `json:"source"`
	SeriesID       int64         `json:"series_id,omitempty"`
	InfoHash       string        `json:"infohash"`
	Title          string        `json:"title"`
	SeriesFolder   string        `json:"series_folder,omitempty"`
	SavePath       string        `json:"save_path"`
	RemoteSavePath string        `json:"remote_save_path"`
	Leftovers      []string      `json:"leftovers_removed"`
	Checks         []CanaryCheck `json:"checks"`
	OK             bool          `json:"ok"`
	Ms             int64         `json:"ms"`
	Listed         *struct {
		SavePath string   `json:"save_path"`
		Category string   `json:"category"`
		Tags     []string `json:"tags"`
		Stopped  bool     `json:"stopped"`
	} `json:"listed,omitempty"`
}
