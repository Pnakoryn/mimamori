// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Pnakoryn/mimamori/internal/rules"
)

// Scenario is one end-to-end case: the world the fake services present (AniList list,
// library tree, nyaa feeds, qBittorrent torrents) and the steps (pipeline runs) to run
// against it, each with its expectations. Unknown YAML keys are an error.
type Scenario struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	// Skip marks a scenario that exposes a bug: the test is skipped with this reason.
	Skip string `yaml:"skip"`
	// Now is the clock of the first step.
	Now    time.Time `yaml:"now"`
	Config Config    `yaml:"config"`
	// AniList is the user's list. Media come from testdata/catalog/anilist.json.
	AniList []ListEntry `yaml:"anilist"`
	// MAL is a second list (MyAnimeList's namespace, without media), synced after AniList's;
	// the same show on both lists must be one series.
	MAL []MALEntry `yaml:"mal"`
	// Offline is the anime-offline-database the `offline` metadata adapter reads: when
	// set, the adapter is one of the sync's metadata providers and merges its titles.
	Offline []OfflineEntry `yaml:"offline"`

	// Kitsu is a Kitsu list, read by the real adapter through a fake of its JSON:API,
	// synced after the others; its entries give mappings (cross references), no media.
	Kitsu []KitsuEntry `yaml:"kitsu"`
	// MALAPI serves the MAL entries as the MyAnimeList API v2 does (two entries a page) and
	// syncs them through the real myanimelist adapter, instead of an in-memory list.
	MALAPI bool `yaml:"mal_api"`
	// Library lists the (empty) files of the library tree, relative to its root.
	Library []string `yaml:"library"`
	// LibraryFrom copies the library tree of a fixture directory, relative to the
	// repository root, before Library is created.
	LibraryFrom string `yaml:"library_from"`
	// Feeds are the releases nyaa knows.
	Feeds []Feed `yaml:"feeds"`
	// Tosho are the releases AnimeTosho knows (the same fields as Feeds; a release with the
	// same hash as a feed is the same torrent).
	Tosho []Feed `yaml:"tosho"`
	// Subsplease are the releases SubsPlease's RSS feed lists (the same fields as Feeds; a
	// release with the same hash as a feed is the same torrent). Seeders are not reported.
	Subsplease []Feed `yaml:"subsplease"`
	// Torznab are the releases the Torznab indexer (Prowlarr) knows: it searches them by the
	// words of q and lists them as its latest feed. A release with the same hash as a feed is
	// the same torrent. Private ones come with the proxied download link only (no magnet).
	Torznab []Feed `yaml:"torznab"`
	// Qbit are the torrents qBittorrent holds at the start.
	Qbit  []Torrent `yaml:"qbit"`
	Steps []Step    `yaml:"steps"`
	// Variants run the whole scenario once per entry, each with its own way of setting the
	// gates, against the same steps and expectations: proof that they behave alike.
	Variants []Variant `yaml:"variants"`
}

// Variant is one way of configuring the download gates before the first step.
type Variant struct {
	Name string `yaml:"name"`
	// Gates is laid over the config file's [gates] (a merge patch, as in the TOML).
	Gates map[string]any `yaml:"gates"`
	// StoredGates are the global overrides stored through the API or UI (wanted.gates).
	StoredGates map[string]any `yaml:"stored_gates"`
	// SeriesGates are per-series overrides by series ID.
	SeriesGates map[int]map[string]any `yaml:"series_gates"`
}

// Config is the part of the configuration a scenario may set.
type Config struct {
	Groups       []string `yaml:"groups"`
	Resolution   []string `yaml:"resolution"`
	StallTimeout string   `yaml:"stall_timeout"`
	Statuses     []string `yaml:"statuses"`
	// Mode is the run mode: dry_run, approve or auto (default: auto, each step may still be
	// a dry run).
	Mode string `yaml:"mode"`
	// ApprovalExpire is how long a queued pick waits (default 7 days).
	ApprovalExpire string `yaml:"approval_expire"`
	// AnimeTosho enables the AnimeTosho fallback source.
	AnimeTosho bool `yaml:"animetosho"`
	// Subsplease enables the SubsPlease source (a '[[sources]]' instance).
	Subsplease bool `yaml:"subsplease"`
	// Torznab enables a Torznab indexer named "prowlarr" (a '[[sources]]' instance) whose API
	// key is the secret sources.prowlarr.api_key.
	Torznab bool `yaml:"torznab"`
	// Gates is laid over the default [gates] section (a merge patch, as in the TOML).
	Gates map[string]any `yaml:"gates"`
	// Media sets the language and format preferences the way the UI stores them
	// (rules.MediaConfig: global and series, series by series ID); without it the defaults
	// apply.
	Media *rules.MediaConfig `yaml:"media"`
}

// ListEntry is one entry of the AniList list. The media is the catalog entry with this ID;
// the other fields override it.
type ListEntry struct {
	ID       int    `yaml:"id"`
	Status   string `yaml:"status"` // list status, default CURRENT
	Progress int    `yaml:"progress"`
	// Airing overrides the media's airing status (RELEASING, FINISHED, ...).
	Airing   string `yaml:"airing"`
	Episodes *int   `yaml:"episodes"`
	// NextEpisode sets nextAiringEpisode; NextAiringAt its time (default 2026-09-21).
	NextEpisode  *int      `yaml:"next_episode"`
	NextAiringAt time.Time `yaml:"next_airing_at"`
	Synonyms     []string  `yaml:"synonyms"`
}

// Feed is one release on nyaa. The uploader is the leading [Group] of the title.
type Feed struct {
	Title   string `yaml:"title"`
	Hash    string `yaml:"hash"` // default: SHA-1 of the title
	Seeders *int   `yaml:"seeders"`
	SizeMB  int    `yaml:"size_mb"`
	Trusted *bool  `yaml:"trusted"`
	Remake  bool   `yaml:"remake"`
	// Private makes a Torznab release come without a magnet link: only the indexer's download
	// proxy, which wants the API key, can deliver the torrent (a private tracker).
	Private bool `yaml:"private"`
	// Pub is the upload time (default 2026-10-12 17:00 UTC).
	Pub time.Time `yaml:"pub"`
	// Count repeats the release with Title's "%02d" filled from From to To, one feed item
	// per number; for generating a whole season.
	From int `yaml:"from"`
	To   int `yaml:"to"`
}

// Torrent is a torrent in qBittorrent.
type Torrent struct {
	Hash string `yaml:"hash"`
	// Release names the torrent by a substring of a feed title instead of its hash and
	// name; in a step it addresses a torrent that was added earlier.
	Release  string   `yaml:"release"`
	Name     string   `yaml:"name"`
	State    string   `yaml:"state"` // qBittorrent state: downloading, stalledDL, uploading, error, ...
	Progress float64  `yaml:"progress"`
	Seeds    int      `yaml:"seeds"`
	Tags     []string `yaml:"tags"`
	SavePath string   `yaml:"save_path"`
}

// Step is one pipeline run with the changes to the world before it.
type Step struct {
	Name string `yaml:"name"`
	// Kind is run (default), plan, sync, feeds, backfill, track or manual (no pipeline run).
	Kind string `yaml:"kind"`
	// Advance moves the clock before the step.
	Advance string `yaml:"advance"`
	// DryRun makes the run a dry run (config dry_run).
	DryRun        bool `yaml:"dry_run"`
	NoSync        bool `yaml:"no_sync"`
	NoScan        bool `yaml:"no_scan"`
	IgnoreBackoff bool `yaml:"ignore_backoff"`

	// Changes to the world before the step.
	SetAniList []ListEntry  `yaml:"set_anilist"`
	SetMAL     []MALEntry   `yaml:"set_mal"`
	MALDown    bool         `yaml:"mal_down"`
	SetKitsu   []KitsuEntry `yaml:"set_kitsu"`
	KitsuDown  bool         `yaml:"kitsu_down"`
	// ResolveConflicts decides the open ID conflicts before the step, as on the dashboard:
	// merge (into the series that was there first) or keep (apart).
	ResolveConflicts string `yaml:"resolve_conflicts"`
	SetFeeds         []Feed `yaml:"set_feeds"`
	AddFeeds         []Feed `yaml:"add_feeds"`
	AddSubsplease    []Feed `yaml:"add_subsplease"`
	AddTorznab       []Feed `yaml:"add_torznab"`
	// SetQbit adds torrents or changes the ones with the same hash.
	SetQbit []Torrent `yaml:"set_qbit"`
	// DelQbit removes torrents (by feed title substring) as if removed by hand.
	DelQbit    []string `yaml:"del_qbit"`
	AddLibrary []string `yaml:"add_library"`
	DelLibrary []string `yaml:"del_library"`
	// Unmount empties the library root as an unmounted share does (the contents are kept
	// aside); Remount puts them back. ConfirmRemoval confirms, as the user does on the
	// series page, that the files of these series IDs that vanished were deleted.
	Unmount        bool  `yaml:"unmount_library"`
	Remount        bool  `yaml:"remount_library"`
	ConfirmRemoval []int `yaml:"confirm_removal"`
	QbitDown       bool  `yaml:"qbit_down"`
	NyaaDown       bool  `yaml:"nyaa_down"`
	// NyaaBlocked makes nyaa answer with a DDoS-protection page.
	NyaaBlocked    bool `yaml:"nyaa_blocked"`
	ToshoDown      bool `yaml:"tosho_down"`
	SubspleaseDown bool `yaml:"subsplease_down"`
	TorznabDown    bool `yaml:"torznab_down"`
	AniListDown    bool `yaml:"anilist_down"`
	// SetLedger changes episode states as a person would (download again, skip, block)
	// before the step.
	SetLedger []LedgerSet `yaml:"set_ledger"`
	// SetSeriesGates replaces series' own gate overrides (merge patches by series ID; an
	// empty one clears them) before the step.
	SetSeriesGates map[int]map[string]any `yaml:"set_series_gates"`
	// Approve and Reject decide the pending approval-queue entries whose release title
	// contains the text, before the step's run (like a person using the UI).
	Approve []string `yaml:"approve"`
	Reject  []string `yaml:"reject"`
	// Search is a manual search on a series page; Pin and Grab act on the releases of the last
	// search of the series (by title substring), as the buttons of the page do. They run in the
	// order pin, search, grab, before the pipeline run of the step; with kind manual the step
	// has no pipeline run.
	Search *ManualSearch   `yaml:"search"`
	Pin    []ManualRelease `yaml:"pin"`
	Grab   []ManualRelease `yaml:"grab"`

	Expect Expect `yaml:"expect"`
}

// LedgerSet is a user action on the episode ledger.
type LedgerSet struct {
	Series   int    `yaml:"series"`
	Episodes string `yaml:"episodes"` // "12", "1-3"
	State    string `yaml:"state"`    // wanted (download again), skipped, blocked, ...
	Reason   string `yaml:"reason"`
}

// HistoryEvent is an expected transition in the episode history.
type HistoryEvent struct {
	Series  int    `yaml:"series"`
	Episode int    `yaml:"episode"`
	From    string `yaml:"from"` // "" = not checked; "none" = the episode had no row
	To      string `yaml:"to"`
	Actor   string `yaml:"actor"`  // not checked when empty
	Reason  string `yaml:"reason"` // substring; not checked when empty
}

// Expect are the expectations of a step. A nil field is not checked.
type Expect struct {
	// Picks is the complete set of picks; [] expects none.
	Picks      *[]Pick       `yaml:"picks"`
	Unresolved *[]Unresolved `yaml:"unresolved"`
	// Dispatch counts the dispatch entries by action (added, adopted, skipped, would-add, failed).
	Dispatch map[string]int `yaml:"dispatch"`
	// Track counts the track report's lists (adopted, completed, stalled, failed, vanished).
	Track map[string]int `yaml:"track"`
	// Steps maps a pipeline step name to its status.
	Steps map[string]string `yaml:"steps"`
	// Queries is the number of requests the planner sent (to nyaa and the fallback).
	Queries *int `yaml:"queries"`
	// ToshoQueries is the number of those that went to AnimeTosho.
	ToshoQueries *int `yaml:"tosho_queries"`
	// SubspleaseQueries is the number of requests that went to the SubsPlease feed.
	SubspleaseQueries *int `yaml:"subsplease_queries"`
	// TorznabQueries is the number of searches and feed requests that went to the Torznab
	// indexer (the capabilities request does not count).
	TorznabQueries *int `yaml:"torznab_queries"`
	// TorznabKeyNotStored requires that the API key is in no stored release link or page.
	TorznabKeyNotStored bool `yaml:"torznab_key_not_stored"`
	// QbitAdds are substrings of the torrent titles added to qBittorrent in this step, in
	// any order; [] expects none.
	QbitAdds *[]string `yaml:"qbit_adds"`
	// QbitRemoves is the number of torrents removed from qBittorrent.
	QbitRemoves *int `yaml:"qbit_removes"`
	// QbitRequests, when 0, requires that qBittorrent was not contacted at all.
	QbitRequests *int `yaml:"qbit_requests"`
	// Inventory maps series IDs to the episodes present in the library, as "1-5,7".
	Inventory map[int]string `yaml:"inventory"`
	// Unknown lists the library files the scan could not place (complete set).
	Unknown *[]string `yaml:"unknown"`
	// Attention maps the series IDs of the series that need attention (complete set; {}
	// expects none) to a substring of their reasons. When the step planned, the plan
	// must report the same series as not planned.
	Attention map[int]string `yaml:"attention"`
	// EpisodesWanted is the number of episodes the run found wanted (before planning).
	EpisodesWanted *int `yaml:"episodes_wanted"`
	// Downloads are the rows of the downloads table, identified by a feed title substring.
	Downloads []DownloadRow `yaml:"downloads"`
	// Errors are substrings the run's collected problems must contain.
	Errors []string `yaml:"errors"`
	// RunError is a substring of the error that ended the run.
	RunError string `yaml:"run_error"`
	// Ledger maps series IDs to their episode ledger as state -> episodes ("1-11"); the
	// states of a listed series are the complete set.
	Ledger map[int]map[string]string `yaml:"ledger"`
	// History are transitions that must be in the episode history (all of it, any order).
	History []HistoryEvent `yaml:"history"`
	// Decisions are decisions the planner recorded, found by a substring of the feed title.
	Decisions []DecisionExpect `yaml:"decisions"`
	// Held is the complete set of episodes the download gates kept back in the plan
	// (grouped by series, gate and reason); [] expects none.
	Held *[]Held `yaml:"held"`
	// Queued is the number of picks the run put in the approval queue.
	Queued *int `yaml:"queued"`
	// Approvals counts the approval-queue entries by status (pending, approved, rejected,
	// expired); a missing status expects none.
	Approvals map[string]int `yaml:"approvals"`
	// EpisodesHeld is the number of missing episodes the gates kept out.
	EpisodesHeld *int `yaml:"episodes_held"`
	// Search checks the manual search of the step.
	Search *SearchExpect `yaml:"search"`
	// Grabs counts the manual grabs by outcome (added, adopted, skipped, would-add, error);
	// GrabErrors are substrings the errors of the failed grabs must contain.
	Grabs      map[string]int `yaml:"grabs"`
	GrabErrors []string       `yaml:"grab_errors"`
	// QbitTags are the tags torrents in qBittorrent must carry.
	QbitTags []QbitTags `yaml:"qbit_tags"`
	// SeriesCount is the number of series in the catalog.
	SeriesCount *int `yaml:"series_count"`
	// ExternalIDs maps series IDs to external IDs they must have ("anilist:1 mal:2").
	ExternalIDs map[int]string `yaml:"external_ids"`
	// Conflicts is the number of open ID conflicts.
	Conflicts *int `yaml:"conflicts"`
	// Lookups is the number of IDs the sync looked up at the AniList metadata adapter.
	Lookups *int `yaml:"lookups"`
}

// Held is an expected group of episodes a gate kept back.
type Held struct {
	Series   int    `yaml:"series"`
	Episodes string `yaml:"episodes"`
	Gate     string `yaml:"gate"`
	Reason   string `yaml:"reason"` // substring; not checked when empty
}

// Pick is an expected pick.
type Pick struct {
	Series   int    `yaml:"series"`
	Episodes string `yaml:"episodes"` // "6-12", "1,3"
	Batch    bool   `yaml:"batch"`
	Release  string `yaml:"release"` // substring of the release title
	// Source is the source the release came from (nyaa, animetosho, subsplease, prowlarr); not checked when empty.
	Source string `yaml:"source"`
	// Reason is a substring of the pick's reasons; not checked when empty.
	Reason string `yaml:"reason"`
}

// DecisionExpect is an expected decision row of the plan.
type DecisionExpect struct {
	// Release is a substring of the title of the feed item the decision is about.
	Release string `yaml:"release"`
	// Verdict is picked, skipped or rejected; not checked when empty.
	Verdict string `yaml:"verdict"`
	// Reason is a substring of the reasons; not checked when empty.
	Reason string `yaml:"reason"`
}

// Unresolved is an expected series with uncovered wanted episodes.
type Unresolved struct {
	Series   int    `yaml:"series"`
	Episodes string `yaml:"episodes"`
	Reason   string `yaml:"reason"` // substring
}

// DownloadRow is an expected row of the downloads table.
type DownloadRow struct {
	Release string `yaml:"release"` // substring of a feed title
	State   string `yaml:"state"`
	Series  int    `yaml:"series"`
	Error   string `yaml:"error"` // substring
}

// LoadScenario reads and validates a scenario file.
func LoadScenario(path string) (*Scenario, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: scenario file chosen by the test
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var s Scenario
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.Name == "" {
		return nil, fmt.Errorf("%s: no name", path)
	}
	if len(s.Steps) == 0 {
		return nil, fmt.Errorf("%s: no steps", path)
	}
	for i, v := range s.Variants {
		if v.Name == "" {
			return nil, fmt.Errorf("%s: variant %d has no name", path, i+1)
		}
	}
	if s.Now.IsZero() {
		s.Now = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	}
	return &s, nil
}
