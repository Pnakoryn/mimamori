// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// What blocks a series (Cause.Kind), in the order Causes.Of tries them.
const (
	CauseNothing       = "nothing"        // the series' own choice is "Nothing"
	CauseOnlyNew       = "only_new"       // the series' own choice is "Only new" and it leaves episodes out
	CauseApproval      = "approval"       // a pick waits in the approval queue
	CauseLimit         = "limit"          // the per-run or per-day limit holds the pick
	CauseGroupLock     = "group_lock"     // the group lock rejected every release found
	CauseRefused       = "refused"        // the built-in client refused the last download: a file is in its way
	CauseGaveUp        = "gave_up"        // too many releases of an episode did not download: no more are picked
	CauseFailed        = "failed"         // the last download failed and nothing else qualifies
	CauseBackoff       = "backoff"        // the last search found nothing; the next one waits
	CauseNeverSearched = "never_searched" // no search has run for the series
)

// Actions that resolve a Cause (Cause.Action).
const (
	ActionApprove = "approve" // approve the pick in the queue
	ActionUnlock  = "unlock"  // remove the group lock
	ActionSearch  = "search"  // search for releases now
	ActionRetry   = "retry"   // move the file away, then "Try again" (the refused download)
	ActionWait    = "wait"    // the next run does it
	ActionChoose  = "choose"  // change "Download for this series"
)

// Gate names the held list of list_wanted uses for what is not a download gate.
const (
	HeldApproval = "approval"
)

// Cause says what keeps the wanted episodes of a series from downloading, and what resolves
// it. It is derived from the current state; the decision log only tells which release the
// last run found and why it was not taken.
type Cause struct {
	Kind string `json:"kind"`
	// Text is the sentence, ending in the action that resolves it.
	Text   string `json:"text"`
	Action string `json:"action"`
	// Gate and Reason name the limit or the approval that holds the pick (Kind limit and
	// approval), Ranges the episodes it holds.
	Gate   string `json:"gate,omitempty"`
	Reason string `json:"reason,omitempty"`
	Ranges string `json:"ranges,omitempty"`
	// Until is when the search backoff ends (Kind backoff).
	Until *time.Time `json:"until,omitempty"`
	// Path is the file in the way of the refused download (Kind refused); nothing was written
	// over it.
	Path string `json:"path,omitempty"`
	// episodes are the ones Ranges names.
	episodes []int
	// group is the group the series is locked to (Kind group_lock).
	group string
}

// groupLockText is the sentence of a group lock that leaves nothing to take.
func groupLockText(group string) string {
	return "The series is locked to " + group + " and nothing from it qualifies. Remove the lock to take another group's release, or search for one."
}

// refusedText is the sentence of a download the built-in client refused over the file path.
func refusedText(path string) string {
	return "The download client refused the last download: " + path + " is already there and is not the download's own, so nothing was written over it. Move or delete that file, then try again."
}

// AgentText is Text for an agent: without names an uploader wrote (the locked group, the file
// in the way of a refused download), which an agent would read as the service's own words. The group stays in locked_out, the file in in_the_way.
func (c *Cause) AgentText() string {
	switch c.Kind {
	case CauseGroupLock:
		return groupLockText("one release group")
	case CauseRefused:
		return refusedText("a file")
	}
	return c.Text
}

// LockedOut is the group whose lock is the cause (SeriesView.LockedOut); "" for any other.
func (c *Cause) LockedOut() string {
	if c == nil {
		return ""
	}
	return c.group
}

// Concerns says whether the cause is what keeps this episode from downloading: an episode the
// series' choice leaves out, one a waiting or held pick or the failed download covers, else
// any wanted one. Episodes another gate holds back (a skip, the look-ahead) are not the cause's.
func (c *Cause) Concerns(res wanted.Result, episode int) bool {
	if c == nil {
		return false
	}
	switch c.Kind {
	case CauseNothing:
		return slices.Contains(res.ExcludedBy(wanted.ReasonListStatus), episode)
	case CauseOnlyNew:
		return slices.Contains(res.ExcludedBy(wanted.ReasonAirDate), episode)
	case CauseApproval, CauseLimit, CauseRefused, CauseGaveUp, CauseFailed:
		return slices.Contains(c.episodes, episode)
	}
	return slices.Contains(res.Wanted, episode)
}

// NeedsYou says whether the owner has to act: the other causes resolve by themselves.
func (c *Cause) NeedsYou() bool {
	return c != nil && (c.Kind == CauseGroupLock || c.Kind == CauseRefused || c.Kind == CauseGaveUp || c.Kind == CauseFailed)
}

// InTheWay is the file in the way of the refused download (Cause.Path); "" for any other cause.
func (c *Cause) InTheWay() string {
	if c == nil {
		return ""
	}
	return c.Path
}

// Held is the cause as an entry of list_wanted's held list; false when it holds nothing back.
func (c *Cause) Held() (wanted.Held, bool) {
	if c == nil || (c.Kind != CauseApproval && c.Kind != CauseLimit) {
		return wanted.Held{}, false
	}
	return wanted.Held{Gate: c.Gate, Reason: c.Reason, Ranges: c.Ranges}, true
}

// Causes holds what Of reads, loaded once for any number of series.
type Causes struct {
	st        *store.Store
	now       time.Time
	own       map[int64][]byte
	approvals map[int64][]store.Approval
	locks     map[int64]store.GroupLock
	lastDL    map[int64]store.Download
	dls       map[int64][]store.Download // every download of a series
	searches  map[int64]store.SearchState
	added     int
}

// LoadCauses reads the state the causes derive from.
func LoadCauses(ctx context.Context, st *store.Store, now time.Time) (*Causes, error) {
	c := &Causes{st: st, now: now, approvals: map[int64][]store.Approval{}, lastDL: map[int64]store.Download{},
		dls: map[int64][]store.Download{}}
	var err error
	if c.own, err = st.ListSeriesGates(ctx); err != nil {
		return nil, err
	}
	pending, err := st.ListApprovals(ctx, 0, store.ApprovalPending)
	if err != nil {
		return nil, err
	}
	for _, a := range pending {
		if a.ExpiresAt.After(now) {
			c.approvals[a.SeriesID] = append(c.approvals[a.SeriesID], a)
		}
	}
	if c.locks, err = st.GroupLocks(ctx); err != nil {
		return nil, err
	}
	dls, err := st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range dls { // oldest first: the last one stays
		if d.SeriesID != nil {
			c.lastDL[*d.SeriesID] = d
			c.dls[*d.SeriesID] = append(c.dls[*d.SeriesID], d)
		}
	}
	if c.searches, err = st.ListSearchStates(ctx); err != nil {
		return nil, err
	}
	if c.added, err = st.CountDownloadsSince(ctx, now.Add(-24*time.Hour)); err != nil {
		return nil, err
	}
	return c, nil
}

// choiceOf is the series' own "Download for this series" choice.
func (c *Causes) choiceOf(id int64) string {
	raw := c.own[id]
	if len(raw) == 0 {
		return gates.SeriesFollow
	}
	p, err := gates.ParsePatch(raw)
	if err != nil {
		return gates.SeriesFollow
	}
	return gates.SeriesChoiceOf(p)
}

// choice is the cause for the episodes the series' own choice leaves out; nil when it leaves
// none out.
func (c *Causes) choice(res wanted.Result) *Cause {
	switch c.choiceOf(res.SeriesID) {
	case gates.SeriesNothing:
		if len(res.ExcludedBy(wanted.ReasonListStatus)) > 0 {
			return &Cause{Kind: CauseNothing, Action: ActionChoose,
				Text: "This series is set to download nothing. Change \"Download for this series\" to get its episodes."}
		}
	case gates.SeriesNewOnly:
		if eps := res.ExcludedBy(wanted.ReasonAirDate); len(eps) > 0 {
			return &Cause{Kind: CauseOnlyNew, Action: ActionChoose,
				Text: fmt.Sprintf("This series is set to download only new episodes, so %s is left out. Change \"Download for this series\" to get it.",
					library.FormatRanges(eps))}
		}
	}
	return nil
}

// OfEpisode is the cause that keeps this episode from downloading: the series' choice when it
// leaves the episode out, else the series' cause when it concerns the episode; nil otherwise.
func (c *Causes) OfEpisode(ctx context.Context, res wanted.Result, episode int) (*Cause, error) {
	if ch := c.choice(res); ch.Concerns(res, episode) {
		return ch, nil
	}
	cause, err := c.Of(ctx, res)
	if err != nil || !cause.Concerns(res, episode) {
		return nil, err
	}
	return cause, nil
}

// Of derives the cause that blocks the series' episodes; nil when nothing blocks them. The
// series' own choice leads while it leaves the series without a wanted episode; of what holds
// the wanted episodes the first that applies wins: an approval, a limit, the group lock, an
// episode the planner gave up on (3 dead releases), a failed download (refused by the built-in client, else any failure), the search backoff, a series never searched. Every one of them is about an
// episode that is wanted now: a pick or a download for an episode that has arrived another way
// since is not a cause.
func (c *Causes) Of(ctx context.Context, res wanted.Result) (*Cause, error) {
	id := res.SeriesID
	if len(res.Wanted) == 0 {
		return c.choice(res), nil
	}
	var eps []int
	n, title := 0, ""
	for _, a := range c.approvals[id] {
		before := len(eps)
		for _, ep := range a.Episodes {
			if slices.Contains(res.Wanted, ep) && !slices.Contains(eps, ep) {
				eps = append(eps, ep)
			}
		}
		if len(eps) > before {
			n++
			title = cmp.Or(title, a.Title)
		}
	}
	if n > 0 {
		what := "A pick"
		if n > 1 {
			what = fmt.Sprintf("%d picks", n)
		}
		return &Cause{Kind: CauseApproval, Action: ActionApprove, Gate: HeldApproval, Ranges: library.FormatRanges(eps), episodes: eps,
			Reason: "waits for your approval: " + title,
			Text:   what + " waits for your approval. Approve it in the queue."}, nil
	}
	all, err := c.st.ListSeriesDecisions(ctx, id, 200)
	if err != nil {
		return nil, err
	}
	var ds []store.Decision // the decisions of the series' latest run
	for _, d := range all {
		if d.RunID == all[0].RunID {
			ds = append(ds, d)
		}
	}
	// The wanted episodes of the picks the run caps held back in that run. An episode that
	// is no longer wanted (downloaded another way since) is not held: the run is stale for it.
	var held []int
	capped := ""
	for _, d := range ds {
		i := slices.IndexFunc(d.Reasons, func(r string) bool { return strings.HasPrefix(r, "run cap: ") })
		if d.Verdict != store.VerdictSkipped || i < 0 {
			continue
		}
		from, to, err := c.st.ReleaseEpisodes(ctx, d.InfoHash)
		if err != nil {
			return nil, err
		}
		if from == nil || to == nil {
			continue
		}
		for _, ep := range res.Wanted {
			if ep >= *from && ep <= *to && !slices.Contains(held, ep) {
				held = append(held, ep)
				capped = cmp.Or(capped, d.Reasons[i])
			}
		}
	}
	if n, why := res.Gates.RunCaps.Allowance(c.added); n == 0 {
		// Nothing may be added now, whatever a run finds: with no held pick on record the
		// limit holds every wanted episode.
		if len(held) == 0 {
			held = res.Wanted
		}
		return limitCause(why, held), nil
	}
	if capped != "" {
		return limitCause(capped, held), nil
	}
	if l := c.locks[id]; l.Group != "" && l.Origin != store.LockOriginUnlocked {
		// Locked out: a wanted episode has releases, but none of the locked group is left
		// to take (a failed or removed one is in downloads; no fallback to another group). The
		// releases say so also when the decision log has no run that rejected them.
		for _, ep := range res.Wanted {
			found, free, err := c.st.EpisodeReleases(ctx, id, ep, l.Group)
			if err != nil {
				return nil, err
			}
			if found > 0 && free == 0 {
				return &Cause{Kind: CauseGroupLock, Action: ActionUnlock, group: l.Group, Text: groupLockText(l.Group)}, nil
			}
		}
	}
	if planner.MayGiveUp(c.dls[id]) {
		// The planner picks nothing for these: before a single failure.
		hist, err := c.st.ListEpisodeHistory(ctx, id, 0, 0)
		if err != nil {
			return nil, err
		}
		if eps := planner.GaveUpEpisodes(c.dls[id], hist, res.Wanted); len(eps) > 0 {
			return &Cause{Kind: CauseGaveUp, Action: ActionSearch, Ranges: library.FormatRanges(eps), episodes: eps,
				Text: "Gave up after 3 releases that did not download. Search for one yourself, or use Download again to let it try again."}, nil
		}
	}
	if d, ok := c.lastDL[id]; ok && d.State == store.DownloadFailed && !anyPicked(ds) {
		// The wanted episodes the failed download was for; all of them when it records no range.
		failed := res.Wanted
		if d.EpFrom != nil && d.EpTo != nil {
			failed = nil
			for _, ep := range res.Wanted {
				if ep >= *d.EpFrom && ep <= *d.EpTo {
					failed = append(failed, ep)
				}
			}
		}
		if path := client.FileInTheWay(d.Error); path != "" && len(failed) > 0 {
			// The built-in client refused it: a run never retries it, the owner does.
			return &Cause{Kind: CauseRefused, Action: ActionRetry, Path: path, episodes: failed, Text: refusedText(path)}, nil
		}
		if len(failed) > 0 {
			why := ""
			if d.Error != "" {
				why = " (" + d.Error + ")"
			}
			return &Cause{Kind: CauseFailed, Action: ActionSearch, episodes: failed,
				Text: "The last download failed" + why + " and no other release qualifies. Search for releases to try again."}, nil
		}
	}
	ss, searched := c.searches[id]
	if searched && ss.BacksOff(res.Wanted, c.now) {
		// The planner's own rule: a newly wanted episode (one aired since the last search)
		// cancels the backoff, and the next run searches at once.
		until := ss.NextSearchAt.UTC()
		return &Cause{Kind: CauseBackoff, Action: ActionSearch, Until: &until,
			Text: "The last search for episodes " + res.WantedRanges() + " found nothing usable; the next automatic one is after " + until.Format("2006-01-02 15:04") + " UTC. Search now to look sooner."}, nil
	}
	if !searched && len(ds) == 0 {
		return &Cause{Kind: CauseNeverSearched, Action: ActionSearch,
			Text: fmt.Sprintf("Episodes %s have not been searched for yet. Search for releases now, or wait for the next run.", res.WantedRanges())}, nil
	}
	return nil, nil
}

// limitCause is the cause for a pick a run limit holds; reason is the planner's wording
// ("run cap: at most 2 downloads per run"), held the episodes of the picks it holds.
func limitCause(reason string, held []int) *Cause {
	reason = strings.TrimPrefix(reason, "run cap: ")
	which := "per-run"
	if strings.Contains(reason, "24 hours") {
		which = "per-day"
	}
	return &Cause{Kind: CauseLimit, Action: ActionWait, Gate: string(gates.RunCaps), Reason: reason, Ranges: library.FormatRanges(held), episodes: held,
		Text: fmt.Sprintf("Held back by the %s limit (%s). The next run continues; wait for it.", which, reason)}
}

func anyPicked(ds []store.Decision) bool {
	for _, d := range ds {
		if d.Verdict == store.VerdictPicked {
			return true
		}
	}
	return false
}
