// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"testing"
	"time"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		// nyaa rows
		"1.4 GiB": 1503238554, "512 MiB": 512 << 20, "10 KiB": 10240, "1 TiB": 1 << 40,
		"3 Bytes": 3, "": 0, "garbage": 0, "1.0 XB": 0, "-1 MiB": 0,
		// subsplease rows
		"1.35 GiB": 1449551462, "700 MiB": 700 << 20, "2 TiB": 2 << 40, "12 B": 12,
		"big": 0, "1.0 parsec": 0, "-3 MiB": 0, "x MiB": 0,
		// every unit, either case
		"1.5 GiB": 1610612736, "1.5 gib": 1610612736, "700 MB": 700000000, "700 mb": 700000000,
		"2 kB": 2000, "2 KB": 2000, "3 GB": 3e9, "1 TB": 1e12, "1 tb": 1e12, "5 b": 5,
		"1 KiB": 1024, "1 kib": 1024, "1 MiB": 1 << 20, "1 tib": 1 << 40,
	} {
		if got := ParseSize(in); got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestNormalizeHash(t *testing.T) {
	for in, want := range map[string]string{
		"RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE": "8d73c713cef468641ad825c0356b3c4072b47804",
		// 20 zero bytes are 32 'A's in base32.
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA":         "0000000000000000000000000000000000000000",
		"8D73C713CEF468641AD825C0356B3C4072B47804": "8d73c713cef468641ad825c0356b3c4072b47804",
		"short": "", "zz73c713cef468641ad825c0356b3c4072b47804": "",
	} {
		if got := NormalizeHash(in); got != want {
			t.Errorf("NormalizeHash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMagnetHash(t *testing.T) {
	const want = "8d73c713cef468641ad825c0356b3c4072b47804"
	for _, in := range []string{
		"magnet:?xt=urn:btih:8d73c713cef468641ad825c0356b3c4072b47804&dn=x",
		"magnet:?xt=urn:btih:8D73C713CEF468641AD825C0356B3C4072B47804",
		"magnet:?xt=urn:btih:RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE&tr=http%3A%2F%2Ft",
		"MAGNET:?xt=URN:BTIH:RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE",
		"magnet:?dn=x&xt=urn:btmh:1220&xt=urn:btih:rvz4oe6o6rugigwyexadk2z4ibzli6ae",
	} {
		if got := MagnetHash(in); got != want {
			t.Errorf("MagnetHash(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"", "http://x/?xt=urn:btih:" + want, "magnet:?dn=x", "magnet:?xt=urn:btih:abc", "magnet:?xt=urn:btih:%zz"} {
		if got := MagnetHash(in); got != "" {
			t.Errorf("MagnetHash(%q) = %q, want empty", in, got)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"": 0, "30": 30 * time.Second, "-5": 0, "junk": 0,
		"Thu, 01 Jan 2026 00:01:00 GMT": time.Minute, "Wed, 31 Dec 2025 00:00:00 GMT": 0,
	} {
		if got := ParseRetryAfter(in, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestLooksLikeHTML(t *testing.T) {
	for in, want := range map[string]bool{
		"<!DOCTYPE html><html>": true, "  <html lang=en>": true, "<?xml?><rss/>": false, "{}": false, "": false,
	} {
		if got := LooksLikeHTML([]byte(in)); got != want {
			t.Errorf("LooksLikeHTML(%q) = %v", in, got)
		}
	}
}
