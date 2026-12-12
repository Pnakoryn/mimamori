// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"encoding/base32"
	"encoding/hex"
	"math"
	"net/url"
	"strconv"
	"strings"
)

var sizeUnits = map[string]float64{
	"b": 1, "bytes": 1,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
	"kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
}

// ParseSize converts "1.4 GiB" (units case-insensitive) to bytes; unparsable input gives 0.
func ParseSize(s string) int64 {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	mult, ok := sizeUnits[strings.ToLower(f[1])]
	if err != nil || !ok || v < 0 {
		return 0
	}
	return int64(math.Round(v * mult))
}

// NormalizeHash returns the lower-case 40-digit hex form of an info hash given as hex or
// base32 (32 characters), or "".
func NormalizeHash(s string) string {
	s = strings.TrimSpace(s)
	switch len(s) {
	case 40:
		if b, err := hex.DecodeString(s); err == nil && len(b) == 20 {
			return strings.ToLower(s)
		}
	case 32:
		if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(s)); err == nil && len(b) == 20 {
			return hex.EncodeToString(b)
		}
	}
	return ""
}

// MagnetHash is the info hash of a magnet link ("xt=urn:btih:..."), or "".
func MagnetHash(link string) string {
	if !strings.HasPrefix(strings.ToLower(link), "magnet:?") {
		return ""
	}
	q, err := url.ParseQuery(link[len("magnet:?"):])
	if err != nil {
		return ""
	}
	for _, xt := range q["xt"] {
		if h, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:"); ok {
			if n := NormalizeHash(h); n != "" {
				return n
			}
		}
	}
	return ""
}
