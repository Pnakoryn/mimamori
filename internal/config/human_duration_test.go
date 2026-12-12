// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"strings"
	"testing"
	"time"
)

func TestDurationHuman(t *testing.T) {
	t.Parallel()
	for in, want := range map[time.Duration]string{
		0: "0", 15 * time.Minute: "15m", 90 * time.Minute: "1h30m", 6 * time.Hour: "6h", 24 * time.Hour: "24h",
		48 * time.Hour: "2d", 168 * time.Hour: "7d", 90 * time.Second: "1m30s", 3 * time.Second: "3s", 36 * time.Hour: "36h",
	} {
		if got := Duration(in).Human(); got != want {
			t.Errorf("Human(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestParseHumanDuration(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{
		"7d": 168 * time.Hour, "7 days": 168 * time.Hour, " 7 Days ": 168 * time.Hour, "1 day": 24 * time.Hour,
		"168h": 168 * time.Hour, "168h0m0s": 168 * time.Hour, "1d12h": 36 * time.Hour, "2 hours": 2 * time.Hour,
		"15m": 15 * time.Minute, "15 min": 15 * time.Minute, "15 minutes": 15 * time.Minute, "30 seconds": 30 * time.Second,
		"1 hour 30 minutes": 90 * time.Minute, "0": 0, "3s": 3 * time.Second,
	} {
		got, err := ParseHumanDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseHumanDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"7x", "", "d", "days", "7 parsecs",
		"2000000000d", "106752d", "106751d24h"} {
		if _, err := ParseHumanDuration(in); err == nil || !strings.Contains(err.Error(), "e.g. 7d") {
			t.Errorf("ParseHumanDuration(%q) error %v, want one with the example", in, err)
		}
	}
}

// A hand-written "7d" reads, and the file written back keeps the Go form.
func TestDurationTextKeepsGoForm(t *testing.T) {
	t.Parallel()
	var d Duration
	if err := d.UnmarshalText([]byte("7d")); err != nil || d.Std() != 168*time.Hour {
		t.Fatalf("UnmarshalText(7d) = %v, %v", d, err)
	}
	if b, _ := d.MarshalText(); string(b) != "168h0m0s" {
		t.Errorf("MarshalText = %q, want 168h0m0s", b)
	}
}
