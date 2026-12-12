// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Policy is how the ranking treats one kind of release.
type Policy string

// Policies, best to worst. Reject also filters: a release the policy rejects never passes.
const (
	PolicyPrefer Policy = "prefer"
	PolicyAllow  Policy = "allow"
	PolicyAvoid  Policy = "avoid"
	PolicyReject Policy = "reject"
)

var policies = []Policy{PolicyPrefer, PolicyAllow, PolicyAvoid, PolicyReject}

// Policies lists the valid policies, best first.
func Policies() []Policy { return slices.Clone(policies) }

func (p Policy) valid() bool { return p == "" || slices.Contains(policies, p) }

// score orders policies for the ranking: lower is better.
func (p Policy) score() int {
	switch p {
	case PolicyPrefer:
		return 0
	case PolicyAvoid, PolicyReject:
		return 2
	default:
		return 1
	}
}

// MediaPrefs are the language and format preferences. Used as the global preferences every
// field is set (Normalize fills the defaults); used as a series' override an empty field
// means "follow the global preference". A non-nil empty list switches a list off for the
// series.
type MediaPrefs struct {
	// Sub is the policy for releases with the original audio and subtitles, the default
	// reading of a name that says nothing about audio.
	Sub Policy `json:"sub,omitempty" yaml:"sub"`
	// Dual is the policy for dual-audio and multi-audio releases.
	Dual Policy `json:"dual,omitempty" yaml:"dual"`
	// Dub is the policy for dub-only releases.
	Dub Policy `json:"dub,omitempty" yaml:"dub"`
	// Hardsub is the policy for releases with burned-in subtitles.
	Hardsub Policy `json:"hardsub,omitempty" yaml:"hardsub"`
	// Cinema is the policy for cinema recordings (CAM, telesync, telecine): reject or allow.
	// Anything but allow rejects them.
	Cinema Policy `json:"cinema,omitempty" yaml:"cinema"`
	// Codecs is the codec preference, best first ("hevc", "avc", "av1"); empty is off.
	Codecs []string `json:"codecs" yaml:"codecs"`
	// BitDepths is the bit-depth preference, best first (10, 8); empty is off.
	BitDepths []int `json:"bit_depths" yaml:"bit_depths"`
	// Sources is the source preference, best first ("bd", "web"); empty is off.
	Sources []string `json:"sources" yaml:"sources"`
}

// MediaConfig is the global preferences and the per-series overrides, keyed by series ID.
type MediaConfig struct {
	Global MediaPrefs           `json:"global" yaml:"global"`
	Series map[int64]MediaPrefs `json:"series,omitempty" yaml:"series"`
}

// DefaultMediaPrefs prefers subtitles over a dub, allows dual audio, avoids dub-only
// releases, rejects cinema recordings and does not rank by codec, bit depth or source.
func DefaultMediaPrefs() MediaPrefs {
	return MediaPrefs{Sub: PolicyPrefer, Dual: PolicyAllow, Dub: PolicyAvoid, Hardsub: PolicyAllow, Cinema: PolicyReject}
}

// Merge returns p with the fields o sets laid over it.
func (p MediaPrefs) Merge(o MediaPrefs) MediaPrefs {
	set := func(dst *Policy, v Policy) {
		if v != "" {
			*dst = v
		}
	}
	out := p
	set(&out.Sub, o.Sub)
	set(&out.Dual, o.Dual)
	set(&out.Dub, o.Dub)
	set(&out.Hardsub, o.Hardsub)
	set(&out.Cinema, o.Cinema)
	if o.Codecs != nil {
		out.Codecs = o.Codecs
	}
	if o.BitDepths != nil {
		out.BitDepths = o.BitDepths
	}
	if o.Sources != nil {
		out.Sources = o.Sources
	}
	return out
}

// IsZero reports a MediaPrefs that overrides nothing.
func (p MediaPrefs) IsZero() bool {
	return p.Sub == "" && p.Dual == "" && p.Dub == "" && p.Hardsub == "" && p.Cinema == "" &&
		p.Codecs == nil && p.BitDepths == nil && p.Sources == nil
}

var validSources = []string{"bd", "web", "dvd", "tv", "ld"}

// Validate checks the policies and lists.
func (p MediaPrefs) Validate() error {
	for name, v := range map[string]Policy{"sub": p.Sub, "dual": p.Dual, "dub": p.Dub, "hardsub": p.Hardsub} {
		if !v.valid() {
			return fmt.Errorf("rules: media: %s policy %q is not prefer, allow, avoid or reject", name, v)
		}
	}
	if p.Cinema != "" && p.Cinema != PolicyReject && p.Cinema != PolicyAllow {
		return fmt.Errorf("rules: media: cinema policy %q is not allow or reject", p.Cinema)
	}
	for _, c := range p.Codecs {
		if release.ParseCodec(c) == release.CodecUnknown {
			return fmt.Errorf("rules: media: unknown codec %q (use hevc, avc or av1)", c)
		}
	}
	for _, d := range p.BitDepths {
		if d != 8 && d != 10 {
			return fmt.Errorf("rules: media: bit depth %d is not 8 or 10", d)
		}
	}
	for _, s := range p.Sources {
		if !slices.Contains(validSources, strings.ToLower(s)) {
			return fmt.Errorf("rules: media: unknown source %q (use bd, web, dvd, tv or ld)", s)
		}
	}
	return nil
}

// Validate checks the global preferences and every override.
func (m MediaConfig) Validate() error {
	if err := m.Global.Validate(); err != nil {
		return err
	}
	for id, p := range m.Series {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("series %d: %w", id, err)
		}
	}
	return nil
}

// For returns the effective preferences of a series: the defaults, the global preferences,
// then the series' own.
func (m MediaConfig) For(seriesID int64) MediaPrefs {
	p := DefaultMediaPrefs().Merge(m.Global)
	if o, ok := m.Series[seriesID]; ok && seriesID != 0 {
		p = p.Merge(o)
	}
	return p
}

// mediaClass is a candidate's place on the audio, subtitle, codec, bit-depth and source
// axes under one set of preferences. Lower scores rank higher.
type mediaClass struct {
	audio, subs, codec, depth, source int
	audioWhy, subsWhy, codecWhy       string
	depthWhy, sourceWhy               string
	reject                            string // why a reject policy filters it, "" when it passes
}

func (p MediaPrefs) classify(in *release.Info) mediaClass {
	var mc mediaClass
	var pol Policy
	switch in.Audio {
	case release.AudioDub:
		pol, mc.audioWhy = p.Dub, "dub"
		if in.DubLanguage != "" {
			mc.audioWhy = in.DubLanguage + " dub"
		}
	case release.AudioDual:
		pol, mc.audioWhy = p.Dual, "dual audio"
	case release.AudioMulti:
		pol, mc.audioWhy = p.Dual, "multi audio"
	default:
		pol, mc.audioWhy = p.Sub, "original audio with subtitles"
	}
	mc.audio = pol.score()
	if pol == PolicyReject {
		mc.reject = mc.audioWhy
	}
	if in.Subs == release.SubsHard {
		mc.subsWhy = "hardsubbed"
		mc.subs = p.Hardsub.score()
		if p.Hardsub == PolicyReject {
			mc.reject = mc.subsWhy
		}
	}
	if in.Source == release.SourceCinema && p.Cinema != PolicyAllow {
		why := "cinema recording"
		if in.Recording != "" {
			why += " (" + in.Recording + ")"
		}
		mc.reject = why
	}
	mc.codec, mc.codecWhy = listRank(p.Codecs, in.Codec.String(), func(s string) string {
		return release.ParseCodec(s).String()
	}, "codec")
	mc.depth, mc.depthWhy = depthRank(p.BitDepths, in.BitDepth)
	mc.source, mc.sourceWhy = listRank(p.Sources, in.Source.String(), strings.ToLower, "source")
	return mc
}

// listRank is the 0-based place of got in a preference list; with no list every value ranks
// 0. Values not on the list, and names that do not state the value, come last.
func listRank(list []string, got string, norm func(string) string, what string) (int, string) {
	if len(list) == 0 {
		return 0, ""
	}
	if got == "" {
		return len(list), "unstated " + what
	}
	why := strings.ToUpper(got) + " " + what
	for i, s := range list {
		if norm(s) == got {
			return i, why
		}
	}
	return len(list), why
}

func depthRank(list []int, got int) (int, string) {
	if len(list) == 0 {
		return 0, ""
	}
	if got == 0 {
		return len(list), "unstated bit depth"
	}
	why := fmt.Sprintf("%d-bit", got)
	for i, d := range list {
		if d == got {
			return i, why
		}
	}
	return len(list), why
}
