// SPDX-License-Identifier: GPL-3.0-or-later

package metadatatest

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// The reference fake passes the suite, which keeps the suite honest about what it demands.
func TestFakeContract(t *testing.T) {
	Run(t, Harness{
		Known: []provider.ExternalID{
			{Namespace: provider.NSAniList, ID: "182255"},
			{Namespace: provider.NSMAL, ID: "52991"}, // resolved through the entry's IDs
		},
		Unknown:     provider.ExternalID{Namespace: provider.NSAniList, ID: "1"},
		SearchQuery: "frieren",
		New: func(_ *testing.T, sc Scenario) metadata.Provider {
			f := NewFake(Sample()...)
			f.SetUnavailable(sc == Unavailable)
			return f
		},
	})
}

func TestMediaCheck(t *testing.T) {
	good := Sample()[0]
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(m *metadata.Media){
		"no ID":            func(m *metadata.Media) { m.ID = provider.ExternalID{} },
		"ID not in IDs":    func(m *metadata.Media) { m.IDs = m.IDs[1:] },
		"no title":         func(m *metadata.Media) { m.Titles = nil },
		"unknown format":   func(m *metadata.Media) { m.Format = "SERIES" },
		"unknown status":   func(m *metadata.Media) { m.Status = "AIRING" },
		"negative count":   func(m *metadata.Media) { m.Episodes = -1 },
		"half a relation":  func(m *metadata.Media) { m.Relations = []metadata.Relation{{Type: metadata.RelationSequel}} },
		"next airing at 0": func(m *metadata.Media) { m.NextAiring = &metadata.Airing{Episode: 1} },
	} {
		m := good
		m.IDs = append(provider.IDs(nil), good.IDs...)
		mutate(&m)
		if m.Check() == nil {
			t.Errorf("%s: Check passed", name)
		}
	}
}
