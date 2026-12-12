// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// named gives a fake metadata provider an instance name and the namespaces of an offline
// database.
type named struct {
	*metadatatest.Fake
	name string
}

func (n named) Name() string { return n.name }
func (n named) Capabilities() metadata.Capabilities {
	return metadata.Capabilities{Synonyms: true, Namespaces: []provider.Namespace{provider.NSAniList, provider.NSMAL}}
}

func TestMergeTitlesFromProviders(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()

	// A second provider knows more names of Frieren, one of them also a name of the first.
	extra := sample[0]
	extra.Titles = []metadata.Title{
		{Text: "Sousou no Frieren", Kind: metadata.TitleRomaji},
		{Text: "Frieren at the Funeral", Kind: metadata.TitleSynonym},
		{Text: "Frieren Beyond Journeys Finale", Kind: metadata.TitleSynonym},
		{Text: "SOUSOU NO FRIEREN", Kind: metadata.TitleSynonym}, // the main title again
	}
	offline := metadatatest.NewFake(extra)

	al := animelisttest.NewFake(animelist.Account{}, anilistEntry(sample[0], 3))
	s := New(al, []string{"CURRENT"})
	s.Metadata = []metadata.Provider{named{offline, "offline"}}
	s.Mapping = Mapping{Offline: offlineEmbedded(st)}

	for range 2 { // a second sync changes nothing
		res, err := s.Sync(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		if res.Titles.Series != 1 || res.Titles.Titles != 1 || res.Titles.Warning != "" {
			t.Fatalf("titles = %+v", res.Titles)
		}
		ts, _ := st.ListTitles(ctx, 154587)
		got := map[string]string{}
		for _, ti := range ts {
			got[ti.Title] = string(ti.Kind) + "/" + ti.Provider
		}
		list := al.Name()
		want := map[string]string{
			"Sousou no Frieren":              "main/" + list,
			"Frieren: Beyond Journey's End":  "main/" + list,
			"葬送のフリーレン":                       "main/" + list,
			"Frieren at the Funeral":         "synonym/" + list,
			"Frieren Beyond Journeys Finale": "synonym/offline",
		}
		for title, w := range want {
			if got[title] != w {
				t.Errorf("%q = %q, want %q (all: %v)", title, got[title], w, got)
			}
		}
		if len(got) != len(want) {
			t.Errorf("titles = %v", got)
		}
	}

	// A provider that fails costs its own titles only: the sync and the stored titles stay.
	offline.SetUnavailable(true)
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatalf("a failing title provider failed the sync: %v", err)
	}
	if res.Titles.Warning == "" {
		t.Error("no warning")
	}
	ts, _ := st.ListTitles(ctx, 154587)
	found := false
	for _, ti := range ts {
		found = found || (ti.Title == "Frieren Beyond Journeys Finale" && ti.Provider == "offline")
	}
	if !found {
		t.Error("the titles of the provider that failed were dropped")
	}
}
