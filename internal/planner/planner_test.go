// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// fakeSource answers queries from a table and counts every request. Like the nyaa
// source it stores what it returns.
type fakeSource struct {
	name    string // default "fake"
	st      *store.Store
	answers map[string][]source.Release
	errs    map[string]error
	calls   []string
}

func (f *fakeSource) Name() string {
	if f.name == "" {
		return "fake"
	}
	return f.name
}

func (f *fakeSource) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	key := describeQuery(q)
	f.calls = append(f.calls, key)
	if err := f.errs[key]; err != nil {
		return nil, err
	}
	rels := f.answers[key]
	for _, r := range rels {
		if err := f.st.UpsertRelease(ctx, store.Release{InfoHash: r.InfoHash, Source: f.Name(), Title: r.Title,
			Link: r.Link, Size: r.Size, Seeders: r.Seeders}, time.Now()); err != nil {
			return nil, err
		}
	}
	return rels, nil
}

const gib = 1 << 30

func hash(title string) string {
	s := sha1.Sum([]byte(title))
	return hex.EncodeToString(s[:])
}

// rel builds a release; size is per episode.
func rel(title string, episodes int, seeders int) source.Release {
	return source.Release{Source: "fake", InfoHash: hash(title), Title: title, Size: int64(episodes) * gib / 2,
		Seeders: seeders, Category: "1_2"}
}

func single(group, title string, ep, res int) source.Release {
	return rel(fmt.Sprintf("[%s] %s - %02d (%dp) [%08X].mkv", group, title, ep, res, ep*res), 1, 50)
}

func batch(group, title string, from, to, res int) source.Release {
	return rel(fmt.Sprintf("[%s] %s (%02d-%02d) (%dp) [Batch]", group, title, from, to, res), to-from+1, 30)
}

type show struct {
	id       int64
	romaji   string
	english  string
	status   string
	episodes int
	synonyms []string
}

var (
	frieren = show{1, "Sousou no Frieren", "Frieren: Beyond Journey's End", wanted.StatusReleasing, 28, nil}
	bocchi  = show{2, "Bocchi the Rock!", "", wanted.StatusFinished, 12, []string{"BTR"}}
	spy     = show{3, "Spy x Family", "", wanted.StatusFinished, 12, nil}
	obscure = show{4, "Kono Anime wa Dare mo Shiranai", "Nobody Knows This Anime", wanted.StatusFinished, 12,
		[]string{"Dare Shira", "KonoDare", "誰も知らない"}}
)

type env struct {
	t   *testing.T
	st  *store.Store
	src *fakeSource
	eng *recognition.Engine
	rl  *rules.Engine
	now time.Time
	o   Options
}

func newEnv(t *testing.T, shows ...show) *env {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var catalog []recognition.Series
	for _, s := range shows {
		eps := s.episodes
		if err := st.UpsertSeries(ctx, store.Series{ID: s.id, TitleRomaji: s.romaji, TitleEnglish: s.english,
			Format: "TV", AiringStatus: s.status, Episodes: &eps, Monitored: true}); err != nil {
			t.Fatal(err)
		}
		rs := recognition.Series{ID: s.id, Format: "TV", Status: s.status, Episodes: s.episodes, Year: 2023,
			Titles: []recognition.Title{{Text: s.romaji, Kind: store.TitleMain}}}
		if s.status == wanted.StatusReleasing {
			rs.NextAiringEp = s.episodes
		}
		if s.english != "" {
			rs.Titles = append(rs.Titles, recognition.Title{Text: s.english, Kind: store.TitleMain})
		}
		for _, syn := range s.synonyms {
			rs.Titles = append(rs.Titles, recognition.Title{Text: syn, Kind: store.TitleSynonym})
			if err := st.UpsertTitle(ctx, store.SeriesTitle{SeriesID: s.id, Title: syn, Kind: store.TitleSynonym}); err != nil {
				t.Fatal(err)
			}
		}
		catalog = append(catalog, rs)
	}
	prefs := config.Preferences{Groups: []string{"SubsPlease", "Erai-raws"}, Resolution: []string{"1080p", "720p"}}
	var gp []store.GroupPriority
	for i, g := range prefs.Groups {
		gp = append(gp, store.GroupPriority{Group: g, Rank: i + 1})
	}
	rl, err := rules.New(rules.DefaultRules(), gp, rules.DefaultRanking(prefs.Resolution))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{
		t: t, st: st, eng: recognition.NewEngine(recognition.Options{}, catalog...), rl: rl,
		src: &fakeSource{st: st, answers: map[string][]source.Release{}, errs: map[string]error{}},
		now: time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC),
	}
	e.o = Options{Now: func() time.Time { return e.now }}
	return e
}

func (e *env) answer(key string, rels ...source.Release) {
	e.src.answers[key] = append(e.src.answers[key], rels...)
}

// plan runs the planner and saves its state, as a scheduled run does.
func (e *env) plan(req Request) *Plan {
	e.t.Helper()
	ctx := e.t.Context()
	pl := New(e.st, e.src, e.eng, e.rl, e.o)
	p, err := pl.Plan(ctx, req)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := pl.Save(ctx, p); err != nil {
		e.t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := p.Write(&buf); err != nil {
		e.t.Fatal(err)
	}
	e.t.Log("\n" + buf.String())
	return p
}

func want(id int64, eps ...int) wanted.Result { return wanted.Result{SeriesID: id, Wanted: eps} }

func span(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

func pickTitles(p *Plan) []string {
	var out []string
	for _, pk := range p.Picks {
		out = append(out, pk.Release.Title)
	}
	return out
}

func decision(t *testing.T, p *Plan, title string) store.Decision {
	t.Helper()
	for _, d := range p.Decisions(1) {
		if d.InfoHash == hash(title) {
			return d
		}
	}
	t.Fatalf("no decision for %q", title)
	return store.Decision{}
}

// The plan names a series as every page does: romaji first, not English.
func TestSeriesTitleIsTheDisplayTitle(t *testing.T) {
	s := store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", TitleEnglish: "Frieren: Beyond Journey's End"}
	if got := seriesTitle(&s); got != "Sousou no Frieren" {
		t.Errorf("plan title %q", got)
	}
	if got := seriesTitle(&store.Series{ID: 5}); got != store.DisplayTitle(5, "", "", "") {
		t.Errorf("untitled plan title %q", got)
	}
}

func TestWeeklyEpisodeFromFeed(t *testing.T) {
	e := newEnv(t, frieren, bocchi)
	ep7 := single("SubsPlease", frieren.romaji, 7, 1080)
	ep7sd := single("SubsPlease", frieren.romaji, 7, 720)
	e.answer("u=SubsPlease", single("SubsPlease", frieren.romaji, 6, 1080), ep7, ep7sd,
		single("SubsPlease", "Some Other Show", 3, 1080))
	e.answer("u=Erai-raws", single("Erai-raws", frieren.romaji, 7, 1080))

	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7), want(bocchi.id)}})

	if got := pickTitles(p); !slices.Equal(got, []string{ep7.Title}) {
		t.Fatalf("picks = %v, want the 1080p SubsPlease release", got)
	}
	if len(p.Unresolved) != 0 {
		t.Errorf("unresolved = %+v", p.Unresolved)
	}
	// Feeds only: two uploader feeds and the category feed; the episode needed no backfill.
	if !slices.Equal(e.src.calls, []string{"u=SubsPlease", "u=Erai-raws", "c=1_2"}) {
		t.Errorf("calls = %v", e.src.calls)
	}
	if d := decision(t, p, ep7sd.Title); d.Verdict != store.VerdictSkipped {
		t.Errorf("720p verdict = %s %v", d.Verdict, d.Reasons)
	} else if d.RunID != 1 || d.SeriesID == nil || len(d.Reasons) == 0 {
		t.Errorf("720p row = %+v", d)
	}
	if d := decision(t, p, single("SubsPlease", frieren.romaji, 6, 1080).Title); d.Verdict != store.VerdictSkipped ||
		!strings.Contains(strings.Join(d.Reasons, "|"), "not wanted") {
		t.Errorf("episode 6 decision = %s %v", d.Verdict, d.Reasons)
	}
	if !p.FeedsPolled {
		t.Error("FeedsPolled not set")
	}

	// Within the feed interval nothing is polled again; the stored release still covers
	// the episode.
	e.src.calls = nil
	e.now = e.now.Add(5 * time.Minute)
	p = e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}})
	if len(e.src.calls) != 0 {
		t.Errorf("calls within the feed interval = %v", e.src.calls)
	}
	if got := pickTitles(p); !slices.Equal(got, []string{ep7.Title}) {
		t.Errorf("picks from known releases = %v", got)
	}
}

// A feed release that matches no series gets no decision; the stored release is what says it
// was not identified (the list of unidentified releases reads it).
func TestUnknownFeedReleaseIsStoredNotDecided(t *testing.T) {
	e := newEnv(t, frieren)
	other := single("SubsPlease", "Some Other Show", 3, 1080)
	known := single("SubsPlease", frieren.romaji, 7, 1080)
	e.answer("u=SubsPlease", known, other)
	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}})
	for _, d := range p.Decisions(1) {
		if d.InfoHash == hash(other.Title) || d.SeriesID == nil {
			t.Errorf("a decision about an unidentified release: %+v", d)
		}
	}
	rels, err := e.st.ListUnidentifiedReleases(t.Context(), time.Now().Add(-time.Hour), 10) // the fake source stores at the real time
	if err != nil || len(rels) != 1 || rels[0].Title != other.Title {
		t.Errorf("unidentified releases %+v, %v, want only %q", rels, err, other.Title)
	}
	if rels, err := e.st.ListUnidentifiedReleases(t.Context(), time.Now().Add(time.Hour), 10); err != nil || len(rels) != 0 {
		t.Errorf("releases seen before since: %+v, %v", rels, err)
	}
}

func TestFinishedShowBackfillByBatch(t *testing.T) {
	e := newEnv(t, bocchi)
	b := batch("SubsPlease", bocchi.romaji, 1, 12, 1080)
	var singles []source.Release
	for ep := 1; ep <= 12; ep++ {
		singles = append(singles, single("Erai-raws", bocchi.romaji, ep, 1080))
	}
	e.answer("Bocchi the Rock!", append([]source.Release{b}, singles...)...)

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, span(1, 12)...)}})

	if got := pickTitles(p); !slices.Equal(got, []string{b.Title}) {
		t.Fatalf("picks = %v, want the batch", got)
	}
	if !p.Picks[0].Batch || !slices.Equal(p.Picks[0].Episodes, span(1, 12)) {
		t.Errorf("pick = %+v", p.Picks[0])
	}
	if d := decision(t, p, singles[3].Title); d.Verdict != store.VerdictSkipped ||
		!strings.Contains(strings.Join(d.Reasons, "|"), "covered by a picked batch") {
		t.Errorf("single decision = %s %v", d.Verdict, d.Reasons)
	}
	if len(p.States) != 1 || p.States[0].Attempts != 0 {
		t.Errorf("states = %+v, want one reset state", p.States)
	}
}

func TestPartialLibrarySinglesBeatBatch(t *testing.T) {
	e := newEnv(t, spy)
	b := batch("SubsPlease", spy.romaji, 1, 12, 1080)
	rels := []source.Release{b}
	var want7 []string
	for ep := 1; ep <= 12; ep++ {
		s := single("SubsPlease", spy.romaji, ep, 1080)
		rels = append(rels, s)
		if ep >= 6 {
			want7 = append(want7, s.Title)
		}
	}
	e.answer("Spy x Family", rels...)

	// Episodes 1-5 are in the library.
	p := e.plan(Request{Wanted: []wanted.Result{want(spy.id, span(6, 12)...)}})

	if got := pickTitles(p); !slices.Equal(got, want7) {
		t.Fatalf("picks = %v, want singles 6-12", got)
	}
	d := decision(t, p, b.Title)
	if d.Verdict != store.VerdictSkipped || !strings.Contains(strings.Join(d.Reasons, "|"), "only 7 of its 12 episodes are wanted") {
		t.Errorf("batch decision = %s %v", d.Verdict, d.Reasons)
	}
}

func TestBatchFillsGapsSinglesCannot(t *testing.T) {
	e := newEnv(t, spy)
	b := batch("Erai-raws", spy.romaji, 1, 12, 1080)
	e.answer("Spy x Family", b, single("SubsPlease", spy.romaji, 12, 1080))

	// 6-12 wanted: the batch is mostly unwanted, but singles only exist for 12.
	p := e.plan(Request{Wanted: []wanted.Result{want(spy.id, span(6, 12)...)}})
	if got := pickTitles(p); !slices.Equal(got, []string{b.Title}) {
		t.Fatalf("picks = %v, want the gap-filling batch", got)
	}
	if r := p.Picks[0].Reasons; !strings.Contains(r[len(r)-1], "fills episodes 6-11") ||
		!strings.Contains(r[len(r)-1], "replaces 1 single release") {
		t.Errorf("reasons = %v", r)
	}
	if len(p.Unresolved) != 0 {
		t.Errorf("unresolved = %+v", p.Unresolved)
	}
}

func TestNoResults(t *testing.T) {
	e := newEnv(t, obscure)
	p := e.plan(Request{Wanted: []wanted.Result{want(obscure.id, 1, 2, 3)}})

	if len(p.Picks) != 0 {
		t.Fatalf("picks = %v", pickTitles(p))
	}
	if len(p.Unresolved) != 1 || !slices.Equal(p.Unresolved[0].Episodes, []int{1, 2, 3}) ||
		!strings.Contains(p.Unresolved[0].Reason, "no usable release found") {
		t.Fatalf("unresolved = %+v", p.Unresolved)
	}
	// Romaji, English, then the shortest Latin synonym; the Japanese one is skipped.
	backfill := e.src.calls[3:]
	if !slices.Equal(backfill, []string{obscure.romaji, obscure.english, "KonoDare"}) {
		t.Errorf("backfill queries = %v", backfill)
	}
	if len(p.States) != 1 || p.States[0].Attempts != 1 || !p.States[0].NextSearchAt.Equal(e.now.Add(6*time.Hour)) {
		t.Errorf("states = %+v", p.States)
	}
}

func TestBackoffProgression(t *testing.T) {
	e := newEnv(t, obscure)
	e.o.QueriesPerSeries = 1
	start := e.now
	req := Request{Wanted: []wanted.Result{want(obscure.id, 5)}, Mode: ModeBackfill}

	searches := func() int {
		n := 0
		for _, c := range e.src.calls {
			if c == obscure.romaji {
				n++
			}
		}
		return n
	}
	// Each fruitless search doubles the wait: 6h, 12h, 24h, 48h, then the 72h cap.
	waits := []time.Duration{6, 12, 24, 48, 72, 72}
	for i, w := range waits {
		before := searches()
		p := e.plan(req)
		if searches() != before+1 {
			t.Fatalf("attempt %d: no search sent", i+1)
		}
		st := p.States[0]
		if st.Attempts != i+1 || !st.NextSearchAt.Equal(e.now.Add(w*time.Hour)) {
			t.Fatalf("attempt %d: state = %+v, want wait %dh", i+1, st, w)
		}
		// Just before the next search is due nothing is sent and the reason says why.
		e.now = st.NextSearchAt.Add(-time.Minute)
		p = e.plan(req)
		if searches() != before+1 {
			t.Fatalf("attempt %d: searched while backed off", i+1)
		}
		if len(p.Unresolved) != 1 || !strings.Contains(p.Unresolved[0].Reason, "backed off") {
			t.Fatalf("attempt %d: unresolved = %+v", i+1, p.Unresolved)
		}
		e.now = st.NextSearchAt
	}
	if e.now.Sub(start) != (6+12+24+48+72+72)*time.Hour {
		t.Errorf("elapsed %v", e.now.Sub(start))
	}

	// A newly wanted episode (one aired) makes the series searchable again at once.
	e.now = e.now.Add(time.Hour)
	before := searches()
	p := e.plan(Request{Wanted: []wanted.Result{want(obscure.id, 5, 6)}, Mode: ModeBackfill})
	if searches() != before+1 || p.States[0].Attempts != 1 {
		t.Errorf("new wanted episode: searches %d -> %d, state %+v", before, searches(), p.States)
	}

	// Finding something resets the backoff.
	e.now = e.now.Add(6 * time.Hour)
	e.answer(obscure.romaji, single("SubsPlease", obscure.romaji, 5, 1080))
	p = e.plan(Request{Wanted: []wanted.Result{want(obscure.id, 5, 6)}, Mode: ModeBackfill})
	if len(p.Picks) != 1 || p.States[0].Attempts != 0 || !p.States[0].NextSearchAt.Equal(e.now) {
		t.Errorf("after a find: picks %v, state %+v", pickTitles(p), p.States)
	}

	// IgnoreBackoff searches regardless.
	e.now = e.now.Add(time.Minute)
	before = searches()
	e.plan(Request{Wanted: []wanted.Result{want(obscure.id, 6)}, Mode: ModeBackfill})
	e.plan(Request{Wanted: []wanted.Result{want(obscure.id, 6)}, Mode: ModeBackfill, IgnoreBackoff: true})
	if searches() != before+2 {
		t.Errorf("IgnoreBackoff: searches %d -> %d, want +2", before, searches())
	}
}

func TestQueryBudget(t *testing.T) {
	var shows []show
	var ws []wanted.Result
	for i := int64(1); i <= 30; i++ {
		s := show{id: 100 + i, romaji: fmt.Sprintf("Mystery Series Number %d", i), status: wanted.StatusFinished, episodes: 12}
		shows = append(shows, s)
		ws = append(ws, want(s.id, 1, 2))
	}
	for _, budget := range []int{1, 2, 3, 7, 20} {
		t.Run(fmt.Sprint(budget), func(t *testing.T) {
			e := newEnv(t, shows...)
			e.o.QueryBudget = budget
			p := e.plan(Request{Wanted: ws})
			if len(e.src.calls) > budget || len(p.Queries) != len(e.src.calls) {
				t.Fatalf("calls = %d (%v), logged %d, budget %d", len(e.src.calls), e.src.calls, len(p.Queries), budget)
			}
			if len(e.src.calls) != budget {
				t.Errorf("calls = %d, want the whole budget %d used", len(e.src.calls), budget)
			}
			exhausted := 0
			for _, u := range p.Unresolved {
				if strings.Contains(u.Reason, "budget exhausted") {
					exhausted++
				}
			}
			if exhausted == 0 {
				t.Error("no series reported as not searched for lack of budget")
			}
		})
	}

	// A second run continues with the series not searched yet.
	e := newEnv(t, shows...)
	e.o.QueryBudget = 13
	e.plan(Request{Wanted: ws}) // 3 feeds + 10 series × 1 title
	e.src.calls = nil
	e.now = e.now.Add(time.Minute)
	e.plan(Request{Wanted: ws, Mode: ModeBackfill})
	if len(e.src.calls) != 13 || e.src.calls[0] != "Mystery Series Number 11" {
		t.Errorf("second run calls = %v", e.src.calls)
	}
}

func TestSourceFailureStopsSearching(t *testing.T) {
	e := newEnv(t, bocchi, spy, obscure)
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 1), want(spy.id, 1), want(obscure.id, 1)}, Mode: ModeBackfill})
	if len(e.src.calls) != 1 {
		t.Errorf("calls after a block = %v", e.src.calls)
	}
	if len(p.Errors) != 1 || len(p.States) != 0 || len(p.Unresolved) != 3 {
		t.Errorf("errors %v, states %+v, unresolved %+v", p.Errors, p.States, p.Unresolved)
	}
	if !strings.Contains(p.Unresolved[1].Reason, "source failed") {
		t.Errorf("reason = %q", p.Unresolved[1].Reason)
	}
}

func TestDownloadedBeforeFallsBack(t *testing.T) {
	e := newEnv(t, frieren)
	best := single("SubsPlease", frieren.romaji, 7, 1080)
	next := single("Erai-raws", frieren.romaji, 7, 1080)
	e.answer("u=SubsPlease", best)
	e.answer("u=Erai-raws", next)
	sid := frieren.id
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: best.InfoHash, SeriesID: &sid,
		State: store.DownloadStalled}); err != nil {
		t.Fatal(err)
	}
	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}})
	if got := pickTitles(p); !slices.Equal(got, []string{next.Title}) {
		t.Fatalf("picks = %v, want the next candidate", got)
	}
	if d := decision(t, p, best.Title); d.Verdict != store.VerdictSkipped ||
		!strings.Contains(strings.Join(d.Reasons, "|"), "downloaded before (stalled)") {
		t.Errorf("stalled decision = %s %v", d.Verdict, d.Reasons)
	}
}

func TestBatchGroupAndStatus(t *testing.T) {
	// A batch from an unlisted group is not preferred over a complete set of singles.
	e := newEnv(t, bocchi)
	b := batch("RandomGroup", bocchi.romaji, 1, 12, 1080)
	rels := []source.Release{b}
	for ep := 1; ep <= 12; ep++ {
		rels = append(rels, single("Erai-raws", bocchi.romaji, ep, 1080))
	}
	e.answer("Bocchi the Rock!", rels...)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, span(1, 12)...)}})
	if len(p.Picks) != 12 || p.Picks[0].Batch {
		t.Fatalf("picks = %v", pickTitles(p))
	}
	if d := decision(t, p, b.Title); !strings.Contains(strings.Join(d.Reasons, "|"), "not ranked high enough") {
		t.Errorf("batch reasons = %v", d.Reasons)
	}

	// With BatchMaxGroupRank 1, an Erai-raws (rank 2) batch is not preferred either, while
	// a SubsPlease one is.
	e = newEnv(t, bocchi)
	e.o.BatchMaxGroupRank = 1
	eb := batch("Erai-raws", bocchi.romaji, 1, 12, 1080)
	sb := batch("SubsPlease", bocchi.romaji, 1, 6, 1080)
	sb2 := batch("SubsPlease", bocchi.romaji, 7, 12, 1080)
	rels = []source.Release{eb, sb, sb2}
	for ep := 1; ep <= 12; ep++ {
		rels = append(rels, single("Erai-raws", bocchi.romaji, ep, 1080))
	}
	e.answer("Bocchi the Rock!", rels...)
	p = e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, span(1, 12)...)}})
	if got := pickTitles(p); !slices.Equal(got, []string{sb.Title, sb2.Title}) {
		t.Fatalf("picks = %v, want the two SubsPlease halves", got)
	}
	if d := decision(t, p, eb.Title); d.Verdict != store.VerdictSkipped {
		t.Errorf("Erai-raws batch = %s %v", d.Verdict, d.Reasons)
	}
}

func TestSearchText(t *testing.T) {
	for in, want := range map[string]string{
		"Re:Zero -Starting Life in Another World-": "Re:Zero Starting Life in Another World-",
		`"Oshi no Ko"`:                "Oshi no Ko",
		"Fate/Zero (TV) | Remastered": "Fate/Zero TV Remastered",
		"Kaguya-sama wa Kokurasetai":  "Kaguya-sama wa Kokurasetai",
		"  -  ":                       "",
	} {
		if got := searchText(in); got != want {
			t.Errorf("searchText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEpisodesOf(t *testing.T) {
	twelve, one := 12, 1
	e := newEnv(t, bocchi)
	for _, tt := range []struct {
		title  string
		eps    *int
		want   []int
		explic bool
	}{
		{"[A] Bocchi the Rock! - 03 (1080p).mkv", &twelve, []int{3}, true},
		{"[A] Bocchi the Rock! (01-12) (1080p)", &twelve, span(1, 12), true},
		{"[A] Bocchi the Rock! [BD 1080p] [Batch]", &twelve, span(1, 12), false},
		{"[A] Bocchi the Rock! [BD 1080p] [Batch]", nil, span(1, 12), false}, // identification knows the count
		{"[A] Unknown Show [BD 1080p] [Batch]", &twelve, span(1, 12), false},
		{"[A] Unknown Show [BD 1080p] [Batch]", nil, nil, false},
		{"[A] Bocchi the Rock! (1080p).mkv", &one, []int{1}, false},
	} {
		m := e.eng.IdentifyName(tt.title)
		c := rules.Candidate{Release: source.Release{Title: tt.title}, Match: m}
		c.Info = release.Parse(tt.title)
		got, explicit := episodesOf(&c, &store.Series{Episodes: tt.eps})
		if !slices.Equal(got, tt.want) || explicit != tt.explic {
			t.Errorf("%q: %v %v, want %v %v", tt.title, got, explicit, tt.want, tt.explic)
		}
	}
}

// TestMatchWithoutEpisodes: a release identified without episodes is never planned with
// the numbers in its name. "Sample Show - 02" matches the title "Sample Show 2"
// with the number as part of the title, so 02 is not an episode of it.
func TestMatchWithoutEpisodes(t *testing.T) {
	merged := show{5, "Sample Show 2", "", wanted.StatusFinished, 12, nil}
	e := newEnv(t, merged)
	r := single("SubsPlease", "Sample Show", 2, 1080)
	m := e.eng.IdentifyName(r.Title)
	if !m.Identified || m.SeriesID != merged.id || m.Episodes != nil {
		t.Fatalf("setup: match = %+v, want identified without episodes", m)
	}
	e.answer("u=SubsPlease", r)

	p := e.plan(Request{Wanted: []wanted.Result{want(merged.id, 2)}, Mode: ModeFeeds})

	if len(p.Picks) != 0 {
		t.Fatalf("picks = %v, want none", pickTitles(p))
	}
	if d := decision(t, p, r.Title); d.Verdict != store.VerdictSkipped ||
		!strings.Contains(strings.Join(d.Reasons, "|"), "episode 2 is not an episode of this series") {
		t.Errorf("decision = %s %v", d.Verdict, d.Reasons)
	}
	if len(p.Unresolved) != 1 || !slices.Equal(p.Unresolved[0].Episodes, []int{2}) ||
		!strings.Contains(p.Unresolved[0].Reason, "1 release identified without usable episode numbers") {
		t.Errorf("unresolved = %+v", p.Unresolved)
	}
	rm := releaseMatch(release.Parse(r.Title), m)
	if rm.SeriesID == nil || rm.EpFrom != nil || rm.EpTo != nil {
		t.Errorf("stored match = %+v, want the series without episodes", rm)
	}
}

func TestCutOffAnswerIsRefined(t *testing.T) {
	e := newEnv(t, bocchi)
	e.o.ResultCap = 3
	// The plain title query is full (cut off) with releases of one episode only.
	e.answer("Bocchi the Rock!", single("A", bocchi.romaji, 12, 1080), single("B", bocchi.romaji, 12, 1080),
		single("C", bocchi.romaji, 12, 720))
	b := batch("SubsPlease", bocchi.romaji, 1, 12, 1080)
	e.answer("Bocchi the Rock! batch", b)

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, span(1, 12)...)}, Mode: ModeBackfill})
	if !slices.Equal(e.src.calls, []string{"Bocchi the Rock!", "Bocchi the Rock! batch"}) {
		t.Errorf("calls = %v", e.src.calls)
	}
	if got := pickTitles(p); !slices.Equal(got, []string{b.Title}) {
		t.Errorf("picks = %v", got)
	}

	// Without a batch the group refinements follow, within the per-series cap.
	e = newEnv(t, bocchi)
	e.o.ResultCap, e.o.QueriesPerSeries = 1, 3
	e.answer("Bocchi the Rock!", single("A", bocchi.romaji, 12, 1080))
	e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, span(1, 12)...)}, Mode: ModeBackfill})
	if !slices.Equal(e.src.calls, []string{"Bocchi the Rock!", "Bocchi the Rock! batch", "Bocchi the Rock! SubsPlease"}) {
		t.Errorf("calls = %v", e.src.calls)
	}
}

func TestAttentionIsReportedNotPlanned(t *testing.T) {
	e := newEnv(t, obscure)
	att := wanted.Result{SeriesID: obscure.id, Attention: []string{"12 unplaced files in \"X\""},
		Excluded: []wanted.Exclusion{{Episode: 1, Reason: wanted.ReasonLocal}, {Episode: 2, Reason: wanted.ReasonAttention}}}
	p := e.plan(Request{Wanted: []wanted.Result{att}, Mode: ModeBackfill})
	if len(p.Picks) != 0 || len(p.Unresolved) != 0 || len(e.src.calls) != 0 {
		t.Fatalf("picks %v, unresolved %+v, queries %v; want nothing planned", pickTitles(p), p.Unresolved, e.src.calls)
	}
	if len(p.Attention) != 1 || p.Attention[0].SeriesID != obscure.id || !slices.Equal(p.Attention[0].Episodes, []int{2}) ||
		!slices.Equal(p.Attention[0].Reasons, att.Attention) {
		t.Fatalf("attention = %+v", p.Attention)
	}
	var buf bytes.Buffer
	if err := p.Write(&buf); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "1 series need attention") || !strings.Contains(out, "Needs attention (not planned)") {
		t.Errorf("plan output:\n%s", out)
	}
}

// The run caps hold back the picks over the limit, episodes asked for again first; the
// gate vetoes of the wanted results are reported with their reasons.
func TestRunCapsAndHeld(t *testing.T) {
	e := newEnv(t, frieren, bocchi)
	e.answer("u=SubsPlease", single("SubsPlease", frieren.romaji, 6, 1080), single("SubsPlease", frieren.romaji, 7, 1080),
		single("SubsPlease", bocchi.romaji, 12, 1080))
	e.o.RunCaps = gates.RunCapsGate{Enabled: true, PerRun: 2}
	bw := want(bocchi.id, 12)
	bw.Requested = []int{12}
	fw := want(frieren.id, 6, 7)
	fw.Excluded = []wanted.Exclusion{{Episode: 5, Reason: wanted.ReasonLookAhead, Gate: gates.LookAhead, Detail: "look-ahead: full"},
		{Episode: 1, Reason: wanted.ReasonLocal}}
	p := e.plan(Request{Wanted: []wanted.Result{fw, bw}, Mode: ModeFeeds})

	// Plan order is Frieren 6, 7, then Bocchi 12; Bocchi's was asked for again and goes first.
	if got := pickTitles(p); !slices.Equal(got, []string{single("SubsPlease", frieren.romaji, 6, 1080).Title,
		single("SubsPlease", bocchi.romaji, 12, 1080).Title}) {
		t.Errorf("picks %v", got)
	}
	var held []string
	for _, h := range p.Held {
		held = append(held, fmt.Sprintf("%d %s %s %s", h.SeriesID, h.HeldRanges(), h.Gate, h.Reason))
	}
	if !slices.Equal(held, []string{"1 5 look_ahead look-ahead: full", "1 7 run_caps run cap: at most 2 downloads per run"}) {
		t.Errorf("held %q", held)
	}
	ep7 := single("SubsPlease", frieren.romaji, 7, 1080).Title
	if d := decision(t, p, ep7); d.Verdict != store.VerdictSkipped || !strings.Contains(strings.Join(d.Reasons, "|"), "run cap") {
		t.Errorf("capped decision %s %v", d.Verdict, d.Reasons)
	}
	if len(p.Unresolved) != 0 {
		t.Errorf("a capped pick is not unresolved: %+v", p.Unresolved)
	}
	var buf bytes.Buffer
	_ = p.Write(&buf)
	if out := buf.String(); !strings.Contains(out, "Held back by gates") || !strings.Contains(out, "run cap: at most 2 downloads per run: "+ep7) {
		t.Errorf("plan output:\n%s", out)
	}

	// Per 24 hours: the downloads added in the last day count.
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "x", State: store.DownloadCompleted,
		AddedAt: e.now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	e.o.RunCaps = gates.RunCapsGate{Enabled: true, PerDay: 2}
	p = e.plan(Request{Wanted: []wanted.Result{fw, bw}, Mode: ModeFeeds})
	if len(p.Picks) != 1 || p.Picks[0].SeriesID != bocchi.id {
		t.Errorf("per-day picks %v", pickTitles(p))
	}
}

// TestContinuousNumberingIntoListedSeason: only Re:Zero's 4th season is on the list.
// SubsPlease numbers on from season 1 ("- 80"); the anime-relations rule from season 1
// (not in the catalog) makes that the 4th season's episode 14. It is picked once,
// with the same episode from another group skipped, and season 1's own "- 14" is not
// taken for the 4th season's episode 14.
func TestContinuousNumberingIntoListedSeason(t *testing.T) {
	rezero4 := show{189046, "Re:Zero kara Hajimeru Isekai Seikatsu 4th Season",
		"Re:ZERO -Starting Life in Another World- Season 4", wanted.StatusFinished, 19, nil}
	e := newEnv(t, rezero4)
	rel, err := relations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	e.eng = recognition.NewEngine(recognition.Options{Relations: rel}, recognition.Series{
		ID: rezero4.id, Format: "TV", Status: rezero4.status, Episodes: rezero4.episodes, Year: 2026,
		Titles: []recognition.Title{{Text: rezero4.romaji, Kind: store.TitleMain}, {Text: rezero4.english, Kind: store.TitleMain}},
	})
	const subsTitle = "Re Zero kara Hajimeru Isekai Seikatsu"
	ep80 := single("SubsPlease", subsTitle, 80, 1080)
	ep81 := single("SubsPlease", subsTitle, 81, 1080)
	own14 := single("SubsPlease", subsTitle, 14, 1080)
	erai14 := single("Erai-raws", "Re Zero kara Hajimeru Isekai Seikatsu 4th Season", 14, 1080)
	e.answer("u=SubsPlease", ep80, ep81, own14)
	e.answer("u=Erai-raws", erai14)

	p := e.plan(Request{Wanted: []wanted.Result{want(rezero4.id, 14, 15, 16)}, Mode: ModeFeeds})

	if got := pickTitles(p); !slices.Equal(got, []string{ep80.Title, ep81.Title}) {
		t.Fatalf("picks = %v, want - 80 and - 81", got)
	}
	for i, wantEp := range []int{14, 15} {
		if pk := p.Picks[i]; pk.SeriesID != rezero4.id || !slices.Equal(pk.Episodes, []int{wantEp}) {
			t.Errorf("pick %d = series %d episodes %v, want %d [%d]", i, pk.SeriesID, pk.Episodes, rezero4.id, wantEp)
		}
	}
	if d := decision(t, p, erai14.Title); d.Verdict == store.VerdictPicked {
		t.Errorf("episode 14 picked twice: %s %v", d.Verdict, d.Reasons)
	}
	if d := decision(t, p, own14.Title); d.Verdict == store.VerdictPicked {
		t.Errorf("season 1's - 14 picked: %s %v", d.Verdict, d.Reasons)
	}
	if len(p.Unresolved) != 1 || !slices.Equal(p.Unresolved[0].Episodes, []int{16}) {
		t.Errorf("unresolved = %+v, want episode 16", p.Unresolved)
	}
	rm := releaseMatch(release.Parse(ep80.Title), e.eng.IdentifyName(ep80.Title))
	if rm.SeriesID == nil || *rm.SeriesID != rezero4.id || rm.EpFrom == nil || *rm.EpFrom != 14 || *rm.EpTo != 14 {
		t.Errorf("stored match of - 80 = %+v, want 189046 episode 14", rm)
	}
}

// TestFeedsPolledWithoutTargets: with nothing wanted a due feed is still read (a release of
// an airing series can make its next episode wanted); nothing is searched, and a feed that
// is not due is left alone.
func TestFeedsPolledWithoutTargets(t *testing.T) {
	e := newEnv(t, frieren)
	e.answer("u=SubsPlease", single("SubsPlease", frieren.romaji, 8, 1080))
	req := Request{}

	p := e.plan(req)
	if !slices.Equal(e.src.calls, []string{"u=SubsPlease", "u=Erai-raws", "c=1_2"}) {
		t.Errorf("calls with a due feed = %v", e.src.calls)
	}
	if !p.FeedsPolled || len(p.Picks) != 0 {
		t.Errorf("FeedsPolled = %v, picks = %v", p.FeedsPolled, pickTitles(p))
	}

	e.src.calls = nil
	e.now = e.now.Add(5 * time.Minute)
	e.plan(req)
	if len(e.src.calls) != 0 {
		t.Errorf("calls with a feed that is not due = %v", e.src.calls)
	}

	// Backfill only: nothing to search, nothing polled.
	e.now = e.now.Add(24 * time.Hour)
	e.plan(Request{Mode: ModeBackfill})
	if len(e.src.calls) != 0 {
		t.Errorf("calls in backfill mode = %v", e.src.calls)
	}
}

// TestBudgetCutNoBackoff: a query budget that runs out between the titles of a series is no
// "nothing found": no backoff is stored and the next run searches the series again.
func TestBudgetCutNoBackoff(t *testing.T) {
	e := newEnv(t, obscure)
	e.o.QueryBudget = 1
	req := Request{Wanted: []wanted.Result{want(obscure.id, 1, 2)}, Mode: ModeBackfill}

	p := e.plan(req)
	if !slices.Equal(e.src.calls, []string{obscure.romaji}) {
		t.Fatalf("calls = %v, want one query", e.src.calls)
	}
	if len(p.States) != 0 {
		t.Fatalf("states = %+v, want no backoff after a budget cut", p.States)
	}

	e.src.calls = nil
	e.now = e.now.Add(time.Minute)
	e.o.QueryBudget = 10
	e.plan(req)
	if len(e.src.calls) == 0 || e.src.calls[0] != obscure.romaji {
		t.Errorf("second run calls = %v, want the series searched again", e.src.calls)
	}
}

// TestSameHashTwoSeries: one info hash seen under the titles of two series is a candidate of
// each; no pick carries the episodes of the other series.
func TestSameHashTwoSeries(t *testing.T) {
	e := newEnv(t, bocchi, spy)
	a := single("SubsPlease", bocchi.romaji, 1, 1080)
	b := single("SubsPlease", spy.romaji, 2, 1080)
	b.InfoHash = a.InfoHash
	e.answer("u=SubsPlease", a, b)

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 1), want(spy.id, 2)}, Mode: ModeFeeds})
	if len(p.Picks) != 2 {
		t.Fatalf("picks = %v", pickTitles(p))
	}
	for _, pk := range p.Picks {
		if pk.Match.SeriesID != pk.SeriesID {
			t.Errorf("pick %q for series %d is matched to series %d", pk.Release.Title, pk.SeriesID, pk.Match.SeriesID)
		}
		wantEp := map[int64]int{bocchi.id: 1, spy.id: 2}[pk.SeriesID]
		if !slices.Equal(pk.Episodes, []int{wantEp}) {
			t.Errorf("pick %q: episodes %v, want [%d]", pk.Release.Title, pk.Episodes, wantEp)
		}
	}
}
