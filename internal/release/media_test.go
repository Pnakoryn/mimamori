// SPDX-License-Identifier: GPL-3.0-or-later

package release

import "testing"

// Names outside the golden corpus: the tags are read from the technical part only.
func TestParseMedia(t *testing.T) {
	tests := []struct {
		name  string
		audio Audio
		subs  Subs
		codec Codec
		depth int
	}{
		{"[Yameii] Saga of Tanya the Evil - S02E01 v2 [English Dub] [CR WEB-DL 1080p H264 AAC] [A1B2C3D4]", AudioDub, SubsUnknown, CodecAVC, 0},
		{"[AnoZu] Saga of Tanya the Evil - S02E01 [1080p x265 10bit] [Dual-Audio]", AudioDual, SubsUnknown, CodecHEVC, 10},
		{"[SubsPlease] Saga of Tanya the Evil S2 - 01 (1080p) [ABCD1234].mkv", AudioUnknown, SubsUnknown, CodecUnknown, 0},
		{"[Erai-raws] Show - 01 [1080p CR WEB-DL AVC AAC][MultiSub]", AudioUnknown, SubsMulti, CodecAVC, 0},
		{"[Group] Show - 01 [1080p][HEVC][EngHardSub]", AudioUnknown, SubsHard, CodecHEVC, 0},
		{"[Group] Show - 01 (BD 1080p Hi10 FLAC) [Eng Sub]", AudioUnknown, SubsSoft, CodecUnknown, 10},
		{"Show.S01E01.1080p.WEB-DL.DUAL.AAC2.0.H.264-VARYG", AudioDual, SubsUnknown, CodecAVC, 0},
		{"Show S01E01 1080p AV1 8-bit MULTi Multi-Audio (Multi-Subs)", AudioMulti, SubsMulti, CodecAV1, 8},
		{"[Group] Dubbed Dreams - 01 (1080p)", AudioDub, SubsUnknown, CodecUnknown, 0}, // a known false positive: title words are not told apart
		{"[Group] Dual Survival - 01 [1080p]", AudioUnknown, SubsUnknown, CodecUnknown, 0},
		{"[SubsPlease Dub] Show - 01 (1080p)", AudioUnknown, SubsUnknown, CodecUnknown, 0}, // the group name is not a tag
	}
	for _, tt := range tests {
		in := Parse(tt.name)
		if in.Audio != tt.audio || in.Subs != tt.subs || in.Codec != tt.codec || in.BitDepth != tt.depth {
			t.Errorf("%s:\n got audio=%q subs=%q codec=%q depth=%d\nwant audio=%q subs=%q codec=%q depth=%d", tt.name,
				in.Audio, in.Subs, in.Codec, in.BitDepth, tt.audio, tt.subs, tt.codec, tt.depth)
		}
	}
	if in := Parse("[Yameii] Show - 01 [English Dub] [1080p]"); in.DubLanguage != "English" {
		t.Errorf("dub language = %q", in.DubLanguage)
	}
	if got := ParseCodec("H.265"); got != CodecHEVC || ParseCodec("x264") != CodecAVC || ParseCodec("divx") != CodecUnknown {
		t.Errorf("ParseCodec: %v", got)
	}
}
