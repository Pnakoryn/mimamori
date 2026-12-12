// SPDX-License-Identifier: GPL-3.0-or-later

package manual

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// The two-step grab of ADR 0005 §5.2: Plan makes a preview of the releases a grab would
// take, GrabPreview takes only the preview's ID. Previews live in memory for 15 minutes,
// at most 20 per principal, are bound to the principal that made them and are used once.

const (
	previewTTL      = 15 * time.Minute
	previewsPerUser = 20
)

// InvalidError is a request the caller can correct (a bad argument, a missing confirm).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// ConflictError is a request the current state does not allow (no preview, the mode
// changed, nothing to plan).
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

func conflictf(format string, a ...any) error {
	return &ConflictError{Msg: fmt.Sprintf(format, a...)}
}

// PreviewPick is one release of a preview.
type PreviewPick struct {
	InfoHash   string
	Title      string
	Group      string
	Resolution int
	Size       int64
	Seeders    int
	Episodes   []int // the episodes the grab is for: the asked ones the release holds
	Ranges     string
	// Release is the ranges of all the release holds when that is more than Episodes
	// (a batch for some of its episodes); "" otherwise.
	Release    string
	Confidence float64
	Reasons    []string
	Held       []int
}

// preview is what Plan stored for GrabPreview.
type preview struct {
	id        string
	owner     string // the principal: "token:<name>" or the user's name
	seriesID  int64
	mode      string
	expires   time.Time
	picks     []PreviewPick
	confirm   bool // a pick covers skipped or blocked episodes
	createdAt time.Time
}

// Previews keeps the previews of the process. The zero value is ready to use.
type Previews struct {
	mu sync.Mutex
	m  map[string]*preview
}

func (ps *Previews) put(p *preview, now time.Time) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.m == nil {
		ps.m = map[string]*preview{}
	}
	var mine []*preview
	for id, q := range ps.m {
		switch {
		case !q.expires.After(now):
			delete(ps.m, id)
		case q.owner == p.owner:
			mine = append(mine, q)
		}
	}
	slices.SortFunc(mine, func(a, b *preview) int { return a.createdAt.Compare(b.createdAt) })
	for len(mine) >= previewsPerUser { // drop the oldest ones
		delete(ps.m, mine[0].id)
		mine = mine[1:]
	}
	ps.m[p.id] = p
}

// take removes the preview and returns it, so two grabs racing for one preview cannot
// both use it. A foreign or expired preview stays where it is and is not returned.
func (ps *Previews) take(id, owner string, now time.Time) (*preview, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p, ok := ps.m[id]
	if !ok || p.owner != owner || !p.expires.After(now) {
		return nil, false
	}
	delete(ps.m, id)
	return p, true
}

// restore puts back a preview that take returned but the grab did not use (it lacked
// confirm, or named a release the preview does not have), unless it has expired since.
func (ps *Previews) restore(p *preview, now time.Time) {
	if p.expires.After(now) {
		ps.put(p, now)
	}
}

// Grabber is the two-step grab over a Service.
type Grabber struct {
	Service  *Service
	Previews *Previews
	// Config returns the effective configuration (the mode and dry run of the grab).
	Config func(ctx context.Context) *config.Config
	Now    func() time.Time
}

// GrabAction says what a grab would do in the mode, for the asker: queue is true when the
// grab is queued for approval in mode approve (a token).
func GrabAction(cfg *config.Config, queue bool) string {
	switch {
	case cfg.DryRun():
		return "nothing (dry run)"
	case queue && cfg.EffectiveMode() == config.ModeApprove:
		return "queue"
	}
	return "add"
}

// Plan is a preview of the releases a grab would take.
type Plan struct {
	PreviewID    string
	ExpiresAt    time.Time
	SeriesID     int64
	SeriesTitle  string
	Mode         string
	Would        string
	Picks        []PreviewPick
	Uncovered    []int
	UncoveredWhy string
	TotalSize    int64
	NeedsConfirm bool
}

// PlanRequest is what Plan previews: the asked episodes (none: what the library lacks), or
// one release by its info hash.
type PlanRequest struct {
	// Owner is the principal the preview is bound to.
	Owner string
	// Queue is who the grab is queued as in mode approve ("" for a person).
	Queue    string
	SeriesID int64
	Asked    []int
	InfoHash string
}

// Plan makes a preview of the releases that cover the wanted (or asked-for) episodes of a
// series: the picks of the series' last search, or of a new one.
func (g *Grabber) Plan(ctx context.Context, in PlanRequest) (*Plan, error) {
	id, asked := in.SeriesID, in.Asked
	sr, err := g.Service.Store.GetSeries(ctx, id)
	if err != nil {
		return nil, err
	}
	res, err := g.Service.Last(ctx, id)
	if errors.Is(err, ErrNoSearch) {
		res, err = g.Service.Search(ctx, id, "")
	}
	if err != nil {
		return nil, err
	}
	hash := strings.ToLower(strings.TrimSpace(in.InfoHash))
	var hits []*planner.Hit
	for i := range res.Hits {
		h := &res.Hits[i]
		switch {
		case hash != "":
			if h.Release.InfoHash == hash {
				hits = append(hits, h)
			}
		case h.Verdict == store.VerdictPicked && h.Grabbable() && wantsAny(h, asked):
			hits = append(hits, h)
		}
	}
	if hash == "" && len(hits) > 1 {
		var err error
		if hits, err = g.selected(ctx, id, hits, asked); err != nil {
			return nil, err
		}
	}
	if hash != "" && len(hits) == 0 {
		return nil, ErrNoSearch
	}
	if hash != "" && !hits[0].Grabbable() {
		return nil, ErrNotGrabbable
	}
	cfg := g.Config(ctx)
	now := g.Now()
	p := &preview{id: newPreviewID(), owner: in.Owner, seriesID: id, mode: cfg.EffectiveMode(),
		createdAt: now, expires: now.Add(previewTTL)}
	b := &Plan{PreviewID: p.id, ExpiresAt: p.expires, SeriesID: id, SeriesTitle: sr.Title(), Mode: p.mode,
		Would: GrabAction(cfg, in.Queue != ""), Picks: []PreviewPick{}, Uncovered: []int{}}
	covered := map[int]bool{}
	for _, h := range hits {
		eps := append([]int{}, h.Episodes...)
		release := ""
		if planned := plannedOf(h.Episodes, asked); len(planned) > 0 && len(planned) < len(h.Episodes) {
			eps, release = planned, library.FormatRanges(h.Episodes)
		}
		pk := PreviewPick{InfoHash: h.Release.InfoHash, Title: h.Release.Title, Group: h.Info.Group,
			Resolution: h.Info.Resolution, Size: h.Release.Size, Seeders: h.Release.Seeders,
			Episodes: eps, Ranges: library.FormatRanges(eps), Release: release,
			Confidence: h.Match.Confidence, Reasons: append([]string{}, h.Reasons...), Held: []int{}}
		for _, he := range h.Held {
			pk.Held = append(pk.Held, he.Episode)
		}
		for _, e := range h.Episodes {
			covered[e] = true
		}
		b.NeedsConfirm = b.NeedsConfirm || len(h.Held) > 0
		b.TotalSize += h.Release.Size
		b.Picks = append(b.Picks, pk)
	}
	for _, e := range asked {
		if !covered[e] {
			b.Uncovered = append(b.Uncovered, e)
		}
	}
	if len(b.Uncovered) > 0 {
		b.UncoveredWhy = "no judged release of the last search covers them; search again with another query or fix the match"
	}
	if len(b.Picks) == 0 {
		return nil, conflictf("no release of the last search covers %s; nothing to plan", episodesPhrase(asked))
	}
	p.picks, p.confirm = b.Picks, b.NeedsConfirm
	g.Previews.put(p, g.Now())
	return b, nil
}

// selected keeps the hits the planner's own selection picks, so no two picks of a preview
// cover the same episode. The wanted episodes are the asked ones, or those the hits bring
// that the library lacks.
func (g *Grabber) selected(ctx context.Context, id int64, hits []*planner.Hit, asked []int) ([]*planner.Hit, error) {
	eps := asked
	if len(eps) == 0 {
		for _, h := range hits {
			for _, e := range h.Episodes {
				if !slices.Contains(h.Have, e) && !slices.Contains(eps, e) {
					eps = append(eps, e)
				}
			}
		}
	}
	pl, _, err := g.Service.planner(ctx)
	if err != nil {
		return nil, err
	}
	keep, err := pl.SelectHits(ctx, id, hits, eps)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(hits, func(h *planner.Hit) bool { return !keep[h.Release.InfoHash] }), nil
}

func episodesPhrase(asked []int) string {
	if len(asked) == 0 {
		return "the wanted episodes"
	}
	return "episodes " + library.FormatRanges(asked)
}

// plannedOf is the episodes of a release (eps) that a grab of the asked episodes is for;
// nil when none were asked or the release holds none of them.
func plannedOf(eps, asked []int) []int {
	var out []int
	for _, e := range eps {
		if slices.Contains(asked, e) {
			out = append(out, e)
		}
	}
	return out
}

// wantsAny reports whether a pick is for the asked episodes, or (none asked) brings
// at least one episode the library does not have yet.
func wantsAny(h *planner.Hit, asked []int) bool {
	if len(asked) > 0 {
		return slices.ContainsFunc(h.Episodes, func(e int) bool { return slices.Contains(asked, e) })
	}
	return slices.ContainsFunc(h.Episodes, func(e int) bool { return !slices.Contains(h.Have, e) })
}

func newPreviewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "pv-" + hex.EncodeToString(b[:])
}

// GrabRequest carries out a preview.
type GrabRequest struct {
	// Owner must be the principal the preview was made for.
	Owner string
	// Queue is who the grab is queued as in mode approve ("" for a person).
	Queue     string
	PreviewID string
	Confirm   bool
	// Only limits the grab to these info hashes of the preview.
	Only []string
}

// PickResult is the outcome of one pick of a grab: the Outcome of GrabWith, or its error.
type PickResult struct {
	Pick    PreviewPick
	Outcome *Outcome
	Err     error
}

// Grabbed is what a grab of a preview did.
type Grabbed struct {
	SeriesID    int64
	SeriesTitle string
	Mode        string
	Results     []PickResult
}

// GrabPreview carries out a preview: the checks of ADR 0005 §5.2, then GrabWith once per
// pick. The preview is used up once the checks pass.
func (g *Grabber) GrabPreview(ctx context.Context, in GrabRequest) (*Grabbed, error) {
	p, ok := g.Previews.take(strings.TrimSpace(in.PreviewID), in.Owner, g.Now())
	if !ok {
		return nil, conflictf("no such preview (it may have expired or been used); plan the download again")
	}
	if mode := g.Config(ctx).EffectiveMode(); mode != p.mode {
		return nil, conflictf("the mode changed since the preview (%s, now %s); plan again", p.mode, mode)
	}
	if p.confirm && !in.Confirm {
		g.Previews.restore(p, g.Now())
		return nil, &InvalidError{Msg: "confirmation required: a release covers episodes you skipped or blocked; ask the user, then grab with confirm"}
	}
	picks := p.picks
	if len(in.Only) > 0 {
		only := make([]string, len(in.Only))
		for i, h := range in.Only {
			only[i] = strings.ToLower(strings.TrimSpace(h))
			if !slices.ContainsFunc(p.picks, func(pk PreviewPick) bool { return pk.InfoHash == only[i] }) {
				g.Previews.restore(p, g.Now())
				return nil, &InvalidError{Msg: fmt.Sprintf("only: %q is not a release of the preview", h)}
			}
		}
		picks = nil
		for _, pk := range p.picks {
			if slices.Contains(only, pk.InfoHash) {
				picks = append(picks, pk)
			}
		}
	}
	out := &Grabbed{SeriesID: p.seriesID, Mode: p.mode}
	if sr, err := g.Service.Store.GetSeries(ctx, p.seriesID); err == nil {
		out.SeriesTitle = sr.Title()
	}
	for _, pk := range picks {
		o, err := g.Service.GrabWith(ctx, p.seriesID, pk.InfoHash, GrabOptions{Confirm: in.Confirm, Queue: in.Queue, Mode: p.mode, Episodes: pk.Episodes})
		if errors.Is(err, ErrModeChanged) && len(out.Results) == 0 {
			return nil, err
		}
		out.Results = append(out.Results, PickResult{Pick: pk, Outcome: o, Err: err})
		if errors.Is(err, ErrModeChanged) {
			break
		}
	}
	return out, nil
}
