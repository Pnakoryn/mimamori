// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Golden identification corpus: every case in testdata/releases carries the AniList ID it
// belongs to, and testdata/catalog/anilist.json is a fixed snapshot of the AniList entries
// they are identified against. See testdata/catalog/README.md.

// Acceptance targets.
const (
	minAccuracy = 0.97
	maxDuration = time.Second // 1,000 identifications against a 1,000-series catalog
)

// fixtureMedia is one entry of testdata/catalog/anilist.json, in AniList's Media shape.
type fixtureMedia struct {
	ID    int64 `json:"id"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Synonyms          []string            `json:"synonyms"`
	Format            string              `json:"format"`
	Status            string              `json:"status"`
	Episodes          *int                `json:"episodes"`
	SeasonYear        *int                `json:"seasonYear"`
	StartDate         struct{ Year *int } `json:"startDate"`
	NextAiringEpisode *struct {
		Episode int `json:"episode"`
	} `json:"nextAiringEpisode"`
	Relations struct {
		Edges []struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID int64 `json:"id"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"relations"`
	// Corpus marks the entries the golden corpus needs; the others pad the catalog to
	// benchmark size and act as distractors.
	Corpus bool `json:"corpus"`
}

// toSeries mirrors what the AniList sync stores (internal/anilist) and LoadCatalog reads.
func (m fixtureMedia) toSeries() Series {
	s := Series{ID: m.ID, Format: m.Format, Status: m.Status}
	if m.Episodes != nil {
		s.Episodes = *m.Episodes
	}
	if m.SeasonYear != nil {
		s.Year = *m.SeasonYear
	} else if m.StartDate.Year != nil {
		s.Year = *m.StartDate.Year
	}
	if m.NextAiringEpisode != nil {
		s.NextAiringEp = m.NextAiringEpisode.Episode
	}
	seen := map[string]bool{}
	add := func(kind store.TitleKind, ts ...string) {
		for _, t := range ts {
			if t = strings.TrimSpace(t); t != "" && !seen[t] {
				seen[t] = true
				s.Titles = append(s.Titles, Title{Text: t, Kind: kind})
			}
		}
	}
	add(store.TitleMain, m.Title.Romaji, m.Title.English, m.Title.Native)
	add(store.TitleSynonym, m.Synonyms...)
	for _, e := range m.Relations.Edges {
		switch e.RelationType {
		case "SEQUEL":
			s.Sequels = append(s.Sequels, e.Node.ID)
		case "PREQUEL":
			s.Prequels = append(s.Prequels, e.Node.ID)
		case "PARENT":
			s.Parents = append(s.Parents, e.Node.ID)
		}
	}
	return s
}

func loadFixtureCatalog(t testing.TB) (all []Series, corpus map[int64]bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "catalog", "anilist.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ms []fixtureMedia
	if err := json.Unmarshal(b, &ms); err != nil {
		t.Fatal(err)
	}
	corpus = map[int64]bool{}
	for _, m := range ms {
		all = append(all, m.toSeries())
		if m.Corpus {
			corpus[m.ID] = true
		}
	}
	return all, corpus
}

// idCase is the part of a corpus case identification needs.
type idCase struct {
	Name      string    `json:"name"`
	AniListID *int64    `json:"anilist_id"`
	AniEps    []float64 `json:"anilist_episodes"`
	AniAmbig  bool      `json:"anilist_ambiguous"`
	AniNote   string    `json:"anilist_note"`
	Episodes  []float64 `json:"episodes"`
	file      string
}

func loadIDCorpus(t testing.TB) []idCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "releases", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus files: %v", err)
	}
	sort.Strings(files)
	var all []idCase
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var cs []idCase
		if err := json.Unmarshal(b, &cs); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for i := range cs {
			cs[i].file = strings.TrimSuffix(filepath.Base(f), ".json")
			if cs[i].AniListID == nil {
				t.Errorf("%s: %q has no anilist_id", cs[i].file, cs[i].Name)
			}
		}
		all = append(all, cs...)
	}
	return all
}

func newCorpusEngine(t testing.TB, catalog []Series) *Engine {
	t.Helper()
	rel, err := relations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(Options{Relations: rel}, catalog...)
}

// expectedEpisodes is what the match's episodes must be for a correct case: the labelled
// AniList numbering when the corpus gives one, else the parsed episodes.
func expectedEpisodes(c idCase) []float64 {
	if c.AniEps != nil {
		return c.AniEps
	}
	return c.Episodes
}

func sameEpisodes(m Match, want []float64) bool {
	if len(want) == 0 {
		return true // nothing to check: no episode in the name
	}
	if m.Episodes == nil {
		return false
	}
	last := want[len(want)-1]
	return m.Episodes.First == want[0] && m.Episodes.Last == last
}

type outcome struct {
	c       idCase
	m       Match
	correct bool // the outcome the gate accepts (testdata/catalog/README.md: ambiguous releases may be declined)
	strict  bool // exactly the labelled outcome
	wrong   bool // identified as a different series: the failure that must never happen
}

func evaluate(e *Engine, cases []idCase, inCatalog func(int64) bool) []outcome {
	out := make([]outcome, len(cases))
	for i, c := range cases {
		m := e.IdentifyName(c.Name)
		want := *c.AniListID
		o := outcome{c: c, m: m}
		if want != 0 && inCatalog(want) {
			o.strict = m.Identified && m.SeriesID == want
		} else {
			o.strict = !m.Identified
		}
		o.correct = o.strict || (c.AniAmbig && !m.Identified)
		o.wrong = m.Identified && m.SeriesID != want
		out[i] = o
	}
	return out
}

func report(t *testing.T, label string, os []outcome) (accuracy float64, wrong int) {
	t.Helper()
	byMethod := map[string][2]int{}
	correct, strict, ambiguous, epsOK, epsN := 0, 0, 0, 0, 0
	worst := 0.0 // highest confidence given to a series other than the labelled one
	var misses []string
	for _, o := range os {
		key := string(o.m.Method)
		if !o.m.Identified {
			key = "unidentified"
		}
		v := byMethod[key]
		v[1]++
		if o.strict {
			strict++
		}
		if o.m.SeriesID != *o.c.AniListID && o.m.SeriesID != 0 {
			worst = max(worst, o.m.Confidence)
		}
		if o.c.AniAmbig {
			ambiguous++
		}
		if o.correct {
			v[0]++
			correct++
			if o.m.Identified && len(expectedEpisodes(o.c)) > 0 {
				epsN++
				if sameEpisodes(o.m, expectedEpisodes(o.c)) {
					epsOK++
				}
			}
		}
		if !o.strict {
			misses = append(misses, fmt.Sprintf("  %-9s want %-6d got %-6d conf %.2f %-7s %s%s%s",
				o.c.file, *o.c.AniListID, o.m.SeriesID, o.m.Confidence, o.m.Method, o.c.Name,
				map[bool]string{true: "  [WRONG]"}[o.wrong], map[bool]string{true: "  (ambiguous)"}[o.c.AniAmbig]))
		}
		byMethod[key] = v
		if o.wrong {
			wrong++
		}
	}
	accuracy = float64(correct) / float64(len(os))
	keys := make([]string, 0, len(byMethod))
	for k := range byMethod {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d/%d correct (%.1f %%; strict %d = %.1f %%; %d cases ambiguous), "+
		"%d wrong IDs above threshold (highest confidence for another series: %.2f), episodes right on %d/%d identified\n",
		label, correct, len(os), 100*accuracy, strict, 100*float64(strict)/float64(len(os)), ambiguous,
		wrong, worst, epsOK, epsN)
	for _, k := range keys {
		v := byMethod[k]
		fmt.Fprintf(&b, "  %-13s %3d/%3d correct\n", k, v[0], v[1])
	}
	if len(misses) > 0 {
		fmt.Fprintf(&b, "not as labelled:\n%s\n", strings.Join(misses, "\n"))
	}
	t.Log(b.String())
	return accuracy, wrong
}

// TestCorpusIdentification is the corpus quality gate.
func TestCorpusIdentification(t *testing.T) {
	catalog, _ := loadFixtureCatalog(t)
	cases := loadIDCorpus(t)
	e := newCorpusEngine(t, catalog)
	ids := map[int64]bool{}
	for _, s := range catalog {
		ids[s.ID] = true
	}
	acc, wrong := report(t, "full catalog", evaluate(e, cases, func(id int64) bool { return ids[id] }))
	if acc < minAccuracy {
		t.Errorf("accuracy %.1f %% < %.0f %%", 100*acc, 100*minAccuracy)
	}
	if wrong > 0 {
		t.Errorf("%d releases identified as the wrong series above the threshold", wrong)
	}
}

// TestCorpusHoldout removes every corpus franchise in turn from the catalog (in five
// folds) and checks that its releases are never confidently matched to something else.
// This is the situation of a show that is not on the user's list.
func TestCorpusHoldout(t *testing.T) {
	catalog, corpus := loadFixtureCatalog(t)
	cases := loadIDCorpus(t)
	byID := map[int64]*Series{}
	for i := range catalog {
		byID[catalog[i].ID] = &catalog[i]
	}
	// A franchise is a connected component of SEQUEL/PREQUEL relations.
	franchise := map[int64]int64{}
	var find func(int64) int64
	find = func(id int64) int64 {
		if p, ok := franchise[id]; ok && p != id {
			r := find(p)
			franchise[id] = r
			return r
		}
		franchise[id] = id
		return id
	}
	for _, s := range catalog {
		for _, r := range append(append([]int64(nil), s.Sequels...), s.Prequels...) {
			if byID[r] != nil {
				a, b := find(s.ID), find(r)
				if a != b {
					franchise[max(a, b)] = min(a, b)
				}
			}
		}
	}
	const folds = 5
	var all []outcome
	for fold := range folds {
		var kept []Series
		dropped := map[int64]bool{}
		for _, s := range catalog {
			if corpus[s.ID] && find(s.ID)%folds == int64(fold) {
				dropped[s.ID] = true
				continue
			}
			kept = append(kept, s)
		}
		e := newCorpusEngine(t, kept)
		for _, o := range evaluate(e, cases, func(id int64) bool { return byID[id] != nil && !dropped[id] }) {
			if dropped[*o.c.AniListID] {
				all = append(all, o)
			}
		}
	}
	_, wrong := report(t, "held-out franchises", all)
	if wrong > 0 {
		t.Errorf("%d releases of a missing series were identified as another one", wrong)
	}
}

// TestIdentifySpeed checks the benchmark target in normal test runs.
func TestIdentifySpeed(t *testing.T) {
	if raceEnabled || testing.Short() {
		t.Skip("timing is meaningless under -race / -short")
	}
	catalog, _ := loadFixtureCatalog(t)
	if len(catalog) < 1000 {
		t.Fatalf("catalog has %d series, the benchmark needs 1,000", len(catalog))
	}
	names := benchNames(t)
	e := newCorpusEngine(t, catalog[:1000])
	start := time.Now()
	for _, n := range names {
		e.IdentifyName(n)
	}
	if d := time.Since(start); d > maxDuration {
		t.Errorf("%d identifications took %v (target < %v)", len(names), d, maxDuration)
	} else {
		t.Logf("%d identifications against %d series in %v", len(names), e.Len(), d)
	}
}

// benchNames returns 1,000 release names: the corpus, repeated.
func benchNames(t testing.TB) []string {
	cases := loadIDCorpus(t)
	names := make([]string, 0, 1000)
	for len(names) < 1000 {
		for _, c := range cases {
			if len(names) == 1000 {
				break
			}
			names = append(names, c.Name)
		}
	}
	return names
}

func BenchmarkIdentify1000(b *testing.B) {
	catalog, _ := loadFixtureCatalog(b)
	names := benchNames(b)
	e := newCorpusEngine(b, catalog[:min(1000, len(catalog))])
	b.ResetTimer()
	for range b.N {
		for _, n := range names {
			e.IdentifyName(n)
		}
	}
}

func BenchmarkBuildIndex1000(b *testing.B) {
	catalog, _ := loadFixtureCatalog(b)
	catalog = catalog[:min(1000, len(catalog))]
	b.ResetTimer()
	for range b.N {
		NewEngine(Options{}, catalog...)
	}
}
