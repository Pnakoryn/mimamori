// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// fakeSource answers every query with the same releases and records the queries.
type fakeSource struct {
	name string
	mu   sync.Mutex
	rels []source.Release
	err  error
	qs   []source.Query
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Search(_ context.Context, q source.Query) ([]source.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.qs = append(f.qs, q)
	if f.err != nil {
		return nil, f.err
	}
	out := slices.Clone(f.rels)
	for i := range out {
		out[i].Source = f.name
	}
	return out, nil
}

func (f *fakeSource) queries() []source.Query {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.qs)
}

const (
	hashEp3     = "3333333333333333333333333333333333333333"
	hashEp4     = "4444444444444444444444444444444444444444"
	hashBatch   = "5555555555555555555555555555555555555555"
	hashUnknown = "6666666666666666666666666666666666666666"
	hashFrieren = "7777777777777777777777777777777777777777"
	hashDead    = "8888888888888888888888888888888888888888"
)

func rel(title, hash string, seeders int) source.Release {
	return source.Release{Title: title, InfoHash: hash, Link: "https://nyaa.test/download/" + hash + ".torrent",
		ViewURL: "https://nyaa.test/view/" + hash, Seeders: seeders, Size: 1 << 30, PubDate: testNow}
}

// manualEnv is an env with a manual search service over fake sources and a fake client.
type manualEnv struct {
	*env
	nyaa, tosho *fakeSource
}

func newManualEnv(t *testing.T) *manualEnv {
	t.Helper()
	e := newEnv(t)
	e.cfg.Mode = config.ModeAuto
	e.cfg.LibraryRoot = t.TempDir()
	e.cfg.AnimeTosho.Enabled = true
	m := &manualEnv{env: e,
		nyaa: &fakeSource{name: "nyaa", rels: []source.Release{
			rel("[SubsPlease] Bocchi the Rock! - 03 (1080p) [AAAA3333].mkv", hashEp3, 40),
			rel("[SubsPlease] Bocchi the Rock! - 04 (1080p) [AAAA4444].mkv", hashEp4, 35),
			rel("[Zorro] Bocchi the Rock! (Season 1) [BD 1080p] [Batch]", hashBatch, 12),
			rel("[Foo] Totally Unrelated Cartoon - 01 (1080p)", hashUnknown, 9),
			rel("[SubsPlease] Sousou no Frieren - 04 (1080p) [FFFF4444].mkv", hashFrieren, 50),
			rel("[Dead] Bocchi the Rock! - 05 (1080p).mkv", hashDead, 0),
		}},
		tosho: &fakeSource{name: "animetosho", rels: []source.Release{
			rel("[SubsPlease] Bocchi the Rock! - 04 (1080p) [AAAA4444].mkv", hashEp4, 35),
		}},
	}
	e.srv.o.Manual = &manual.Service{Store: e.st, Source: m.nyaa, Fallback: m.tosho, Client: e.dl,
		Config: func(context.Context) *config.Config { return e.cfg }, Now: func() time.Time { return testNow }}
	return m
}

func (m *manualEnv) search(query string) api.SearchBody {
	m.t.Helper()
	var b api.SearchBody
	body := any(nil)
	if query != "" {
		body = map[string]string{"query": query}
	}
	m.do("POST", "/api/series/130003/search", body, 200, &b)
	return b
}

func hitOf(b api.SearchBody, hash string) *api.HitView {
	for i := range b.Results {
		if b.Results[i].InfoHash == hash {
			return &b.Results[i]
		}
	}
	return nil
}

func TestManualSearchJudgesEveryResult(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	if err := m.st.AddSeriesQuery(context.Background(), 130003, "bocchi 1080p"); err != nil {
		t.Fatal(err)
	}
	if err := m.srv.ed.AddAlias(context.Background(), 130003, "Hitori Bocchi no Marumaru Seikatsu"); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reconcile(context.Background(), m.st, testNow); err != nil { // the two files on disk
		t.Fatal(err)
	}
	b := m.search("")

	// The extra query comes first, then the title and the alias, at both sources.
	var texts []string
	for _, q := range m.nyaa.queries() {
		texts = append(texts, q.Text)
		if q.Category != "1_2" {
			t.Errorf("query %+v: category", q)
		}
	}
	if !slices.Equal(texts, []string{"bocchi 1080p", "Bocchi the Rock!", "Hitori Bocchi no Marumaru Seikatsu"}) {
		t.Errorf("nyaa queries %q", texts)
	}
	if len(m.tosho.queries()) != 3 || len(b.Queries) != 6 || b.Queries[0].Purpose != "manual" {
		t.Errorf("tosho %d queries, logged %+v", len(m.tosho.queries()), b.Queries)
	}
	if b.SeriesID != 130003 || b.Mode != "auto" || len(b.Errors) != 0 {
		t.Errorf("body %+v", b)
	}

	// Every distinct release once; the one both sources have lists both.
	if len(b.Results) != 6 {
		t.Fatalf("%d results: %+v", len(b.Results), b.Results)
	}
	ep4 := hitOf(b, hashEp4)
	if ep4 == nil || !slices.Equal(ep4.Sources, []string{"nyaa", "animetosho"}) {
		t.Errorf("ep 4 sources %+v", ep4)
	}
	if h := hitOf(b, hashEp3); h == nil || h.Relation != "series" || !slices.Equal(h.Episodes, []int{3}) || !h.Grabbable ||
		h.Verdict == "rejected" || h.Group != "SubsPlease" || h.Resolution != 1080 {
		t.Errorf("ep 3: %+v", h)
	}
	if h := hitOf(b, hashBatch); h == nil || !h.Batch || h.Relation != "series" || len(h.Episodes) != 12 {
		t.Errorf("batch: %+v", h)
	}
	h := hitOf(b, hashDead)
	if h == nil || h.Verdict != "rejected" || len(h.Reasons) == 0 || !strings.Contains(h.Reasons[0], "seeders") {
		t.Errorf("dead release: %+v", h)
	}
	if h := hitOf(b, hashUnknown); h == nil || h.Relation != "none" || h.Grabbable {
		t.Errorf("unidentified: %+v", h)
	}
	if h := hitOf(b, hashFrieren); h == nil || h.Relation != "other" || h.OtherID != 154587 || h.Grabbable {
		t.Errorf("other series: %+v", h)
	}
	// The covered episodes the library has already are marked.
	if h := hitOf(b, hashBatch); !slices.Equal(h.Have, []int{1, 2}) {
		t.Errorf("have %v", h.Have)
	}
	// Order: this series' accepted releases first (newest episode first), the rejected one
	// after them, then the unidentified, then the other series'.
	var order []string
	for _, r := range b.Results {
		order = append(order, r.InfoHash)
	}
	want := []string{hashBatch, hashEp4, hashEp3, hashDead, hashUnknown, hashFrieren}
	if !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}

	// The same search can be read again, without asking the sources.
	n := len(m.nyaa.queries())
	var again api.SearchBody
	m.do("GET", "/api/series/130003/search", nil, 200, &again)
	if len(again.Results) != 6 || len(m.nyaa.queries()) != n {
		t.Errorf("GET: %d results, %d queries (was %d)", len(again.Results), len(m.nyaa.queries()), n)
	}
}

func TestManualSearchOptionsAndErrors(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	m.errorOf("GET", "/api/series/130003/search", nil, 409) // nothing searched yet
	m.errorOf("POST", "/api/series/999/search", nil, 404)
	m.errorOf("POST", "/api/series/130003/search", `{"nope":1}`, 400)

	// An extra text is tried first and is not repeated when it is a title already.
	m.search("Bocchi 2023 bluray")
	if q := m.nyaa.queries(); len(q) != 2 || q[0].Text != "Bocchi 2023 bluray" || q[1].Text != "Bocchi the Rock!" {
		t.Errorf("queries %+v", q)
	}

	// A failing source does not stop the other one; the problem is reported.
	m.nyaa.err = source.ErrBlocked
	b := m.search("")
	if len(b.Errors) != 1 || !strings.Contains(b.Errors[0], "nyaa") || len(b.Results) != 1 || b.Results[0].InfoHash != hashEp4 {
		t.Errorf("errors %v results %+v", b.Errors, b.Results)
	}
	if got := len(m.nyaa.queries()); got != 3 { // asked once more, then given up for this search
		t.Errorf("nyaa asked %d times", got)
	}

	// Without a service the routes answer 503.
	m.srv.o.Manual = nil
	m.srv.rebuildHandler()
	m.errorOf("POST", "/api/series/130003/search", nil, 503)
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"x"}`, 503)
}

// A search whose source does not answer says so once, under Results, in a sentence; the raw
// error is only in the closed block, and the redirect carries no flash of it.
func TestManualSearchSourceFailureOnce(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	m.srv.o.Manual.Fallback = nil
	m.nyaa.err = errors.New(`nyaa: request: Get "https://nyaa.si/?page=rss": dial tcp: connection refused`)
	loc := m.post("/series/130003/search", url.Values{})
	u, err := url.Parse(loc)
	if err != nil || u.Query().Has("err") || u.Query().Has("msg") {
		t.Fatalf("redirect %q", loc)
	}
	body := m.page("GET", u.Path, nil, 200).Body.String()
	const sentence = "nyaa.si did not answer. Nothing was searched."
	if strings.Count(body, sentence) != 1 {
		t.Errorf("want the sentence once:\n%s", body)
	}
	head, rest, ok := strings.Cut(body, "<details><summary>Technical detail</summary>")
	if !ok || strings.Contains(head, "dial tcp") || !strings.Contains(rest, "dial tcp") ||
		strings.Index(head, sentence) < strings.Index(head, `id="results"`) {
		t.Errorf("want the raw error only in the closed block after the sentence in Results:\n%s", body)
	}
	if strings.Count(rest, "dial tcp") != 1 || strings.Index(rest, "dial tcp") > strings.Index(rest, "</details>") {
		t.Errorf("raw error outside its block:\n%s", rest)
	}
}

func TestManualSearchSpendsNoPlannerBudget(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	for range 5 {
		m.search("")
	}
	// Every request is logged as manual and the planner's search state is untouched.
	states, err := m.st.ListSearchStates(context.Background())
	if err != nil || len(states) != 0 {
		t.Errorf("search states %v, %v", states, err)
	}
	runs, err := m.st.ListRuns(context.Background(), 0)
	if err != nil || len(runs) != 0 {
		t.Errorf("runs %v, %v", runs, err)
	}
}

func TestManualGrabAddsThroughDispatch(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 409) // search first
	m.search("")
	m.errorOf("POST", "/api/series/130003/grab", `{}`, 400)
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashUnknown+`"}`, 409)
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashFrieren+`"}`, 409)

	var g api.GrabBody
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 200, &g)
	if g.Action != dispatch.ActionAdded || g.DryRun || !slices.Equal(g.Episodes, []int{3}) || g.RunID == 0 ||
		g.Reasons[0] != "picked manually" {
		t.Errorf("grab %+v", g)
	}
	if len(m.dl.adds) != 1 {
		t.Fatalf("client adds %+v", m.dl.adds)
	}
	add := m.dl.adds[0]
	if add.URL != "https://nyaa.test/download/"+hashEp3+".torrent" || !slices.Contains(add.Tags, client.Tag) ||
		!slices.Contains(add.Tags, client.SeriesTag(130003)) || !strings.HasPrefix(add.SavePath, m.cfg.LibraryRoot) {
		t.Errorf("add %+v", add)
	}

	ctx := context.Background()
	dls, _ := m.st.ListDownloads(ctx)
	if len(dls) != 1 || dls[0].InfoHash != hashEp3 || dls[0].State != store.DownloadQueued || *dls[0].EpFrom != 3 {
		t.Errorf("downloads %+v", dls)
	}
	recs, _ := ledger.Load(ctx, m.st, 130003)
	if recs[130003][3].State != ledger.Downloading {
		t.Errorf("ledger %+v", recs[130003][3])
	}
	runs, _ := m.st.ListRuns(ctx, 0)
	if len(runs) != 1 || runs[0].Kind != manual.KindRun || runs[0].FinishedAt == nil {
		t.Errorf("runs %+v", runs)
	}
	ds, _ := m.st.ListDecisions(ctx, g.RunID)
	if len(ds) != 1 || ds[0].Verdict != store.VerdictPicked || ds[0].Reasons[0] != "picked manually" {
		t.Errorf("decisions %+v", ds)
	}

	// A second click does not add it again.
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 200, &g)
	if g.Action != dispatch.ActionSkipped || len(m.dl.adds) != 1 {
		t.Errorf("second grab %+v, adds %d", g, len(m.dl.adds))
	}

	// A release the rules reject can be grabbed: the user chose it, and the reasons say so.
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashDead+`"}`, 200, &g)
	if g.Action != dispatch.ActionAdded || !strings.Contains(strings.Join(g.Reasons, "|"), "rules would have rejected it") {
		t.Errorf("rejected grab %+v", g)
	}

	m.dl.addErr = errors.New("connection refused")
	// A client that cannot be reached is a 500 with a generic message (the cause is in the log), and nothing is recorded as added.
	e := m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp4+`"}`, 500)
	if !strings.Contains(e, "internal error") {
		t.Errorf("error %q", e)
	}
	if dls, _ = m.st.ListDownloads(ctx); len(dls) != 2 {
		t.Errorf("downloads after a failed add: %+v", dls)
	}
}

func TestManualGrabByMode(t *testing.T) {
	t.Parallel()
	// Approve mode: the user's choice is the approval, the release is added at once and the
	// approval queue stays empty.
	m := newManualEnv(t)
	m.cfg.Mode = config.ModeApprove
	m.search("")
	var g api.GrabBody
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 200, &g)
	if g.Action != dispatch.ActionAdded || len(m.dl.adds) != 1 {
		t.Errorf("approve mode: %+v, adds %d", g, len(m.dl.adds))
	}
	if n, _ := m.st.CountPendingApprovals(context.Background()); n != 0 {
		t.Errorf("%d approvals queued", n)
	}

	// Dry run: it only says what would happen. Nothing is sent, nothing is stored.
	d := newManualEnv(t)
	d.cfg.Mode = config.ModeDryRun
	d.search("")
	g = api.GrabBody{}
	d.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 200, &g)
	if g.Action != dispatch.ActionWouldAdd || !g.DryRun || g.SavePath == "" || g.RunID != 0 || len(d.dl.adds) != 0 {
		t.Errorf("dry run: %+v, adds %d", g, len(d.dl.adds))
	}
	ctx := context.Background()
	if dls, _ := d.st.ListDownloads(ctx); len(dls) != 0 {
		t.Errorf("dry run stored downloads %+v", dls)
	}
	if runs, _ := d.st.ListRuns(ctx, 0); len(runs) != 0 {
		t.Errorf("dry run stored runs %+v", runs)
	}
	if recs, _ := ledger.Load(ctx, d.st, 130003); len(recs[130003]) != 0 {
		t.Errorf("dry run changed the ledger %+v", recs)
	}
}

func TestManualGrabAsksHeldBackEpisodesAgain(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	ctx := context.Background()
	if _, err := ledger.Skip(ctx, m.st, 130003, []int{3}, "not interested", testNow); err != nil {
		t.Fatal(err)
	}
	b := m.search("")
	if h := hitOf(b, hashEp3); len(h.Held) != 1 || h.Held[0].Episode != 3 || h.Held[0].State != "skipped" || h.Held[0].Reason == "" {
		t.Errorf("held %+v", h.Held)
	}
	// Without the confirmation nothing is added, and the page asks for it.
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`"}`, 400)
	loc := m.page("POST", "/series/130003/grab", url.Values{"infohash": {hashEp3}}, 303).Header().Get("Location")
	if !strings.Contains(loc, "err=confirmation+required") || len(m.dl.adds) != 0 {
		t.Errorf("unconfirmed grab: %q, adds %d", loc, len(m.dl.adds))
	}
	if body := m.page("GET", "/series/130003/search", nil, 200).Body.String(); !strings.Contains(body, `name="confirm"`) ||
		!strings.Contains(body, "skipped 3") {
		t.Error("the search page does not ask for the confirmation")
	}
	var g api.GrabBody
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashEp3+`","confirm":true}`, 200, &g)
	if !slices.Equal(g.Requested, []int{3}) {
		t.Errorf("requested %v", g.Requested)
	}
	recs, _ := ledger.Load(ctx, m.st, 130003)
	if recs[130003][3].State != ledger.Downloading {
		t.Errorf("ledger %+v", recs[130003][3])
	}
	hist, _ := m.st.ListEpisodeHistory(ctx, 130003, 3, 10)
	var actors []string
	for _, h := range hist {
		actors = append(actors, h.Actor+":"+string(h.To))
	}
	if !slices.Equal(actors, []string{"user:skipped", "user:wanted", "dispatch:downloading"}) {
		t.Errorf("history %v", actors)
	}
}

func TestManualPinMakesAReleaseGrabbable(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	m.nyaa.rels = []source.Release{rel("[Foo] Hitori Bocchi - 06 (1080p)", hashUnknown, 20)}
	m.tosho.rels = nil
	b := m.search("")
	if h := hitOf(b, hashUnknown); h == nil || h.Relation != "none" || h.Grabbable {
		t.Fatalf("before the pin: %+v", h)
	}
	m.errorOf("POST", "/api/series/130003/grab", `{"infohash":"`+hashUnknown+`"}`, 409)

	// Pinning from the search page re-identifies the release; the page shows it as this series.
	rec := m.page("POST", "/series/130003/search/pin", url.Values{"infohash": {hashUnknown}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/series/130003/search?") || !strings.Contains(loc, "msg=") {
		t.Errorf("location %q", loc)
	}
	if m.run.reloads != 1 {
		t.Errorf("reloads %d", m.run.reloads)
	}
	var again api.SearchBody
	m.do("GET", "/api/series/130003/search", nil, 200, &again)
	h := hitOf(again, hashUnknown)
	if h == nil || h.Relation != "series" || !slices.Equal(h.Episodes, []int{6}) || !h.Grabbable {
		t.Fatalf("after the pin: %+v", h)
	}
	var g api.GrabBody
	m.do("POST", "/api/series/130003/grab", `{"infohash":"`+hashUnknown+`"}`, 200, &g)
	if g.Action != dispatch.ActionAdded || !slices.Equal(g.Episodes, []int{6}) {
		t.Errorf("grab %+v", g)
	}
	// A bad hash is refused with a message.
	loc := m.page("POST", "/series/130003/search/pin", url.Values{"infohash": {"nothex"}}, 303).Header().Get("Location")
	if !strings.Contains(loc, "err=") {
		t.Errorf("location %q", loc)
	}
}

func TestManualSearchPages(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	body := m.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	for _, want := range []string{`href="/series/130003/search"`, "Search for releases"} {
		if !strings.Contains(body, want) {
			t.Errorf("series page lacks %q", want)
		}
	}
	body = m.page("GET", "/series/130003/search", nil, 200).Body.String()
	if !strings.Contains(body, "No search yet") {
		t.Errorf("empty search page: %s", body)
	}

	rec := m.page("POST", "/series/130003/search", url.Values{"query": {"bocchi"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/series/130003/search?") {
		t.Errorf("location %q", loc)
	}
	body = m.page("GET", "/series/130003/search?msg=done", nil, 200).Body.String()
	for _, want := range []string{
		"[SubsPlease] Bocchi the Rock! - 03 (1080p)", `action="/series/130003/grab"`, `name="infohash" value="` + hashEp3 + `"`,
		"not identified", `action="/series/130003/search/pin"`, "identified as", "Sousou no Frieren", "seeders", "batch",
		"rejected", "animetosho", ">Grab<",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("search page lacks %q", want)
		}
	}
	// The grab button of an unidentified release does not exist; its pin button does.
	if strings.Contains(body, `name="infohash" value="`+hashUnknown+`"><button class="primary"`) {
		t.Error("an unidentified release has a grab button")
	}

	rec = m.page("POST", "/series/130003/grab", url.Values{"infohash": {hashEp3}}, 303)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if msg := loc.Query().Get("msg"); !strings.Contains(msg, "Added") || !strings.Contains(msg, "episodes 3") {
		t.Errorf("grab message %q", msg)
	}
	rec = m.page("POST", "/series/130003/grab", url.Values{"infohash": {hashUnknown}}, 303)
	loc, _ = url.Parse(rec.Header().Get("Location"))
	if !strings.Contains(loc.Query().Get("err"), "pin it") {
		t.Errorf("unidentified grab: %q", loc.RawQuery)
	}
	m.cfg.Mode = config.ModeDryRun
	body = m.page("GET", "/series/130003/search", nil, 200).Body.String()
	if !strings.Contains(body, "Dry run is on") || !strings.Contains(body, "Preview grab") {
		t.Error("dry run page")
	}
	rec = m.page("POST", "/series/130003/grab", url.Values{"infohash": {hashEp4}}, 303)
	loc, _ = url.Parse(rec.Header().Get("Location"))
	if !strings.Contains(loc.Query().Get("msg"), "would add") || len(m.dl.adds) != 1 {
		t.Errorf("dry run grab: %q, adds %d", loc.RawQuery, len(m.dl.adds))
	}
}

func TestManualSearchFlagsNotLockedGroup(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	if err := m.st.SetGroupLock(context.Background(), 130003, "Zorro", testNow); err != nil {
		t.Fatal(err)
	}
	b := m.search("")
	if h := hitOf(b, hashEp3); h == nil || !h.NotLockedGroup {
		t.Errorf("SubsPlease hit of a series locked to Zorro: %+v", h)
	}
	if h := hitOf(b, hashBatch); h == nil || h.NotLockedGroup {
		t.Errorf("Zorro hit is the locked group: %+v", h)
	}
	if body := m.page("GET", "/series/130003/search", nil, 200).Body.String(); !strings.Contains(body, "not the locked group") {
		t.Errorf("search page does not say not the locked group")
	}
}

// "Try again" on a download the built-in client refused: while the file in its way is
// there nothing is added and the page says it was refused again; once it is gone the release is
// added afresh, the client's refused entry removed first.
func TestTryAgainARefusedDownload(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	ctx := context.Background()
	inTheWay := filepath.Join(t.TempDir(), "Bocchi - 03.mkv")
	if err := os.WriteFile(inTheWay, []byte("the owner's episode"), 0o600); err != nil {
		t.Fatal(err)
	}
	reason := (&client.InTheWayError{Path: inTheWay}).Error()
	r := m.nyaa.rels[0] // episode 3
	if err := m.st.UpsertRelease(ctx, store.Release{InfoHash: r.InfoHash, Source: "nyaa", Title: r.Title, Link: r.Link}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := m.st.UpsertDownload(ctx, store.Download{InfoHash: r.InfoHash, SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
		State: store.DownloadFailed, AddedAt: testNow, Error: reason}); err != nil {
		t.Fatal(err)
	}
	m.dl.list = []client.Torrent{{Hash: r.InfoHash, State: client.StateFailed, ClientState: client.ClientStateRefused,
		Error: reason, Tags: []string{client.Tag, client.SeriesTag(130003)}}}

	loc := m.post("/series/130003/retry", nil)
	if body := m.page("GET", loc, nil, 200).Body.String(); !strings.Contains(body, "Refused again") ||
		!strings.Contains(body, html.EscapeString(inTheWay)) {
		t.Errorf("the page after a retry over the file does not say it was refused again: %s", loc)
	}
	if len(m.dl.adds) != 0 || len(m.dl.removed) != 0 {
		t.Fatalf("refused again, but adds %d, removed %v", len(m.dl.adds), m.dl.removed)
	}

	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	loc = m.post("/series/130003/retry", nil)
	if !strings.Contains(m.page("GET", loc, nil, 200).Body.String(), "The download started again.") {
		t.Errorf("the page after the retry: %s", loc)
	}
	if len(m.dl.adds) != 1 || m.dl.adds[0].URL != r.Link || !slices.Equal(m.dl.removed, []string{r.InfoHash}) {
		t.Fatalf("adds %+v, removed %v", m.dl.adds, m.dl.removed)
	}
	rows, _ := m.st.ListDownloads(ctx)
	if len(rows) != 1 || rows[0].State != store.DownloadQueued || rows[0].Error != "" || *rows[0].EpFrom != 3 || *rows[0].EpTo != 3 {
		t.Errorf("rows %+v", rows)
	}

	// Nothing refused any more: nothing to try again.
	loc = m.post("/series/130003/retry", nil)
	if !strings.Contains(loc, "err=") || len(m.dl.adds) != 1 {
		t.Errorf("a retry without a refusal: %s, adds %d", loc, len(m.dl.adds))
	}
}
