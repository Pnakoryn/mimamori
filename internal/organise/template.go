// SPDX-License-Identifier: GPL-3.0-or-later

package organise

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DefaultTemplate is the name template used when none is configured.
const DefaultTemplate = "{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}"

// maxNameBytes keeps rendered names below the 255-byte limit of common file systems, with
// room for the temporary name of a copy.
const maxNameBytes = 200

// Fields are the values a Template renders. Zero values render as nothing, so a missing
// group or resolution drops its "[]".
type Fields struct {
	Title        string // the series title: romaji, else English, else native
	TitleRomaji  string
	TitleEnglish string
	Year         int
	Season       int
	// EpFrom and EpTo are the episodes the file holds; they differ for a file with a range.
	EpFrom, EpTo float64
	Group        string
	Resolution   int // frame height, 0 when unknown
	Version      int // release revision; 1 and 0 render as nothing
	Ext          string
}

// Template is a parsed file-name template. Placeholders are written {name} or {name:02};
// the number is a minimum width, zero padded, for numeric fields.
//
// Fields: title, title_romaji, title_english, year, season, episode (or ep), group, res
// (or resolution), version ("v2" for a second release, else empty), ext (without the dot).
// A template must contain an episode and {ext}, and no path separators.
type Template struct {
	src   string
	parts []part
}

type part struct {
	lit   string // literal text, when field is empty
	field string
	width int
}

var knownFields = map[string]bool{
	"title": true, "title_romaji": true, "title_english": true, "year": true, "season": true,
	"episode": true, "ep": true, "group": true, "res": true, "resolution": true, "version": true, "ext": true,
}

var numericFields = map[string]bool{"year": true, "season": true, "episode": true, "ep": true}

// ParseTemplate parses and validates a template.
func ParseTemplate(s string) (*Template, error) {
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("template must not be empty")
	}
	if strings.ContainsAny(s, `/\`) {
		return nil, errors.New("template must be a file name: no slashes (organised files stay in the series folder)")
	}
	t := &Template{src: s}
	rest := s
	var haveEp, haveExt bool
	for rest != "" {
		open := strings.IndexAny(rest, "{}")
		if open < 0 {
			t.parts = append(t.parts, part{lit: rest})
			break
		}
		if rest[open] == '}' {
			return nil, fmt.Errorf("unmatched } in template %q", s)
		}
		if open > 0 {
			t.parts = append(t.parts, part{lit: rest[:open]})
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return nil, fmt.Errorf("unclosed { in template %q", s)
		}
		spec := rest[open+1 : open+end]
		rest = rest[open+end+1:]
		name, w, hasW := strings.Cut(spec, ":")
		name = strings.TrimSpace(name)
		if !knownFields[name] {
			return nil, fmt.Errorf("unknown placeholder {%s} (valid: title, title_romaji, title_english, year, season, episode, group, res, version, ext)", spec)
		}
		p := part{field: name}
		if hasW {
			if !numericFields[name] {
				return nil, fmt.Errorf("{%s}: only season, episode and year take a width", spec)
			}
			n, err := strconv.Atoi(w)
			if err != nil || n < 1 || n > 9 {
				return nil, fmt.Errorf("{%s}: width must be a number from 1 to 9 (e.g. {episode:02})", spec)
			}
			p.width = n
		}
		haveEp = haveEp || name == "episode" || name == "ep"
		haveExt = haveExt || name == "ext"
		t.parts = append(t.parts, p)
	}
	if !haveEp {
		return nil, errors.New("template needs {episode}, or every episode would get the same name")
	}
	if !haveExt {
		return nil, errors.New("template needs {ext}")
	}
	return t, nil
}

// String returns the template source.
func (t *Template) String() string { return t.src }

var (
	reEmptyBrackets = regexp.MustCompile(`\[\s*\]|\(\s*\)`)
	reSpaces        = regexp.MustCompile(`\s{2,}`)
	reSpaceBeforeEx = regexp.MustCompile(`\s+(\.[A-Za-z0-9]+)$`)
)

// Render fills the template. The result is a safe single file name: path separators and
// characters Windows and SMB shares reject are removed from the values, empty brackets are
// dropped and an over-long title is shortened.
func (t *Template) Render(f Fields) string {
	name := t.render(f)
	if over := len(name) - maxNameBytes; over > 0 {
		f.Title, f.TitleRomaji, f.TitleEnglish = cut(f.Title, over), cut(f.TitleRomaji, over), cut(f.TitleEnglish, over)
		name = t.render(f)
	}
	return name
}

// cut removes at least n bytes from the end of s (whole runes), keeping something.
func cut(s string, n int) string {
	if s == "" {
		return s
	}
	keep := len(s) - n
	if keep < 1 {
		keep = 1
	}
	for keep > 0 && keep < len(s) && !utf8.RuneStart(s[keep]) {
		keep--
	}
	return strings.TrimSpace(s[:keep])
}

func (t *Template) render(f Fields) string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.field == "" {
			b.WriteString(p.lit)
			continue
		}
		b.WriteString(value(p, f))
	}
	s := reEmptyBrackets.ReplaceAllString(b.String(), "")
	s = reSpaces.ReplaceAllString(s, " ")
	s = reSpaceBeforeEx.ReplaceAllString(strings.TrimSpace(s), "$1")
	return strings.TrimSpace(s)
}

func value(p part, f Fields) string {
	switch p.field {
	case "title":
		return clean(f.Title)
	case "title_romaji":
		return clean(f.TitleRomaji)
	case "title_english":
		return clean(f.TitleEnglish)
	case "year":
		return num(float64(f.Year), p.width, f.Year > 0)
	case "season":
		return num(float64(f.Season), p.width, true)
	case "episode", "ep":
		s := num(f.EpFrom, p.width, true)
		if f.EpTo > f.EpFrom {
			s += "-" + num(f.EpTo, p.width, true)
		}
		return s
	case "group":
		return clean(f.Group)
	case "res", "resolution":
		if f.Resolution > 0 {
			return strconv.Itoa(f.Resolution) + "p"
		}
	case "version":
		if f.Version > 1 {
			return "v" + strconv.Itoa(f.Version)
		}
	case "ext":
		return strings.ToLower(clean(strings.TrimPrefix(f.Ext, ".")))
	}
	return ""
}

// num formats n padded to width; the fraction of a ".5" episode is kept.
func num(n float64, width int, ok bool) string {
	if !ok {
		return ""
	}
	whole := math.Floor(n)
	s := fmt.Sprintf("%0*d", width, int(whole))
	if frac := n - whole; frac > 0 {
		s += strings.TrimPrefix(strconv.FormatFloat(frac, 'f', -1, 64), "0")
	}
	return s
}

var reIllegal = regexp.MustCompile(`[\/*?"<>|\x00-\x1f]`)

// clean makes a value safe inside a file name. A colon followed by a space becomes " -"
// ("Show: Sub" → "Show - Sub"); other illegal characters are dropped.
func clean(s string) string {
	s = strings.ReplaceAll(s, ": ", " - ")
	s = strings.ReplaceAll(s, ":", "")
	s = reIllegal.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	return strings.Trim(s, " .")
}
