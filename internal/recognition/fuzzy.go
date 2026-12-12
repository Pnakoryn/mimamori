// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import "math"

// Fuzzy string similarity. Every measure works on runes and returns a value in [0, 1],
// where 1 means equal. The combination follows the weighting described in DESIGN §2.3.

// JaroWinkler is the Jaro similarity of a and b with the Winkler bonus for a common
// prefix of up to four runes (scaling factor 0.1).
func JaroWinkler(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	j := jaro(ra, rb)
	p := 0
	for p < len(ra) && p < len(rb) && p < 4 && ra[p] == rb[p] {
		p++
	}
	return j + float64(p)*0.1*(1-j)
}

func jaro(a, b []rune) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	window := max(len(a), len(b))/2 - 1
	window = max(window, 0)
	var buf [128]bool
	var flags []bool
	if len(a)+len(b) <= len(buf) {
		flags = buf[:len(a)+len(b)]
	} else {
		flags = make([]bool, len(a)+len(b))
	}
	ma, mb := flags[:len(a)], flags[len(a):]
	matches := 0
	for i, r := range a {
		lo, hi := max(0, i-window), min(len(b), i+window+1)
		for k := lo; k < hi; k++ {
			if !mb[k] && b[k] == r {
				ma[i], mb[k] = true, true
				matches++
				break
			}
		}
	}
	if matches == 0 {
		return 0
	}
	transpositions, k := 0, 0
	for i := range a {
		if !ma[i] {
			continue
		}
		for !mb[k] {
			k++
		}
		if a[i] != b[k] {
			transpositions++
		}
		k++
	}
	m := float64(matches)
	return (m/float64(len(a)) + m/float64(len(b)) + (m-float64(transpositions)/2)/m) / 3
}

// LevenshteinSimilarity is 1 - edit distance / length of the longer string.
func LevenshteinSimilarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	n := max(len(ra), len(rb))
	if n == 0 {
		return 1
	}
	return 1 - float64(levenshtein(ra, rb))/float64(n)
}

func levenshtein(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	row := make([]int, len(b)+1)
	for k := range row {
		row[k] = k
	}
	for i := 1; i <= len(a); i++ {
		prev := row[0]
		row[0] = i
		for k := 1; k <= len(b); k++ {
			cur := row[k]
			cost := 1
			if a[i-1] == b[k-1] {
				cost = 0
			}
			row[k] = min(row[k]+1, row[k-1]+1, prev+cost)
			prev = cur
		}
	}
	return row[len(b)]
}

// OverlapScore is our prefix/substring/LCS measure. It averages three views of how much
// of the shorter string the longer one contains: the common prefix and the longest common
// substring, both relative to the shorter string, and the longest common subsequence
// relative to the longer one (so that a short string inside a long one still loses
// something). It rewards "Title" vs "Title: Subtitle" more than the edit distance does.
func OverlapScore(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		if len(ra) == len(rb) {
			return 1
		}
		return 0
	}
	short, long := len(ra), len(rb)
	if short > long {
		short, long = long, short
	}
	p := 0
	for p < len(ra) && p < len(rb) && ra[p] == rb[p] {
		p++
	}
	sub, seq := commonRuns(ra, rb)
	return (float64(p)/float64(short) + float64(sub)/float64(short) + float64(seq)/float64(long)) / 3
}

// commonRuns returns the lengths of the longest common substring and the longest common
// subsequence of a and b in one dynamic-programming pass.
func commonRuns(a, b []rune) (substring, subsequence int) {
	subPrev := make([]int, len(b)+1)
	subCur := make([]int, len(b)+1)
	seqPrev := make([]int, len(b)+1)
	seqCur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for k := 1; k <= len(b); k++ {
			if a[i-1] == b[k-1] {
				subCur[k] = subPrev[k-1] + 1
				substring = max(substring, subCur[k])
				seqCur[k] = seqPrev[k-1] + 1
			} else {
				subCur[k] = 0
				seqCur[k] = max(seqPrev[k], seqCur[k-1])
			}
		}
		subPrev, subCur = subCur, subPrev
		seqPrev, seqCur = seqCur, seqPrev
	}
	return substring, seqPrev[len(b)]
}

// Weights of the combined fuzzy score (DESIGN §2.3): each measure is raised to its
// exponent, then the weighted mean is taken.
const (
	weightJW, weightOverlap, weightLev, weightTrigram = 1.0, 0.5, 0.3, 0.2
	expOverlap, expLev, expTrigram                    = 0.66, 0.8, 0.8
)

// Similarity combines the fuzzy measures into one score in [0, 1]. a and b are lookup-level
// keys (no whitespace); at and bt are the same titles at the trigram level.
func Similarity(a, b, at, bt string) float64 {
	if a == b {
		return 1
	}
	s := weightJW*JaroWinkler(a, b) +
		weightOverlap*math.Pow(OverlapScore(a, b), expOverlap) +
		weightLev*math.Pow(LevenshteinSimilarity(a, b), expLev) +
		weightTrigram*math.Pow(TrigramSimilarity(at, bt), expTrigram)
	return s / (weightJW + weightOverlap + weightLev + weightTrigram)
}
