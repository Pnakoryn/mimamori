// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Names on disk differ from release names: files are often renamed to a bare episode
// number, and folders follow media-server conventions ("Season 2", "Specials", "Extras").

// skipDir reports directories the scanner never enters: hidden ones and NAS/OS
// housekeeping folders.
func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "#recycle", "#snapshot", "$recycle.bin", "system volume information", "lost+found":
		return true
	}
	return false
}

// skipFile reports files that are never episodes whatever their extension: hidden files
// and partial downloads (qBittorrent's ".!qB", browser and tool temp files).
func skipFile(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	lower := strings.ToLower(name)
	for _, suf := range []string{".!qb", ".part", ".partial", ".tmp", ".crdownload"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

// folderKind classifies a subfolder name.
type folderKind int

const (
	folderOther   folderKind = iota
	folderSeason             // "Season 2", "S02", "2nd Season"
	folderSpecial            // "Specials", "OVA", "Movies": changes the type of the files inside
	folderExtras             // "Extras", "NCOP": no episodes inside
)

var (
	reSeasonFolder  = regexp.MustCompile(`(?i)^(?:season|series|s)[\s._-]*0*(\d{1,3})$`)
	reSeasonOrdinal = regexp.MustCompile(`(?i)^0*(\d{1,3})(?:st|nd|rd|th)[\s._-]+season$`)
	reExtrasFolder  = regexp.MustCompile(`(?i)^(?:extras?|bonus(?:es)?|nc(?:op|ed)s?|nc|creditless|menus?|trailers?|pvs?|cms?|previews?|scans?|fonts?|subs|subtitles|attachments|featurettes?|interviews?|behind the scenes|deleted scenes|samples?|other)$`)
)

// classifyFolder reads a subfolder name. For season folders it returns the season; for
// special folders the release type the files inside have.
func classifyFolder(name string) (kind folderKind, season int, typ release.Type) {
	n := strings.TrimSpace(name)
	if m := reSeasonFolder.FindStringSubmatch(n); m != nil {
		season, _ = strconv.Atoi(m[1])
	} else if m := reSeasonOrdinal.FindStringSubmatch(n); m != nil {
		season, _ = strconv.Atoi(m[1])
	}
	if season > 0 {
		return folderSeason, season, release.TypeTV
	}
	if m := reSeasonFolder.FindStringSubmatch(n); m != nil {
		return folderSpecial, 0, release.TypeSpecial // "Season 0", "S00"
	}
	switch strings.ToLower(n) {
	case "specials", "special", "sp", "sps":
		return folderSpecial, 0, release.TypeSpecial
	case "ova", "ovas", "oad", "oads", "ova & oad", "ovas & specials":
		return folderSpecial, 0, release.TypeOVA
	case "movie", "movies", "film", "films":
		return folderSpecial, 0, release.TypeMovie
	}
	if reExtrasFolder.MatchString(n) {
		return folderExtras, 0, release.TypeTV
	}
	return folderOther, 0, release.TypeTV
}

var (
	// reBareEpisode: a file renamed to its number ("01", "001v2", "12.5").
	reBareEpisode = regexp.MustCompile(`(?i)^0*(\d{1,4}(?:\.5)?)(?:v(\d))?$`)
	// reSpecialNumber: "SP01", "Show - SP1", "OVA 2", "Special 3".
	reSpecialNumber = regexp.MustCompile(`(?i)^(?:(.*?)[\s._-]+)?(sp|ova|oad|special)[\s._-]*0*(\d{1,3})$`)
	// reUnderscoreHalf: a title ending in "07_5", a half episode written with an underscore
	// (the release parser leaves it in the title).
	reUnderscoreHalf = regexp.MustCompile(`[\s._-]0*\d{1,3}_5$`)
	// reExtraFile: creditless openings and endings, previews, trailers and menus.
	// reLayoutTags: the tags of a layout episode name, " - S01E02[-E03] [Group][1080p].ext"
	// (either tag may be missing).
	reLayoutTags    = regexp.MustCompile(` - S\d+E\d+(?:-E\d+)? \[([^\[\]]+)\](\[[^\[\]]+\])?\.[^.]+$`)
	reResolutionTag = regexp.MustCompile(`^\d+p$`)
	reExtraFile     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[(])(?:nc[\s._-]?(?:op|ed)|creditless|op|ed|opening|ending|pv|cm|preview|trailer|teaser|menu)[\s._-]*\d{0,2}(?:$|[\s._\-\])])`)
)

// reNeverEpisode: names that are extras even when the release parser reads a number in them
// ("Show NCOP - 01").
var reNeverEpisode = regexp.MustCompile(`(?i)(?:^|[\s._\-\[(])(?:nc[\s._-]?(?:op|ed)|creditless|sample)(?:v?\d{1,2})?(?:$|[\s._\-\])])`)

// IsExtra reports a file of a release that is not an episode: hidden or partial, in an
// extras folder ("Extras", "NCOP", "Samples"), or named like a sample, creditless opening
// or ending, preview, trailer or menu. path is "/"-separated and starts below the release's
// own top folder.
func IsExtra(path string) bool {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	for _, dir := range parts[:len(parts)-1] {
		if kind, _, _ := classifyFolder(dir); kind == folderExtras {
			return true
		}
	}
	if skipFile(name) || reNeverEpisode.MatchString(strings.TrimSuffix(name, filepath.Ext(name))) {
		return true
	}
	_, extra := parseFile(name)
	return extra
}

// parseFile parses a file name with the release parser and fills in what renamed files
// look like. extra is true for files that are not episodes.
func parseFile(name string) (info release.Info, extra bool) {
	info = release.Parse(name)
	if info.Episodes == nil {
		title := strings.TrimSpace(info.Title)
		switch {
		case reBareEpisode.MatchString(title):
			m := reBareEpisode.FindStringSubmatch(title)
			ep, _ := strconv.ParseFloat(m[1], 64)
			info.Episodes = &release.Episodes{First: ep, Last: ep}
			info.Title = ""
			if m[2] != "" {
				info.Version, _ = strconv.Atoi(m[2])
			}
			if ep != math.Trunc(ep) {
				info.Type = release.TypeSpecial
			}
		case reSpecialNumber.MatchString(title):
			m := reSpecialNumber.FindStringSubmatch(title)
			ep, _ := strconv.Atoi(m[3])
			info.Episodes = &release.Episodes{First: float64(ep), Last: float64(ep)}
			info.Title = strings.TrimSpace(strings.TrimRight(m[1], " -_."))
			if strings.EqualFold(m[2], "ova") || strings.EqualFold(m[2], "oad") {
				info.Type = release.TypeOVA
			} else {
				info.Type = release.TypeSpecial
			}
		case reExtraFile.MatchString(" " + title + " "):
			return info, true
		}
	}
	// A layout name ("Show - S01E02 [Group][1080p].mkv", layout.Plan) carries the group
	// after the episode, where the release parser does not look for it.
	if m := reLayoutTags.FindStringSubmatch(name); m != nil && info.Group == "" &&
		(m[2] != "" || !reResolutionTag.MatchString(m[1])) {
		info.Group = m[1]
	}
	// A single file is never a batch unless it holds a range of episodes; a season pack
	// flag on "Show S2.mkv" would claim the whole season.
	info.IsBatch = info.Episodes != nil && !info.Episodes.Single()
	return info, false
}
