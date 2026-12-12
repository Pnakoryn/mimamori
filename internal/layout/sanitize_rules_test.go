// SPDX-License-Identifier: GPL-3.0-or-later
package layout

import (
	"context"
	"testing"
)

func TestSanitizeNameWindowsSafe(t *testing.T) {
	for in, want := range map[string]string{
		"Jishou Akuyaku Reijou na Konyakusha no Kansatsu Kiroku.": "Jishou Akuyaku Reijou na Konyakusha no Kansatsu Kiroku",
		"Show...":             "Show",
		"Show . . ":           "Show",
		"Show. (2026)":        "Show. (2026)",
		"S.H.I.E.L.D.":        "S.H.I.E.L.D",
		".hack//Sign":         ".hackSign",
		"Re:Zero  kara?":      "ReZero kara",
		`a<b>c:d"e/f\g|h?i*j`: "abcdefghij",
		"A\x00B\x1fC\x7f":     "ABC",
		"Line\nBreak\t":       "Line Break",
		"...":                 "",
		" . ":                 "",
		"Mob Psycho 100":      "Mob Psycho 100",
	} {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLayoutNamesHaveNoTrailingDot(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Jishou Akuyaku Reijou na Konyakusha no Kansatsu Kiroku.", "ONA", 2026)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	const title = "Jishou Akuyaku Reijou na Konyakusha no Kansatsu Kiroku"
	if m := mapping(t, st, 11); m.Title != title {
		t.Errorf("title = %q, want %q", m.Title, title)
	}
	s, err := st.GetSeries(ctx, 11)
	if err != nil {
		t.Fatal(err)
	}
	if got := SeriesFolder(s, 0); got != title+"/Season 01" {
		t.Errorf("SeriesFolder without year = %q", got)
	}
}
