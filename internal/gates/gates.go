// SPDX-License-Identifier: GPL-3.0-or-later

package gates

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Series is what the gates know of a series.
type Series struct {
	ID           int64
	Format       string // AniList format: TV, TV_SHORT, MOVIE, SPECIAL, OVA, ONA, MUSIC
	AiringStatus string // RELEASING, FINISHED, ...
	ListStatus   string // CURRENT, PLANNING, ...; "" = not on the list
	Progress     int
	NextAiringEp *int
	NextAiringAt *time.Time
}

// Facts are the inputs of one series' evaluation.
type Facts struct {
	Series Series
	Now    time.Time
	// Ledger holds the episodes' ledger records.
	Ledger map[int]store.EpisodeRecord
	// OnDisk, InFlight and Requested are the episodes in the library, on the way, and asked
	// for again; the look-ahead limit counts the ones after the list progress.
	OnDisk, InFlight, Requested []int
	// FirstSeen is the earliest upload time of a single-episode release per episode: the
	// air date when AniList's schedule cannot tell.
	FirstSeen map[int]time.Time
}

// Veto is an episode a gate keeps out.
type Veto struct {
	Episode int
	Gate    Name
	// Code is the short reason: the ledger state for the ledger gate, else the gate's name.
	Code string
	// Detail says why in words; the same for every episode the same rule keeps out, so that
	// episodes can be grouped by it.
	Detail string
}

// Outcome is the result of the chain for one series.
type Outcome struct {
	Allowed []int
	Vetoes  []Veto
}

// Evaluate runs the episode gates of c in chain order over eps (episodes that the facts did
// not rule out). Each gate sees only what the gates before it let through.
func (c Config) Evaluate(f Facts, eps []int) Outcome {
	remaining := slices.Clone(eps)
	slices.Sort(remaining)
	var out Outcome
	for _, n := range c.Chain() {
		if !c.Enabled(n) || len(remaining) == 0 {
			continue
		}
		var vetoes []Veto
		switch n {
		case Ledger:
			vetoes = c.ledger(f, remaining)
		case ListStatus:
			vetoes = c.listStatus(f, remaining)
		case Format:
			vetoes = c.format(f, remaining)
		case ListProgress:
			vetoes = c.listProgress(f, remaining)
		case AirDate:
			vetoes = c.airDate(f, remaining)
		case LookAhead:
			vetoes = c.lookAhead(f, remaining)
		default:
			// Run caps apply to the whole run, not per series: no vetoes here.
		}
		if len(vetoes) == 0 {
			continue
		}
		out.Vetoes = append(out.Vetoes, vetoes...)
		remaining = withoutVetoed(remaining, vetoes)
	}
	out.Allowed = remaining
	slices.SortStableFunc(out.Vetoes, func(a, b Veto) int { return a.Episode - b.Episode })
	return out
}

// every vetoes all episodes with the same reason.
func every(eps []int, n Name, detail string) []Veto {
	out := make([]Veto, len(eps))
	for i, e := range eps {
		out[i] = Veto{Episode: e, Gate: n, Code: string(n), Detail: detail}
	}
	return out
}

// withoutVetoed drops the vetoed episodes from eps.
func withoutVetoed(eps []int, vetoes []Veto) []int {
	gone := map[int]bool{}
	for _, v := range vetoes {
		gone[v.Episode] = true
	}
	return slices.DeleteFunc(eps, func(e int) bool { return gone[e] })
}

func (c Config) ledger(f Facts, eps []int) []Veto {
	var out []Veto
	for _, e := range eps {
		rec := f.Ledger[e]
		if ledger.Excludes(rec.State) {
			out = append(out, ledgerVeto(e, rec))
		}
	}
	return out
}

// RemovedWords says what an episode whose file was removed (acquired_removed) is, and how
// to bring it back.
const RemovedWords = "removed from disk; use Download again to fetch it"

// ledgerVeto is the veto for an episode the ledger rules out. The detail is in the
// product's words, the state's code is in Code. For skipped and blocked episodes it says
// who decided and why ("blocked (user: not canon)"), so that the plan, the API and the UI
// show the reason; episodes sharing it group together.
func ledgerVeto(ep int, rec store.EpisodeRecord) Veto {
	detail := strings.ReplaceAll(string(rec.State), "_", " ")
	if rec.State == ledger.AcquiredRemoved {
		detail = RemovedWords
	}
	if (rec.State == ledger.Skipped || rec.State == ledger.Blocked) && rec.Actor != "" {
		detail += " (" + rec.Actor
		if rec.Reason != "" {
			detail += ": " + rec.Reason
		}
		detail += ")"
	}
	return Veto{Episode: ep, Gate: Ledger, Code: string(rec.State), Detail: detail}
}

func (c Config) listStatus(f Facts, eps []int) []Veto {
	g, s := c.ListStatus, f.Series
	switch {
	case s.ListStatus == "":
		return every(eps, ListStatus, "not on the list")
	case c.DownloadsNothing():
		return every(eps, ListStatus, `"Download for this series" is set to Nothing`)
	case !slices.Contains(g.Statuses, s.ListStatus):
		return every(eps, ListStatus, "list status "+s.ListStatus+" does not download")
	case s.ListStatus == "PLANNING" && g.PlanningOnlyAiring && s.AiringStatus != "RELEASING":
		return every(eps, ListStatus, "list status PLANNING downloads only while the show airs")
	}
	return nil
}

func (c Config) format(f Facts, eps []int) []Veto {
	g := c.Format
	var off string
	switch f.Series.Format {
	case "SPECIAL":
		if !g.Specials {
			off = "specials are"
		}
	case "OVA":
		if !g.OVA {
			off = "OVAs are"
		}
	case "MOVIE":
		if !g.Movies {
			off = "movies are"
		}
	}
	if off == "" {
		return nil
	}
	return every(eps, Format, off+" turned off")
}

func (c Config) listProgress(f Facts, eps []int) []Veto {
	p, off := f.Series.Progress, c.ListProgress.Offset
	limit := p - off
	if limit <= 0 {
		return nil
	}
	detail := fmt.Sprintf("at or before list progress %d", p)
	if off > 0 {
		detail = fmt.Sprintf("at or before episode %d (list progress %d, keeping %d watched)", limit, p, off)
	}
	var out []Veto
	for _, e := range eps {
		if e <= limit {
			out = append(out, Veto{Episode: e, Gate: ListProgress, Code: string(ListProgress), Detail: detail})
		}
	}
	return out
}

// week is the assumed time between two episodes of an airing show.
const week = 7 * 24 * time.Hour

// AiredAt estimates when an episode aired: from AniList's next airing episode and time,
// assuming one episode a week, for episodes before the next one; else the first upload of a
// single-episode release of it. ok is false when neither can tell.
func AiredAt(s Series, ep int, firstSeen map[int]time.Time) (at time.Time, ok bool) {
	if s.NextAiringEp != nil && s.NextAiringAt != nil && ep < *s.NextAiringEp {
		return s.NextAiringAt.Add(-time.Duration(*s.NextAiringEp-ep) * week), true
	}
	at, ok = firstSeen[ep]
	return at, ok
}

func (c Config) airDate(f Facts, eps []int) []Veto {
	window := time.Duration(c.AirDate.Days) * 24 * time.Hour
	old := fmt.Sprintf("aired more than %d days ago", c.AirDate.Days)
	var out []Veto
	for _, e := range eps {
		at, ok := AiredAt(f.Series, e, f.FirstSeen)
		switch {
		case !ok:
			out = append(out, Veto{Episode: e, Gate: AirDate, Code: string(AirDate), Detail: "air date unknown (no release seen yet)"})
		case f.Now.Sub(at) > window:
			out = append(out, Veto{Episode: e, Gate: AirDate, Code: string(AirDate), Detail: old})
		}
	}
	return out
}

func (c Config) lookAhead(f Facts, eps []int) []Veto {
	p, limit := f.Series.Progress, c.LookAhead.Max
	held := map[int]bool{}
	for _, list := range [][]int{f.OnDisk, f.InFlight, f.Requested} {
		for _, e := range list {
			if e > p {
				held[e] = true
			}
		}
	}
	n := len(held)
	detail := fmt.Sprintf("look-ahead: %d unwatched %s on disk or on the way already", limit, plural(limit, "episode", "episodes"))
	var out []Veto
	for _, e := range eps { // ascending: the next episodes to watch fill the buffer first
		if e <= p || held[e] {
			continue
		}
		if n < limit {
			n++
			continue
		}
		out = append(out, Veto{Episode: e, Gate: LookAhead, Code: string(LookAhead), Detail: detail})
	}
	return out
}

// Allowance returns how many picks a run may add under the run caps, given how many
// downloads were added in the last 24 hours, and the reason the limit is what it is. n < 0
// means no limit.
func (r RunCapsGate) Allowance(addedLastDay int) (n int, reason string) {
	if !r.Enabled {
		return -1, ""
	}
	n = -1
	if r.PerRun > 0 {
		n, reason = r.PerRun, fmt.Sprintf("run cap: at most %d %s per run", r.PerRun, plural(r.PerRun, "download", "downloads"))
	}
	if r.PerDay > 0 {
		left := max(r.PerDay-addedLastDay, 0)
		if n < 0 || left < n {
			n = left
			reason = fmt.Sprintf("run cap: at most %d %s per 24 hours (%d added)", r.PerDay,
				plural(r.PerDay, "download", "downloads"), addedLastDay)
		}
	}
	return n, reason
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Summary describes the chain in one line, for notes and the UI: the gates that are on, in
// order.
func (c Config) Summary() string {
	var on []string
	for _, n := range c.Chain() {
		if c.Enabled(n) {
			on = append(on, string(n))
		}
	}
	if c.RunCaps.Enabled {
		on = append(on, string(RunCaps))
	}
	if len(on) == 0 {
		return "no gates"
	}
	return strings.Join(on, " → ")
}
