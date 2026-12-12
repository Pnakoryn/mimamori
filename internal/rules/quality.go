// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import "github.com/Pnakoryn/mimamori/internal/release"

// qualityCriteria are the ranking criteria that describe a file rather than a torrent: what
// a quality upgrade (docs/DESIGN.md §4.2.13) may improve. Prefer rules, trusted, seeders and
// size say nothing about the file once it is on disk, or change from day to day.
var qualityCriteria = map[Criterion]bool{
	CritAudio: true, CritSubtitles: true, CritGroup: true, CritResolution: true,
	CritCodec: true, CritBitDepth: true, CritSource: true, CritVersion: true,
}

// CompareQuality orders two parsed releases of a series by the quality criteria of the
// configured ranking, in its order: negative when a is better than b, 0 when they rank the
// same on every one of them. why says what decided, from a's side ("resolution 1080p vs
// 720p (preference 1 vs 2)"); it is empty for 0. A strict, fixed order: an upgrade chain
// along it cannot come back to where it started.
func (e *Engine) CompareQuality(seriesID int64, a, b *release.Info) (d int, why string) {
	ka, kb := e.qualityKey(seriesID, a), e.qualityKey(seriesID, b)
	for _, c := range e.ranking {
		if !qualityCriteria[c] {
			continue
		}
		var d int
		switch c {
		case CritAudio:
			d = cmpInt(ka.media.audio, kb.media.audio)
		case CritSubtitles:
			d = cmpInt(ka.media.subs, kb.media.subs)
		case CritCodec:
			d = cmpInt(ka.media.codec, kb.media.codec)
		case CritBitDepth:
			d = cmpInt(ka.media.depth, kb.media.depth)
		case CritSource:
			d = cmpInt(ka.media.source, kb.media.source)
		case CritGroup:
			d = cmpInt(ka.groupRk, kb.groupRk)
		case CritResolution:
			d = cmpInt(ka.resRk, kb.resRk)
		case CritVersion:
			d = cmpInt(kb.version, ka.version)
		default:
			// Other criteria do not describe quality: d stays 0.
		}
		if d != 0 {
			return d, e.explainBy(c, &ka, &kb)
		}
	}
	return 0, ""
}

func (e *Engine) qualityKey(seriesID int64, in *release.Info) rankKey {
	k := rankKey{group: in.Group, res: in.Resolution, version: max(in.Version, 1)}
	k.media = e.media.For(seriesID).classify(in)
	k.groupRk, k.groupOwn = e.groups.rank(seriesID, in.Group)
	k.resRk = e.ResolutionRank(in.Resolution)
	return k
}

// ResolutionRank is the place of a frame height in the preferred resolutions (1 = best);
// unlisted heights share the place after the last.
func (e *Engine) ResolutionRank(height int) int {
	if r, ok := e.resRank[height]; ok {
		return r
	}
	return len(e.resRank) + 1
}

// Resolutions is how many preferred resolutions the ranking lists.
func (e *Engine) Resolutions() int { return len(e.resRank) }
