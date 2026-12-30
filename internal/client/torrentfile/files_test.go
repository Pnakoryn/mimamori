// SPDX-License-Identifier: GPL-3.0-or-later

package torrentfile

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func bstr(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }

func torrent(info string) []byte { return []byte("d4:infod" + info + "6:pieces0:ee") }

func entry(length string, path ...string) string {
	s := "d6:lengthi" + length + "e4:pathl"
	for _, p := range path {
		s += bstr(p)
	}
	return s + "ee"
}

func multi(name string, entries ...string) []byte {
	return torrent("5:filesl" + strings.Join(entries, "") + "e4:name" + bstr(name))
}

func TestFiles(t *testing.T) {
	got, err := Files(torrent("6:lengthi42e4:name" + bstr("Show - 01.mkv")))
	if err != nil || !slices.Equal(got, []File{{Path: "Show - 01.mkv", Size: 42}}) {
		t.Errorf("single file: %v %v", got, err)
	}
	got, err = Files(multi("Pack", entry("1", "01.mkv"), entry("2", "Extras", "NCOP.mkv")))
	if err != nil || !slices.Equal(got, []File{{Path: "Pack/01.mkv", Size: 1}, {Path: "Pack/Extras/NCOP.mkv", Size: 2}}) {
		t.Errorf("multi file: %v %v", got, err)
	}
}

func TestFilesHostile(t *testing.T) {
	one := func(path ...string) []byte { return multi("Pack", entry("1", path...)) }
	many := strings.Repeat(entry("1", "a"), MaxFiles+1)
	cases := map[string][]byte{
		"empty":              nil,
		"not a dictionary":   []byte("le"),
		"truncated":          []byte("d4:infod5:filesl"),
		"no info":            []byte("de"),
		"info not a dict":    []byte("d4:infoi1ee"),
		"no name":            torrent("6:lengthi1e"),
		"no length or files": torrent("4:name1:a"),
		"both":               torrent("5:filesle6:lengthi1e4:name1:a"),
		"no files":           multi("Pack"),
		"files not a list":   torrent("5:filesi1e4:name1:a"),
		"negative length":    torrent("6:lengthi-1e4:name1:a"),
		"huge length":        torrent("6:lengthi99999999999999999999e4:name1:a"),
		"size overflow":      multi("P", entry("9223372036854775807", "a"), entry("1", "b")),
		"huge string":        []byte("d4:infod4:name9999999999:aee"),
		"repeated key":       torrent("6:lengthi1e4:name1:a4:name1:b"),
		"dot dot":            one("..", "etc"),
		"dot":                one("."),
		"absolute":           one("", "etc", "passwd"),
		"slash":              one("/etc/passwd"),
		"backslash":          one(`..\x`),
		"nul":                one("a\x00"),
		"name dot dot":       multi("..", entry("1", "a")),
		"name absolute":      torrent("6:lengthi1e4:name" + bstr("/etc/passwd")),
		"empty path":         one(),
		"long element":       one(strings.Repeat("a", maxElem+1)),
		"deep path":          one(strings.Split(strings.Repeat("a/", maxElems+1)+"a", "/")...),
		"too many files":     multi("Pack", many),
		"paths too long":     multi("Pack", strings.Repeat(entry("1", strings.Repeat("a", 250)), MaxFiles)),
		"deeply nested":      []byte("d4:info" + strings.Repeat("l", 1_000_000)),
		"v2 only":            []byte("d4:infod9:file treede12:meta versioni2e4:name1:aee"),
	}
	for name, b := range cases {
		if got, err := Files(b); err == nil {
			t.Errorf("%s: accepted with %d files", name, len(got))
		}
	}
}

func FuzzFiles(f *testing.F) {
	f.Add(multi("Pack", entry("1", "01.mkv"), entry("2", "a", "b")))
	f.Add(torrent("6:lengthi42e4:name1:a"))
	f.Add([]byte("d4:infod6:pieces0:5:fileslee"))
	f.Fuzz(func(t *testing.T, b []byte) {
		files, err := Files(b)
		if err != nil {
			return
		}
		if len(files) == 0 || len(files) > MaxFiles {
			t.Fatalf("%d files", len(files))
		}
		for _, x := range files {
			if x.Size < 0 || strings.HasPrefix(x.Path, "/") || slices.Contains(strings.Split(x.Path, "/"), "..") {
				t.Fatalf("unsafe file %+v", x)
			}
		}
	})
}

func TestFilesMarksPadding(t *testing.T) {
	const b = "d4:infod5:filesl" +
		"d6:lengthi1e4:pathl1:aee" + "d4:attr1:p6:lengthi2e4:pathl1:xee" + "d6:lengthi3e4:pathl4:.pad1:3ee" + "e4:name1:n6:pieces0:ee"
	got, err := Files([]byte(b))
	if err != nil || len(got) != 3 || got[0].Pad || !got[1].Pad || !got[2].Pad {
		t.Errorf("Files = %+v, %v; want the last two marked as padding", got, err)
	}
}
