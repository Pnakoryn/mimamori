// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"strings"
	"unicode/utf8"
)

// maxNameLen caps the input. Real names stay well under 300 bytes; the cap keeps the
// look-ahead in the title rules cheap on hostile input.
const maxNameLen = 1024

// Parse reads a release name. It never fails: whatever it cannot find stays empty.
//
// The pipeline:
//  1. Clean up: unify spaces, strip a file extension, turn "."/"_" word separators into spaces.
//  2. Tokenize into bracketed groups, words and stand-alone separators.
//  3. Take the group: the leading "[...]", else a scene "-GROUP" suffix or a trailing "[GROUP]".
//  4. Split the rest into sections at "|" and the first section into segments at "/".
//     The first section holds the release; later ones are aliases. A segment written in
//     CJK script is passed over for the title when a Latin-script one follows.
//  5. The title is the run of words up to the first marker, keyword, bracket or separator
//     that does not continue it ("Title - Subtitle - 02" keeps "- Subtitle").
//  6. The words and brackets after the title are scanned in order. The first episode
//     marker wins: SxxEyy, Episode N, EPnn, 第N话, "- 12", a bracketed range, a range
//     after a season marker. Season, part, version, year and type come from the same scan.
//  7. Only when nothing marked an episode does a number at the end of the title count,
//     and then only if what follows it looks like release tags ("Bleach TYBW 41 (Web
//     1080p)"), so "Steins;Gate 0", "Mob Psycho 100 S2" and "Elf 17 (1987)" keep it.
//  8. Derived fields: type from S00 and ".5" episodes, batch from ranges, keywords and packs.
//
// Names longer than 1 KiB are cut to that length first.
func Parse(name string) Info {
	var p parser
	p.run(name)
	p.info.media(name)
	return p.info
}

var extensions = map[string]bool{
	"mkv": true, "mp4": true, "avi": true, "m4v": true, "webm": true, "wmv": true,
	"flv": true, "mov": true, "ogm": true, "m2ts": true, "rmvb": true, "ts": true,
}

type parser struct {
	info Info

	title       []string // words of the primary title
	follower    token    // the token right after the primary title run
	hasFollower bool
	alts        []string

	seasonSet  bool
	noSeason   bool // inside a bracket that lists several seasons
	typeRank   int
	s00        bool // an S00 marker: a special
	plus       bool // a free-text "+" was seen: what follows is an add-on ("+ OVA", "+ SPs 01-06")
	tail       bool // a technical bracket closed the release part: later free text is an alias
	techSeen   bool // a technical word was seen in free text: later bare numbers are not episodes
	inBracket  bool
	inPrimary  bool // parsing the first section, where a year in the title run counts
	batchWord  bool
	altMovie   bool
	strongLate bool // a later "|" section has an SxxEyy marker
}

func (p *parser) run(name string) {
	if len(name) > maxNameLen {
		n := maxNameLen
		for n > 0 && !utf8.RuneStart(name[n]) {
			n--
		}
		name = name[:n]
	}
	s := cleanSpace(name)
	if i := strings.LastIndexByte(s, '.'); i > 0 && len(s)-i <= 5 {
		if ext := strings.ToLower(s[i+1:]); extensions[ext] {
			p.info.Extension = ext
			s = strings.TrimSpace(s[:i])
		}
	}
	s = normalizeSeparators(s)
	toks := tokenize(s)
	toks = p.takeGroup(toks)
	p.scanBatchWords(toks)
	toks = p.skipLeading(toks)

	sections := splitSep(toks, "|")
	if len(sections) > 0 {
		p.inPrimary = true
		p.primary(sections[0])
		p.inPrimary = false
	}
	for _, sec := range sections[1:] {
		for _, t := range sec {
			if t.kind == tWord {
				if _, _, _, ok := parseSE(core(t.text)); ok {
					p.strongLate = true
				}
			}
		}
	}
	p.trailingNumber()
	for _, sec := range sections[1:] {
		p.secondary(sec)
	}
	p.finish()
}

// takeGroup removes and records the release group.
func (p *parser) takeGroup(toks []token) []token {
	if len(toks) == 0 {
		return toks
	}
	if t := toks[0]; t.kind == tBracket && (t.open == '[' || t.open == '【') {
		c := classifyBracket(t.text)
		if c != bChecksum && c != bResolution {
			p.info.Group = t.text
			return toks[1:]
		}
	}
	// Scene style: the last word of the first section, followed only by brackets,
	// ends in "-GROUP" after a codec ("H.264-VARYG", "x265-iAHD") or is "-GROUP" itself.
	end := len(toks)
	for i, t := range toks {
		if t.isSep("|") {
			end = i
			break
		}
	}
	for i := end - 1; i >= 0; i-- {
		t := toks[i]
		if t.kind == tBracket {
			continue
		}
		if t.kind != tWord {
			break
		}
		dash := strings.LastIndexByte(t.text, '-')
		if dash < 0 || dash == len(t.text)-1 {
			break
		}
		prefix, group := t.text[:dash], t.text[dash+1:]
		if !isGroupName(group) || (prefix != "" && !isCodec(prefix)) {
			break
		}
		p.info.Group = group
		if prefix == "" {
			return append(toks[:i:i], toks[i+1:]...)
		}
		toks[i].text = prefix
		return toks
	}
	// A single-word group in a trailing bracket: "... Dual Kira [SEV]".
	if t := toks[len(toks)-1]; t.kind == tBracket && t.open == '[' && isGroupName(t.text) &&
		keyword(t.text) == kwNone && classifyBracket(t.text) == bText {
		p.info.Group = t.text
		return toks[:len(toks)-1]
	}
	return toks
}

func isGroupName(s string) bool {
	if s == "" || len(s) > 32 || !isAlnum(s[0]) || isDigit(s[0]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !isAlnum(c) && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isCodec(s string) bool {
	if s == "264" || s == "265" {
		return true
	}
	k := keyword(s)
	return k == kwVideo || k == kwAudio
}

// scanBatchWords looks for batch keywords anywhere outside the group.
func (p *parser) scanBatchWords(toks []token) {
	walk := func(s string) {
		if strings.Contains(s, "全集") {
			p.batchWord = true
		}
		for _, w := range strings.FieldsFunc(s, func(r rune) bool {
			return r > 'z' || !isAlnum(byte(r)) || isDigit(byte(r)) //nolint:gosec // G115: r > 'z' is excluded first, so r fits a byte
		}) {
			switch strings.ToLower(w) {
			case "batch", "complete", "collection", "pack":
				p.batchWord = true
				return
			}
		}
	}
	for _, t := range toks {
		walk(t.text)
	}
}

// skipLeading drops separators and tag brackets in front of the title, recording what
// they say ("[Shridhuu][1080p] Title", "(2020) Title", "(OVA) Title", "- Title").
func (p *parser) skipLeading(toks []token) []token {
	for len(toks) > 0 {
		t := toks[0]
		if t.isDash() {
			toks = toks[1:]
			continue
		}
		if t.kind == tWord && isDecoration(t.text) {
			toks = toks[1:] // "【喵萌奶茶屋】★01月新番★[Title]"
			continue
		}
		if t.kind != tBracket {
			break
		}
		c := classifyBracket(t.text)
		switch c {
		case bEmpty, bChecksum, bYear, bVersion, bType, bTech, bLang, bResolution:
			p.bracket(t, c, true, true)
			toks = toks[1:]
			continue
		default:
			// Other brackets end the leading run.
		}
		break
	}
	if len(toks) == 0 || toks[0].kind != tBracket {
		return toks
	}
	// The title itself is bracketed. Followed by free text, the brackets belong to the
	// title ("[Oshi no Ko] 3rd Season"); otherwise everything is bracketed and the
	// content is the title ("[DBD-Raws][彗星路西法/Comet Lucifer][01-12TV]").
	t := toks[0]
	if len(toks) > 1 && toks[1].kind == tWord {
		toks[0] = token{kind: tWord, text: string(t.open) + t.text + string(closer(t.open))}
		return toks
	}
	inner := tokenize(strings.ReplaceAll(t.text, "/", " / "))
	return append(inner, toks[1:]...)
}

// isDecoration reports a leading "★...★" banner used by Chinese groups.
func isDecoration(w string) bool {
	return strings.HasPrefix(w, "★") && strings.HasSuffix(w, "★") && len(w) > len("★★")
}

func splitSep(toks []token, sep string) [][]token {
	var out [][]token
	start := 0
	for i, t := range toks {
		if t.isSep(sep) {
			out = append(out, toks[start:i])
			start = i + 1
		}
	}
	return append(out, toks[start:])
}

func wordsText(toks []token) string {
	var b strings.Builder
	for _, t := range toks {
		if t.kind == tWord {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(t.text)
		}
	}
	return b.String()
}

// primary parses the first "|" section: the title and everything about the release.
func (p *parser) primary(sec []token) {
	segs := splitSep(sec, "/")
	pick := 0
	if hasCJK(wordsText(segs[0])) {
		for i := 1; i < len(segs); i++ {
			if s := wordsText(segs[i]); hasLatin(s) && !hasCJK(s) {
				pick = i
				break
			}
		}
	}
	for i, seg := range segs {
		if i < pick {
			p.addAlt(strings.Join(p.titleWords(seg), " "))
			continue
		}
		title, rest := p.titleRun(seg)
		if i == pick {
			p.title = title
			if len(rest) > 0 {
				p.follower, p.hasFollower = rest[0], true
			}
		} else {
			p.addAlt(strings.Join(title, " "))
		}
		p.scan(rest, true)
	}
}

// titleWords is the title run of a token list, ignoring what follows it.
func (p *parser) titleWords(toks []token) []string {
	title, _ := p.titleRun(toks)
	return title
}

// titleRun takes the title from the front of seg and returns the remaining tokens.
func (p *parser) titleRun(seg []token) (title []string, rest []token) {
	for i := 0; i < len(seg); i++ {
		t := seg[i]
		switch t.kind {
		case tBracket:
			// SubsPlease and others treat "(The Final Season)" as part of the title.
			if len(title) > 0 && t.open == '(' && containsFold(t.text, "final season") {
				title = append(title, "("+t.text+")")
				continue
			}
			return title, seg[i:]
		case tSep:
			if !t.isDash() && !t.isTilde() {
				return title, seg[i:]
			}
			if len(title) == 0 {
				continue
			}
			if len(title) == 1 && dubPrefixes[title[0]] {
				title = title[:0]
				continue
			}
			if i+1 < len(seg) && seg[i+1].kind == tWord && p.continuesTitle(seg, i+1) {
				title = append(title, t.text)
				continue
			}
			return title, seg[i:]
		case tWord:
			if p.stopsTitle(seg, i, len(title)) {
				return title, seg[i:]
			}
			title = append(title, t.text)
		}
	}
	return title, nil
}

// continuesTitle reports whether the word after a " - " or " ~ " is more title. A number
// is the episode, unless it reads as the start of a subtitle: no leading zero and followed
// by a title word ("Fairy Tail - 100 Years Quest - 25").
func (p *parser) continuesTitle(seg []token, j int) bool {
	if c := core(seg[j].text); isNumberish(c) {
		if c[0] == '0' || !isAllDigits(c) || j+1 >= len(seg) || seg[j+1].kind != tWord {
			return false
		}
		return !isNumberish(core(seg[j+1].text)) && !p.stopsTitle(seg, j+1, 2)
	}
	return !p.stopsTitle(seg, j, 1)
}

func isAllDigits(s string) bool { return s != "" && leadingDigits(s) == len(s) }

func isNumberish(c string) bool {
	_, _, ok := parseEpisodes(c, false)
	return ok
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), sub)
}

// nextWord returns the core of the word after i, if the next token is a word.
func nextWord(toks []token, i int) (raw, c string, ok bool) {
	if i+1 < len(toks) && toks[i+1].kind == tWord {
		return toks[i+1].text, core(toks[i+1].text), true
	}
	return "", "", false
}

// endsRun reports whether position i ends a phrase: end of tokens, a bracket or a separator.
func endsRun(toks []token, i int) bool {
	return i >= len(toks) || toks[i].kind != tWord
}

// partValue reads the number after "Part", "pt." or "Cour". Part numbers of 5 and up name
// the series ("Lupin the Third Part 6", "JoJo ... Part 7: ..."), as does "Part N:".
func partValue(word, raw string, next string) (int, bool) {
	if strings.HasSuffix(raw, ":") {
		return 0, false
	}
	n, ok := parseRoman(next)
	if !ok {
		d := leadingDigits(next)
		if d == 0 || d > 2 || d != len(next) {
			return 0, false
		}
		n = atoi(next)
	}
	if strings.EqualFold(word, "part") && n >= 5 {
		return 0, false
	}
	return n, n > 0
}

func isPartWord(c string) bool {
	return strings.EqualFold(c, "part") || strings.EqualFold(c, "pt") || strings.EqualFold(c, "cour")
}

// seasonNumber reads the number after "Season": "2", "01v3", "4:", "1-2" (first), "S1", "II".
func seasonNumber(c string) (n, ver int, ok bool) {
	if s, v, _, ok := parseSeasonToken(c); ok {
		return s, v, true
	}
	if n, ok := parseRoman(c); ok && c == strings.ToUpper(c) {
		return n, 0, true
	}
	d := leadingDigits(c)
	if d == 0 || d > 2 {
		return 0, 0, false
	}
	n = atoi(c[:d])
	rest := c[d:]
	ver, rest = scanVersion(rest)
	if rest == "" {
		return n, ver, true
	}
	if r, ok := skipRangeSep(rest); ok && ver == 0 && leadingDigits(r) == len(r) && r != "" {
		return n, 0, true
	}
	return 0, 0, false
}

// stopsTitle reports whether the word at i ends the title: a marker, a technical keyword,
// a release type, or a year followed by tags.
func (p *parser) stopsTitle(seg []token, i, n int) bool {
	w := seg[i].text
	c := core(w)
	if c == "" {
		return false
	}
	if isMarker(seg, i) {
		return true
	}
	_, next, hasNext := nextWord(seg, i)
	if typ, ok := typeKeyword(c); ok {
		prevDash := i > 0 && seg[i-1].isDash()
		switch {
		case typ == TypeOVA || typ == TypeONA:
			return true
		case strings.EqualFold(c, "special"):
			return prevDash || endsRun(seg, i+1) || (hasNext && isNumberish(next))
		case strings.EqualFold(c, "recap"):
			return prevDash || endsRun(seg, i+1) || (hasNext && strings.EqualFold(next, "part"))
		case typ == TypeMovie:
			if prevDash {
				return true
			}
			if hasNext && isNumberish(next) && yearOf(next) == 0 {
				raw := seg[i+1].text
				return !strings.HasSuffix(raw, ":") && (endsRun(seg, i+2) || p.stopsTitle(seg, i+2, n+2))
			}
			return false
		default: // Specials, SP, SPs
			return true
		}
	}
	if k := keyword(w); k != kwNone {
		return true
	}
	if n > 0 && yearOf(c) > 0 && (endsRun(seg, i+1) || p.stopsTitle(seg, i+1, n+1)) {
		if p.inPrimary {
			p.setYear(yearOf(c))
		}
		return true
	}
	return false
}

// isMarker reports season, episode, part, volume and version markers at i.
func isMarker(toks []token, i int) bool {
	c := core(toks[i].text)
	if _, _, _, ok := parseSE(c); ok {
		return true
	}
	if _, _, _, ok := parseSeasonToken(c); ok {
		return true
	}
	if _, _, ok := parsePrefixedEpisode(c); ok {
		return true
	}
	if _, _, ok := parseCJKMarker(c); ok {
		return true
	}
	if v, rest := scanVersion(c); v > 0 && rest == "" {
		return true
	}
	raw, next, hasNext := nextWord(toks, i)
	if !hasNext {
		return false
	}
	switch strings.ToLower(c) {
	case "season":
		_, _, ok := seasonNumber(next)
		return ok
	case "episode", "ep", "volume", "vol":
		return isNumberish(next)
	}
	if isPartWord(c) {
		_, ok := partValue(c, raw, next)
		return ok
	}
	if _, ok := parseOrdinal(c); ok && strings.EqualFold(next, "season") {
		return true
	}
	return false
}

// scan reads markers, tags and numbers from the tokens after a title. primary is false
// for alias sections, where only release-wide facts (resolution, checksum, ...) count.
func (p *parser) scan(toks []token, primary bool) {
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch t.kind {
		case tBracket:
			p.bracket(t, classifyBracket(t.text), primary, false)
		case tSep:
			if t.isSep("+") && primary {
				p.plus = true
			}
			if t.isDash() && primary && !p.plus && p.info.Episodes == nil {
				if j, ok := p.episodeAt(toks, i+1); ok {
					i = j
				} else if p.info.EpisodeTitle == "" && !p.tail && !p.inBracket {
					// The words are still scanned below; only their text is kept here.
					p.info.EpisodeTitle = strings.Join(p.titleWords(toks[i:]), " ")
				}
			}
		case tWord:
			i = p.word(toks, i, primary)
		}
	}
}

// episodeAt reads "12", "12v2", "01-12" or "01 ~ 13" starting at token i.
func (p *parser) episodeAt(toks []token, i int) (last int, ok bool) {
	if i >= len(toks) || toks[i].kind != tWord {
		return i, false
	}
	e, ver, ok := parseEpisodes(core(toks[i].text), false)
	if !ok {
		return i, false
	}
	if i+2 < len(toks) && (toks[i+1].isTilde() || toks[i+1].isDash()) && toks[i+2].kind == tWord && e.Single() {
		if e2, v2, ok := parseEpisodes(core(toks[i+2].text), false); ok && e2.Single() && e2.First > e.First &&
			(toks[i+1].isTilde() || i > 0 && strings.EqualFold(core(toks[i-1].text), "episode")) {
			e.Last, ver, i = e2.First, v2, i+2
		}
	}
	p.setEpisodes(e)
	p.setVersion(ver)
	return i, true
}

// word handles the word at i and returns the index of the last token it consumed.
func (p *parser) word(toks []token, i int, primary bool) int {
	w := toks[i].text
	c := core(w)
	if v, rest := scanVersion(c); v > 0 && rest == "" {
		p.setVersion(v)
		return i
	}
	if k := keyword(w); k != kwNone {
		p.tech(w, k)
		if !p.inBracket && (k == kwVideo || k == kwAudio || k == kwSource) {
			p.techSeen = true
		}
		return i
	}
	if !primary || p.plus {
		return i
	}
	if p.tail && !p.inBracket {
		// After the release tags: an alias ("[Batch] Kage no Jitsuryokusha ni Naritakute!")
		// or a repeated episode marker ("{Corrected Names} Episode 02").
		if p.info.Episodes == nil && isMarker(toks, i) {
			return p.marker(toks, i)
		}
		title, rest := p.titleRun(toks[i:])
		if len(title) == 0 {
			return i
		}
		p.addAlt(strings.Join(title, " "))
		return len(toks) - len(rest) - 1
	}
	if isMarker(toks, i) {
		return p.marker(toks, i)
	}
	_, next, hasNext := nextWord(toks, i)
	if typ, ok := typeKeyword(c); ok {
		if !p.noSeason { // "(S1, S2, S2 OVA, S3)" lists a collection's contents
			p.setType(typ)
		}
		if hasNext && isNumberish(next) && yearOf(next) == 0 && p.info.Episodes == nil {
			p.episodeAt(toks, i+1)
			return i + 1
		}
		return i
	}
	if c == "第" && i+2 < len(toks) && toks[i+2].kind == tWord {
		if n, ok := parseCJKNumber(next); ok {
			switch core(toks[i+2].text) {
			case "话", "話", "集":
				p.setEpisodes(Episodes{float64(n), float64(n)})
				return i + 2
			}
		}
	}
	// A bare number after the title and before the tags: "Fate Zero S2 14-25",
	// "Occultic;Nine ~ Batch 01-12", "Sonic X (JPN) 01-78".
	if p.info.Episodes == nil && !p.techSeen && !p.inBracket {
		if y := yearOf(c); y > 0 {
			p.setYear(y)
			return i
		}
		if e, _, ok := parseEpisodes(c, false); ok && e.First == float64(int(e.First)) {
			j, _ := p.episodeAt(toks, i)
			return j
		}
	}
	return i
}

// marker handles a season, episode, part or volume marker at i (isMarker is true).
func (p *parser) marker(toks []token, i int) int {
	c := core(toks[i].text)
	tail := p.tail && !p.inBracket
	if season, e, ver, ok := parseSE(c); ok {
		if !tail {
			p.setSeason(season)
		}
		p.setEpisodes(e)
		p.setVersion(ver)
		return i
	}
	if tail {
		// Only episode markers count after the tags.
		_, next, _ := nextWord(toks, i)
		if e, ver, ok := parsePrefixedEpisode(c); ok {
			p.setEpisodes(e)
			p.setVersion(ver)
		} else if strings.EqualFold(c, "episode") {
			if e, _, ok := parseEpisodes(next, false); ok {
				p.setEpisodes(e)
				return i + 1
			}
		}
		return i
	}
	if s, ver, isRange, ok := parseSeasonToken(c); ok {
		if !isRange || !p.inBracket {
			p.setSeason(s)
		}
		p.setVersion(ver)
		// Scene "S04.P2" puts the part right after the season.
		if _, n, ok := nextWord(toks, i); ok && len(n) == 2 && (n[0] == 'P' || n[0] == 'p') && isDigit(n[1]) {
			p.setPart(int(n[1] - '0'))
			return i + 1
		}
		return i
	}
	if e, ver, ok := parsePrefixedEpisode(c); ok {
		p.setEpisodes(e)
		p.setVersion(ver)
		return i
	}
	if n, isSeason, ok := parseCJKMarker(c); ok {
		if isSeason {
			p.setSeason(n)
		} else {
			p.setEpisodes(Episodes{float64(n), float64(n)})
		}
		return i
	}
	if v, rest := scanVersion(c); v > 0 && rest == "" {
		p.setVersion(v)
		return i
	}
	raw, next, _ := nextWord(toks, i)
	switch strings.ToLower(c) {
	case "season":
		n, ver, _ := seasonNumber(next)
		p.setSeason(n)
		p.setVersion(ver)
		return i + 1
	case "episode", "ep":
		if p.info.Episodes == nil {
			j, _ := p.episodeAt(toks, i+1)
			return j
		}
		return i + 1
	case "volume", "vol":
		return i + 1
	}
	if isPartWord(c) {
		n, _ := partValue(c, raw, next)
		p.setPart(n)
		return i + 1
	}
	if n, ok := parseOrdinal(c); ok {
		p.setSeason(n)
		return i + 1
	}
	return i
}

// bracket handles a bracketed group after (or before) the title.
func (p *parser) bracket(t token, c bclass, primary, leading bool) {
	switch c {
	case bChecksum:
		if p.info.Checksum == "" {
			p.info.Checksum = strings.ToUpper(t.text)
		}
	case bYear:
		if primary && !p.inBracket {
			p.setYear(yearOf(t.text))
		}
	case bVersion:
		v, _ := scanVersion(t.text)
		p.setVersion(v)
	case bResolution:
		if p.info.Resolution == 0 {
			p.info.Resolution = isBracketResolution(t.text)
		}
	case bType:
		words := strings.Fields(t.text)
		typ, _ := typeKeyword(words[0])
		p.setType(typ)
		if len(words) == 2 && p.info.Episodes == nil && !p.plus {
			if e, _, ok := parseEpisodes(words[1], false); ok {
				p.setEpisodes(e)
			}
		}
	case bEpisodes:
		if primary && p.info.Episodes == nil && !p.plus {
			e, ver, _ := parseEpisodes(t.text, true)
			p.setEpisodes(e)
			p.setVersion(ver)
		}
	case bMeta:
		p.sub(t.text, primary, true)
	case bTech:
		p.sub(t.text, false, false)
		if primary && !leading && !p.inBracket {
			p.tail = true
		}
	case bText:
		p.textBracket(t.text, primary)
	default:
		// Other classes carry nothing to record.
	}
}

// sub scans the inside of a bracket. meta brackets ("(Season 2 pt. 2)", "(S1 Complete)")
// carry markers; their "+" is local ("(Season 4 Part 03+04)").
func (p *parser) sub(inner string, primary, meta bool) {
	toks := tokenize(inner)
	savedPlus, savedIn, savedNoSeason := p.plus, p.inBracket, p.noSeason
	p.plus, p.inBracket = false, true
	if meta {
		// "(S1, S2, S2 OVA, S3)", "[S1-S4+OVA]": a list of seasons is a collection.
		n := 0
		for _, t := range toks {
			if t.kind == tWord {
				if _, _, isRange, ok := parseSeasonToken(core(t.text)); ok {
					n++
					if isRange {
						n++
					}
				}
			} else if t.isSep("+") && n > 0 {
				n++ // "S01+02+03"
			}
		}
		p.noSeason = n > 1
	}
	p.scan(toks, primary && meta)
	p.plus, p.inBracket, p.noSeason = savedPlus, savedIn, savedNoSeason
}

// textBracket handles a bracket of free text: alternative titles, possibly mixed with
// tags ("(Ore dake Level Up na Ken, Dual-Audio, Multi-Subs)").
func (p *parser) textBracket(inner string, primary bool) {
	var run []string
	flush := func() {
		if len(run) == 0 {
			return
		}
		item := strings.Join(run, ", ")
		run = run[:0]
		toks := tokenize(item)
		p.noteMovie(toks)
		if !primary {
			return
		}
		p.addAlt(strings.Join(p.titleWords(toks), " "))
	}
	for _, part := range strings.FieldsFunc(inner, func(r rune) bool { return r == ',' || r == ';' || r == '|' }) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if isTechItem(part) {
			flush()
			p.sub(part, false, false)
			continue
		}
		run = append(run, part)
	}
	flush()
}

// noteMovie remembers "Movie" in an alias ("(Shin Gintama Movie: Yoshiwara Daienjou)"),
// unless it is an add-on after "+".
func (p *parser) noteMovie(toks []token) {
	for _, t := range toks {
		if t.isSep("+") {
			return
		}
		if t.kind == tWord && strings.EqualFold(core(t.text), "movie") {
			p.altMovie = true
			return
		}
	}
}

// secondary handles a later "|" section: aliases, plus an episode number when the first
// section had none, or an alternative episode number when it had one.
func (p *parser) secondary(sec []token) {
	if len(sec) == 1 && sec[0].kind == tBracket && classifyBracket(sec[0].text) == bText {
		sec = tokenize(sec[0].text)
	}
	for _, seg := range splitSep(sec, "/") {
		title, rest := p.titleRun(seg)
		p.noteMovie(seg)
		p.addAlt(strings.Join(title, " "))
		p.altEpisode(len(title) > 0, rest)
		p.scan(rest, false)
	}
}

func (p *parser) altEpisode(hasTitle bool, rest []token) {
	if p.info.Episodes == nil {
		if hasTitle && len(rest) >= 2 && rest[0].isDash() && rest[1].kind == tWord {
			if s, _, isRange, ok := parseSeasonToken(core(rest[1].text)); ok && !isRange {
				p.setSeason(s)
			}
		}
		for _, t := range rest {
			if t.kind != tWord {
				continue
			}
			if season, e, ver, ok := parseSE(core(t.text)); ok {
				p.setSeason(season)
				p.setEpisodes(e)
				p.setVersion(ver)
				return
			}
		}
		return
	}
	if len(rest) < 2 || p.info.EpisodeAlt != 0 || rest[1].kind != tWord {
		return
	}
	switch {
	case hasTitle && rest[0].isDash():
	case !hasTitle && rest[0].kind == tWord && strings.EqualFold(core(rest[0].text), "episode"):
	default:
		return
	}
	e, _, ok := parseEpisodes(core(rest[1].text), false)
	if !ok || !e.Single() {
		return
	}
	if e.First != p.info.Episodes.First {
		p.info.EpisodeAlt = e.First
	}
}

// trailingNumber decides whether a number at the end of the title is the episode.
func (p *parser) trailingNumber() {
	n := len(p.title)
	if p.info.Episodes != nil || n < 2 || p.strongLate {
		return
	}
	last := p.title[n-1]
	e, ver, ok := parseEpisodes(last, false)
	if !ok || e.First != float64(int(e.First)) || e.Last != float64(int(e.Last)) {
		return
	}
	switch strings.ToLower(core(p.title[n-2])) {
	case "no", "#", "part", "pt", "vol", "volume", "cour", "movie", "season":
		return
	}
	if e.Single() {
		if e.First == 0 || yearOf(last) > 0 || !p.followerIsTags() {
			return
		}
	} else if p.hasFollower {
		f := p.follower
		if f.kind == tBracket && classifyBracket(f.text) == bYear {
			return
		}
		if f.kind == tWord && (isMarker([]token{f}, 0) || yearOf(core(f.text)) > 0) {
			return
		}
	}
	p.setEpisodes(e)
	p.setVersion(ver)
	p.title = p.title[:n-1]
}

// followerIsTags reports whether the title run ended at release tags (or at the end).
func (p *parser) followerIsTags() bool {
	if !p.hasFollower {
		return true
	}
	f := p.follower
	switch f.kind {
	case tBracket:
		switch classifyBracket(f.text) {
		case bTech, bChecksum, bLang, bResolution, bVersion, bEmpty:
			return true
		default:
			// Other brackets: not technical.
		}
		return false
	case tWord:
		c := core(f.text)
		if v, rest := scanVersion(c); v > 0 && rest == "" {
			return true
		}
		switch keyword(f.text) {
		case kwNone, kwLang:
			return false
		default:
			// Other keywords are technical.
		}
		return true
	default:
		// A separator follows: nothing to decide on.
	}
	return false
}

func (p *parser) setEpisodes(e Episodes) {
	if p.info.Episodes == nil {
		p.info.Episodes = &e
	}
}

func (p *parser) setVersion(v int) {
	if v > 0 && p.info.Version == 0 {
		p.info.Version = v
	}
}

func (p *parser) setSeason(n int) {
	if p.noSeason {
		return
	}
	if n == 0 {
		p.s00 = true
		return
	}
	if !p.seasonSet {
		p.info.Season, p.seasonSet = n, true
	}
}

func (p *parser) setPart(n int) {
	if n > 0 && p.info.Part == 0 {
		p.info.Part = n
	}
}

func (p *parser) setYear(y int) {
	if y > 0 && p.info.Year == 0 {
		p.info.Year = y
	}
}

var typeRanks = map[Type]int{TypeTV: 0, TypeSpecial: 1, TypeMovie: 2, TypeONA: 2, TypeOVA: 3}

func (p *parser) setType(t Type) {
	if r := typeRanks[t]; r > p.typeRank {
		p.info.Type, p.typeRank = t, r
	}
}

func (p *parser) tech(w string, k kw) {
	l := strings.ToLower(core(w))
	h := resolution(l)
	if p.info.Resolution == 0 && h > 0 {
		p.info.Resolution = h
	}
	if tag := cinemaTag(w); tag != "" {
		p.info.Source, p.info.Recording = SourceCinema, tag
	} else if p.info.Source == SourceUnknown {
		p.info.Source = sourceOf(w)
	}
	if k == kwVideo && h == 0 {
		p.info.VideoTerms = append(p.info.VideoTerms, core(w))
	}
}

func (p *parser) addAlt(s string) {
	s = trimTitle(s)
	if s == "" {
		return
	}
	for _, a := range p.alts {
		if a == s {
			return
		}
	}
	p.alts = append(p.alts, s)
}

// trimTitle removes separators and punctuation left at the ends of a title.
func trimTitle(s string) string {
	s = strings.TrimSpace(s)
	for {
		t := strings.TrimRight(s, " ,;:")
		for _, sep := range []string{" -", " –", " —", " ~", " ～", " |", " /", " +"} {
			t = strings.TrimSuffix(t, sep)
		}
		if t == s {
			break
		}
		s = t
	}
	if s == "-" || s == "~" {
		return ""
	}
	return s
}

func (p *parser) finish() {
	in := &p.info
	in.Title = trimTitle(strings.Join(p.title, " "))
	for _, w := range p.title {
		switch strings.ToLower(core(w)) {
		case "movie", "gekijouban":
			p.setType(TypeMovie)
		case "special":
			p.setType(TypeSpecial)
		}
	}
	for _, a := range p.alts {
		if a != in.Title {
			in.AltTitles = append(in.AltTitles, a)
		}
	}
	if in.Title == "" && len(in.AltTitles) > 0 {
		in.Title, in.AltTitles = in.AltTitles[0], in.AltTitles[1:]
	}
	if p.s00 {
		in.S00 = true
		p.setType(TypeSpecial)
	}
	if e := in.Episodes; e != nil && (e.First != float64(int(e.First))) {
		p.setType(TypeSpecial)
	}
	if p.altMovie && in.Type == TypeTV && in.Episodes == nil && in.Season == 0 {
		p.setType(TypeMovie)
	}
	switch e := in.Episodes; {
	case e != nil && e.Single():
		in.IsBatch = false
	case e != nil:
		in.IsBatch = e.Last-e.First >= 2 || p.batchWord
	default:
		pack := in.Extension == "" && in.Checksum == "" && in.Type != TypeMovie &&
			(in.Year == 0 || in.Season > 0 || in.Part > 0)
		in.IsBatch = p.batchWord || pack
	}
	if in.Version == 0 {
		in.Version = 1
	}
}
