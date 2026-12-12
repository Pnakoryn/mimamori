// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/release"
)

// The checks are pure functions of what the suite fetched, so that every verdict can be
// tested without an instance.

// Check names, in the order of the report.
const (
	CheckConnections = "connections"
	CheckList        = "list"
	CheckLibrary     = "library"
	CheckPlan        = "plan"
	CheckCanary      = "canary"
	CheckIdempotency = "idempotency"
)

// checkConnections judges the doctor checks: a failed check fails, a warning or skip warns
// unless its name matches an allowed pattern (shell globs).
func checkConnections(d *doctorBody, err error, allow []string) Check {
	c := Check{Name: CheckConnections, Status: Pass}
	if err != nil {
		c.note(Fail, "doctor: %v", err)
		c.Summary = "doctor unavailable"
		return c
	}
	if len(d.Results) == 0 {
		c.note(Fail, "doctor returned no results")
		c.Summary = "no doctor results"
		return c
	}
	counts := map[string]int{}
	for _, r := range d.Results {
		counts[r.Status]++
		detail := r.Detail
		if r.Hint != "" {
			detail += " (fix: " + r.Hint + ")"
		}
		switch r.Status {
		case "pass":
		case "fail":
			c.note(Fail, "%s: %s", r.Name, detail)
		case "warn", "skip":
			if allowed(r.Name, allow) {
				c.Details = append(c.Details, fmt.Sprintf("allowed %s: %s: %s", r.Status, r.Name, detail))
			} else {
				c.note(Warn, "%s is %s: %s", r.Name, r.Status, detail)
			}
		default:
			c.note(Fail, "%s has unknown status %q", r.Name, r.Status)
		}
	}
	c.Summary = fmt.Sprintf("%d doctor checks: %d pass, %d warn, %d skip, %d fail",
		len(d.Results), counts["pass"], counts["warn"], counts["skip"], counts["fail"])
	return c
}

func allowed(name string, patterns []string) bool {
	for _, p := range patterns {
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}

// listInput is what the list check compares.
type listInput struct {
	// AniList are the user's entries by media id with their list status; nil when not fetched.
	AniList    map[int64]string
	AniListErr error
	User       string
	Statuses   []string
	Series     []Series
	SyncStep   *Step // the plan's sync step, nil when there was none
	Baseline   *Baseline
}

// checkList compares AniList's own list with the series of the app and the baseline.
func checkList(in listInput) Check {
	c := Check{Name: CheckList, Status: Pass}
	// app has the series by series ID, byAniList by AniList ID (the same for servers from
	// before the cross-provider mapping).
	app := make(map[int64]Series, len(in.Series))
	byAniList := make(map[int64]Series, len(in.Series))
	monitored := 0
	for _, s := range in.Series {
		app[s.ID] = s
		if s.AniListID != nil {
			byAniList[*s.AniListID] = s
		} else {
			byAniList[s.ID] = s
		}
		if s.Monitored {
			monitored++
		}
	}
	switch {
	case in.SyncStep == nil:
		c.note(Warn, "the plan did not sync the AniList list; the app's list may be stale")
	case in.SyncStep.Status != "ok":
		c.note(Warn, "the plan's AniList sync is %s: %s", in.SyncStep.Status, in.SyncStep.Error)
	}

	switch {
	case in.AniListErr != nil:
		c.note(Fail, "AniList: %v", in.AniListErr)
	case in.AniList == nil:
		c.note(Warn, "AniList was not asked directly (no AniList token given); compared with the baseline only")
	default:
		var missing, unmonitored, mismatch []string
		onList := 0
		for id, status := range in.AniList {
			s, ok := byAniList[id]
			if !ok {
				missing = append(missing, strconv.FormatInt(id, 10))
				continue
			}
			onList++
			if !s.Monitored {
				unmonitored = append(unmonitored, label(s))
			}
			if s.ListStatus != status {
				mismatch = append(mismatch, fmt.Sprintf("%s: app %s, AniList %s", label(s), s.ListStatus, status))
			}
		}
		var extra []string
		for _, s := range in.Series {
			al := s.ID
			if s.AniListID != nil {
				al = *s.AniListID
			}
			if _, ok := in.AniList[al]; !ok && s.Monitored {
				extra = append(extra, label(s))
			}
		}
		for _, l := range [][]string{missing, unmonitored, mismatch, extra} {
			sort.Strings(l)
		}
		if len(missing) > 0 {
			c.note(Fail, "%d AniList entries are not in the app (AniList ids %s)", len(missing), strings.Join(limit(missing, 20), ", "))
		}
		if len(mismatch) > 0 {
			c.note(Warn, "list status differs for %d series: %s", len(mismatch), strings.Join(limit(mismatch, 10), "; "))
		}
		if len(extra) > 0 {
			c.note(Warn, "%d monitored series are not on the AniList list (any more): %s", len(extra), strings.Join(limit(extra, 10), "; "))
		}
		if len(unmonitored) > 0 {
			c.Details = append(c.Details, fmt.Sprintf("not monitored by choice: %s", strings.Join(limit(unmonitored, 10), "; ")))
		}
		c.Summary = fmt.Sprintf("AniList %s: %d entries (%s); app: %d of them, %d series monitored",
			orDash(in.User), len(in.AniList), strings.Join(in.Statuses, ", "), onList, monitored)
	}
	if c.Summary == "" {
		c.Summary = fmt.Sprintf("app: %d series, %d monitored", len(in.Series), monitored)
	}

	if b := in.Baseline; b != nil {
		var lost []string
		for _, id := range b.Series {
			if _, ok := app[id]; ok {
				continue
			}
			lost = append(lost, strconv.FormatInt(id, 10))
		}
		if len(lost) > 0 {
			c.note(Fail, "%d series of the last successful run are gone from the app (series ids %s)",
				len(lost), strings.Join(limit(lost, 20), ", "))
		}
		if in.AniList != nil && b.AniListCount > 0 && len(in.AniList) < b.AniListCount {
			c.Details = append(c.Details, fmt.Sprintf("AniList entries: %d, %d at the last successful run", len(in.AniList), b.AniListCount))
		}
	}
	return c
}

// libraryInput is what the library check compares.
type libraryInput struct {
	Library    Library
	LibraryErr error
	// Scan is the plan's scan step (nil: the plan did not scan).
	Scan *Step
	// Attention are the series that need attention now.
	Attention []Series
	// PresentTotal is the number of episodes on disk over all series.
	PresentTotal int
	Baseline     *Baseline
	// Tolerance is how far the identified ratio may fall below the baseline's.
	Tolerance float64
	// MaxGrowth is how many more attention series or unmapped folders fail the check
	// (fewer warn).
	MaxGrowth int
}

// checkLibrary compares the library after the plan's scan with the baseline.
func checkLibrary(in libraryInput) Check {
	c := Check{Name: CheckLibrary, Status: Pass}
	if in.LibraryErr != nil {
		c.note(Fail, "library summary: %v", in.LibraryErr)
		c.Summary = "library summary unavailable"
		return c
	}
	l := in.Library
	c.Summary = fmt.Sprintf("%d of %d files identified (%.1f%%), %d episodes on disk, %d need attention, %d unmapped folders",
		l.Present, l.Present+l.Unknown, 100*l.IdentifiedRatio, in.PresentTotal, l.AttentionSeries, l.UnmappedFolders)
	switch {
	case in.Scan == nil:
		c.note(Warn, "the plan did not scan the library: these numbers are from an earlier scan")
	case in.Scan.Status != "ok":
		c.note(Warn, "the plan's library scan is %s: %s", in.Scan.Status, in.Scan.Error)
	}
	if l.Problems > 0 {
		c.note(Warn, "%d library problems held back removals (GET /api/library/problems)", l.Problems)
	}
	b := in.Baseline
	if b == nil {
		c.Details = append(c.Details, "no baseline yet: nothing to compare with")
		return c
	}
	if l.IdentifiedRatio < b.Library.IdentifiedRatio-in.Tolerance {
		c.note(Fail, "identified ratio fell from %.1f%% to %.1f%% (tolerance %.1f points)",
			100*b.Library.IdentifiedRatio, 100*l.IdentifiedRatio, 100*in.Tolerance)
	}
	if b.PresentTotal > 0 && in.PresentTotal < b.PresentTotal*9/10 {
		c.note(Fail, "episodes on disk fell from %d to %d: a mis-scan or a missing mount would make them all wanted",
			b.PresentTotal, in.PresentTotal)
	}

	was := map[int64]bool{}
	for _, id := range b.Attention {
		was[id] = true
	}
	var newAttention []string
	for _, s := range in.Attention {
		if !was[s.ID] {
			newAttention = append(newAttention, label(s))
		}
	}
	growth(&c, "series needing attention", len(b.Attention), len(in.Attention), newAttention, in.MaxGrowth)

	wasDir := map[string]bool{}
	for _, p := range b.Library.Unmapped {
		wasDir[p] = true
	}
	var newDirs []string
	for _, p := range l.Unmapped {
		if !wasDir[p] {
			newDirs = append(newDirs, p)
		}
	}
	growth(&c, "unmapped folders", b.Library.UnmappedFolders, l.UnmappedFolders, newDirs, in.MaxGrowth)
	return c
}

// growth reports a count that grew since the baseline, with the new entries.
func growth(c *Check, what string, before, now int, added []string, maxGrowth int) {
	sort.Strings(added)
	if len(added) == 0 && now <= before {
		return
	}
	s := Warn
	if now-before > maxGrowth {
		s = Fail
	}
	if len(added) == 0 {
		c.note(s, "%s: %d, %d at the last successful run", what, now, before)
		return
	}
	c.note(s, "%s: %d, %d at the last successful run; new: %s", what, now, before, strings.Join(limit(added, 10), "; "))
}

// planInput is what the plan sanity check judges.
type planInput struct {
	Job     *PlanJob
	JobErr  error
	Elapsed time.Duration
	Budget  time.Duration
	Sync    bool
	// Details are the series details by id (at least of every picked series).
	Details map[int64]*SeriesDetail
	Series  []Series
	// Decisions are the decisions of the plan's run.
	Decisions []Decision
	Groups    groupsBody
	// Prefer is set when an enabled rule has action prefer.
	Prefer   bool
	Criteria []string
	Gates    gates.Config
	// MaxWanted is the cap of wanted episodes over all series.
	MaxWanted int
	Baseline  *Baseline
}

// stepOf returns the named step of a plan.
func stepOf(steps []Step, name string) *Step {
	for i := range steps {
		if steps[i].Name == name {
			return &steps[i]
		}
	}
	return nil
}

// checkPlan judges a plan preview: it finished in time, it scanned the library, no pick is
// for an episode that is not wanted (on disk, in flight, removed, skipped, blocked, held by
// a gate), the wanted count is sane, and picks follow the gates, the group priority and the
// query budget.
func checkPlan(in planInput) Check {
	c := Check{Name: CheckPlan, Status: Pass}
	if in.JobErr != nil {
		c.note(Fail, "plan preview: %v", in.JobErr)
		c.Summary = "no plan"
		return c
	}
	j := in.Job
	switch {
	case j == nil:
		c.note(Fail, "no plan preview")
		c.Summary = "no plan"
		return c
	case j.State == "running":
		c.note(Fail, "the plan preview did not finish within %s", in.Budget)
		c.Summary = "plan still running"
		return c
	case j.State != "done" || j.Plan == nil:
		c.note(Fail, "the plan preview %s: %s", j.State, orDash(j.Error))
		c.Summary = "plan " + j.State
		return c
	}
	p := j.Plan
	c.Summary = fmt.Sprintf("%d picks, %d of %d queries, finished in %s", len(p.Picks), len(p.Queries), p.Budget,
		in.Elapsed.Round(time.Second))
	if j.Error != "" {
		c.note(Fail, "the plan ended early: %s", j.Error)
	}
	if in.Elapsed > in.Budget {
		c.note(Fail, "the plan took %s, more than the budget of %s", in.Elapsed.Round(time.Second), in.Budget)
	}
	if !p.DryRun {
		c.note(Fail, "the plan preview was not a dry run")
	}

	// The plan must reflect the files on disk: a plan that did not scan picks
	// episodes the library already holds.
	switch scan := stepOf(p.Steps, "scan"); {
	case scan == nil:
		c.note(Fail, "the plan did not scan the library (no scan step): its picks may cover episodes already on disk")
	case scan.Status != "ok":
		c.note(Fail, "the plan's library scan is %s: %s", scan.Status, orDash(scan.Error))
	}
	if in.Sync {
		if s := stepOf(p.Steps, "sync"); s == nil {
			c.note(Warn, "the plan did not sync the AniList list")
		}
	}
	for _, s := range p.Steps {
		if s.Name != "scan" && s.Status != "ok" && s.Status != "skipped" {
			c.note(Warn, "step %s is %s: %s", s.Name, s.Status, orDash(s.Error))
		}
	}
	for _, e := range p.Errors {
		c.note(Warn, "plan error: %s", e)
	}

	// Wanted cap: an "everything is missing" library shows up here first.
	wanted, series := 0, 0
	for _, s := range in.Series {
		if s.Monitored && s.WantedCount > 0 {
			wanted += s.WantedCount
			series++
		}
	}
	c.Summary += fmt.Sprintf(", %d episodes wanted in %d series", wanted, series)
	if in.MaxWanted > 0 && wanted > in.MaxWanted {
		c.note(Fail, "%d episodes are wanted, more than the cap of %d: a mis-scan or a lost mapping makes everything look missing",
			wanted, in.MaxWanted)
	}
	if b := in.Baseline; b != nil && b.WantedTotal >= 0 && wanted > 2*b.WantedTotal+50 {
		c.note(Warn, "%d episodes are wanted, %d at the last successful run", wanted, b.WantedTotal)
	}

	// No pick for an episode that is not wanted.
	held := map[int64]map[int]PlanHeld{}
	for _, h := range p.Held {
		if h.Release != "" {
			continue // a pick over the run caps: the release, not its episodes, is held back
		}
		if held[h.SeriesID] == nil {
			held[h.SeriesID] = map[int]PlanHeld{}
		}
		for _, e := range h.Episodes {
			held[h.SeriesID][e] = h
		}
	}
	perSeries := map[int64][]Pick{}
	for _, pk := range p.Picks {
		perSeries[pk.SeriesID] = append(perSeries[pk.SeriesID], pk)
		d := in.Details[pk.SeriesID]
		if d == nil {
			c.note(Fail, "pick %q: series %d is unknown to the app", pk.Title, pk.SeriesID)
			continue
		}
		var bad []string
		for _, e := range pk.Episodes {
			switch st := d.state(e); st {
			case "wanted":
			case "present":
				bad = append(bad, fmt.Sprintf("%d is on disk", e))
			case "in_flight":
				bad = append(bad, fmt.Sprintf("%d is downloading already", e))
			case "removed", "skipped", "blocked":
				bad = append(bad, fmt.Sprintf("%d is %s", e, st))
			case "":
				bad = append(bad, fmt.Sprintf("%d is beyond the series' episodes", e))
			default:
				bad = append(bad, fmt.Sprintf("%d is %s", e, st))
			}
			if h, ok := held[pk.SeriesID][e]; ok {
				bad = append(bad, fmt.Sprintf("%d is held by gate %s (%s)", e, h.Gate, h.Reason))
			}
			if b := in.Baseline; b != nil && slices.Contains(b.Present[pk.SeriesID], e) && d.state(e) == "wanted" {
				c.note(Warn, "pick %q is for %s episode %d, which was on disk at the last successful run",
					pk.Title, label(d.Series), e)
			}
		}
		if len(bad) > 0 {
			c.note(Fail, "pick %q for %s covers episodes that are not wanted: %s", pk.Title, label(d.Series), strings.Join(bad, ", "))
		}
	}

	// Gates, checked independently of the planner where the API shows enough.
	if rc := in.Gates.RunCaps; rc.Enabled && rc.PerRun > 0 && len(p.Picks) > rc.PerRun {
		c.note(Fail, "%d picks, more than the run cap of %d", len(p.Picks), rc.PerRun)
	}
	ids := make([]int64, 0, len(perSeries))
	for id := range perSeries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if d := in.Details[id]; d != nil {
			for _, msg := range gateViolations(d, perSeries[id]) {
				c.note(Fail, "%s", msg)
			}
		}
	}

	for _, msg := range groupViolations(p.Picks, in.Decisions, in.Groups, in.Criteria, in.Prefer) {
		c.note(Fail, "%s", msg)
	}

	if p.Budget > 0 && len(p.Queries) > p.Budget {
		c.note(Fail, "%d queries, more than the query budget of %d", len(p.Queries), p.Budget)
	}
	return c
}

// gateViolations checks the picks of one series against the gates it is evaluated with.
func gateViolations(d *SeriesDetail, picks []Pick) []string {
	g := d.Gates
	var out []string
	name := label(d.Series)
	if g.ListStatus.Enabled && !slices.Contains(g.ListStatus.Statuses, d.ListStatus) {
		out = append(out, fmt.Sprintf("%s is picked although its list status %s is not one of %v (list_status gate)",
			name, d.ListStatus, g.ListStatus.Statuses))
	}
	if g.ListStatus.Enabled && g.ListStatus.PlanningOnlyAiring && d.ListStatus == "PLANNING" && d.AiringStatus != "" &&
		d.AiringStatus != "RELEASING" {
		out = append(out, fmt.Sprintf("%s is PLANNING and not airing, but picked (list_status gate)", name))
	}
	if g.Format.Enabled {
		off := (d.Format == "SPECIAL" && !g.Format.Specials) || (d.Format == "OVA" && !g.Format.OVA) ||
			(d.Format == "MOVIE" && !g.Format.Movies)
		if off {
			out = append(out, fmt.Sprintf("%s is a %s, which the format gate turns off, but picked", name, d.Format))
		}
	}
	var eps []int
	for _, p := range picks {
		eps = append(eps, p.Episodes...)
	}
	slices.Sort(eps)
	eps = slices.Compact(eps)
	if g.ListProgress.Enabled {
		limit := d.Progress - g.ListProgress.Offset
		var early []string
		for _, e := range eps {
			if e <= limit {
				early = append(early, strconv.Itoa(e))
			}
		}
		if len(early) > 0 {
			out = append(out, fmt.Sprintf("%s: episodes %s are at or before list progress %d but picked (list_progress gate)",
				name, strings.Join(early, ", "), d.Progress))
		}
	}
	if g.LookAhead.Enabled {
		have := 0
		for _, c := range d.Grid {
			if c.Episode > d.Progress && (c.State == "present" || c.State == "in_flight") {
				have++
			}
		}
		ahead := 0
		for _, e := range eps {
			if e > d.Progress {
				ahead++
			}
		}
		if ahead > 0 && have+ahead > g.LookAhead.Max {
			out = append(out, fmt.Sprintf("%s: %d unwatched episodes on disk or on the way and %d picked, more than look-ahead %d",
				name, have, ahead, g.LookAhead.Max))
		}
	}
	return out
}

// groupViolations finds picks that a release of the same episodes from a better group
// should have beaten. Only the criteria ranked before "group" can excuse it; the ones the
// decisions do not show (prefer rules, trusted, seeders, size) make the comparison unsure,
// and an unsure comparison is not reported.
func groupViolations(picks []Pick, decisions []Decision, groups groupsBody, criteria []string, prefer bool) []string {
	if len(criteria) == 0 {
		criteria = []string{"prefer", "group"}
	}
	gi := slices.Index(criteria, "group")
	if gi < 0 {
		return nil // group priority is not a ranking criterion
	}
	before := criteria[:gi]
	for _, cr := range before {
		switch cr {
		case "prefer":
			if prefer {
				return nil
			}
		case "resolution", "version":
		default:
			return nil // trusted, seeders or size outrank the group: not visible in the decisions
		}
	}
	var out []string
	for _, pk := range picks {
		order := groups.Global
		if o, ok := groups.Series[strconv.FormatInt(pk.SeriesID, 10)]; ok && len(o) > 0 {
			order = o
		}
		if len(order) == 0 {
			continue
		}
		mine := release.Parse(pk.Title)
		myRank := groupRank(order, firstNonEmpty(pk.Group, mine.Group))
		for _, d := range decisions {
			if d.Verdict != "skipped" || d.SeriesID == nil || *d.SeriesID != pk.SeriesID || strings.EqualFold(d.InfoHash, pk.InfoHash) {
				continue
			}
			other := release.Parse(d.Title)
			if !sameEpisodes(mine.Episodes, other.Episodes) {
				continue
			}
			if slices.Contains(before, "resolution") && other.Resolution != mine.Resolution {
				continue
			}
			if slices.Contains(before, "version") && other.Version != mine.Version {
				continue
			}
			if r := groupRank(order, other.Group); r < myRank {
				out = append(out, fmt.Sprintf("pick %q (group %s) was chosen over %q of the better-ranked group %s",
					pk.Title, orDash(firstNonEmpty(pk.Group, mine.Group)), d.Title, other.Group))
				break
			}
		}
	}
	return out
}

func groupRank(order []string, group string) int {
	for i, g := range order {
		if strings.EqualFold(g, group) {
			return i
		}
	}
	return len(order)
}

func sameEpisodes(a, b *release.Episodes) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.First == b.First && a.Last == b.Last
}

// checkCanary judges the canaries (the second run is the idempotency check's).
func checkCanary(res *CanaryResult, err error, qbitRoot string) Check {
	c := Check{Name: CheckCanary, Status: Pass}
	if err != nil {
		c.note(Fail, "%v", err)
		c.Summary = "canary did not run"
		return c
	}
	what := "test torrent"
	if res.Source == "pick" {
		what = fmt.Sprintf("pick %q", res.Title)
	}
	c.Summary = fmt.Sprintf("%s added stopped at %s, verified and removed in %s", what, orDash(res.RemoteSavePath),
		(time.Duration(res.Ms) * time.Millisecond).Round(100*time.Millisecond))
	for _, ch := range res.Checks {
		if !ch.OK {
			c.note(Fail, "%s: %s", ch.Name, ch.Detail)
		}
	}
	if !res.OK && c.Status != Fail {
		c.note(Fail, "the instance reports the canary as failed")
	}
	if len(res.Checks) == 0 {
		c.note(Fail, "the canary ran no checks")
	}
	if len(res.Leftovers) > 0 {
		c.note(Warn, "an earlier canary had left %d torrent(s) in the download client; removed now", len(res.Leftovers))
	}
	if qbitRoot != "" && !underRoot(res.RemoteSavePath, qbitRoot) {
		c.note(Fail, "qBittorrent save path %q is not below %q: check qbittorrent.path_map", res.RemoteSavePath, qbitRoot)
	}
	if res.SeriesFolder != "" {
		c.Details = append(c.Details, fmt.Sprintf("a real download would go to %s", res.SeriesFolder))
	}
	return c
}

// underRoot reports whether p lies below root, in either separator style, ignoring case.
func underRoot(p, root string) bool {
	n := func(s string) string { return strings.ToLower(strings.TrimRight(strings.ReplaceAll(s, `\`, "/"), "/")) }
	p, root = n(p), n(root)
	return p == root || strings.HasPrefix(p, root+"/")
}

// snapshot is the state the suite must not change.
type snapshot struct {
	Mode      string
	DryRun    bool
	Downloads []string
	Approvals []string
	Library   string
	LastRun   int64
}

// diff lists what changed between two snapshots.
func (s snapshot) diff(o snapshot) []string {
	var out []string
	if s.Mode != o.Mode || s.DryRun != o.DryRun {
		out = append(out, fmt.Sprintf("mode changed from %s (dry_run %v) to %s (dry_run %v)", s.Mode, s.DryRun, o.Mode, o.DryRun))
	}
	out = append(out, listDiff("downloads", s.Downloads, o.Downloads)...)
	out = append(out, listDiff("approvals", s.Approvals, o.Approvals)...)
	if s.Library != o.Library {
		out = append(out, fmt.Sprintf("library changed: %s -> %s", s.Library, o.Library))
	}
	return out
}

func listDiff(what string, a, b []string) []string {
	var out []string
	for _, x := range b {
		if !slices.Contains(a, x) {
			out = append(out, fmt.Sprintf("%s: new %s", what, x))
		}
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, fmt.Sprintf("%s: gone %s", what, x))
		}
	}
	return out
}

// idempotencyInput is what the idempotency check compares.
type idempotencyInput struct {
	// Start is the mode before the suite did anything.
	Start statusBody
	// Before, After and Again are the snapshots before the canary, after it and after the
	// second canary.
	Before, After, Again snapshot
	SnapErr              error
	Second               *CanaryResult
	SecondErr            error
	// Canary is set when the canary ran (otherwise only the mode is compared).
	Canary bool
	// Hashes are the info hashes of both canaries: none may show up as a download.
	Hashes []string
}

func checkIdempotency(in idempotencyInput) Check {
	c := Check{Name: CheckIdempotency, Status: Pass}
	if in.SnapErr != nil {
		c.note(Fail, "snapshot: %v", in.SnapErr)
		c.Summary = "could not compare"
		return c
	}
	end := in.Again
	if !in.Canary {
		end = in.Before
	}
	if in.Start.Mode != end.Mode || in.Start.DryRun != end.DryRun {
		c.note(Fail, "the mode changed during the suite: %s (dry_run %v) -> %s (dry_run %v)",
			in.Start.Mode, in.Start.DryRun, end.Mode, end.DryRun)
	}
	if !in.Canary {
		c.Status = worse(c.Status, Skip)
		c.Summary = "canary skipped: only the mode was compared"
		return c
	}
	switch {
	case in.SecondErr != nil:
		c.note(Fail, "second canary: %v", in.SecondErr)
	case in.Second == nil:
	default:
		if !in.Second.OK {
			c.note(Fail, "the second canary failed")
		}
		if len(in.Second.Leftovers) > 0 {
			c.note(Fail, "the first canary left %d torrent(s) behind in the download client", len(in.Second.Leftovers))
		}
	}
	for _, h := range in.Hashes {
		for _, d := range slices.Concat(in.After.Downloads, in.Again.Downloads) {
			if strings.Contains(d, strings.ToLower(h)) {
				c.note(Fail, "the canary release %s was recorded as a download: %s", h, d)
			}
		}
	}
	changes := slices.Concat(in.Before.diff(in.After), in.After.diff(in.Again))
	// A scheduled job of the instance may have run meanwhile: then a change is not
	// necessarily ours.
	s := Fail
	if in.Before.LastRun != in.Again.LastRun {
		s = Warn
	}
	for _, ch := range changes {
		c.note(s, "%s", ch)
	}
	c.Summary = "two canaries left no download, approval, library or mode change"
	if len(changes) > 0 {
		c.Summary = fmt.Sprintf("%d changes during the suite", len(changes))
	}
	return c
}

func label(s Series) string {
	return fmt.Sprintf("%s (%d)", s.Title(), s.ID)
}

func limit(l []string, n int) []string {
	if len(l) <= n {
		return l
	}
	return append(slices.Clone(l[:n]), fmt.Sprintf("… %d more", len(l)-n))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
