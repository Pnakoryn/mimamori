// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
)

func TestPathMap(t *testing.T) {
	tests := []struct {
		name         string
		maps         []config.PathMapping
		local        string
		wantRemote   string
		remote       string
		wantLocalOut string
	}{
		{
			name:         "posix to posix",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: "/downloads/anime"}},
			local:        "/mnt/anime/Frieren",
			wantRemote:   "/downloads/anime/Frieren",
			remote:       "/downloads/anime/Frieren/S01",
			wantLocalOut: "/mnt/anime/Frieren/S01",
		},
		{
			name:         "exact root and trailing slashes",
			maps:         []config.PathMapping{{Local: "/mnt/anime/", Remote: "/downloads/anime/"}},
			local:        "/mnt/anime",
			wantRemote:   "/downloads/anime",
			remote:       "/downloads/anime/",
			wantLocalOut: "/mnt/anime",
		},
		{
			name:         "prefix must end on a component boundary",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: "/d/a"}},
			local:        "/mnt/anime-old/x",
			wantRemote:   "/mnt/anime-old/x",
			remote:       "/d/ab/x",
			wantLocalOut: "/d/ab/x",
		},
		{
			name:         "windows drive remote with backslashes",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: `D:\Anime`}},
			local:        "/mnt/anime/Frieren",
			wantRemote:   `D:\Anime\Frieren`,
			remote:       `D:\Anime\Frieren\Season 1`,
			wantLocalOut: "/mnt/anime/Frieren/Season 1",
		},
		{
			name:         "windows remote is case-insensitive",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: `D:\Anime`}},
			local:        "/mnt/anime/X",
			wantRemote:   `D:\Anime\X`,
			remote:       `d:\anime\X`,
			wantLocalOut: "/mnt/anime/X",
		},
		{
			name:         "windows remote with forward slashes",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: "E:/Media/Anime"}},
			local:        "/mnt/anime/X",
			wantRemote:   `E:\Media\Anime\X`,
			remote:       "E:/Media/Anime/X/Y",
			wantLocalOut: "/mnt/anime/X/Y",
		},
		{
			name:         "windows UNC remote",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: `\\nas\share\anime`}},
			local:        "/mnt/anime/X",
			wantRemote:   `\\nas\share\anime\X`,
			remote:       `\\nas\share\anime\X\Y`,
			wantLocalOut: "/mnt/anime/X/Y",
		},
		{
			name:         "windows local too",
			maps:         []config.PathMapping{{Local: `C:\Library`, Remote: "/data"}},
			local:        `C:\Library\Show`,
			wantRemote:   "/data/Show",
			remote:       "/data/Show/Ep",
			wantLocalOut: `C:\Library\Show\Ep`,
		},
		{
			name: "longest prefix wins",
			maps: []config.PathMapping{
				{Local: "/mnt", Remote: "/a"},
				{Local: "/mnt/anime", Remote: "/b"},
			},
			local:        "/mnt/anime/X",
			wantRemote:   "/b/X",
			remote:       "/b/X",
			wantLocalOut: "/mnt/anime/X",
		},
		{
			name:         "unmapped paths pass through",
			maps:         []config.PathMapping{{Local: "/mnt/anime", Remote: "/d"}},
			local:        "/other/X",
			wantRemote:   "/other/X",
			remote:       "/elsewhere/X",
			wantLocalOut: "/elsewhere/X",
		},
		{
			name:         "no mappings",
			local:        "/mnt/anime/X",
			wantRemote:   "/mnt/anime/X",
			remote:       `D:\X`,
			wantLocalOut: `D:\X`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pm := NewPathMap(tt.maps)
			if got := pm.ToRemote(tt.local); got != tt.wantRemote {
				t.Errorf("ToRemote(%q) = %q, want %q", tt.local, got, tt.wantRemote)
			}
			if got := pm.ToLocal(tt.remote); got != tt.wantLocalOut {
				t.Errorf("ToLocal(%q) = %q, want %q", tt.remote, got, tt.wantLocalOut)
			}
		})
	}
}

func TestSeriesTag(t *testing.T) {
	if got := SeriesTag(154587); got != "mimamori-154587" {
		t.Errorf("SeriesTag = %q", got)
	}
}
