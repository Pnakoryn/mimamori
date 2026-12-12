// SPDX-License-Identifier: GPL-3.0-or-later

package release

import "strings"

// Audio says which audio tracks a release carries, as far as the name tells. The zero
// value means the name says nothing, which for anime almost always means the original
// Japanese audio with subtitles.
type Audio uint8

// Audio kinds.
const (
	AudioUnknown Audio = iota
	// AudioDub is a dub only ("English Dub").
	AudioDub
	// AudioDual has the original and a dubbed track ("Dual Audio").
	AudioDual
	// AudioMulti has several dubbed tracks ("Multi Audio").
	AudioMulti
)

func (a Audio) String() string {
	switch a {
	case AudioDub:
		return "dub"
	case AudioDual:
		return "dual"
	case AudioMulti:
		return "multi"
	default:
		return ""
	}
}

// Subs says how a release carries subtitles. The zero value means the name does not say.
type Subs uint8

// Subtitle kinds.
const (
	SubsUnknown Subs = iota
	// SubsSoft are selectable subtitle tracks ("Eng Sub", "Subbed").
	SubsSoft
	// SubsMulti are several subtitle languages ("Multi-Subs").
	SubsMulti
	// SubsHard are burned into the video ("HardSub").
	SubsHard
)

func (s Subs) String() string {
	switch s {
	case SubsSoft:
		return "sub"
	case SubsMulti:
		return "multi"
	case SubsHard:
		return "hard"
	default:
		return ""
	}
}

// Codec is the video codec. The zero value means the name does not say (or names one this
// package does not rank).
type Codec uint8

// Video codecs.
const (
	CodecUnknown Codec = iota
	CodecAVC
	CodecHEVC
	CodecAV1
)

func (c Codec) String() string {
	switch c {
	case CodecAVC:
		return "avc"
	case CodecHEVC:
		return "hevc"
	case CodecAV1:
		return "av1"
	default:
		return ""
	}
}

// ParseCodec reads a codec as written in a preference or a condition: "hevc", "x265",
// "h.264", "AV1". It returns CodecUnknown for anything else.
func ParseCodec(s string) Codec {
	return codecWord(strings.ToLower(strings.TrimSpace(s)))
}

func codecWord(w string) Codec {
	switch strings.ReplaceAll(w, ".", "") {
	case "hevc", "x265", "h265":
		return CodecHEVC
	case "avc", "x264", "h264":
		return CodecAVC
	case "av1":
		return CodecAV1
	}
	return CodecUnknown
}

// media reads the audio, subtitle, codec and bit-depth tags. It looks at everything but the
// leading release group and works on words, so "[Dual-Audio]", "(Dual Audio)" and
// "Dual.Audio" are the same. Single-word tags that are ordinary words ("sub", "dual") only
// count inside brackets, where release tags live.
func (in *Info) media(name string) {
	rest := strings.TrimSpace(name[:min(len(name), 1024)])
	if strings.HasPrefix(rest, "[") {
		if i := strings.IndexByte(rest, ']'); i > 0 {
			rest = rest[i+1:]
		}
	}
	depth := 0
	var seg []rune
	flush := func(bracketed bool) {
		if len(seg) > 0 {
			in.mediaSegment(strings.ToLower(string(seg)), bracketed)
			seg = seg[:0]
		}
	}
	for _, r := range rest {
		switch {
		case closer(r) != 0:
			flush(depth > 0)
			depth++
		case isCloser(r):
			flush(depth > 0)
			depth = max(depth-1, 0)
		default:
			seg = append(seg, r)
		}
	}
	flush(depth > 0)
}

func (in *Info) mediaSegment(s string, bracketed bool) {
	words := strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	english := false
	for _, w := range words {
		if w == "english" || w == "eng" {
			english = true
		}
	}
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	tech := false // a technical word came earlier in the segment
	for i, w := range words {
		next := at(i + 1)
		prev := ""
		if i > 0 {
			prev = words[i-1]
		}
		wasTech := tech
		tech = tech || techWord(w)
		switch {
		case w == "dual" && (next == "audio" || audioCodecs[next] || wasTech || bracketed && len(words) == 1), w == "dualaudio":
			in.setAudio(AudioDual)
		case w == "multi" && next == "audio", w == "multiaudio":
			in.setAudio(AudioMulti)
		case w == "dub" || w == "dubs" || w == "dubbed" || len(w) > 3 && strings.HasSuffix(w, "dub"):
			in.setAudio(AudioDub)
			if english || strings.HasPrefix(w, "eng") {
				in.DubLanguage = "English"
			}
		case w == "hardsub" || w == "hardsubs" || w == "hardsubbed" || w == "enghardsub",
			w == "hard" && (next == "sub" || next == "subs"):
			in.Subs = SubsHard
		case w == "multisub" || w == "multisubs",
			(w == "multi" || w == "multiple") && (next == "sub" || next == "subs" || next == "subtitle" || next == "subtitles"):
			if in.Subs != SubsHard {
				in.Subs = SubsMulti
			}
		case (bracketed || wasTech || prev == "eng" || prev == "english") && (w == "sub" || w == "subs" || w == "subbed" || w == "softsub" || w == "softsubs" ||
			w == "subtitle" || w == "subtitles" || w == "engsub" || w == "engsubs"):
			if in.Subs == SubsUnknown {
				in.Subs = SubsSoft
			}
		case w == "hi10" || w == "hi10p" || w == "10bit" || w == "10bits":
			in.BitDepth = 10
		case w == "8bit" || w == "8bits":
			in.BitDepth = 8
		case (w == "10" || w == "8") && (next == "bit" || next == "bits"):
			in.BitDepth = 8
			if w == "10" {
				in.BitDepth = 10
			}
		case (w == "h" || w == "x") && (next == "264" || next == "265"):
			in.setCodec(codecWord(w + next))
		default:
			in.setCodec(codecWord(w))
		}
	}
}

func (in *Info) setAudio(a Audio) {
	// A dub tag next to a dual-audio tag ("Dual Audio ... English Dub") describes the
	// second track, not a dub-only release.
	if in.Audio == AudioUnknown || a > in.Audio && in.Audio == AudioDub {
		in.Audio = a
	}
}

func (in *Info) setCodec(c Codec) {
	if c != CodecUnknown && in.Codec == CodecUnknown {
		in.Codec = c
	}
}

// audioCodecs are the audio codec words that follow "Dual" in "Dual EAC3 AAC".
var audioCodecs = map[string]bool{
	"aac": true, "flac": true, "opus": true, "dts": true, "eac3": true, "ac3": true, "e": true,
	"ddp": true, "dd": true, "truehd": true,
}

// techWord reports a word that only occurs in the technical part of a name: a resolution, a
// codec or a source.
func techWord(w string) bool {
	if resolution(w) > 0 || codecWord(w) != CodecUnknown || audioCodecs[w] {
		return true
	}
	switch w {
	case "web", "webrip", "bd", "bdrip", "bluray", "dvd", "hdtv", "bit", "10bit", "8bit", "hi10":
		return true
	}
	return false
}
