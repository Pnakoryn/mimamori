// SPDX-License-Identifier: GPL-3.0-or-later

// Package gates decides, after the facts (on disk, in flight, recently downloaded), which
// of a series' missing episodes may be downloaded (docs/DESIGN.md §4.2.8). A gate looks at
// an episode and either lets it through or vetoes it with a reason; the episode gates run as
// an ordered chain, each over what the gates before it let through. Run caps limit the picks
// of a run and are applied by the planner.
//
// The configuration comes in layers: the defaults, the config file's [gates] section, the
// global overrides stored through the API or the UI, and a series' own overrides. Overrides
// are JSON merge patches (RFC 7386) over the layer below, so a series can change one field
// of one gate and follow the global configuration in everything else.
//
// The former wanted policies are presets: all_missing is the default chain (list progress
// off), after_progress turns the list-progress gate on.
package gates

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Name names a gate.
type Name string

// Episode gates, and the run caps (which the planner applies to picks).
const (
	Ledger       Name = "ledger"
	ListStatus   Name = "list_status"
	Format       Name = "format"
	ListProgress Name = "list_progress"
	AirDate      Name = "air_date"
	LookAhead    Name = "look_ahead"
	RunCaps      Name = "run_caps"
)

// DefaultOrder is the chain order. The gates all have to agree, so the order only changes
// which reason is shown, except that the look-ahead limit must come last: it counts only
// episodes no other gate keeps out.
var DefaultOrder = []Name{Ledger, ListStatus, Format, ListProgress, AirDate, LookAhead}

// Valid reports whether n is an episode gate (one that can be ordered).
func (n Name) Valid() bool { return slices.Contains(DefaultOrder, n) }

// AniList list statuses.
var listStatuses = []string{"CURRENT", "PLANNING", "COMPLETED", "DROPPED", "PAUSED", "REPEATING"}

// Config is the complete gate configuration. The JSON names are the TOML names.
type Config struct {
	ListStatus   ListStatusGate   `toml:"list_status" json:"list_status"`
	Format       FormatGate       `toml:"format" json:"format"`
	ListProgress ListProgressGate `toml:"list_progress" json:"list_progress"`
	AirDate      AirDateGate      `toml:"air_date" json:"air_date"`
	LookAhead    LookAheadGate    `toml:"look_ahead" json:"look_ahead"`
	RunCaps      RunCapsGate      `toml:"run_caps" json:"run_caps"`
}

// ListStatusGate lets only series with certain list statuses download.
type ListStatusGate struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	// Statuses are the AniList list statuses that download.
	Statuses []string `toml:"statuses" json:"statuses"`
	// PlanningOnlyAiring lets a PLANNING series download only while it airs (RELEASING).
	PlanningOnlyAiring bool `toml:"planning_only_airing" json:"planning_only_airing"`
}

// FormatGate turns specials, OVAs and movies (AniList formats SPECIAL, OVA, MOVIE) on or off.
type FormatGate struct {
	Enabled  bool `toml:"enabled" json:"enabled"`
	Specials bool `toml:"specials" json:"specials"`
	OVA      bool `toml:"ova" json:"ova"`
	Movies   bool `toml:"movies" json:"movies"`
}

// ListProgressGate keeps out the episodes at or before the list progress (the
// after_progress preset).
type ListProgressGate struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	// Offset keeps that many watched episodes wanted: with progress 5 and offset 1,
	// episodes 1-4 are kept out and 5 is not.
	Offset int `toml:"offset" json:"offset"`
}

// AirDateGate only lets episodes through that aired within the last Days days ("no
// backfill").
type AirDateGate struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	Days    int  `toml:"days" json:"days"`
}

// LookAheadGate keeps at most Max unwatched episodes (after the list progress) on disk or
// on the way per series: a rolling buffer.
type LookAheadGate struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	Max     int  `toml:"max" json:"max"`
}

// RunCapsGate limits the downloads one run adds, and the downloads added in any 24 hours.
// 0 means no limit. Global only.
type RunCapsGate struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	PerRun  int  `toml:"per_run" json:"per_run"`
	PerDay  int  `toml:"per_day" json:"per_day"`
}

// Default returns the configuration of a fresh install: the ledger gate on, everything else
// off (the all_missing preset). The values of the gates that are off are what they use
// once they are turned on.
func Default() Config {
	return Config{
		ListStatus:   ListStatusGate{Statuses: []string{"CURRENT", "REPEATING", "PLANNING"}, PlanningOnlyAiring: true},
		Format:       FormatGate{Specials: true, OVA: true, Movies: true},
		ListProgress: ListProgressGate{},
		AirDate:      AirDateGate{Days: 14},
		LookAhead:    LookAheadGate{Max: 3},
	}
}

// Chain returns the order the episode gates run in: always DefaultOrder.
func (Config) Chain() []Name { return slices.Clone(DefaultOrder) }

// Enabled reports whether the named gate is on.
func (c Config) Enabled(n Name) bool {
	switch n {
	case Ledger:
		return true
	case ListStatus:
		return c.ListStatus.Enabled
	case Format:
		return c.Format.Enabled
	case ListProgress:
		return c.ListProgress.Enabled
	case AirDate:
		return c.AirDate.Enabled
	case LookAhead:
		return c.LookAhead.Enabled
	case RunCaps:
		return c.RunCaps.Enabled
	}
	return false
}

// DownloadsNothing reports whether c lets no series download: the list-status gate is on and
// allows no status (the series choice "Nothing"). It wins over an explicit request.
func (c Config) DownloadsNothing() bool {
	return c.ListStatus.Enabled && len(c.ListStatus.Statuses) == 0
}

// Validate reports every problem of the configuration.
func (c Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	for _, s := range c.ListStatus.Statuses {
		if !slices.Contains(listStatuses, s) {
			add("gates.list_status.statuses: %q is not one of %s", s, strings.Join(listStatuses, ", "))
		}
	}
	if c.ListProgress.Offset < 0 {
		add("gates.list_progress.offset: must not be negative")
	}
	if c.AirDate.Days < 0 || (c.AirDate.Enabled && c.AirDate.Days == 0) {
		add("gates.air_date.days: must be at least 1")
	}
	if c.LookAhead.Max < 0 || (c.LookAhead.Enabled && c.LookAhead.Max == 0) {
		add("gates.look_ahead.max: must be at least 1")
	}
	if c.RunCaps.PerRun < 0 || c.RunCaps.PerDay < 0 {
		add("gates.run_caps: per_run and per_day must not be negative (0 = no limit)")
	}
	return errors.Join(errs...)
}

func (c Config) clone() Config {
	c.ListStatus.Statuses = slices.Clone(c.ListStatus.Statuses)
	return c
}

// Patch is a JSON merge patch (RFC 7386) over a Config: {"list_progress": {"enabled": true}}
// changes one field and leaves the rest. A null removes the key from a stored patch (Merge),
// so the layer below shows through again.
type Patch map[string]any

// ParsePatch reads a patch from JSON; empty input and null are no patch.
func ParsePatch(b []byte) (Patch, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var p Patch
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("gates: not a JSON object: %w", err)
	}
	return p, nil
}

// JSON returns the patch as JSON ("{}" for none).
func (p Patch) JSON() []byte {
	if p == nil {
		return []byte("{}")
	}
	b, _ := json.Marshal(p) // a decoded patch always encodes
	return b
}

// Apply lays p over c and validates the result. Unknown keys are an error.
func (c Config) Apply(p Patch) (Config, error) {
	out := c.clone()
	if len(p) == 0 {
		return out, out.Validate()
	}
	dec := json.NewDecoder(bytes.NewReader(stripNulls(p).JSON()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return c, fmt.Errorf("gates: %w", err)
	}
	return out, out.Validate()
}

// CheckSeries rejects what a series' own patch may not change: the run caps are global.
func CheckSeries(p Patch) error {
	if _, ok := p[string(RunCaps)]; ok {
		return errors.New("gates: run_caps are global and cannot be set per series")
	}
	return nil
}

// Merge applies the merge patch b to the stored patch a (RFC 7386): objects merge, a null
// removes the key, anything else replaces it. Emptied objects are dropped. a is not changed.
func Merge(a, b Patch) Patch {
	out := Patch(mergeMaps(map[string]any(a), map[string]any(b)))
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeMaps(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if v == nil {
			delete(out, k)
			continue
		}
		bm, bok := v.(map[string]any)
		am, aok := out[k].(map[string]any)
		switch {
		case bok && aok:
			m := mergeMaps(am, bm)
			if len(m) == 0 {
				delete(out, k)
			} else {
				out[k] = m
			}
		case bok:
			if m := mergeMaps(nil, bm); len(m) > 0 {
				out[k] = m
			} else {
				delete(out, k)
			}
		default:
			out[k] = v
		}
	}
	return out
}

// stripNulls drops the nulls of p (a null means "the layer below" in a stored patch) and
// keeps everything else, empty objects included, so that unknown keys are still reported.
func stripNulls(p Patch) Patch { return Patch(withoutNulls(map[string]any(p))) }

func withoutNulls(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch x := v.(type) {
		case nil:
		case map[string]any:
			out[k] = withoutNulls(x)
		default:
			out[k] = v
		}
	}
	return out
}

// Diff returns the patch that turns base into c: only the values that differ.
func Diff(base, c Config) Patch {
	out := Patch(diffMaps(toMap(base), toMap(c)))
	if len(out) == 0 {
		return nil
	}
	return out
}

func toMap(c Config) map[string]any {
	b, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func diffMaps(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, bv := range b {
		av := a[k]
		am, aok := av.(map[string]any)
		bm, bok := bv.(map[string]any)
		if aok && bok {
			if d := diffMaps(am, bm); len(d) > 0 {
				out[k] = d
			}
			continue
		}
		if !reflect.DeepEqual(normEmpty(av), normEmpty(bv)) {
			out[k] = bv
		}
	}
	return out
}

// normEmpty makes a null list and an empty one equal.
func normEmpty(v any) any {
	if v == nil {
		return []any{}
	}
	return v
}

// Presets of the list-progress gate (the wanted policy of the API).
const (
	PresetAllMissing    = "all_missing"
	PresetAfterProgress = "after_progress"
	// PresetCustom is reported when the list-progress gate is on with an offset.
	PresetCustom = "custom"
)

// PresetPatch returns the patch of a preset.
func PresetPatch(name string) (Patch, error) {
	switch name {
	case PresetAllMissing:
		return Patch{string(ListProgress): map[string]any{"enabled": false, "offset": 0}}, nil
	case PresetAfterProgress:
		return Patch{string(ListProgress): map[string]any{"enabled": true, "offset": 0}}, nil
	}
	return nil, fmt.Errorf("gates: unknown preset %q (want %q or %q)", name, PresetAllMissing, PresetAfterProgress)
}

// PresetOf names the preset c's list-progress gate corresponds to.
func PresetOf(c Config) string {
	switch {
	case !c.ListProgress.Enabled:
		return PresetAllMissing
	case c.ListProgress.Offset == 0:
		return PresetAfterProgress
	}
	return PresetCustom
}

// Title is the name of a gate for the UI; the code name stays for the API and the logs.
func Title(n Name) string {
	switch n {
	case Ledger:
		return "Already downloaded"
	case ListStatus:
		return "List status"
	case Format:
		return "Specials, OVAs and movies"
	case ListProgress:
		return "List progress"
	case AirDate:
		return "Air-date window"
	case LookAhead:
		return "Look-ahead limit"
	case RunCaps:
		return "Download limits"
	}
	return string(n)
}

// Describe says in a few words what a gate does, for the UI.
func Describe(n Name) string {
	switch n {
	case Ledger:
		return "Never fetches an episode again that was downloaded and deleted, watched, skipped, blocked or unavailable."
	case ListStatus:
		return "Only series whose list status is one of these download."
	case Format:
		return "Download specials, OVAs and movies, or not."
	case ListProgress:
		return "Skip episodes at or before your list progress, optionally keeping some watched ones."
	case AirDate:
		return "Only episodes that aired within the last N days: no backfill."
	case LookAhead:
		return "At most N unwatched episodes on disk or on the way per series."
	case RunCaps:
		return "At most N downloads per run and per 24 hours (0 = no limit)."
	}
	return ""
}
