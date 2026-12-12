// SPDX-License-Identifier: GPL-3.0-or-later

package manual

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

type answerSource struct{ rels []source.Release }

func (a answerSource) Name() string { return "fake" }
func (a answerSource) Search(context.Context, source.Query) ([]source.Release, error) {
	return a.rels, nil
}

func fakeRelease(title string, seeders int) source.Release {
	h := sha1.Sum([]byte(title))
	return source.Release{Source: "fake", InfoHash: hex.EncodeToString(h[:]), Title: title, Size: 1 << 30,
		Seeders: seeders, Category: "1_2"}
}

// TestPreviewNoOverlappingPicks: a finished series with a batch 01-12 and singles 01 to 12
// gets a preview whose picks cover no episode twice (the planner's selection, not "rank 1 of
// its bucket").
func TestPreviewNoOverlappingPicks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eps := 12
	if err := st.UpsertSeries(ctx, store.Series{ID: 2, TitleRomaji: "Bocchi the Rock!", Format: "TV",
		AiringStatus: "FINISHED", Episodes: &eps, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTitle(ctx, store.SeriesTitle{SeriesID: 2, Title: "Bocchi the Rock!", Kind: store.TitleMain}); err != nil {
		t.Fatal(err)
	}
	rels := []source.Release{fakeRelease("[SubsPlease] Bocchi the Rock! (01-12) (1080p) [Batch]", 30)}
	for e := 1; e <= 12; e++ {
		rels = append(rels, fakeRelease(fmt.Sprintf("[SubsPlease] Bocchi the Rock! - %02d (1080p) [%08X].mkv", e, e), 50))
	}
	cfg := config.Defaults()
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	svc := &Service{Store: st, Source: answerSource{rels}, Config: func(context.Context) *config.Config { return &cfg },
		Now: func() time.Time { return now }}
	g := &Grabber{Service: svc, Previews: &Previews{}, Config: svc.Config, Now: svc.now}

	p, err := g.Plan(ctx, PlanRequest{Owner: "o", SeriesID: 2})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	for _, pk := range p.Picks {
		for _, e := range pk.Episodes {
			if prev, dup := seen[e]; dup {
				t.Errorf("episode %d is in %q and %q", e, prev, pk.Title)
			}
			seen[e] = pk.Title
		}
	}
	if len(seen) != 12 {
		t.Errorf("covered %d episodes, want 12 (picks %d)", len(seen), len(p.Picks))
	}
}
