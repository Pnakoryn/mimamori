// SPDX-License-Identifier: GPL-3.0-or-later

// Package upgrade decides whether a release should replace the file of an episode on disk
// (docs/DESIGN.md §4.2.13, Sonarr-style quality upgrades with a cutoff, off by default).
//
// A release is an upgrade only when it is strictly better than the file on the quality
// criteria of the configured ranking (rules.Engine.CompareQuality: audio, subtitles, group,
// resolution, codec, bit depth, source, version, in the ranking's order) and the file has
// not reached the cutoff. Seeders, trust, size and prefer rules do not count: they describe
// the torrent, not the file. Because every replacement moves strictly up one fixed order,
// releases that rank the same never replace each other, and with the per-episode cap and
// the downloads archive (a hash is never downloaded twice) an upgrade cannot loop.
package upgrade

import (
	"fmt"
	"path"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/release"
)

// Ranker is the part of *rules.Engine the decision uses.
type Ranker interface {
	CompareQuality(seriesID int64, a, b *release.Info) (int, string)
	GroupRank(seriesID int64, group string) (int, bool)
	Groups(seriesID int64) []string
	ResolutionRank(height int) int
	Resolutions() int
}

// File is the copy of one episode in the library, with what the decision needs to know
// about it.
type File struct {
	SeriesID int64
	Episode  int
	// ID and Path identify the local_files row (Path relative to library_root).
	ID   int64
	Path string
	// Info is the file name parsed as a release name.
	Info release.Info
	// Episodes is how many whole episodes the file holds.
	Episodes int
	// Keep is set when the user keeps this episode's file as it is.
	Keep bool
	// FromBatch is set when the file came with a download of several episodes: replacing
	// one of them would break the batch's seeding.
	FromBatch bool
	// Replaced is how often the episode was upgraded already.
	Replaced int
	// Watched is set when the list progress is at or past the episode.
	Watched bool
}

// Quality describes a parsed release in a few words: "SubsPlease 1080p v2".
func Quality(in *release.Info) string {
	var parts []string
	if in.Group != "" {
		parts = append(parts, in.Group)
	}
	if in.Resolution > 0 {
		parts = append(parts, fmt.Sprintf("%dp", in.Resolution))
	}
	if in.Version > 1 {
		parts = append(parts, fmt.Sprintf("v%d", in.Version))
	}
	if len(parts) == 0 {
		return "unknown quality"
	}
	return strings.Join(parts, " ")
}

// Eligible reports whether the file may be upgraded at all, whatever the release; why says
// why not. A file that reached the cutoff stays eligible for revisions (v2 of the same
// group and resolution) when the settings allow them: cutoff reports that.
func Eligible(s config.Upgrades, rk Ranker, f File) (ok, cutoff bool, why string) {
	switch {
	case !s.Enabled:
		return false, false, "upgrades are off"
	case f.Keep:
		return false, false, "the file is kept as it is (keep)"
	case f.Episodes != 1:
		return false, false, "the file holds several episodes"
	case f.FromBatch:
		return false, false, "the file came with a batch download (replacing it would break the batch's seeding)"
	case f.Info.Resolution == 0 || strings.TrimSpace(f.Info.Group) == "":
		return false, false, "the file's quality is unknown (no group or resolution in its name)"
	case f.Replaced >= config.UpgradeMaxPerEpisode:
		return false, false, fmt.Sprintf("upgraded %d %s already (at most %d per episode)", f.Replaced, times(f.Replaced), config.UpgradeMaxPerEpisode)
	case s.SkipWatched && f.Watched:
		return false, false, "watched already (list progress)"
	}
	if met, what := CutoffMet(s, rk, f); met {
		return config.UpgradeVersionsAfterCutoff, true, "the file meets the cutoff (" + what + ")"
	}
	return true, false, ""
}

// CutoffMet reports whether the file is good enough that no more upgrades are wanted: its
// resolution is at or above the cutoff resolution in the preference order, and its group
// is ranked at or above the cutoff rank (when one is set and a group list exists). what
// describes the cutoff.
func CutoffMet(s config.Upgrades, rk Ranker, f File) (met bool, what string) {
	resOK, groupOK := true, true
	var parts []string
	if rk.Resolutions() > 0 {
		want := 1
		if r := strings.TrimSpace(s.CutoffResolution); r != "" {
			if h, ok := parseResolution(r); ok {
				want = rk.ResolutionRank(h)
			}
			parts = append(parts, r)
		} else {
			parts = append(parts, "the first preferred resolution")
		}
		// A cutoff outside the preference list is never met.
		resOK = want <= rk.Resolutions() && rk.ResolutionRank(f.Info.Resolution) <= want
	}
	if s.CutoffGroupRank > 0 && len(rk.Groups(f.SeriesID)) > 0 {
		r, _ := rk.GroupRank(f.SeriesID, f.Info.Group)
		groupOK = r <= s.CutoffGroupRank
		parts = append(parts, fmt.Sprintf("group rank %d or better", s.CutoffGroupRank))
	}
	if len(parts) == 0 {
		parts = append(parts, "no resolution or group preferences")
	}
	return resOK && groupOK, strings.Join(parts, ", ")
}

// Verdict is the decision on one release for one file.
type Verdict struct {
	Upgrade bool
	// Reason says why, from the release's side: "better than the file: resolution 1080p vs
	// 720p (preference 1 vs 2)" or "not an upgrade: ...".
	Reason string
}

// Decide says whether the release (parsed name cand, torrent title) should replace the file.
// The decision table, first match wins:
//
//	file not eligible (off, keep, several episodes, batch, unknown quality, cap, watched)  no
//	release has the file's name                                                            no
//	release ranks the same as the file, or worse                                           no
//	cutoff met, and the release is not a revision of the file (same group and resolution)  no
//	cutoff met, revision, versions_after_cutoff                                             yes
//	strictly better                                                                         yes
func Decide(s config.Upgrades, rk Ranker, f File, cand *release.Info, title string) Verdict {
	ok, cutoff, why := Eligible(s, rk, f)
	if !ok {
		return Verdict{Reason: "not an upgrade: " + why}
	}
	if sameName(f.Path, title) {
		return Verdict{Reason: "not an upgrade: the release has the file's name"}
	}
	d, how := rk.CompareQuality(f.SeriesID, cand, &f.Info)
	switch {
	case d == 0:
		return Verdict{Reason: fmt.Sprintf("not an upgrade: ranks the same as the file (%s)", Quality(&f.Info))}
	case d > 0:
		return Verdict{Reason: fmt.Sprintf("not an upgrade: %s", how)}
	}
	if cutoff {
		if !revision(&f.Info, cand) {
			return Verdict{Reason: "not an upgrade: " + why + "; only revisions of the same release are taken"}
		}
		return Verdict{Upgrade: true, Reason: fmt.Sprintf("upgrade of %s: revision %s (%s)", f.Path, how, why)}
	}
	return Verdict{Upgrade: true, Reason: fmt.Sprintf("upgrade of %s (%s): %s", f.Path, Quality(&f.Info), how)}
}

// revision reports whether cand is a later version of the file's release: same group and
// resolution, higher version.
func revision(file, cand *release.Info) bool {
	return strings.EqualFold(strings.TrimSpace(file.Group), strings.TrimSpace(cand.Group)) &&
		file.Resolution == cand.Resolution && max(cand.Version, 1) > max(file.Version, 1)
}

// sameName reports whether a torrent title names the file itself: the client would write
// over it.
func sameName(filePath, title string) bool {
	base := path.Base(filePath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	t := strings.TrimSpace(title)
	return strings.EqualFold(t, base) || strings.EqualFold(t, stem)
}

func parseResolution(s string) (int, bool) {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "4k" || l == "uhd" {
		return 2160, true
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSuffix(strings.TrimSuffix(l, "p"), "i"), "%d", &n); err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func times(n int) string {
	if n == 1 {
		return "time"
	}
	return "times"
}
