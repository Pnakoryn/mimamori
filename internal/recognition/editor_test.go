// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// storeEditor puts the fixture catalog into a fresh store and returns an Editor whose engine
// was built from it, like the service does at start-up.
func storeEditor(t *testing.T) (*Editor, context.Context) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, _ := loadFixtureCatalog(t)
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		for _, s := range cat {
			eps, year, next := s.Episodes, s.Year, s.NextAiringEp
			row := store.Series{ID: s.ID, Format: s.Format, AiringStatus: s.Status, Monitored: true, UpdatedAt: time.Now()}
			if eps > 0 {
				row.Episodes = &eps
			}
			if year > 0 {
				row.SeasonYear = &year
			}
			if next > 0 {
				row.NextAiringEp = &next
			}
			if err := tx.UpsertSeries(ctx, row); err != nil {
				return err
			}
			for _, ti := range s.Titles {
				if err := tx.UpsertTitle(ctx, store.SeriesTitle{SeriesID: s.ID, Title: ti.Text, Kind: ti.Kind,
					Normalized: normalizeForms(ti.Text).lookup}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ed := &Editor{Store: st, Engine: NewEngine(Options{})}
	if err := ed.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if ed.Engine.Len() != len(cat) {
		t.Fatalf("engine has %d series, want %d", ed.Engine.Len(), len(cat))
	}
	return ed, ctx
}

// One of the declined misses of the golden corpus: AniList spells the title "Koi to Uso:
// Isshou no Koi/Koi no Kimochi", so the release only matches fuzzily.
const aliasMiss = "[Techmod] Koi to Uso Isshou no Koi Ova (DVD 480p) [CC7DD6F5]"

func TestAliasMakesMissConfident(t *testing.T) {
	ed, ctx := storeEditor(t)
	const want = 101501
	if m := ed.Engine.IdentifyName(aliasMiss); m.Identified {
		t.Fatalf("precondition: %q is already identified as %d (%.2f)", aliasMiss, m.SeriesID, m.Confidence)
	}

	if err := ed.AddAlias(ctx, want, "Koi to Uso Isshou no Koi"); err != nil {
		t.Fatal(err)
	}
	m := ed.Engine.IdentifyName(aliasMiss)
	if !m.Identified || m.SeriesID != want || m.Confidence < 0.95 {
		t.Fatalf("with alias: %+v", m)
	}

	// The alias is persisted: an engine rebuilt from the store knows it.
	fresh := &Editor{Store: ed.Store, Engine: NewEngine(Options{})}
	if err := fresh.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if m := fresh.Engine.IdentifyName(aliasMiss); !m.Identified || m.SeriesID != want {
		t.Fatalf("after reload: %+v", m)
	}

	if err := ed.RemoveAlias(ctx, want, "Koi to Uso Isshou no Koi"); err != nil {
		t.Fatal(err)
	}
	if m := ed.Engine.IdentifyName(aliasMiss); m.Identified {
		t.Errorf("alias removed but still identified: %+v", m)
	}
}

func TestAliasRejectsExistingTitle(t *testing.T) {
	ed, ctx := storeEditor(t)
	titles, err := ed.Store.ListTitles(ctx, 101501)
	if err != nil || len(titles) == 0 {
		t.Fatal(titles, err)
	}
	if err := ed.AddAlias(ctx, 101501, titles[0].Title); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("alias equal to a main title: %v", err)
	}
	if err := ed.AddAlias(ctx, 1, "!!!"); err == nil {
		t.Error("alias without letters accepted")
	}
	if err := ed.AddAlias(ctx, -5, "Whatever"); err == nil {
		t.Error("alias for an unknown series accepted")
	}
	if err := ed.RemoveAlias(ctx, 101501, titles[0].Title); err == nil {
		t.Error("removing a non-user title succeeded")
	}
}

func TestPinOverridesFuzzyResult(t *testing.T) {
	ed, ctx := storeEditor(t)
	// The engine reads this as 20920 (0.70, declined); the user knows it is 21660.
	const name = "[Kametsu] DanMachi - OVA 01 (BD 1080p) [ABCD1234]"
	const hash = "0123456789abcdef0123456789abcdef01234567"
	base := ed.Engine.IdentifyRelease(name, hash)
	if base.Identified && base.SeriesID == 21660 {
		t.Fatalf("precondition: already identified as the pin target: %+v", base)
	}

	if err := ed.AddPin(ctx, store.PinInfoHash, strings.ToUpper(hash), 21660); err != nil {
		t.Fatal(err)
	}
	m := ed.Engine.IdentifyRelease(name, hash)
	if !m.Identified || m.SeriesID != 21660 || m.Confidence != 1 || m.Method != MethodPin {
		t.Fatalf("info hash pin: %+v", m)
	}
	if m.Episodes == nil || m.Episodes.First != 1 {
		t.Errorf("pin lost the parsed episode: %+v", m.Episodes)
	}
	// A different torrent is not affected.
	if o := ed.Engine.IdentifyRelease(name, "ffffffffffffffffffffffffffffffffffffffff"); o.Method == MethodPin {
		t.Errorf("pin leaked to another info hash: %+v", o)
	}
	if err := ed.RemovePin(ctx, store.PinInfoHash, hash); err != nil {
		t.Fatal(err)
	}
	if o := ed.Engine.IdentifyRelease(name, hash); o.Method == MethodPin {
		t.Errorf("pin removed but still applied: %+v", o)
	}

	// A title prefix pin overrides even a confident exact match, and only on word boundaries.
	if err := ed.AddPin(ctx, store.PinPrefix, "DanMachi", 21660); err != nil {
		t.Fatal(err)
	}
	if m := ed.Engine.IdentifyName(name); m.Method != MethodPin || m.SeriesID != 21660 {
		t.Fatalf("prefix pin: %+v", m)
	}
	if m := ed.Engine.IdentifyName("[Group] DanMachiXYZ - 01"); m.Method == MethodPin {
		t.Errorf("prefix pin matched inside a word: %+v", m)
	}
	if m := ed.Engine.IdentifyName("[Group] DanMachi: Sword Oratoria - 03"); m.Method != MethodPin {
		t.Errorf("prefix pin should cover longer titles: %+v", m)
	}
	pins, err := ed.Store.ListPins(ctx)
	if err != nil || len(pins) != 1 || pins[0].Key != "danmachi" {
		t.Errorf("stored pins = %+v, %v", pins, err)
	}
}

func TestIgnorePatterns(t *testing.T) {
	ed, ctx := storeEditor(t)
	const dub = "[Group] Steins;Gate (Dub) - 01 [1080p]"
	const sub = "[Group] Steins;Gate - 01 [1080p]"
	sub0 := ed.Engine.IdentifyName(sub)
	if !sub0.Identified {
		t.Fatalf("precondition: %+v", sub0)
	}
	if err := ed.AddIgnore(ctx, sub0.SeriesID, `\bdub\b`); err != nil {
		t.Fatal(err)
	}
	if m := ed.Engine.IdentifyName(dub); !m.Ignored || m.Identified || m.SeriesID != sub0.SeriesID {
		t.Errorf("per-series ignore: %+v", m)
	}
	if m := ed.Engine.IdentifyName(sub); !m.Identified || m.Ignored {
		t.Errorf("sub release affected: %+v", m)
	}
	if err := ed.AddIgnore(ctx, 0, `\[Group\]`); err != nil {
		t.Fatal(err)
	}
	if m := ed.Engine.IdentifyName(sub); !m.Ignored || m.SeriesID != 0 {
		t.Errorf("global ignore: %+v", m)
	}
	if err := ed.AddIgnore(ctx, 0, `(`); err == nil {
		t.Error("invalid pattern accepted")
	}
	if err := ed.RemoveIgnore(ctx, 0, `\[Group\]`); err != nil {
		t.Fatal(err)
	}
	if m := ed.Engine.IdentifyName(sub); m.Ignored {
		t.Errorf("global ignore removed but applied: %+v", m)
	}
}
