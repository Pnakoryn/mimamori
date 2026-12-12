// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Top-level folders whose name ties between several series. A folder cannot hold
// "?" or ":" on every file system, so "Kaguya-sama Love is War" fits season 1 ("Love is
// War") and season 2 ("Love is War?") alike. Leaving it unmapped made season 1 look fully
// wanted; settle decides from the folder's contents and from the other folders, and what
// it cannot decide is reported (Attention) instead of guessed.

// maxSettleFiles caps the files read to settle one folder.
const maxSettleFiles = 500

// scoreUnclaimed is the confidence of a tied folder settled by the other folders.
const scoreUnclaimed = 0.85

// settle maps the tied top-level folders it can tell apart. It runs after every top-level
// folder has been identified, so the other folders' mappings count.
func (r *scan) settle() {
	names := make([]string, 0, len(r.ties))
	for name := range r.ties {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		m := r.eng.Settle(r.ties[name], r.contents(name))
		if !m.Identified && len(m.Tied) > 1 && scoreUnclaimed >= r.eng.Threshold() {
			if id, ok := r.unclaimed(name, m.Tied); ok {
				m = recognition.Match{SeriesID: id, Confidence: scoreUnclaimed, Method: recognition.MethodContents,
					Identified: true, Notes: []string{"the folder name fits " +
						strconv.Itoa(len(m.Tied)) + " series; the others have folders of their own"}}
			}
		}
		f := r.outFolders[name]
		if m.Identified {
			id := m.SeriesID
			f.SeriesID, f.Confidence, f.Method, f.Suggestion = &id, m.Confidence, store.FolderAuto, nil
			f.Notes = strings.Join(m.Notes, "; ")
			r.tops[name] = folderCtx{series: id, conf: m.Confidence}
			r.claim(id, name)
		} else {
			f.Candidates = m.Tied
			f.Notes = strings.Join(m.Notes, "; ")
			fc := r.tops[name]
			fc.reason += ": " + f.Notes
			r.tops[name] = fc
		}
		r.outFolders[name] = f
	}
}

// unclaimed returns the one candidate no other folder is mapped to, if there is exactly
// one: "Kaguya-sama Love is War" next to "Kaguya-sama Love is War Season 2" is season 1.
func (r *scan) unclaimed(name string, cands []int64) (int64, bool) {
	claimed := map[int64]bool{}
	for p, f := range r.outFolders {
		if p != name && f.SeriesID != nil {
			claimed[*f.SeriesID] = true
		}
	}
	for p, f := range r.folders { // folders outside a ScanSeries scope keep their rows
		if _, ok := r.outFolders[p]; !ok && p != name && f.SeriesID != nil {
			claimed[*f.SeriesID] = true
		}
	}
	var free []int64
	for _, id := range cands {
		if !claimed[id] {
			free = append(free, id)
		}
	}
	if len(free) == 1 {
		return free[0], true
	}
	return 0, false
}

// contents reads what the top-level folder name holds for Settle: the parsed episode
// files, also in subfolders that say nothing of their own, and whether it has season
// folders. Extras, specials and season folders are not read.
func (r *scan) contents(name string) recognition.FolderContents {
	fc := recognition.FolderContents{Name: name}
	var walk func(rel string, depth int)
	walk = func(rel string, depth int) {
		entries, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(rel)))
		if err != nil {
			return
		}
		for _, e := range entries {
			n := e.Name()
			if len(fc.Files) >= maxSettleFiles {
				return
			}
			if e.IsDir() {
				p := rel + "/" + n
				if skipDir(n) || depth >= 3 {
					continue
				}
				if _, locked := r.locked[p]; locked {
					continue
				}
				switch kind, _, _ := classifyFolder(n); kind {
				case folderSeason:
					fc.SeasonFolders = true
				case folderOther:
					walk(p, depth+1)
				default:
					// Special and extras folders hold no regular episodes.
				}
				continue
			}
			if skipFile(n) || !r.exts[strings.ToLower(filepath.Ext(n))] {
				continue
			}
			if info, extra := parseFile(n); !extra {
				fc.Files = append(fc.Files, info)
			}
		}
	}
	walk(name, 0)
	return fc
}
