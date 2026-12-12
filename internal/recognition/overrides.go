// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Pin forces releases to one series. For store.PinInfoHash the key is the info hash; for
// store.PinPrefix it is a title prefix, compared after normalisation and on word
// boundaries ("shingeki no kyojin" pins "Shingeki no Kyojin Season 2" too).
type Pin struct {
	Kind     store.PinKind
	Key      string
	SeriesID int64
}

// Ignore is a case-insensitive regular expression for release names that must not be
// matched. SeriesID 0 applies to every release, else to releases identified as that series.
type Ignore struct {
	SeriesID int64
	Pattern  string
}

// Overrides are the user's manual corrections, applied on top of the fuzzy result.
type Overrides struct {
	Pins    []Pin
	Ignores []Ignore
}

// ValidatePattern reports whether pattern is a usable ignore pattern.
func ValidatePattern(pattern string) error {
	_, err := compilePattern(pattern)
	return err
}

func compilePattern(pattern string) (*regexp.Regexp, error) {
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid ignore pattern %q: %w", pattern, err)
	}
	return re, nil
}

// NormalizeInfoHash lower-cases a hex info hash and rejects anything else.
func NormalizeInfoHash(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	if (len(h) != 40 && len(h) != 64) || strings.Trim(h, "0123456789abcdef") != "" {
		return "", fmt.Errorf("%q is not a 40 or 64 character hex info hash", h)
	}
	return h, nil
}

// NormalizePrefix reduces a pin title prefix to its stored form.
func NormalizePrefix(p string) (string, error) {
	k := normalizeForms(p).trigrams
	if k == "" {
		return "", fmt.Errorf("%q has no letters or digits to match on", p)
	}
	return k, nil
}

// overrides is the compiled, immutable form the engine reads.
type overrides struct {
	hashes   map[string]int64
	prefixes []prefixPin // longest key first
	global   []*regexp.Regexp
	perSerie map[int64][]*regexp.Regexp
}

type prefixPin struct {
	key string
	id  int64
}

func compileOverrides(o Overrides) *overrides {
	c := &overrides{hashes: map[string]int64{}, perSerie: map[int64][]*regexp.Regexp{}}
	for _, p := range o.Pins {
		switch p.Kind {
		case store.PinInfoHash:
			c.hashes[strings.ToLower(p.Key)] = p.SeriesID
		case store.PinPrefix:
			if k := normalizeForms(p.Key).trigrams; k != "" {
				c.prefixes = append(c.prefixes, prefixPin{k, p.SeriesID})
			}
		}
	}
	sort.SliceStable(c.prefixes, func(i, k int) bool { return len(c.prefixes[i].key) > len(c.prefixes[k].key) })
	for _, ig := range o.Ignores {
		re, err := compilePattern(ig.Pattern)
		if err != nil {
			continue // validated on entry; a hand-edited row must not break identification
		}
		if ig.SeriesID == 0 {
			c.global = append(c.global, re)
		} else {
			c.perSerie[ig.SeriesID] = append(c.perSerie[ig.SeriesID], re)
		}
	}
	return c
}

func matchesAny(res []*regexp.Regexp, name string) bool {
	for _, re := range res {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// SetOverrides replaces the engine's pins and ignore patterns.
func (e *Engine) SetOverrides(o Overrides) {
	c := compileOverrides(o)
	e.mu.Lock()
	e.ov = c
	e.mu.Unlock()
}

func (e *Engine) overrides() *overrides {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.ov
}

// pinned builds the match of a pin, nil when the pinned series is not indexed.
func (e *Engine) pinned(id int64, key string, eps *release.Episodes, how string) *Match {
	e.mu.RLock()
	_, ok := e.series[id]
	e.mu.RUnlock()
	if !ok {
		return nil
	}
	return &Match{SeriesID: id, Episodes: eps, Confidence: 1, Method: MethodPin, Title: key,
		Identified: true, Notes: []string{"pinned by " + how}}
}

// prefixPinned returns the match of the prefix pin that covers title, if any.
func (e *Engine) prefixPinned(c *overrides, info *release.Info) *Match {
	if c == nil || len(c.prefixes) == 0 {
		return nil
	}
	title := normalizeForms(info.Title).trigrams
	for _, p := range c.prefixes {
		if title == p.key || strings.HasPrefix(title, p.key+" ") {
			if m := e.pinned(p.id, p.key, info.Episodes, "title prefix"); m != nil {
				return m
			}
		}
	}
	return nil
}

// IdentifyRelease identifies a release by name and, when known, info hash, with the user's
// overrides applied: an info hash pin, a title prefix pin, then ignore patterns; only then
// the fuzzy pipeline. IdentifyName is IdentifyRelease without an info hash.
func (e *Engine) IdentifyRelease(name, infoHash string) Match {
	c := e.overrides()
	if c != nil {
		if id, ok := c.hashes[strings.ToLower(infoHash)]; ok && infoHash != "" {
			if m := e.pinned(id, strings.ToLower(infoHash), release.Parse(name).Episodes, "info hash"); m != nil {
				return *m
			}
		}
	}
	info := release.Parse(name)
	if m := e.prefixPinned(c, &info); m != nil {
		return *m
	}
	if c != nil && matchesAny(c.global, name) {
		return Match{Method: MethodIgnored, Ignored: true, Notes: []string{"matches an ignore pattern"}}
	}
	m := e.identify(&info)
	if c != nil && m.SeriesID != 0 && matchesAny(c.perSerie[m.SeriesID], name) {
		return Match{SeriesID: m.SeriesID, Method: MethodIgnored, Ignored: true,
			Notes: []string{"matches an ignore pattern of the series"}}
	}
	return m
}
