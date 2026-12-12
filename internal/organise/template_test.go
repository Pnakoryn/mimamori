// SPDX-License-Identifier: GPL-3.0-or-later

package organise

import (
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

func TestTemplateRender(t *testing.T) {
	base := Fields{Title: "Bocchi the Rock!", TitleRomaji: "Bocchi the Rock!", TitleEnglish: "Bocchi the Rock!", Year: 2022,
		Season: 1, EpFrom: 5, EpTo: 5, Group: "SubsPlease", Resolution: 1080, Version: 1, Ext: ".MKV"}
	with := func(f func(*Fields)) Fields { x := base; f(&x); return x }
	tests := []struct {
		name string
		tmpl string
		f    Fields
		want string
	}{
		{"default", DefaultTemplate, base, "Bocchi the Rock! - S01E05 [SubsPlease][1080p].mkv"},
		{"no group drops brackets", DefaultTemplate, with(func(f *Fields) { f.Group = "" }), "Bocchi the Rock! - S01E05 [1080p].mkv"},
		{"no res or group", DefaultTemplate, with(func(f *Fields) { f.Group, f.Resolution = "", 0 }), "Bocchi the Rock! - S01E05.mkv"},
		{"three digit episode", DefaultTemplate, with(func(f *Fields) { f.EpFrom, f.EpTo = 112, 112 }), "Bocchi the Rock! - S01E112 [SubsPlease][1080p].mkv"},
		{"range", DefaultTemplate, with(func(f *Fields) { f.EpFrom, f.EpTo = 1, 2 }), "Bocchi the Rock! - S01E01-02 [SubsPlease][1080p].mkv"},
		{"half episode", "{title} - {ep:02}.{ext}", with(func(f *Fields) { f.EpFrom, f.EpTo = 5.5, 5.5 }), "Bocchi the Rock! - 05.5.mkv"},
		{"ep alias and width", "{title} {ep:03}.{ext}", base, "Bocchi the Rock! 005.mkv"},
		{"version", "{title} - {episode:02}{version}.{ext}", with(func(f *Fields) { f.Version = 2 }), "Bocchi the Rock! - 05v2.mkv"},
		{"version 1 is silent", "{title} - {episode:02}{version}.{ext}", base, "Bocchi the Rock! - 05.mkv"},
		{"year and english", "{title_english} ({year}) - {episode:02}.{ext}", base, "Bocchi the Rock! (2022) - 05.mkv"},
		{"year unknown", "{title} ({year}) - {episode:02}.{ext}", with(func(f *Fields) { f.Year = 0 }), "Bocchi the Rock! - 05.mkv"},
		{"colon with space", DefaultTemplate, with(func(f *Fields) { f.Title = "Re:Zero: Starting Life" }), "ReZero - Starting Life - S01E05 [SubsPlease][1080p].mkv"},
		{"illegal characters", "{title} - {episode:02}.{ext}", with(func(f *Fields) { f.Title = `AC/DC <Live>? "x" | *y*` }), "ACDC Live x y - 05.mkv"},
		{"path traversal in a value", "{title} - {episode:02}.{ext}", with(func(f *Fields) { f.Title = "../../etc/passwd" }), "etcpasswd - 05.mkv"},
		{"trailing dot of title", "{title}.{episode:02}.{ext}", with(func(f *Fields) { f.Title = "Mr. Show..." }), "Mr. Show.05.mkv"},
		{"unicode title", DefaultTemplate, with(func(f *Fields) { f.Title = "ぼっち・ざ・ろっく！" }), "ぼっち・ざ・ろっく！ - S01E05 [SubsPlease][1080p].mkv"},
		{"season 2", DefaultTemplate, with(func(f *Fields) { f.Season = 2 }), "Bocchi the Rock! - S02E05 [SubsPlease][1080p].mkv"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := ParseTemplate(tc.tmpl)
			if err != nil {
				t.Fatal(err)
			}
			got := tmpl.Render(tc.f)
			if got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			if strings.ContainsAny(got, `/\`) {
				t.Errorf("result has a path separator: %q", got)
			}
		})
	}
}

func TestTemplateLongTitleIsShortened(t *testing.T) {
	tmpl, _ := ParseTemplate(DefaultTemplate)
	long := strings.Repeat("あ", 200) // 600 bytes
	got := tmpl.Render(Fields{Title: long, Season: 1, EpFrom: 1, EpTo: 1, Group: "G", Resolution: 1080, Ext: "mkv"})
	if len(got) > 255-len(".mimamori.tmp")-1 {
		t.Errorf("name is %d bytes", len(got))
	}
	if !strings.HasSuffix(got, " - S01E01 [G][1080p].mkv") {
		t.Errorf("tail lost: %q", got)
	}
}

func TestParseTemplateErrors(t *testing.T) {
	tests := []struct{ tmpl, want string }{
		{"", "empty"},
		{"{title}.{ext}", "{episode}"},
		{"{title} {episode:02}", "{ext}"},
		{"{title} {episode:02}.{ext", "unclosed"},
		{"{title} }{episode}.{ext}", "unmatched"},
		{"{titel} {episode}.{ext}", "unknown placeholder"},
		{"{title:02} {episode}.{ext}", "only season, episode and year"},
		{"{title} {episode:x}.{ext}", "width"},
		{"{title}/{episode}.{ext}", "slashes"},
		{`{title}\{episode}.{ext}`, "slashes"},
	}
	for _, tc := range tests {
		_, err := ParseTemplate(tc.tmpl)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseTemplate(%q) = %v, want error containing %q", tc.tmpl, err, tc.want)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Off, "off": Off, "copy": Copy, "MOVE": Move, "hardlink": Hardlink} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("link"); err == nil {
		t.Error("unknown mode accepted")
	}
}

// The scanner reads organised names with the same parser: what the template writes must
// parse back to the same season, episode and resolution. The group is read back only when
// the template starts with it (like release names do).
func TestRenderedNameParsesBack(t *testing.T) {
	for _, tc := range []struct {
		tmpl      string
		wantGroup bool
	}{{DefaultTemplate, false}, {"[{group}] {title} - S{season:02}E{episode:02} [{res}].{ext}", true}} {
		tmpl, err := ParseTemplate(tc.tmpl)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []Fields{
			{Title: "Bocchi the Rock!", Season: 1, EpFrom: 5, EpTo: 5, Group: "SubsPlease", Resolution: 1080, Ext: "mkv"},
			{Title: "Mob Psycho 100", Season: 3, EpFrom: 12, EpTo: 12, Group: "Erai-raws", Resolution: 720, Ext: "mp4"},
			{Title: "Re:Zero", Season: 2, EpFrom: 112, EpTo: 112, Group: "ASW", Resolution: 1080, Ext: "mkv"},
		} {
			name := tmpl.Render(f)
			info := release.Parse(name)
			if info.Episodes == nil || info.Episodes.First != f.EpFrom || info.Season != f.Season ||
				info.Resolution != f.Resolution || (tc.wantGroup && info.Group != f.Group) {
				t.Errorf("%q parses as %+v", name, info)
			}
		}
	}
}
