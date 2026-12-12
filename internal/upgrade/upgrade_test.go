// SPDX-License-Identifier: GPL-3.0-or-later

package upgrade

import (
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const sid = 7

func engine(t *testing.T, groups ...string) *rules.Engine {
	t.Helper()
	var gp []store.GroupPriority
	for i, g := range groups {
		gp = append(gp, store.GroupPriority{Group: g, Rank: i + 1})
	}
	e, err := rules.New(nil, gp, rules.DefaultRanking([]string{"1080p", "720p"}))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func on() config.Upgrades {
	return config.Upgrades{Enabled: true, CutoffGroupRank: 1, SkipWatched: true}
}

func file(name string) File {
	return File{SeriesID: sid, Episode: 3, ID: 1, Path: "Show/" + name, Info: release.Parse(name), Episodes: 1}
}

func info(name string) *release.Info {
	in := release.Parse(name)
	return &in
}

// TestDecideTable is the decision table of Decide (docs/DESIGN.md §4.2.13), row by row.
func TestDecideTable(t *testing.T) {
	const (
		sp720   = "[SubsPlease] Show - 03 (720p) [AAAAAAAA].mkv"
		sp1080  = "[SubsPlease] Show - 03 (1080p) [BBBBBBBB].mkv"
		sp1080b = "[SubsPlease] Show - 03v2 (1080p) [CCCCCCCC].mkv"
		er720   = "[Erai-raws] Show - 03 [720p].mkv"
		er1080  = "[Erai-raws] Show - 03 [1080p].mkv"
		er1080b = "[Erai-raws] Show - 03v2 [1080p].mkv"
		dub1080 = "[SubsPlease] Show - 03 (1080p) [English Dub].mkv"
		x480    = "[Erai-raws] Show - 03 [480p].mkv"
		noname  = "03.mkv"
	)
	off := on()
	off.Enabled = false
	allWatched := on()
	allWatched.SkipWatched = false
	cut720 := on()
	cut720.CutoffResolution = "720p"
	cut720.CutoffGroupRank = 0

	cases := []struct {
		name   string
		s      config.Upgrades
		f      func(File) File
		file   string
		cand   string
		want   bool
		reason string
	}{
		{name: "off by default", s: config.Upgrades{}, file: er720, cand: sp1080, reason: "upgrades are off"},
		{name: "disabled", s: off, file: er720, cand: sp1080, reason: "upgrades are off"},
		{name: "kept file", s: on(), f: func(f File) File { f.Keep = true; return f }, file: er720, cand: sp1080, reason: "kept"},
		{name: "file of two episodes", s: on(), f: func(f File) File { f.Episodes = 2; return f }, file: er720, cand: sp1080,
			reason: "several episodes"},
		{name: "file from a batch", s: on(), f: func(f File) File { f.FromBatch = true; return f }, file: er720, cand: sp1080,
			reason: "batch"},
		{name: "renamed file of unknown quality", s: on(), file: noname, cand: sp1080, reason: "quality is unknown"},
		{name: "per-episode cap", s: on(), f: func(f File) File { f.Replaced = 2; return f }, file: er720, cand: sp1080,
			reason: "at most 2 per episode"},
		{name: "watched", s: on(), f: func(f File) File { f.Watched = true; return f }, file: er720, cand: sp1080,
			reason: "watched"},
		{name: "watched, skip_watched off", s: allWatched, f: func(f File) File { f.Watched = true; return f },
			file: er720, cand: sp1080, want: true},
		{name: "release has the file's name", s: on(), file: er720, cand: strings.TrimSuffix(er720, ".mkv"),
			reason: "file's name"},
		{name: "same quality, other release", s: on(), file: er1080, cand: "[Erai-raws] Show - 03 [1080p][x].mkv",
			reason: "ranks the same"},
		{name: "worse resolution", s: on(), file: er720, cand: x480, reason: "resolution 480p vs 720p"},
		{name: "worse audio (dub)", s: on(), file: er720, cand: dub1080, reason: "audio"},
		{name: "better resolution", s: on(), file: er720, cand: er1080, want: true, reason: "resolution 1080p vs 720p"},
		{name: "better group", s: on(), file: er1080, cand: sp1080, want: true, reason: "group rank 1 vs 2"},
		{name: "higher group beats higher resolution (ranking order)", s: on(), file: sp720, cand: er1080,
			reason: "group rank 2 vs 1"},
		{name: "v2 of the same release below the cutoff", s: on(), file: er1080, cand: er1080b, want: true,
			reason: "version v2 vs v1"},
		{name: "unlisted resolution is worse", s: on(), file: sp1080, cand: "[SubsPlease] Show - 03 (2160p).mkv",
			reason: "preference unlisted vs 1"},
		{name: "cutoff met: a better audio is not taken", s: on(), file: "[SubsPlease] Show - 03 (1080p) [Dual Audio].mkv",
			cand: sp1080, reason: "meets the cutoff"},
		{name: "cutoff met, v2 of the same release", s: on(), file: sp1080, cand: sp1080b, want: true, reason: "revision"},
		{name: "cutoff 720p any group: 720p file stays", s: cut720, file: er720, cand: sp1080, reason: "meets the cutoff"},
		{name: "cutoff 720p any group: 480p file upgrades", s: cut720, file: x480, cand: er720, want: true},
	}
	e := engine(t, "SubsPlease", "Erai-raws")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := file(c.file)
			if c.f != nil {
				f = c.f(f)
			}
			v := Decide(c.s, e, f, info(c.cand), strings.TrimSuffix(c.cand, ".mkv")+" x")
			if c.name == "release has the file's name" {
				v = Decide(c.s, e, f, info(c.cand), c.cand)
			}
			if v.Upgrade != c.want {
				t.Fatalf("Upgrade = %v, want %v (%s)", v.Upgrade, c.want, v.Reason)
			}
			if c.reason != "" && !strings.Contains(v.Reason, c.reason) {
				t.Errorf("reason %q does not mention %q", v.Reason, c.reason)
			}
		})
	}
}

// TestNoLoopBetweenEqualReleases: two releases of the same quality never replace each other,
// in either direction, and a chain of upgrades only climbs.
func TestNoLoopBetweenEqualReleases(t *testing.T) {
	e := engine(t, "SubsPlease", "Erai-raws")
	a := "[Erai-raws] Show - 03 [1080p][AAAA].mkv"
	b := "[Erai-raws] Show - 03 [1080p][BBBB].mkv"
	if v := Decide(on(), e, file(a), info(b), "b"); v.Upgrade {
		t.Fatalf("a -> b: %s", v.Reason)
	}
	if v := Decide(on(), e, file(b), info(a), "a"); v.Upgrade {
		t.Fatalf("b -> a: %s", v.Reason)
	}
	// A strict order: if x upgrades y, y never upgrades x.
	names := []string{
		"[Erai-raws] Show - 03 [480p].mkv", "[Erai-raws] Show - 03 [720p].mkv", "[Erai-raws] Show - 03 [1080p].mkv",
		"[Erai-raws] Show - 03v2 [1080p].mkv", "[SubsPlease] Show - 03 (720p).mkv", "[SubsPlease] Show - 03 (1080p).mkv",
		"[Other] Show - 03 [1080p].mkv", "[SubsPlease] Show - 03 (1080p) [English Dub].mkv",
	}
	s := on()
	s.CutoffResolution, s.CutoffGroupRank = "4K", 0 // never reached: compare everything
	for _, x := range names {
		for _, y := range names {
			if x == y {
				continue
			}
			xy := Decide(s, e, file(y), info(x), "t").Upgrade
			yx := Decide(s, e, file(x), info(y), "t").Upgrade
			if xy && yx {
				t.Errorf("%s and %s upgrade each other", x, y)
			}
		}
	}
}

func TestCutoffWithoutGroupList(t *testing.T) {
	e := engine(t) // no group list: the group condition holds
	if met, _ := CutoffMet(on(), e, file("[Any] Show - 03 [1080p].mkv")); !met {
		t.Error("1080p without a group list should meet the cutoff")
	}
	if met, _ := CutoffMet(on(), e, file("[Any] Show - 03 [720p].mkv")); met {
		t.Error("720p is below the first preferred resolution")
	}
}

func TestQuality(t *testing.T) {
	if got := Quality(info("[SubsPlease] Show - 03v2 (1080p).mkv")); got != "SubsPlease 1080p v2" {
		t.Errorf("Quality = %q", got)
	}
	if got := Quality(info("03.mkv")); got != "unknown quality" {
		t.Errorf("Quality = %q", got)
	}
}

// A cutoff that is not a preferred resolution is never met, so upgrades stay on.
func TestCutoffOutsidePreferences(t *testing.T) {
	s := on()
	s.CutoffResolution = "2160p"
	s.CutoffGroupRank = 0
	e := engine(t)
	f := file("[Any] Show - 03 [720p].mkv")
	if met, _ := CutoffMet(s, e, f); met {
		t.Error("720p met a 2160p cutoff that is not preferred")
	}
	if v := Decide(s, e, f, info("[Any] Show - 03 [1080p].mkv"), "x"); !v.Upgrade {
		t.Errorf("1080p is not an upgrade: %s", v.Reason)
	}
}
