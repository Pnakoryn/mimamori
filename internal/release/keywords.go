// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"slices"
	"strings"
)

// kw is the class of a technical keyword: anything that describes the encode or the
// release rather than naming the show.
type kw uint8

const (
	kwNone   kw = iota
	kwVideo     // codecs and bit depth
	kwAudio     // audio codecs, channels, dual audio
	kwSource    // BD, WEB-DL, DVD, ...
	kwOther     // streaming services, subtitle and dub tags, containers, release notes
	kwBatch     // Batch, Complete
	kwLang      // language codes ("ENG", "POR-BR")
)

// keywords holds lower-case technical keywords. Words that are also ordinary English or
// title words in some case ("TV", "END", "CR") are in exactKeywords instead.
var keywords = map[string]kw{}

// exactKeywords are matched case-sensitively.
var exactKeywords = map[string]kw{
	"BD": kwSource, "LD": kwSource, "CAM": kwSource, "TS": kwSource, "TC": kwSource,
	"CR": kwOther, "NF": kwOther, "IQ": kwOther, "OV": kwOther, "IVI": kwOther,
	"ADN": kwOther, //nolint:misspell // Animation Digital Network, not "AND"
	"TV":  kwOther, "MA": kwAudio, "DD": kwAudio, "END": kwOther, "SUB": kwOther, "DUB": kwOther,
	"OmU": kwOther, "OmeU": kwOther, "DF": kwOther,
}

// sources maps lower-case source keywords to their Source.
var sources = map[string]Source{
	"bd": SourceBD, "bdrip": SourceBD, "bd-rip": SourceBD, "bdremux": SourceBD, "bd-remux": SourceBD,
	"bdmv": SourceBD, "blu-ray": SourceBD, "bluray": SourceBD, "brrip": SourceBD,
	"web": SourceWeb, "web-dl": SourceWeb, "webdl": SourceWeb, "webrip": SourceWeb, "web-rip": SourceWeb,
	"dvd": SourceDVD, "dvdrip": SourceDVD, "dvd-rip": SourceDVD, "dvd-remux": SourceDVD, "dvdremux": SourceDVD,
	"hdtv": SourceTV, "hdtvrip": SourceTV, "tvrip": SourceTV,
	"ld": SourceLD, "laserdisc": SourceLD,
	"camrip": SourceCinema, "hdcam": SourceCinema, "hdts": SourceCinema,
	"telesync": SourceCinema, "telecine": SourceCinema,
}

func init() {
	add := func(k kw, words string) {
		for _, w := range strings.Fields(words) {
			keywords[w] = k
		}
	}
	add(kwVideo, `x264 x265 x.264 x.265 h264 h265 h.264 h.265 hevc avc av1 xvid divx vp9 mpeg2
		10bit 10-bit 10bits 8bit 8-bit 8bits hi10 hi10p hi444pp hdr hdr10 dovi`)
	add(kwAudio, `aac aac2.0 aac5.1 ac3 ac-3 eac3 e-ac3 e-ac-3 eac-3 ddp ddp2.0 ddp5.1 dd2.0 dd5.1
		flac flac2.0 opus dts dts-hd truehd lpcm pcm mp3 atmos 2.0 5.1 dual dual-audio multi-audio audio`)
	add(kwOther, `amzn dsnp bili bilibili b-global iqiyi hidive funi funi-dl as-dl sentai bstation ytb
		wetv cthp netflix crunchyroll abema
		sub subs subbed softsub softsubs hardsub hardsubs enghardsub multisub multisubs multi-sub
		multi-subs multiple subtitle subtitles dub dubs dubbed eng eng-sub eng-subs english japanese
		vostfr m-sub d-sub multi soft weekly repack proper uncensored remastered unofficial remux
		reseed modified mkv mp4 avi`)
	add(kwBatch, `batch complete`)
	for w := range sources {
		keywords[w] = kwSource
	}
	for _, w := range strings.Fields(`ENG JPN JAP POR POR-BR SPA SPA-LA FRE GER ITA RUS ARA CHI KOR
		VIE THA IND POL DUT NOB FIN TUR SWE GRE HEB RUM DAN UKR HUN CES HRV MAY FIL HIN CHS CHT`) {
		exactKeywords[w] = kwLang
	}
}

// keyword classifies a word against the keyword tables. Compound words are tried part by
// part: "WETV.WEB-DL" and "HEVC-x265" are keywords when every part is one.
func keyword(w string) kw {
	c := core(w)
	if c == "" {
		return kwNone
	}
	if k, ok := exactKeywords[c]; ok {
		return k
	}
	l := strings.ToLower(c)
	if k, ok := keywords[l]; ok {
		return k
	}
	if resolution(l) > 0 {
		return kwVideo
	}
	if hyphenCinemaTag(l) != "" {
		return kwSource
	}
	if strings.ContainsAny(l, ".-_") {
		return compoundKeyword(l)
	}
	return kwNone
}

// compoundKeyword classifies "wetv.web-dl", "hevc-x265", "bd_1080p": every part split at
// "." or "_" must be a keyword, either whole or as "-"-joined keywords.
func compoundKeyword(l string) kw {
	first := kwNone
	for _, part := range strings.FieldsFunc(l, func(r rune) bool { return r == '.' || r == '_' }) {
		k, ok := keywords[part]
		if !ok && resolution(part) > 0 {
			k, ok = kwVideo, true
		}
		if !ok {
			for _, sub := range strings.Split(part, "-") {
				sk, sok := keywords[sub]
				if !sok && resolution(sub) > 0 {
					sk, sok = kwVideo, true
				}
				if !sok {
					return kwNone
				}
				if k == kwNone {
					k = sk
				}
			}
		}
		if first == kwNone {
			first = k
		}
	}
	return first
}

// cinemaExact are the short cinema-recording tags that are also ordinary words or file
// extensions ("Cam", ".ts"), so only the upper-case spelling counts.
var cinemaExact = []string{"CAM", "TS", "TC"}

// cinemaShort are the same tags in lower case, for the hyphenated spellings.
var cinemaShort = []string{"cam", "ts", "tc"}

// cinemaLong are the unambiguous cinema-recording tags, matched case-insensitively.
var cinemaLong = []string{"camrip", "hdcam", "hdts", "telesync", "telecine"}

// cinemaTag returns the upper-case cinema-recording tag a word is ("HDTS"), or "". A
// compound ("HDTS.x264") is tried part by part.
func cinemaTag(w string) string {
	c := core(w)
	if slices.Contains(cinemaExact, c) {
		return c
	}
	for _, part := range strings.FieldsFunc(strings.ToLower(c), func(r rune) bool { return r == '.' || r == '_' || r == '-' }) {
		if slices.Contains(cinemaLong, part) {
			return strings.ToUpper(part)
		}
	}
	return hyphenCinemaTag(strings.ToLower(c))
}

// hyphenCinemaTag recognises the hyphenated spellings "cam-rip", "hd-ts" and "hd-cam", and a
// short tag joined to a resolution ("ts-1080p"), in any case. l is lower-case.
func hyphenCinemaTag(l string) string {
	a, b, ok := strings.Cut(l, "-")
	if !ok {
		return ""
	}
	switch {
	case a == "cam" && b == "rip", a == "hd" && (b == "ts" || b == "cam"):
		return strings.ToUpper(a + b)
	case resolution(b) > 0 && slices.Contains(cinemaShort, a):
		return strings.ToUpper(a)
	}
	return ""
}

// sourceOf returns the source a keyword names, looking inside compounds ("CR-1080p" has
// none, "WETV.WEB-DL" is web, "DVD-480p" is dvd).
func sourceOf(w string) Source {
	if cinemaTag(w) != "" {
		return SourceCinema
	}
	c := core(w)
	if c == "BD" || strings.HasPrefix(c, "BD") && resolution(strings.ToLower(c[2:])) > 0 {
		return SourceBD
	}
	if c == "LD" {
		return SourceLD
	}
	l := strings.ToLower(c)
	if s, ok := sources[l]; ok && l != "ld" {
		return s
	}
	for _, part := range strings.FieldsFunc(l, func(r rune) bool { return r == '.' || r == '_' || r == ' ' }) {
		if s, ok := sources[part]; ok && part != "ld" {
			return s
		}
		if i := strings.IndexByte(part, '-'); i > 0 {
			if s, ok := sources[part[:i]]; ok && part[:i] != "ld" && part[:i] != "bd" {
				return s
			}
		}
	}
	return SourceUnknown
}

// resolution returns the frame height a lower-case word names: "1080p", "480i",
// "1920x1080", "4k", or a prefixed/suffixed form ("bd1080p", "dvd-480p", "1080p-flac").
func resolution(l string) int {
	if l == "4k" || l == "uhd" {
		return 2160
	}
	if strings.ContainsAny(l, "-_") {
		for _, part := range strings.FieldsFunc(l, func(r rune) bool { return r == '-' || r == '_' }) {
			if h := resolution(part); h > 0 {
				return h
			}
		}
		return 0
	}
	l = strings.TrimPrefix(l, "bd")
	n := leadingDigits(l)
	if n < 3 || n > 4 {
		return 0
	}
	switch rest := l[n:]; {
	case rest == "p" || rest == "i":
		return atoi(l[:n])
	case len(rest) > 1 && rest[0] == 'x':
		m := leadingDigits(rest[1:])
		if m >= 3 && m <= 4 && m == len(rest)-1 {
			return atoi(rest[1:])
		}
	}
	return 0
}

// isBracketResolution reports a bare height in its own bracket ("[1080]").
func isBracketResolution(s string) int {
	switch s {
	case "360", "480", "540", "576", "720", "1080", "1440", "2160":
		return atoi(s)
	}
	return 0
}

// typeKeyword classifies the words that name a release type.
func typeKeyword(w string) (Type, bool) {
	c := core(w)
	switch c {
	case "SP", "SPs":
		return TypeSpecial, true
	}
	switch strings.ToLower(c) {
	case "ova", "oad", "oav", "ovas", "oads":
		return TypeOVA, true
	case "ona":
		return TypeONA, true
	case "movie":
		return TypeMovie, true
	case "special", "specials", "recap":
		return TypeSpecial, true
	}
	return TypeTV, false
}

// dubPrefixes are leading dub-language tags that come before the title ("台配 - 我独自升级").
var dubPrefixes = map[string]bool{"台配": true, "国配": true, "國配": true, "粤配": true, "日配": true}
