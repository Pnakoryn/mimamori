// SPDX-License-Identifier: GPL-3.0-or-later

// Package wanted computes which episodes of a series still have to be downloaded:
// expected − local − in-flight − recently archived, then whatever the download gates keep
// out (internal/gates: the episode ledger, list status, format, list progress, media
// server, air date, look-ahead; docs/DESIGN.md §4.2 step 3, §4.2.8).
//
// Compute is the pure core; Calculator gathers its inputs from the store and the
// download client.
package wanted

import (
	"slices"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Policy names a gate preset, a shortcut for the list-progress gate (gates.PresetPatch).
type Policy string

// Policies.
const (
	// AllMissing wants every aired episode that is not on disk (the default): the
	// list-progress gate is off.
	AllMissing Policy = gates.PresetAllMissing
	// AfterProgress only wants episodes after the user's AniList progress: the
	// list-progress gate is on without an offset.
	AfterProgress Policy = gates.PresetAfterProgress
)

// Valid reports whether p is a known policy.
func (p Policy) Valid() bool { return p == AllMissing || p == AfterProgress }

// Preset returns base with the preset p applied (base itself for an unknown p).
func (p Policy) Preset(base gates.Config) gates.Config {
	patch, err := gates.PresetPatch(string(p))
	if err != nil {
		return base
	}
	c, err := base.Apply(patch)
	if err != nil {
		return base
	}
	return c
}

// PresetOf names the policy c corresponds to (gates.PresetOf; "custom" is not Valid).
func PresetOf(c gates.Config) Policy { return Policy(gates.PresetOf(c)) }

// DefaultGrace is how long a completed download counts as present while the library has
// not (yet) picked it up.
const DefaultGrace = 48 * time.Hour

// Reason says why an expected episode is not wanted.
type Reason string

// Exclusion reasons.
const (
	ReasonLocal       Reason = "local"       // already in the library
	ReasonInFlight    Reason = "in_flight"   // queued or downloading
	ReasonArchived    Reason = "archived"    // downloaded within the grace period
	ReasonUnmonitored Reason = "unmonitored" // series is not monitored
	// ReasonAttention: the library may hold the episode in files the scan could not place
	// (a folder whose name fits several series); nothing is wanted until it is mapped.
	ReasonAttention Reason = "attention"
	// The ledger gate keeps out episodes by their ledger state (internal/ledger): the
	// reason is the state.
	ReasonAcquiredRemoved Reason = "acquired_removed" // downloaded or on disk once, now gone
	ReasonWatched         Reason = "watched"
	ReasonSkipped         Reason = "skipped"
	ReasonBlocked         Reason = "blocked"
	ReasonUnavailable     Reason = "unavailable"
	// The other gates: the reason is the gate's name (gates.Veto.Code).
	ReasonListStatus   Reason = Reason(gates.ListStatus)
	ReasonFormat       Reason = Reason(gates.Format)
	ReasonListProgress Reason = Reason(gates.ListProgress) // at or before the list progress (after_progress)
	ReasonAirDate      Reason = Reason(gates.AirDate)
	ReasonLookAhead    Reason = Reason(gates.LookAhead)
)

// Airing statuses as AniList reports them.
const (
	StatusFinished  = "FINISHED"
	StatusReleasing = "RELEASING"
	StatusNotYet    = "NOT_YET_RELEASED"
	StatusCancelled = "CANCELLED"
	StatusHiatus    = "HIATUS"
)

// Series is the airing and list data the calculation needs.
type Series struct {
	ID           int64
	Format       string
	AiringStatus string
	Episodes     *int       // nil = unknown
	NextAiringEp *int       // the next episode to air (RELEASING)
	NextAiringAt *time.Time // when it airs
	ListStatus   string
	Progress     int
	Monitored    bool
}

// Input is everything Compute needs for one series.
type Input struct {
	Series Series
	// Gates is the series' effective gate configuration. The zero value has every gate
	// off; gates.Default() is a fresh install's chain.
	Gates gates.Config
	// Local holds the whole episodes on disk.
	Local []int
	// InFlight holds episodes of downloads that are queued, downloading or stalled
	// (database state merged with the client's torrents).
	InFlight []int
	// Archived holds episodes of completed downloads with the time they finished.
	Archived []Archived
	// MaxSeen is the highest episode any release of the series reports; 0 = none.
	MaxSeen int
	Now     time.Time
	Grace   time.Duration
	// Attention are the reasons the series needs attention (library.Attention). With
	// any, no episode that is not on disk is wanted.
	Attention []string
	// Ledger holds the episodes' ledger records, for the ledger gate.
	Ledger map[int]store.EpisodeRecord
	// Requested are episodes the user asked for again (ledger state wanted, set by a
	// person). Neither a recent download nor any gate keeps them out.
	Requested []int
	// Replace are episodes on disk the user asked to replace with another release
	// (store.Replacement whose file still holds the episode).
	Replace []int
	// FirstSeen is the earliest upload of a single-episode release per episode: the
	// air-date gate's fallback when AniList's schedule cannot tell.
	FirstSeen map[int]time.Time
}

// Archived is a completed download covering one episode.
type Archived struct {
	Episode int
	At      time.Time
}

// Exclusion is an expected episode that is not wanted, and why.
type Exclusion struct {
	Episode int
	Reason  Reason
	// Gate is the gate that kept the episode out; empty for the facts (local, in flight,
	// archived, unmonitored, attention).
	Gate gates.Name
	// Detail says why in words (gate vetoes only).
	Detail string
	// At is when the download finished (ReasonArchived only).
	At time.Time
}

// Result is the outcome for one series.
type Result struct {
	SeriesID int64
	// Policy is the preset the list-progress gate corresponds to (gates.PresetOf).
	Policy Policy
	// Gates is the configuration the series was evaluated with.
	Gates gates.Config
	// Expected are the episodes that should exist by now.
	Expected []int
	// Wanted are the expected episodes still to be downloaded.
	Wanted []int
	// Excluded lists every expected episode that is not wanted, ascending.
	Excluded []Exclusion
	// UncertainUpperBound is set when the episode count was not known and Expected came
	// from the highest episode seen in releases (more may exist).
	UncertainUpperBound bool
	// UpperBound says why the upper bound is uncertain: UpperBoundCountUnknown,
	// UpperBoundAiringUnknown or UpperBoundCancelled; "" when it is not.
	UpperBound string
	// Notes are series-level remarks ("not yet released", "no episode count").
	Notes []string
	// Attention are the reasons the series needs the user before anything of it is
	// planned: its episodes may be on disk in files the scan could not place. Its missing
	// episodes are excluded with ReasonAttention.
	Attention []string
	// Requested are the wanted episodes the user asked for again; a release downloaded
	// before may be picked for them. It includes the replacements being looked for.
	Requested []int
	// Replace are the episodes on disk with a pending replacement: wanted (and
	// requested) while no replacement is open, excluded as local while one is (in flight, or
	// ledger state upgrading).
	Replace []int
}

// WantedRanges formats Wanted as "1-3, 5".
func (r Result) WantedRanges() string { return library.FormatRanges(r.Wanted) }

// ExcludedBy returns the excluded episodes with the given reason.
func (r Result) ExcludedBy(reason Reason) []int {
	var out []int
	for _, e := range r.Excluded {
		if e.Reason == reason {
			out = append(out, e.Episode)
		}
	}
	return out
}

// Gated returns the exclusions a gate made.
func (r Result) Gated() []Exclusion {
	var out []Exclusion
	for _, e := range r.Excluded {
		if e.Gate != "" {
			out = append(out, e)
		}
	}
	return out
}

// Compute works out the wanted episodes of one series: the facts (monitored, on disk, in
// flight, asked for again, recently downloaded) first, then the gate chain over the rest.
func Compute(in Input) Result {
	res := Result{SeriesID: in.Series.ID, Policy: PresetOf(in.Gates), Gates: in.Gates,
		Attention: in.Attention}
	hi := expectedUpper(in, &res)
	for ep := 1; ep <= hi; ep++ {
		res.Expected = append(res.Expected, ep)
	}

	local, inflight, requested, replace := toSet(in.Local), toSet(in.InFlight), toSet(in.Requested), toSet(in.Replace)
	archived := map[int]time.Time{}
	for _, a := range in.Archived {
		if in.Grace > 0 && !a.At.IsZero() && in.Now.Sub(a.At) <= in.Grace && a.At.After(archived[a.Episode]) {
			archived[a.Episode] = a.At
		}
	}

	// A series set to "Nothing" downloads nothing: an explicit request or a replacement goes
	// to the gates like any missing episode, and the list-status gate keeps it out.
	if in.Gates.DownloadsNothing() {
		requested, replace = map[int]bool{}, map[int]bool{}
	}
	var open []int // the missing episodes the facts leave to the gates
	for _, ep := range res.Expected {
		// A replacement of an episode the user skipped or blocked since is not looked for:
		// the user's later "never download it" wins.
		replace[ep] = replace[ep] && in.Ledger[ep].State != ledger.Skipped && in.Ledger[ep].State != ledger.Blocked
		if local[ep] && replace[ep] {
			res.Replace = append(res.Replace, ep)
		}
		switch {
		case local[ep] && replace[ep] && in.Series.Monitored && len(in.Attention) == 0 && !inflight[ep] &&
			in.Ledger[ep].State != ledger.Upgrading:
			// The user asked for another release of a file on disk: wanted like a request. Not
			// while a replacement is open (downloading, or downloaded with the old file not
			// moved away yet): a second one would leave several files for the episode.
			res.Requested = append(res.Requested, ep)
		case local[ep]:
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonLocal})
		case !in.Series.Monitored && inflight[ep]:
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonInFlight})
		case !in.Series.Monitored && !archived[ep].IsZero():
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonArchived, At: archived[ep]})
		case !in.Series.Monitored:
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonUnmonitored})
		case len(in.Attention) > 0:
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonAttention})
		case inflight[ep]:
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonInFlight})
		case requested[ep]:
			res.Requested = append(res.Requested, ep)
		case !archived[ep].IsZero():
			res.Excluded = append(res.Excluded, Exclusion{Episode: ep, Reason: ReasonArchived, At: archived[ep]})
		default:
			open = append(open, ep)
		}
	}
	if len(open) > 0 {
		s := in.Series
		out := in.Gates.Evaluate(gates.Facts{
			Series: gates.Series{ID: s.ID, Format: s.Format, AiringStatus: s.AiringStatus, ListStatus: s.ListStatus,
				Progress: s.Progress, NextAiringEp: s.NextAiringEp, NextAiringAt: s.NextAiringAt},
			Now: in.Now, Ledger: in.Ledger, OnDisk: in.Local, InFlight: in.InFlight, Requested: res.Requested,
			FirstSeen: in.FirstSeen,
		}, open)
		for _, v := range out.Vetoes {
			res.Excluded = append(res.Excluded, Exclusion{Episode: v.Episode, Reason: Reason(v.Code), Gate: v.Gate, Detail: v.Detail})
		}
		res.Wanted = append(res.Wanted, out.Allowed...)
	}
	res.Wanted = append(res.Wanted, res.Requested...)
	slices.Sort(res.Wanted)
	slices.SortStableFunc(res.Excluded, func(a, b Exclusion) int { return a.Episode - b.Episode })
	return res
}

// Why an upper bound is uncertain (Result.UpperBound).
const (
	// UpperBoundCountUnknown: FINISHED without an episode count.
	UpperBoundCountUnknown = "count_unknown"
	// UpperBoundAiringUnknown: RELEASING or HIATUS without a next airing episode.
	UpperBoundAiringUnknown = "airing_unknown"
	// UpperBoundCancelled: CANCELLED; fewer episodes may have aired than planned.
	UpperBoundCancelled = "cancelled"
)

// expectedUpper returns the highest episode that should exist by now, and records notes
// and the uncertainty flag on res.
func expectedUpper(in Input, res *Result) int {
	s := in.Series
	known := 0
	if s.Episodes != nil && *s.Episodes > 0 {
		known = *s.Episodes
	}
	// fromReleases is the fallback when AniList cannot tell: the highest episode seen,
	// never above a known total.
	fromReleases := func(code, why string) int {
		res.UncertainUpperBound = true
		res.UpperBound = code
		res.Notes = append(res.Notes, why)
		hi := in.MaxSeen
		if known > 0 && hi > known {
			hi = known
		}
		return hi
	}
	switch s.AiringStatus {
	case StatusFinished:
		if known > 0 {
			return known
		}
		return fromReleases(UpperBoundCountUnknown, "episode count unknown; using the highest episode seen in releases")
	case StatusReleasing, StatusHiatus:
		if s.NextAiringEp != nil && *s.NextAiringEp > 0 {
			hi := *s.NextAiringEp - 1
			if known > 0 && hi > known {
				hi = known
			}
			return hi
		}
		return fromReleases(UpperBoundAiringUnknown, "next airing episode unknown; using the highest episode seen in releases")
	case StatusCancelled:
		// Fewer episodes may have aired than were planned.
		return fromReleases(UpperBoundCancelled, "cancelled; using the highest episode seen in releases")
	case StatusNotYet:
		res.Notes = append(res.Notes, "not yet released")
		return 0
	default:
		res.Notes = append(res.Notes, "unknown airing status "+strconv.Quote(s.AiringStatus))
		return 0
	}
}

func toSet(eps []int) map[int]bool {
	m := make(map[int]bool, len(eps))
	for _, e := range eps {
		m[e] = true
	}
	return m
}
