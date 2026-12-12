// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

package demo

import "github.com/Pnakoryn/mimamori/internal/store"

// show is one series of the demo catalogue. Titles are real series names; everything else
// (counts, progress, what is on disk) is made up to show a state of the UI.
type show struct {
	ID       int64 // also the AniList ID
	Title    string
	English  string
	Format   string
	Year     int
	List     string // CURRENT, PLANNING, PAUSED, COMPLETED or DROPPED
	Episodes int
	// Day and Hour are the weekly airing slot (UTC) of a series that airs: Day 1 is the Monday
	// of the week the seed runs in, 7 its Sunday; 0 is a series that does not air. Aired are
	// the episodes out when the seed runs: the last one came out in this week's slot when that
	// has passed (the next one airs a week later), else a week before it (the next one airs in it).
	Day, Hour, Aired int
	// NotYet is a series that starts in three weeks.
	NotYet   bool
	Progress int
	// Folder is the library folder and Disk the episodes with a file in it ("" and 0: none).
	Folder string
	Group  string
	Disk   int
	// Unmonitored series are in the catalogue but not searched.
	Unmonitored bool
}

// shows is the catalogue: every list status, one airing slot on each day of the week, a long
// series, a movie, a special, one series without a library folder (it needs attention).
var shows = []show{
	{ID: 154587, Title: "Sousou no Frieren", English: "Frieren: Beyond Journey's End", Format: "TV", Year: 2026, List: "CURRENT",
		Episodes: 28, Day: 1, Hour: 15, Aired: 13, Progress: 6, Folder: "Sousou no Frieren", Group: "SubsPlease", Disk: 7},
	{ID: 171018, Title: "Dandadan", English: "DAN DA DAN", Format: "TV", Year: 2026, List: "CURRENT",
		Episodes: 12, Day: 2, Hour: 16, Aired: 6, Progress: 5, Folder: "Dandadan", Group: "SubsPlease", Disk: 6},
	{ID: 161645, Title: "Kusuriya no Hitorigoto", English: "The Apothecary Diaries", Format: "TV", Year: 2026, List: "CURRENT",
		Episodes: 24, Day: 3, Hour: 17, Aired: 10, Progress: 8, Folder: "Kusuriya no Hitorigoto", Group: "Erai-raws", Disk: 8},
	{ID: 140960, Title: "Spy x Family", English: "SPY x FAMILY", Format: "TV", Year: 2026, List: "PAUSED",
		Episodes: 13, Day: 4, Hour: 15, Aired: 6, Progress: 3, Folder: "Spy x Family", Group: "SubsPlease", Disk: 4},
	{ID: 153288, Title: "Kaijuu 8-gou", English: "Kaiju No. 8", Format: "TV", Year: 2026, List: "CURRENT",
		Episodes: 12, Day: 5, Hour: 14, Aired: 3},
	{ID: 108632, Title: "Re:Zero kara Hajimeru Isekai Seikatsu", English: "Re:ZERO -Starting Life in Another World-", Format: "TV",
		Year: 2026, List: "CURRENT", Episodes: 16, Day: 6, Hour: 13, Aired: 4, Progress: 2,
		Folder: "ReZero kara Hajimeru Isekai Seikatsu", Group: "SubsPlease", Disk: 3},
	{ID: 127230, Title: "Chainsaw Man", Format: "TV", Year: 2026, List: "PLANNING",
		Episodes: 12, Day: 7, Hour: 16, Aired: 4},
	{ID: 172463, Title: "Jujutsu Kaisen: Shimetsu Kaiyuu", English: "JUJUTSU KAISEN: The Culling Game", Format: "TV", Year: 2027,
		List: "PLANNING", Episodes: 12, NotYet: true},
	{ID: 11061, Title: "Hunter x Hunter (2011)", English: "Hunter x Hunter (2011)", Format: "TV", Year: 2011, List: "COMPLETED",
		Episodes: 148, Progress: 148, Folder: "Hunter x Hunter (2011)", Group: "Judas", Disk: 148},
	{ID: 130003, Title: "Bocchi the Rock!", English: "BOCCHI THE ROCK!", Format: "TV", Year: 2022, List: "COMPLETED",
		Episodes: 12, Progress: 12, Folder: "Bocchi the Rock!", Group: "SubsPlease", Disk: 12},
	{ID: 21519, Title: "Kimi no Na wa.", English: "Your Name.", Format: "MOVIE", Year: 2016, List: "COMPLETED",
		Episodes: 1, Progress: 1, Folder: "Kimi no Na wa", Group: "MTBB", Disk: 1},
	{ID: 457, Title: "Mushishi", English: "MUSHI-SHI", Format: "TV", Year: 2005, List: "PAUSED",
		Episodes: 26, Progress: 10, Folder: "Mushishi", Group: "Judas", Disk: 10},
	{ID: 101348, Title: "Vinland Saga", English: "Vinland Saga", Format: "TV", Year: 2019, List: "DROPPED",
		Episodes: 24, Progress: 5, Folder: "Vinland Saga", Group: "Erai-raws", Disk: 5, Unmonitored: true},
	{ID: 21827, Title: "Violet Evergarden: Kitto \"Ai\" wo Shiru Hi ga Kuru no Darou", English: "Violet Evergarden: Special",
		Format: "SPECIAL", Year: 2018, List: "PLANNING", Episodes: 1},
}

// unmappedFolder is a library folder no series claims; the scan suggests Mushishi for it.
const unmappedFolder = "Mushishi Zoku Shou"

// download is one row of the download archive. Pct is what the demo download client reports
// for an active one.
type download struct {
	Series int64
	Ep     int
	State  store.DownloadState
	Pct    int
	// AgoMin is how many minutes before the seed it was added; finished ones took 20 minutes.
	AgoMin int
	Error  string
}

// downloads holds every download state. Frieren 8 finished but has no file (deleted: the
// grid shows it as removed), Kusuriya 10 failed and is wanted again.
var downloads = []download{
	{Series: 154587, Ep: 11, State: store.DownloadDownloading, Pct: 62, AgoMin: 25},
	{Series: 108632, Ep: 4, State: store.DownloadDownloading, Pct: 18, AgoMin: 12},
	{Series: 161645, Ep: 9, State: store.DownloadQueued, AgoMin: 5},
	{Series: 140960, Ep: 5, State: store.DownloadStalled, Pct: 41, AgoMin: 60 * 26},
	{Series: 171018, Ep: 6, State: store.DownloadCompleted, AgoMin: 60 * 3},
	{Series: 154587, Ep: 7, State: store.DownloadCompleted, AgoMin: 60 * 7},
	{Series: 161645, Ep: 8, State: store.DownloadCompleted, AgoMin: 60 * 28},
	{Series: 108632, Ep: 3, State: store.DownloadCompleted, AgoMin: 60 * 50},
	{Series: 154587, Ep: 8, State: store.DownloadCompleted, AgoMin: 60 * 24 * 9},
	{Series: 161645, Ep: 10, State: store.DownloadFailed, AgoMin: 60 * 5,
		Error: "the client reported an error: no space left on device"},
}

// mark is an episode a person skipped or blocked.
type mark struct {
	Series int64
	Ep     int
	Block  bool
	Reason string
}

var marks = []mark{
	{Series: 154587, Ep: 9, Reason: "recap episode"},
	{Series: 154587, Ep: 10, Block: true, Reason: "wait for the BD"},
	{Series: 140960, Ep: 6, Reason: "recap episode"},
}

// pick is a release in the approval queue.
type pick struct {
	Series  int64
	Ep      int
	Group   string
	SizeMB  int64
	Seeders int
	Status  store.ApprovalStatus
	Reasons []string
}

var picks = []pick{
	{Series: 154587, Ep: 12, Group: "SubsPlease", SizeMB: 1420, Seeders: 812, Status: store.ApprovalPending,
		Reasons: []string{"ranked 1st of 4: group rank 1 vs 3 (SubsPlease vs Erai-raws)", "source: subsplease", "picked: best release for episode 12"}},
	{Series: 153288, Ep: 3, Group: "SubsPlease", SizeMB: 1390, Seeders: 344, Status: store.ApprovalPending,
		Reasons: []string{"ranked 1st of 2: resolution 1080p vs 720p (preference 1 vs 2)", "source: nyaa", "picked: best release for episode 3"}},
	{Series: 161645, Ep: 10, Group: "Erai-raws", SizeMB: 1105, Seeders: 97, Status: store.ApprovalPending,
		Reasons: []string{"ranked 1st of 3: seeders 97 vs 12", "source: nyaa", "picked: replaces the release that failed"}},
	{Series: 171018, Ep: 6, Group: "SubsPlease", SizeMB: 1377, Seeders: 1203, Status: store.ApprovalApproved,
		Reasons: []string{"ranked 1st of 5: group rank 1 vs 3 (SubsPlease vs Erai-raws)", "source: subsplease"}},
	{Series: 140960, Ep: 5, Group: "ASW", SizeMB: 310, Seeders: 58, Status: store.ApprovalRejected,
		Reasons: []string{"ranked 1st of 1", "source: nyaa"}},
}

// verdict is what a run decided about one release.
type verdict struct {
	Series  int64 // 0: the release was not identified
	Title   string
	Verdict string
	Reasons []string
}

// run is one finished run of the history, HoursAgo before the seed.
type run struct {
	Kind     string
	HoursAgo int
	Secs     int // how long it took
	Error    string
	Verdicts []verdict
}

// runs are the history, oldest first: picks, rejections for different reasons, an episode a
// gate held, and one run that failed.
var runs = []run{
	{Kind: "feeds", HoursAgo: 74, Secs: 6},
	{Kind: "sync", HoursAgo: 57, Secs: 3},
	{Kind: "run", HoursAgo: 50, Secs: 41, Verdicts: []verdict{
		{Series: 108632, Title: "[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 03 (1080p) [5A1C77E0].mkv", Verdict: store.VerdictPicked,
			Reasons: []string{"ranked 1st of 2: resolution 1080p vs 720p (preference 1 vs 2)", "source: subsplease", "picked: best release for episode 3"}},
		{Series: 108632, Title: "[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 03 (720p) [0B9D21F4].mkv", Verdict: store.VerdictRejected,
			Reasons: []string{"ranked 2nd of 2: resolution 720p vs 1080p (preference 2 vs 1)"}},
	}},
	{Kind: "backfill", HoursAgo: 33, Secs: 95},
	{Kind: "feeds", HoursAgo: 28, Secs: 9, Verdicts: []verdict{
		{Series: 161645, Title: "[Erai-raws] Kusuriya no Hitorigoto - 08 [1080p][Multiple Subtitle][7C3E90AA].mkv", Verdict: store.VerdictPicked,
			Reasons: []string{"ranked 1st of 3: group rank 3 vs 4 (Erai-raws vs MTBB)", "source: nyaa", "picked: best release for episode 8"}},
	}},
	{Kind: "sync", HoursAgo: 9, Secs: 61, Error: "anilist: 429 Too Many Requests, retry after 60 s"},
	{Kind: "run", HoursAgo: 5, Secs: 52, Verdicts: []verdict{
		{Series: 154587, Title: "[SubsPlease] Sousou no Frieren - 11 (1080p) [D41F8B02].mkv", Verdict: store.VerdictPicked,
			Reasons: []string{"ranked 1st of 4: group rank 1 vs 3 (SubsPlease vs Erai-raws)", "source: subsplease", "picked: best release for episode 11"}},
		{Series: 154587, Title: "[Erai-raws] Sousou no Frieren - 11 [1080p][HEVC][6E02C1D9].mkv", Verdict: store.VerdictRejected,
			Reasons: []string{"ranked 2nd of 4: group rank 3 vs 1 (Erai-raws vs SubsPlease)"}},
		{Series: 154587, Title: "[Yameii] Frieren - Beyond Journey's End - S01E11 [English Dub] [CR WEB-DL 1080p] [A9C4E771].mkv", Verdict: store.VerdictRejected,
			Reasons: []string{"rejected: Japanese audio not met (audio: English)"}},
		{Series: 154587, Title: "[NoobSubs] Sousou no Frieren - 11 (480p) [11B0C3F5].mkv", Verdict: store.VerdictRejected,
			Reasons: []string{"rejected: minimum resolution (resolution 480p < 720p)"}},
		{Series: 161645, Title: "[Erai-raws] Kusuriya no Hitorigoto - 09 [1080p][Multiple Subtitle][2F6A0D13].mkv", Verdict: store.VerdictPicked,
			Reasons: []string{"ranked 1st of 2: seeders 431 vs 80", "source: nyaa", "picked: best release for episode 9"}},
		{Series: 140960, Title: "[SubsPlease] Spy x Family - 05 (1080p) [C0FFEE42].mkv", Verdict: store.VerdictSkipped,
			Reasons: []string{"ranked 1st of 2: group rank 1 vs 4 (SubsPlease vs MTBB)", "source: subsplease", "run cap: at most 2 downloads per run"}},
		{Series: 127230, Title: "[SubsPlease] Chainsaw Man - 04 (1080p) [77D2A6B8].mkv", Verdict: store.VerdictSkipped,
			Reasons: []string{"ranked 1st of 1", "source: subsplease", "not dispatched: free space is low (38 GiB free, 50 GiB wanted)"}},
		{Title: "[Kaleido-subs] Mahou Shoujo ni Akogarete - Vol.1 [BD 1080p][3B5D9E20]", Verdict: store.VerdictRejected,
			Reasons: []string{"no series matched"}},
	}},
	{Kind: "feeds", HoursAgo: 1, Secs: 5},
}

// event is one row of the activity log, HoursAgo before the seed.
type event struct {
	HoursAgo                                 int
	Actor, Via, Action, Target, Args, Result string
}

var events = []event{
	{HoursAgo: 72, Actor: "admin", Via: "ui", Action: "series.follow", Target: "series:153288", Args: `{"status":"CURRENT"}`, Result: "ok"},
	{HoursAgo: 49, Actor: "admin", Via: "ui", Action: "series.skip", Target: "series:154587", Args: `{"episodes":[9],"reason":"recap episode"}`, Result: "ok"},
	{HoursAgo: 48, Actor: "admin", Via: "ui", Action: "series.block", Target: "series:154587", Args: `{"episodes":[10],"reason":"wait for the BD"}`, Result: "ok"},
	{HoursAgo: 30, Actor: "token:claude", Via: "mcp", Action: "tool.follow_series", Target: "series:127230", Args: `{"status":"PLANNING"}`, Result: "ok"},
	{HoursAgo: 6, Actor: "token:claude", Via: "mcp", Action: "series.grab", Target: "series:140960", Args: `{"episode":5}`, Result: "denied"},
	{HoursAgo: 5, Actor: "admin", Via: "ui", Action: "run.start", Target: "run", Args: `{"kind":"run"}`, Result: "ok"},
	{HoursAgo: 2, Actor: "admin", Via: "ui", Action: "settings.mode", Target: "settings", Args: `{"mode":"dry_run"}`, Result: "ok"},
}
