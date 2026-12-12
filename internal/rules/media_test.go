// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// tanya is the first real plan's case: an English dub from one group beside a sub release
// from another, the dub having the better group priority.
func tanyaCands() []Candidate {
	dub := cand("dub", "Yameii", 1080)
	dub.Info.Audio, dub.Info.DubLanguage = release.AudioDub, "English"
	sub := cand("sub", "SubsPlease", 1080)
	dual := cand("dual", "AnoZu", 1080)
	dual.Info.Audio = release.AudioDual
	return []Candidate{dub, dual, sub}
}

func mediaEngine(t *testing.T, mc *MediaConfig, groups ...string) *Engine {
	t.Helper()
	rk := DefaultRanking(testPrefs.Resolution)
	rk.Media = mc
	e, err := New(DefaultRules(), globalGroups(groups...), rk)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestDefaultsPreferSubOverDualOverDub(t *testing.T) {
	// Even with the dub group first on the priority list.
	e := mediaEngine(t, &MediaConfig{}, "Yameii", "AnoZu", "SubsPlease")
	cands := tanyaCands()
	res := e.Evaluate(cands)
	if got := winner(t, cands, res); got != "sub" {
		t.Fatalf("winner = %s, want sub", got)
	}
	if res[1].Rank != 2 || res[0].Rank != 3 {
		t.Fatalf("ranks dual=%d dub=%d, want 2 and 3", res[1].Rank, res[0].Rank)
	}
	if !hasReason(res[0], "ranked lower: English dub") || !hasReason(res[1], "ranked lower: dual audio") {
		t.Errorf("reasons: dub %v, dual %v", res[0].Reasons, res[1].Reasons)
	}
	if hasReason(res[2], "ranked lower") {
		t.Errorf("the winner is not ranked lower: %v", res[2].Reasons)
	}
}

func TestDubOnlyStillPicked(t *testing.T) {
	cands := tanyaCands()[:1]
	res := mediaEngine(t, &MediaConfig{}).Evaluate(cands)
	if !res[0].Accepted || res[0].Rank != 1 {
		t.Fatalf("a lone dub is avoided, not rejected: %+v", res[0])
	}
}

func TestPolicyRejectAndPreferDub(t *testing.T) {
	mc := &MediaConfig{Global: MediaPrefs{Dub: PolicyReject}}
	cands := tanyaCands()
	res := mediaEngine(t, mc).Evaluate(cands)
	if res[0].Accepted || !hasReason(res[0], "rejected: English dub (media policy: reject)") {
		t.Fatalf("dub should be rejected: %+v", res[0])
	}

	mc = &MediaConfig{Global: MediaPrefs{Sub: PolicyAllow, Dual: PolicyAllow, Dub: PolicyPrefer}}
	res = mediaEngine(t, mc).Evaluate(cands)
	if got := winner(t, cands, res); got != "dub" {
		t.Fatalf("a preferred dub wins, got %s", got)
	}
}

func TestPerSeriesOverride(t *testing.T) {
	mc := &MediaConfig{Series: map[int64]MediaPrefs{1: {Dub: PolicyPrefer}}}
	cands := tanyaCands()
	if got := winner(t, cands, mediaEngine(t, mc).Evaluate(cands)); got != "dub" {
		t.Fatalf("series 1 prefers dubs, winner %s", got)
	}
	for i := range cands {
		cands[i].Match.SeriesID = 2
	}
	if got := winner(t, cands, mediaEngine(t, mc).Evaluate(cands)); got != "sub" {
		t.Fatalf("series 2 follows the global defaults, winner %s", got)
	}
}

func TestCodecPreferenceOffByDefault(t *testing.T) {
	a, b := cand("avc", "G", 1080), cand("hevc", "G", 1080)
	a.Info.Codec, b.Info.Codec = release.CodecAVC, release.CodecHEVC
	a.Release.Seeders, b.Release.Seeders = 50, 5
	cands := []Candidate{a, b}
	if got := winner(t, cands, mediaEngine(t, &MediaConfig{}).Evaluate(cands)); got != "avc" {
		t.Fatalf("codec ignored by default, seeders decide: %s", got)
	}
	mc := &MediaConfig{Global: MediaPrefs{Codecs: []string{"hevc", "avc"}, BitDepths: []int{10}}}
	res := mediaEngine(t, mc).Evaluate(cands)
	if got := winner(t, cands, res); got != "hevc" {
		t.Fatalf("hevc preferred, got %s", got)
	}
	if !hasReason(res[0], "ranked lower: AVC codec") {
		t.Errorf("reasons: %v", res[0].Reasons)
	}
}

func TestHardsubRanksBelowSoft(t *testing.T) {
	soft, hard := cand("soft", "G", 1080), cand("hard", "G", 1080)
	hard.Info.Subs = release.SubsHard
	hard.Release.Seeders = 99
	cands := []Candidate{hard, soft}
	res := mediaEngine(t, &MediaConfig{}).Evaluate(cands)
	if got := winner(t, cands, res); got != "soft" || !hasReason(res[0], "ranked lower: hardsubbed") {
		t.Fatalf("winner %s, reasons %v", got, res[0].Reasons)
	}
}

func cinemaCand(hash string, seeders int) Candidate {
	c := cand(hash, "G", 1080)
	c.Info.Source, c.Info.Recording = release.SourceCinema, "CAM"
	c.Release.Seeders = seeders
	return c
}

func TestCinemaRecordingRejectedByDefault(t *testing.T) {
	web := cand("web", "G", 720)
	web.Info.Source = release.SourceWeb
	cands := []Candidate{cinemaCand("cam", 99), web}
	res := mediaEngine(t, &MediaConfig{}).Evaluate(cands)
	if got := winner(t, cands, res); got != "web" {
		t.Fatalf("winner %s, want web", got)
	}
	if res[0].Accepted || !hasReason(res[0], "cinema recording (CAM)") {
		t.Errorf("cam: accepted %v, reasons %v", res[0].Accepted, res[0].Reasons)
	}

	only := []Candidate{cinemaCand("a", 5), cinemaCand("b", 9)}
	for i, r := range mediaEngine(t, &MediaConfig{}).Evaluate(only) {
		if r.Accepted || r.Rank != 0 {
			t.Errorf("only-cam candidate %d accepted: %+v", i, r)
		}
	}
}

func TestCinemaRecordingAllowed(t *testing.T) {
	for name, mc := range map[string]*MediaConfig{
		"global": {Global: MediaPrefs{Cinema: PolicyAllow}},
		"series": {Series: map[int64]MediaPrefs{1: {Cinema: PolicyAllow}}},
	} {
		cands := []Candidate{cinemaCand("cam", 99)}
		if res := mediaEngine(t, mc).Evaluate(cands); !res[0].Accepted {
			t.Errorf("%s: cinema recording still rejected: %v", name, res[0].Reasons)
		}
	}
	if (MediaPrefs{Cinema: PolicyAvoid}).Validate() == nil {
		t.Error("cinema policy avoid should be invalid")
	}
}

func TestMediaConditions(t *testing.T) {
	c := tanyaCands()[0]
	c.Info.Codec, c.Info.BitDepth, c.Info.Subs = release.CodecHEVC, 10, release.SubsMulti
	for field, want := range map[string]string{"episode.audio": "dub", "episode.codec": "hevc", "episode.subs": "multi", "episode.bit_depth": "10"} {
		op := OpEq
		cc, err := compileCondition(cond(field, op, want))
		if err != nil || !cc.eval(&c) {
			t.Errorf("%s = %s: %v", field, want, err)
		}
	}
}

func TestMediaValidate(t *testing.T) {
	for _, mc := range []MediaConfig{
		{Global: MediaPrefs{Dub: "hate"}},
		{Global: MediaPrefs{Codecs: []string{"divx"}}},
		{Series: map[int64]MediaPrefs{3: {BitDepths: []int{12}}}},
		{Global: MediaPrefs{Sources: []string{"vhs"}}},
	} {
		if err := mc.Validate(); err == nil {
			t.Errorf("%+v should not validate", mc)
		}
	}
	if err := (MediaConfig{Global: DefaultMediaPrefs()}).Validate(); err != nil {
		t.Error(err)
	}
}
