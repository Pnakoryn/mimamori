// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"slices"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Quality presets (docs/adr/0004-ui-tiers.md §4): the default UI offers a few named
// setups instead of the rules and ranking editors. A preset is a small change to what Seed
// writes: the preferred resolutions and the upper size limit per episode. Everything else,
// the other five rules and the criteria order, stays at its default. A stored setup that
// differs from every preset in anything else is Custom and is never changed by the presets.

// SettingPreset holds the name of the preset the user chose, as JSON. It only breaks a tie
// between presets that describe the same setup; what the rules and the ranking actually say
// decides (DetectPreset).
const SettingPreset = "quality.preset"

// Preset is a named quality setup.
type Preset string

// Presets.
const (
	// PresetBest is today's defaults: the resolutions of [preferences], the default limits.
	PresetBest Preset = "best"
	// Preset1080 prefers 1080p and keeps out files that only a 4K or remux release reaches.
	Preset1080 Preset = "1080p"
	// PresetSmall prefers 720p and limits the size per episode.
	PresetSmall Preset = "small"
	// PresetCustom is any other setup; it is detected, never applied.
	PresetCustom Preset = "custom"
)

// Presets lists the presets that can be applied, in display order.
func Presets() []Preset { return []Preset{PresetBest, Preset1080, PresetSmall} }

// Valid reports a preset that can be applied.
func (p Preset) Valid() bool { return slices.Contains(Presets(), p) }

// Title is the preset's name in the UI.
func (p Preset) Title() string {
	switch p {
	case PresetBest:
		return "Best available"
	case Preset1080:
		return "1080p preferred"
	case PresetSmall:
		return "Smaller files"
	default:
		// Custom and unknown: Custom below.
	}
	return "Custom"
}

// Summary says in a sentence what the preset does.
func (p Preset) Summary() string {
	switch p {
	case PresetBest:
		return "The usual order: 1080p, then 720p. Files up to 16 GiB per episode."
	case Preset1080:
		return "1080p first, then 720p and 480p. Skips files over 4 GiB per episode, such as 4K and remuxes."
	case PresetSmall:
		return "720p first, then 480p and 1080p. Skips files over 1 GiB per episode."
	default:
		// Custom and unknown: the custom summary below.
	}
	return "Your own rules and ranking, edited under Rules."
}

// Names of the seeded rules a preset touches or tolerates a change of.
const (
	ruleTooLarge   = "episode too large"
	ruleMinSeeders = "below min seeders"
)

// Resolutions returns the preferred resolutions of a preset, best first.
func (p Preset) Resolutions(prefs config.Preferences) []string {
	switch p {
	case Preset1080:
		return []string{"1080p", "720p", "480p"}
	case PresetSmall:
		return []string{"720p", "480p", "1080p"}
	default:
		// Best, custom and unknown: the global preferences below.
	}
	return slices.Clone(prefs.Resolution)
}

// MaxEpisodeSize returns the "episode too large" limit of a preset.
func (p Preset) MaxEpisodeSize() string {
	switch p {
	case Preset1080:
		return "4GiB"
	case PresetSmall:
		return "1GiB"
	default:
		// Best, custom and unknown: the default limit below.
	}
	return defaultMaxEpisodeSize
}

// presetRules are the rules a preset stands for: the seeded rules with its size limit.
func presetRules(p Preset) []store.Rule {
	rs := DefaultRules()
	for i := range rs {
		if rs[i].Name == ruleTooLarge {
			rs[i].Conditions[0].Value = p.MaxEpisodeSize()
		}
	}
	return rs
}

// sameRule compares two rules apart from their ID. The seeder floor of "below min seeders"
// is not compared: it is seeded with the fixed config.MinSeeders and the user
// may have changed it, which does not make the setup custom.
func sameRule(want, got store.Rule) bool {
	if want.Name != got.Name || want.Enabled != got.Enabled || want.Priority != got.Priority ||
		want.Action != got.Action || want.Match != got.Match || len(got.Scope) != 0 {
		return false
	}
	if want.Name == ruleMinSeeders {
		return len(got.Conditions) == 1 && got.Conditions[0].Field == want.Conditions[0].Field &&
			got.Conditions[0].Op == want.Conditions[0].Op
	}
	return slices.Equal(want.Conditions, got.Conditions)
}

// Matches reports whether the stored rules and ranking are exactly preset p. The language
// policies, which have their own choice, and the group lists are not part of a preset.
func (p Preset) Matches(rs []store.Rule, rk Ranking, prefs config.Preferences) bool {
	if !p.Valid() {
		return false
	}
	want := presetRules(p)
	if len(rs) != len(want) {
		return false
	}
	for _, w := range want { // the seeded names are unique
		if !slices.ContainsFunc(rs, func(g store.Rule) bool { return sameRule(w, g) }) {
			return false
		}
	}
	rk = WithMedia(rk)
	if !slices.Equal(rk.Criteria, allCriteria) || !slices.Equal(rk.Resolutions, p.Resolutions(prefs)) {
		return false
	}
	m := rk.Media
	return len(m.Series) == 0 && len(m.Global.Codecs) == 0 && len(m.Global.BitDepths) == 0 && len(m.Global.Sources) == 0
}

// DetectPreset returns the preset the stored setup is. chosen is the stored choice
// (SettingPreset); it wins when the setup still matches it, otherwise the first preset that
// matches does. Anything else is PresetCustom.
func DetectPreset(chosen Preset, rs []store.Rule, rk Ranking, prefs config.Preferences) Preset {
	if chosen.Matches(rs, rk, prefs) {
		return chosen
	}
	for _, p := range Presets() {
		if p.Matches(rs, rk, prefs) {
			return p
		}
	}
	return PresetCustom
}

// ApplyPreset returns the rules and ranking that make preset p. When the current setup is a
// preset already (current is not PresetCustom) only the resolutions and the size limit
// change, in place: rules keep their IDs and anything else stays. Otherwise the setup is
// custom and is replaced by the preset (rebuilt is true: the caller deletes every stored
// rule and creates the returned ones, which have ID 0); the language policies of the old
// ranking are kept, its criteria order, other format preferences and per-series overrides
// are not.
func ApplyPreset(p Preset, current Preset, rs []store.Rule, rk Ranking, prefs config.Preferences) (out []store.Rule, nrk Ranking, rebuilt bool) {
	res := p.Resolutions(prefs)
	if current != PresetCustom {
		out = slices.Clone(rs)
		for i := range out {
			if out[i].Name == ruleTooLarge {
				out[i].Conditions = slices.Clone(out[i].Conditions)
				out[i].Conditions[0].Value = p.MaxEpisodeSize()
			}
		}
		nrk = WithMedia(rk)
		nrk.Resolutions = res
		return out, nrk, false
	}
	nrk = DefaultRanking(res)
	if rk.Media != nil {
		g := rk.Media.Global
		nrk.Media.Global = MediaPrefs{Sub: g.Sub, Dual: g.Dual, Dub: g.Dub, Hardsub: g.Hardsub, Cinema: g.Cinema}
	}
	return presetRules(p), nrk, true
}

// Language is the one audio and subtitle choice of the default UI.
type Language string

// Languages.
const (
	// LangSubs prefers the original audio with subtitles (the default).
	LangSubs Language = "subs"
	// LangDual prefers dual or multi audio.
	LangDual Language = "dual"
	// LangDub prefers dub-only releases.
	LangDub Language = "dub"
	// LangCustom is any other combination of policies; it is detected, never applied.
	LangCustom Language = "custom"
)

// Languages lists the choices that can be applied, in display order.
func Languages() []Language { return []Language{LangSubs, LangDual, LangDub} }

// Title is the choice's name in the UI.
func (l Language) Title() string {
	switch l {
	case LangSubs:
		return "Subtitles"
	case LangDual:
		return "Dual audio"
	case LangDub:
		return "Dubbed"
	default:
		// Custom and unknown: Custom below.
	}
	return "Custom"
}

// Summary says in a sentence what the choice does.
func (l Language) Summary() string {
	switch l {
	case LangSubs:
		return "Original audio with subtitles first; dual audio next; dubs last."
	case LangDual:
		return "Dual or multi audio first; subtitles next; dubs last."
	case LangDub:
		return "Dubs first; dual audio next; subtitles last."
	default:
		// Custom and unknown: the custom summary below.
	}
	return "You chose the languages and formats yourself."
}

// Prefs returns the policies of the choice for sub, dual and dub releases. Hardsub is not
// part of the choice.
func (l Language) Prefs() (sub, dual, dub Policy) {
	switch l {
	case LangDual:
		return PolicyAllow, PolicyPrefer, PolicyAvoid
	case LangDub:
		return PolicyAvoid, PolicyAllow, PolicyPrefer
	default:
		// Subs, custom and unknown: the subtitle order below.
	}
	return PolicyPrefer, PolicyAllow, PolicyAvoid
}

// DetectLanguage reads the language choice from the global preferences.
func DetectLanguage(m *MediaConfig) Language {
	var g MediaPrefs
	if m != nil {
		g = m.Global
	}
	g = DefaultMediaPrefs().Merge(g)
	for _, l := range Languages() {
		if s, d, u := l.Prefs(); g.Sub == s && g.Dual == d && g.Dub == u {
			return l
		}
	}
	return LangCustom
}

// ApplyLanguage sets the sub, dual and dub policies of the global preferences, nothing else.
func ApplyLanguage(rk Ranking, l Language) Ranking {
	rk = WithMedia(rk)
	m := *rk.Media
	m.Global.Sub, m.Global.Dual, m.Global.Dub = l.Prefs()
	rk.Media = &m
	return rk
}
