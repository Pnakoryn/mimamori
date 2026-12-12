// SPDX-License-Identifier: GPL-3.0-or-later

package config

// Fixed values of engine settings that are not options (docs/OPTIONS.md, "Fixed values (internal)"). Each
// one is a constant of the engine whose right value does not depend on the user's setup.
// Packages with a tunable of their own keep that package's default instead: planner.Default*,
// recognition.DefaultThreshold (0.8) and library.DefaultMaxRemovedPercent (50).

// MinSeeders is the value the "below min seeders" rule is seeded with.
const MinSeeders = 1

// UpgradeVersionsAfterCutoff says a higher version (v2) of the same group and resolution is a
// fixed release, so it is taken even past the cutoff.
const UpgradeVersionsAfterCutoff = true

// UpgradeMaxPerEpisode is the loop guard against replacing one episode again and again.
const UpgradeMaxPerEpisode = 2

// VideoExtensions are the containers anime releases use; anything else is not an episode.
func VideoExtensions() []string {
	return []string{"mkv", "mp4", "avi", "m4v", "webm", "ts", "m2ts", "wmv", "mov", "ogm", "flv"}
}
