// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import "testing"

// LoadFixtureCatalog and RunCorpus expose the corpus helpers to the external tests.
func LoadFixtureCatalog(t testing.TB) ([]Series, map[int64]bool) { return loadFixtureCatalog(t) }

// RunCorpus identifies the golden corpus against a catalog and applies the quality gate.
func RunCorpus(t *testing.T, label string, catalog []Series) {
	t.Helper()
	cases := loadIDCorpus(t)
	e := newCorpusEngine(t, catalog)
	ids := map[int64]bool{}
	for _, s := range catalog {
		ids[s.ID] = true
	}
	acc, wrong := report(t, label, evaluate(e, cases, func(id int64) bool { return ids[id] }))
	if acc < minAccuracy {
		t.Errorf("accuracy %.1f %% < %.0f %%", 100*acc, 100*minAccuracy)
	}
	if wrong > 0 {
		t.Errorf("%d releases identified as the wrong series above the threshold", wrong)
	}
}
