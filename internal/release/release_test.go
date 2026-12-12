// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"reflect"
	"testing"
)

// These names are not in the golden corpus. They check that the rules generalise beyond
// the cases they were written against.
func TestParseHeldOut(t *testing.T) {
	type want struct {
		title    string
		group    string
		season   int
		part     int
		episodes []float64
		version  int
		typ      Type
		year     int
		batch    bool
	}
	tests := []struct {
		name string
		want want
	}{
		{"S02E01-The Devil Screams in Sasazuka [308D4707].mkv",
			want{title: "", season: 2, episodes: []float64{1}}},
		{"S02E01-E02-Some Title [AB12CD34].mkv",
			want{title: "", season: 2, episodes: []float64{1, 2}}},
		{"S02E13-My Dream Home [C9DE2770].mkv",
			want{title: "", season: 2, episodes: []float64{13}}},
		{"Mushoku Tensei S02E13-My Dream Home [C9DE2770].mkv",
			want{title: "Mushoku Tensei", season: 2, episodes: []float64{13}}},
		{"[SubsPlease] Kimetsu no Yaiba - 05 (1080p) [ABCDEF12].mkv",
			want{title: "Kimetsu no Yaiba", group: "SubsPlease", episodes: []float64{5}}},
		{"[Erai-raws] Spy x Family Season 2 - 12 [1080p][Multiple Subtitle][ABCD1234]",
			want{title: "Spy x Family", group: "Erai-raws", season: 2, episodes: []float64{12}}},
		{"[HorribleSubs] Boku no Hero Academia - 88 [720p].mkv",
			want{title: "Boku no Hero Academia", group: "HorribleSubs", episodes: []float64{88}}},
		{"[Judas] Vinland Saga (Season 2) [1080p][HEVC x265 10bit][Multi-Subs] (Batch)",
			want{title: "Vinland Saga", group: "Judas", season: 2, batch: true}},
		{"[EMBER] Sono Bisque Doll wa Koi wo Suru S02E03 [1080p] [HEVC WEBRip] (My Dress-Up Darling Season 2)",
			want{title: "Sono Bisque Doll wa Koi wo Suru", group: "EMBER", season: 2, episodes: []float64{3}}},
		{"Frieren Beyond Journeys End S01E28 1080p CR WEB-DL AAC2.0 H 264-VARYG (Sousou no Frieren, Multi-Subs)",
			want{title: "Frieren Beyond Journeys End", group: "VARYG", season: 1, episodes: []float64{28}}},
		{"[Yameii] Wind Breaker - S02E05 [English Dub] [CR WEB-DL 1080p H264 AAC] [12345678]",
			want{title: "Wind Breaker", group: "Yameii", season: 2, episodes: []float64{5}}},
		{"[Anime Time] Dandadan (Season 1) [BD] [Dual Audio][1080p][HEVC 10bit x265][AAC][Eng Sub] [Batch]",
			want{title: "Dandadan", group: "Anime Time", season: 1, batch: true}},
		{"[DKB] Jujutsu Kaisen - S01E24 [1080p][HEVC x265 10bit][Multi-Subs][weekly]",
			want{title: "Jujutsu Kaisen", group: "DKB", season: 1, episodes: []float64{24}}},
		{"[Golumpa] Toradora! - 25 (OVA) [English Dub] [FuniDub 720p x264 AAC] [MKV] [ABCDEF12]",
			want{title: "Toradora!", group: "Golumpa", episodes: []float64{25}, typ: TypeOVA}},
		{"[Commie] Hyouka - 11.5 [BD 720p AAC] [ABCDEF12].mkv",
			want{title: "Hyouka", group: "Commie", episodes: []float64{11.5}, typ: TypeSpecial}},
		{"[Erai-raws] 2.5-jigen no Ririsa - 24 [1080p CR WEB-DL AVC AAC][MultiSub][ABCDEF12]",
			want{title: "2.5-jigen no Ririsa", group: "Erai-raws", episodes: []float64{24}}},
		{"[SubsPlease] Kono Subarashii Sekai ni Shukufuku wo! 3 - 11 (1080p) [ABCDEF12].mkv",
			want{title: "Kono Subarashii Sekai ni Shukufuku wo! 3", group: "SubsPlease", episodes: []float64{11}}},
		{"[ToonsHub] Dragon Ball DAIMA S01E20 1080p NF WEB-DL AAC2.0 H.264 (Multi-Subs)",
			want{title: "Dragon Ball DAIMA", group: "ToonsHub", season: 1, episodes: []float64{20}}},
		{"Kimi ni Todoke 3rd Season - 05 [1080p][ABCDEF12].mkv",
			want{title: "Kimi ni Todoke", season: 3, episodes: []float64{5}}},
		{"[Erai-raws] Kaijuu 8-gou 2nd Season - 01 [1080p CR WEB-DL AVC AAC][MultiSub][ABCDEF12]",
			want{title: "Kaijuu 8-gou", group: "Erai-raws", season: 2, episodes: []float64{1}}},
		{"[SubsPlease] 100-man no Inochi no Ue ni Ore wa Tatteiru - 12 (1080p) [ABCDEF12].mkv",
			want{title: "100-man no Inochi no Ue ni Ore wa Tatteiru", group: "SubsPlease", episodes: []float64{12}}},
		{"[Coalgirls] Clannad After Story (1920x1080 Blu-ray FLAC)",
			want{title: "Clannad After Story", group: "Coalgirls", batch: true}},
		{"[SubsPlease] Bleach - Sennen Kessen-hen - Soukoku-tan - 01 (1080p) [ABCDEF12].mkv",
			want{title: "Bleach - Sennen Kessen-hen - Soukoku-tan", group: "SubsPlease", episodes: []float64{1}}},
		{"[Some-Stuffs]_Pocket_Monster_Diamond_Pearl_035_(1280x720)_[ABCDEF12].mp4",
			want{title: "Pocket Monster Diamond Pearl", group: "Some-Stuffs", episodes: []float64{35}}},
		{"[SubsPlease] Shikanoko Nokonoko Koshitantan - 01v2 (1080p) [ABCDEF12].mkv",
			want{title: "Shikanoko Nokonoko Koshitantan", group: "SubsPlease", episodes: []float64{1}, version: 2}},
		{"One Punch Man S03E01 1080p WEB H264-SENPAI",
			want{title: "One Punch Man", group: "SENPAI", season: 3, episodes: []float64{1}}},
		{"[Erai-raws] Dungeon Meshi - 01 ~ 24 [1080p][Multiple Subtitle]",
			want{title: "Dungeon Meshi", group: "Erai-raws", episodes: []float64{1, 24}, batch: true}},
		{"[Judas] Naruto Shippuden (Season 01-21) [1080p][HEVC x265 10bit][Dual-Audio][Multi-Subs] (Batch)",
			want{title: "Naruto Shippuden", group: "Judas", season: 1, batch: true}},
		{"[ASW] Mahoutsukai no Yome S2 - 24 [1080p HEVC x265 10Bit][AAC]",
			want{title: "Mahoutsukai no Yome", group: "ASW", season: 2, episodes: []float64{24}}},
		{"[Erai-raws] Tsuki ga Michibiku Isekai Douchuu 2nd Season - 25 END [1080p][Multiple Subtitle]",
			want{title: "Tsuki ga Michibiku Isekai Douchuu", group: "Erai-raws", season: 2, episodes: []float64{25}}},
		{"[SubsPlease] Mushoku Tensei S2 - 00 (1080p) [ABCDEF12].mkv",
			want{title: "Mushoku Tensei", group: "SubsPlease", season: 2, episodes: []float64{0}}},
		{"[ANE] Yosuga no Sora - Ep01 [BDRip 1080p x264 FLAC]",
			want{title: "Yosuga no Sora", group: "ANE", episodes: []float64{1}}},
		{"[Kawaiika-Raws] Toaru Kagaku no Railgun T 01 [BDRip 1920x1080 HEVC FLAC].mkv",
			want{title: "Toaru Kagaku no Railgun T", group: "Kawaiika-Raws", episodes: []float64{1}}},
		{"Akira (1988) [BDRip 1080p x265 10bit FLAC]",
			want{title: "Akira", year: 1988}},
		{"[Ohys-Raws] Kanojo, Okarishimasu 3rd Season - 12 END (MBS 1280x720 x264 AAC).mp4",
			want{title: "Kanojo, Okarishimasu", group: "Ohys-Raws", season: 3, episodes: []float64{12}}},
		{"Ijiranaide, Nagatoro-san - 2nd Attack - 01 [1080p].mkv",
			want{title: "Ijiranaide, Nagatoro-san - 2nd Attack", episodes: []float64{1}}},
		{"[Erai-raws] Ore no Imouto ga Konna ni Kawaii Wake ga Nai. 2 - 13 [1080p]",
			want{title: "Ore no Imouto ga Konna ni Kawaii Wake ga Nai. 2", group: "Erai-raws", episodes: []float64{13}}},
		{"[Lilith-Raws] Kage no Jitsuryokusha ni Naritakute! S02 - 01 [Baha][WEB-DL][1080p][AVC AAC][CHT][MP4]",
			want{title: "Kage no Jitsuryokusha ni Naritakute!", group: "Lilith-Raws", season: 2, episodes: []float64{1}}},
		{"[Erai-raws] Sword Art Online - Alicization - War of Underworld - 23 [1080p].mkv",
			want{title: "Sword Art Online - Alicization - War of Underworld", group: "Erai-raws", episodes: []float64{23}}},
		{"[Anime Time] Hunter x Hunter (2011) [BD] [Dual Audio][1080p][HEVC 10bit x265][AAC][Eng Sub] [Batch]",
			want{title: "Hunter x Hunter", group: "Anime Time", year: 2011, batch: true}},
		{"[SubsPlease] Dr. Stone - New World - 11 (1080p)",
			want{title: "Dr. Stone - New World", group: "SubsPlease", episodes: []float64{11}}},
		{"[GJM] Sounan Desu ka - 12 (BD 1080p) [ABCDEF12]",
			want{title: "Sounan Desu ka", group: "GJM", episodes: []float64{12}}},
		{"[Ohys-Raws] Steins;Gate 0 - 23 END (AT-X 1280x720 x264 AAC).mp4",
			want{title: "Steins;Gate 0", group: "Ohys-Raws", episodes: []float64{23}}},
		{"[Erai-raws] Kusuriya no Hitorigoto 2nd Season - 01 ~ 24 [1080p][Multiple Subtitle] [ENG]",
			want{title: "Kusuriya no Hitorigoto", group: "Erai-raws", season: 2, episodes: []float64{1, 24}, batch: true}},
		{"[SubsPlease] Mob Psycho 100 III - 01 (1080p) [ABCDEF12].mkv",
			want{title: "Mob Psycho 100 III", group: "SubsPlease", episodes: []float64{1}}},
		{"[SubsPlease] Boku no Kokoro no Yabai Yatsu S2 - 13 (1080p) [ABCDEF12].mkv",
			want{title: "Boku no Kokoro no Yabai Yatsu", group: "SubsPlease", season: 2, episodes: []float64{13}}},
		{"[Erai-raws] Shingeki no Kyojin - The Final Season Part 2 - 12 [1080p]",
			want{title: "Shingeki no Kyojin - The Final Season", group: "Erai-raws", part: 2, episodes: []float64{12}}},
		{"[SubsPlease] Kaguya-sama wa Kokurasetai S3 - 13 (1080p) [ABCDEF12].mkv",
			want{title: "Kaguya-sama wa Kokurasetai", group: "SubsPlease", season: 3, episodes: []float64{13}}},
		{"[EMBER] Kimi no Na wa. (2016) [1080p] [Dual Audio HEVC BDRip] (Your Name.) (Movie)",
			want{title: "Kimi no Na wa.", group: "EMBER", year: 2016, typ: TypeMovie}},
		{"[Erai-raws] Kimetsu no Yaiba - Hashira Geiko-hen - 08 END [1080p CR WEB-DL AVC AAC][MultiSub][ABCDEF12]",
			want{title: "Kimetsu no Yaiba - Hashira Geiko-hen", group: "Erai-raws", episodes: []float64{8}}},
		{"[ToonsHub] Solo Leveling S01E01-E12 1080p CR WEB-DL DUAL AAC2.0 H.264 (Ore dake Level Up na Ken, Dual-Audio, Multi-Subs) [BATCH]",
			want{title: "Solo Leveling", group: "ToonsHub", season: 1, episodes: []float64{1, 12}, batch: true}},
		{"[SubsPlease] Ao no Exorcist - Shimane Illuminati-hen - 12 (1080p) [ABCDEF12].mkv",
			want{title: "Ao no Exorcist - Shimane Illuminati-hen", group: "SubsPlease", episodes: []float64{12}}},
		{"[LostYears] Vinland Saga - S02E24 (WEB 1080p x264 10-bit AAC) [Dual-Audio] | Vinland Saga Season 2 - 48",
			want{title: "Vinland Saga", group: "LostYears", season: 2, episodes: []float64{24}}},
		{"[Nekomoe kissaten] Bocchi the Rock! - 05 [WebRip 1080p HEVC-10bit AAC ASSx2].mkv",
			want{title: "Bocchi the Rock!", group: "Nekomoe kissaten", episodes: []float64{5}}},
		{"[SubsPlease] Tensei shitara Dainana Ouji Datta node S2 - 03 (1080p) [ABCDEF12].mkv",
			want{title: "Tensei shitara Dainana Ouji Datta node", group: "SubsPlease", season: 2, episodes: []float64{3}}},
		{"[Erai-raws] Ninja Kamui - 01 ~ 13 [1080p][Multiple Subtitle][BATCH]",
			want{title: "Ninja Kamui", group: "Erai-raws", episodes: []float64{1, 13}, batch: true}},
		{"[SubsPlease] Ranma 1-2 (2024) - 12 (1080p) [ABCDEF12].mkv",
			want{title: "Ranma 1-2", group: "SubsPlease", year: 2024, episodes: []float64{12}}},
		{"[Erai-raws] Overlord IV - 01 ~ 13 [1080p][BATCH]",
			want{title: "Overlord IV", group: "Erai-raws", episodes: []float64{1, 13}, batch: true}},
		{"[SubsPlease] Dandadan - 13 (1080p) [ABCDEF12].mkv",
			want{title: "Dandadan", group: "SubsPlease", episodes: []float64{13}}},
		{"[SubsPlease] Ore wa Subete wo Parry suru - 07 (1080p) [ABCDEF12].mkv",
			want{title: "Ore wa Subete wo Parry suru", group: "SubsPlease", episodes: []float64{7}}},
		{"[SubsPlease] Fairy Tail - 100 Years Quest - 25 (1080p) [ABCDEF12].mkv",
			want{title: "Fairy Tail - 100 Years Quest", group: "SubsPlease", episodes: []float64{25}}},
		{"[SubsPlease] Gekijouban Jujutsu Kaisen 0 (1080p) [ABCDEF12].mkv",
			want{title: "Gekijouban Jujutsu Kaisen 0", group: "SubsPlease", typ: TypeMovie}},
		{"【喵萌奶茶屋】★01月新番★[葬送的芙莉莲 / Sousou no Frieren][29][1080p][简日双语]",
			want{title: "Sousou no Frieren", group: "喵萌奶茶屋", episodes: []float64{29}}},
		{"[ANi] 葬送的芙莉蓮 - 29 [1080P][Baha][WEB-DL][AAC AVC][CHT][MP4]",
			want{title: "葬送的芙莉蓮", group: "ANi", episodes: []float64{29}}},
		{"[SubsPlease] 22 7 - 12 (1080p)",
			want{title: "22 7", group: "SubsPlease", episodes: []float64{12}}},
		{"[SubsPlease] Tokyo 24-ku - 12 (1080p) [ABCDEF12].mkv",
			want{title: "Tokyo 24-ku", group: "SubsPlease", episodes: []float64{12}}},
		{"[EMBER] One Piece (1999) (Season 21) [1080p] [HEVC WEBRip] (Wano Country Arc) (Batch)",
			want{title: "One Piece", group: "EMBER", season: 21, year: 1999, batch: true}},
		{"[Erai-raws] Kami-tachi ni Hirowareta Otoko 2 - 12 END [1080p]",
			want{title: "Kami-tachi ni Hirowareta Otoko 2", group: "Erai-raws", episodes: []float64{12}}},
		{"[Mysteria] Ghost in the Shell - Stand Alone Complex 2nd GIG - 01 [BD 1080p]",
			want{title: "Ghost in the Shell - Stand Alone Complex 2nd GIG", group: "Mysteria", episodes: []float64{1}}},
		{"Dan Da Dan S01E01 That's How Love Starts, Ya Know 1080p NF WEB-DL DDP5.1 H 264-VARYG",
			want{title: "Dan Da Dan", group: "VARYG", season: 1, episodes: []float64{1}}},
		{"[Cattleya] Sakamoto Days - S01E05 - The Assassin (CR WEB-DL 1080p AAC H264) [ABCDEF12]",
			want{title: "Sakamoto Days", group: "Cattleya", season: 1, episodes: []float64{5}}},
		{"Sousou.no.Frieren.S01.1080p.BluRay.FLAC2.0.x264-DTOne",
			want{title: "Sousou no Frieren", group: "DTOne", season: 1, batch: true}},
		{"[SubsPlease] Haikyuu!! Movie - Gomisuteba no Kessen (1080p) [ABCDEF12].mkv",
			want{title: "Haikyuu!! Movie - Gomisuteba no Kessen", group: "SubsPlease", typ: TypeMovie}},
		{"[EMBER] Chainsaw Man - The Movie: Reze Arc (2025) [1080p] [HEVC WEBRip] (Movie)",
			want{title: "Chainsaw Man - The Movie: Reze Arc", group: "EMBER", typ: TypeMovie, year: 2025}},
		{"[SubsPlease] Ore dake Level Up na Ken S2 - Arise from the Shadow - 13 (1080p) [ABCDEF12].mkv",
			want{title: "Ore dake Level Up na Ken", group: "SubsPlease", season: 2, episodes: []float64{13}}},
		{"[Erai-raws] NieR Automata Ver1.1a Part 2 - 12 [1080p]",
			want{title: "NieR Automata Ver1.1a", group: "Erai-raws", part: 2, episodes: []float64{12}}},
		{"[Erai-raws] Kimi to Boku no Saigo no Senjou, Aruiwa Sekai ga Hajimaru Seisen Season II - 01 [1080p]",
			want{title: "Kimi to Boku no Saigo no Senjou, Aruiwa Sekai ga Hajimaru Seisen", group: "Erai-raws", season: 2, episodes: []float64{1}}},
		{"[HorribleSubs] Shingeki no Kyojin S3 - 59 [1080p].mkv",
			want{title: "Shingeki no Kyojin", group: "HorribleSubs", season: 3, episodes: []float64{59}}},
		{"[Erai-raws] 7-nin no Nakama to Isekai Seikatsu - 01 [1080p]",
			want{title: "7-nin no Nakama to Isekai Seikatsu", group: "Erai-raws", episodes: []float64{1}}},
		{"[ASW] Ao no Hako - 01-25 [1080p HEVC x265 10Bit][AAC] (Batch)",
			want{title: "Ao no Hako", group: "ASW", episodes: []float64{1, 25}, batch: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := Parse(tt.name)
			got := want{
				title: in.Title, group: in.Group, season: in.Season, part: in.Part,
				episodes: episodesOf(in), version: in.Version, typ: in.Type, year: in.Year, batch: in.IsBatch,
			}
			w := tt.want
			if w.version == 0 {
				w.version = 1
			}
			if !reflect.DeepEqual(got, w) {
				t.Errorf("Parse(%q)\n got  %+v\n want %+v", tt.name, got, w)
			}
		})
	}
}

func TestParseFields(t *testing.T) {
	in := Parse("[SubsPlease] Sousou no Frieren S2 - 10v2 (1080p) [7d35515e].mkv")
	if in.Checksum != "7D35515E" || in.Extension != "mkv" || in.Resolution != 1080 || in.Version != 2 {
		t.Errorf("got %+v", in)
	}
	in = Parse("[Kaizoku] Jujutsu Kaisen - 48 (WEB 1080p HEVC EAC-3) [A8D631E4] (Season 3)")
	if in.Source != SourceWeb || !reflect.DeepEqual(in.VideoTerms, []string{"HEVC"}) || in.Season != 3 {
		t.Errorf("got %+v", in)
	}
	in = Parse("[LostYears] My Happy Marriage - S02E07 (WEB 1080p) | (Watashi no Shiawase na Kekkon - 20)")
	if in.EpisodeAlt != 20 || !reflect.DeepEqual(in.AltTitles, []string{"Watashi no Shiawase na Kekkon"}) {
		t.Errorf("got %+v", in)
	}
}

func TestParseCinemaRecording(t *testing.T) {
	for name, tag := range map[string]string{
		"[Group] Film [720p CAM V1]":                 "CAM",
		"[Group] Film [1080p][CAM]":                  "CAM",
		"Film.2026.HDTS.x264":                        "HDTS",
		"Film (TELESYNC)":                            "TELESYNC",
		"Film 2026 TS 1080p":                         "TS",
		"[Group] Film [TC][720p]":                    "TC",
		"[Group] Film [Telecine][720p]":              "TELECINE",
		"[Group] Film [CAMRip][720p]":                "CAMRIP",
		"[Group] Film [1080p HDCAM]":                 "HDCAM",
		"[Group] Film [BD 1080p CAM]":                "CAM",
		"[Group] Film [Remux 1080p] [Group2] [HDTS]": "HDTS",
		"[Group] Film [CAM-Rip][720p]":               "CAMRIP",
		"Film.2026.hd-ts.x264":                       "HDTS",
		"Film 2026 TS-1080p":                         "TS",
	} {
		if in := Parse(name); in.Source != SourceCinema || in.Recording != tag {
			t.Errorf("%q: source %v recording %q, want cinema %q", name, in.Source, in.Recording, tag)
		}
	}
	for name, want := range map[string]Source{
		"[Group] Camp Show - 03 [1080p]":      SourceUnknown,
		"[TSGroup] Show - 03":                 SourceUnknown,
		"[Cam Group] Show - 03 [1080p]":       SourceUnknown,
		"[Group] Show - 03 [1080p].ts":        SourceUnknown,
		"Show - 03 [1080p].ts":                SourceUnknown,
		"[Group] Show Cam - 03 [1080p]":       SourceUnknown,
		"[Group] Hits-Show - 03 [1080p]":      SourceUnknown,
		"[Group] Show - 03 [1080p].TS":        SourceUnknown,
		"[Group] Film [WEB 1080p]":            SourceWeb,
		"[Group] Film [BD 1080p]":             SourceBD,
		"[Group] Film [1080p WEB-DL][Ts Cam]": SourceWeb,
	} {
		if in := Parse(name); in.Source != want || in.Recording != "" {
			t.Errorf("%q: source %v recording %q, want %v", name, in.Source, in.Recording, want)
		}
	}
}

func TestParseDegenerate(t *testing.T) {
	for _, name := range []string{"", " ", "[", "]", "()", "[]", "-", "|", "/ / /", "+", "[a", "第话", "S", "S01E", "01-", "..."} {
		in := Parse(name)
		if in.Version != 1 {
			t.Errorf("Parse(%q).Version = %d", name, in.Version)
		}
	}
}

func TestTypeAndSourceStrings(t *testing.T) {
	for typ, s := range map[Type]string{TypeTV: "tv", TypeMovie: "movie", TypeOVA: "ova", TypeONA: "ona", TypeSpecial: "special"} {
		if typ.String() != s {
			t.Errorf("%d.String() = %q, want %q", typ, typ.String(), s)
		}
	}
	for src, s := range map[Source]string{SourceUnknown: "", SourceBD: "bd", SourceWeb: "web", SourceDVD: "dvd", SourceTV: "tv", SourceLD: "ld"} {
		if src.String() != s {
			t.Errorf("%d.String() = %q, want %q", src, src.String(), s)
		}
	}
}

func BenchmarkParse(b *testing.B) {
	cases := loadCorpus(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Parse(cases[i%len(cases)].Name)
	}
}

func TestEpisodeTitle(t *testing.T) {
	tests := []struct{ name, title, epTitle string }{
		{"[Anime Time] Kaiju No. 8 (Kaijuu 8-gou) - Hoshina's Day Off [1080p][HEVC 10bit x265][AAC][Dual-Audio] [Multi Sub]", "Kaiju No. 8", "Hoshina's Day Off"},
		{"[SubsPlease] Sousou no Frieren S2 - 10 (1080p) [7D35515E].mkv", "Sousou no Frieren", ""},
		{"[Erai-raws] Steins Gate 0 - Special [1080p].mkv", "Steins Gate 0", ""},
		{"[Erai-raws] Shingeki no Kyojin: Kanketsu-hen - The Last Attack - Movie [720p CR WEB-DL AVC EAC3][MultiSub][56FA4EDF]", "Shingeki no Kyojin: Kanketsu-hen - The Last Attack", ""},
		{"[Erai-raws] Bocchi the Rock! - Recap Part 1 [720p CR WEB-DL AVC EAC3][MultiSub][CFF56779]", "Bocchi the Rock!", ""},
	}
	for _, tt := range tests {
		in := Parse(tt.name)
		if in.Title != tt.title || in.EpisodeTitle != tt.epTitle {
			t.Errorf("%s: title %q, episode title %q; want %q, %q", tt.name, in.Title, in.EpisodeTitle, tt.title, tt.epTitle)
		}
	}
}
