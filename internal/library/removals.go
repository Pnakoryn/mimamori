// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Deletion detection (DESIGN §4.2.9). A scan that no longer finds a file on record deletes
// its row, and the ledger then moves the episode to acquired_removed ("removed_by_user").
// That is only right when the file really was deleted. A share that is not mounted, a
// directory listing that failed halfway or a flaky SMB connection look the same from here, so
// the scan holds back the rows of files that vanished when
//   - the library root is empty (or unreadable) while files are on record: nothing is scanned;
//   - a folder that was listed disappears while it is walked: its rows are kept;
//   - more than MaxRemovedPercent of a series' files vanish at once (series of at least
//     MinMassFiles files), or of the whole library's (at least MinMassLibrary files).
//
// Held rows stay in local_files, so the ledger keeps the episodes on_disk, and a Problem is
// recorded (and notified) instead. A mass disappearance the user did mean is confirmed with
// ConfirmRemoval; the next scan then removes the rows.

// Defaults of Options.MaxRemovedPercent, MinMassFiles and MinMassLibrary.
const (
	DefaultMaxRemovedPercent = 50
	DefaultMinMassFiles      = 4
	DefaultMinMassLibrary    = 10
)

// ProblemKind says what a Problem is about.
type ProblemKind string

// Problem kinds.
const (
	// ProblemRoot: the library root is empty or unreadable while files are on record
	// (a missing mount). Nothing was scanned.
	ProblemRoot ProblemKind = "root"
	// ProblemFolder: a folder disappeared while it was scanned; its files were kept.
	ProblemFolder ProblemKind = "folder"
	// ProblemMass: a large share of a series' files vanished at once; they were kept.
	ProblemMass ProblemKind = "mass_removal"
	// ProblemUnreadable: a folder or file exists but cannot be read (permissions, an I/O
	// error); its rows were kept and the rest of the library was scanned. Files holds the path.
	ProblemUnreadable ProblemKind = "unreadable"
)

// Problem is something wrong with the library that stopped the scan from trusting it. Held
// back removals stay on record until a later scan finds the files again or the user
// confirms them.
type Problem struct {
	Kind ProblemKind `json:"kind"`
	// SeriesID is the series whose files were held back; 0 for the whole library.
	SeriesID int64     `json:"series_id"`
	Message  string    `json:"message"`
	Files    []string  `json:"files,omitempty"`
	At       time.Time `json:"at"`
}

// Key identifies the condition, for notification repeat suppression.
func (p Problem) Key() string {
	return "library:" + string(p.Kind) + ":" + strconv.FormatInt(p.SeriesID, 10)
}

// Cache is the part of the store the problems and confirmations are kept in.
type Cache interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

const (
	problemsKey   = "library:problems"
	confirmPrefix = "library:confirm:"
	confirmTTL    = 7 * 24 * time.Hour
	problemFiles  = 10 // file paths kept per problem
)

// LoadProblems returns the library problems of the last scans.
func LoadProblems(ctx context.Context, c Cache) ([]Problem, error) {
	b, err := c.CacheGet(ctx, problemsKey)
	if errors.Is(err, store.ErrNotFound) || (err == nil && len(b) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Problem
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("library problems: %w", err)
	}
	return out, nil
}

// UnreadableProblems returns the messages of the recorded ProblemUnreadable problems: each
// names the path and the error.
func UnreadableProblems(ctx context.Context, c Cache) ([]string, error) {
	ps, err := LoadProblems(ctx, c)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ps {
		if p.Kind == ProblemUnreadable {
			out = append(out, p.Message)
		}
	}
	return out, nil
}

func saveProblems(ctx context.Context, c Cache, ps []Problem) error {
	if ps == nil {
		ps = []Problem{}
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	return c.CacheSet(ctx, problemsKey, b, 0)
}

// ConfirmRemoval tells the scanner that the files of the series that vanished were removed on
// purpose: the next scan of the series drops them even when they are a large share.
func ConfirmRemoval(ctx context.Context, c Cache, seriesID int64) error {
	return c.CacheSet(ctx, confirmPrefix+strconv.FormatInt(seriesID, 10), []byte("1"), confirmTTL)
}

func (r *scan) confirmed(ctx context.Context, seriesID int64) bool {
	b, err := r.st.CacheGet(ctx, confirmPrefix+strconv.FormatInt(seriesID, 10))
	return err == nil && string(b) == "1"
}

// checkRoot refuses to scan a root that is empty while files are on record, and records the
// problem. entries is the number of entries in the root.
func (s *Scanner) checkRoot(ctx context.Context, entries int) error {
	if entries > 0 {
		return nil
	}
	files, err := s.st.ListLocalFiles(ctx)
	if err != nil {
		return err
	}
	present := 0
	for _, f := range files {
		if f.Status == store.FilePresent {
			present++
		}
	}
	if present == 0 {
		return nil
	}
	msg := fmt.Sprintf("library root %s is empty but %d files are on record; not scanning (is the mount missing?)",
		s.root, present)
	p := Problem{Kind: ProblemRoot, Message: msg + ". Nothing was marked removed.", At: s.now()}
	if err := s.mergeProblems(ctx, nil, false, p); err != nil {
		return err
	}
	return errors.New(msg)
}

// mergeProblems stores the problems: those of the examined series (all when whole) are
// replaced by ps, the others are kept. A root problem is always replaced.
func (s *Scanner) mergeProblems(ctx context.Context, examined map[int64]bool, whole bool, ps ...Problem) error {
	old, err := LoadProblems(ctx, s.st)
	if err != nil {
		return err
	}
	var out []Problem
	for _, p := range old {
		if p.Kind == ProblemRoot || whole || examined[p.SeriesID] {
			continue
		}
		out = append(out, p)
	}
	out = append(out, ps...)
	sort.SliceStable(out, func(i, k int) bool { return out[i].SeriesID < out[k].SeriesID })
	return saveProblems(ctx, s.st, out)
}

// guard decides which vanished rows to hold back. It returns the held paths, the problems
// found and the series examined. Rows that never counted as an episode (unknown files) are
// never held.
func (r *scan) guard(ctx context.Context, inScope func(string) bool) (map[string]bool, []Problem, map[int64]bool) {
	type tally struct {
		total  int
		vanish []string
	}
	per := map[int64]*tally{}
	examined := map[int64]bool{}
	allTotal, allVanished := 0, 0
	for p, f := range r.files {
		if f.Status != store.FilePresent || f.SeriesID == nil || !inScope(p) {
			continue
		}
		t := per[*f.SeriesID]
		if t == nil {
			t = &tally{}
			per[*f.SeriesID] = t
		}
		examined[*f.SeriesID] = true
		t.total++
		allTotal++
		if _, ok := r.outFiles[p]; !ok {
			t.vanish = append(t.vanish, p)
			allVanished++
		}
	}
	over := func(n, total, minTotal int) bool { return total >= minTotal && n*100 > total*r.maxPct }
	global := over(allVanished, allTotal, r.minLibrary)

	held := map[string]bool{}
	var problems []Problem
	ids := make([]int64, 0, len(per))
	for id := range per {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, k int) bool { return ids[i] < ids[k] })
	for _, id := range ids {
		t := per[id]
		sort.Strings(t.vanish)
		var unstable, rest []string
		for _, p := range t.vanish {
			if r.underUnstable(p) {
				unstable = append(unstable, p)
			} else {
				rest = append(rest, p)
			}
		}
		if len(unstable) > 0 {
			for _, p := range unstable {
				held[p] = true
			}
			problems = append(problems, Problem{Kind: ProblemFolder, SeriesID: id, At: r.now, Files: sample(unstable),
				Message: fmt.Sprintf("%s: a folder disappeared while it was scanned; kept %d %s on record, nothing marked removed",
					r.title(id), len(unstable), plural(len(unstable), "file", "files"))})
		}
		if len(rest) == 0 {
			continue
		}
		bySeries := over(len(rest), t.total, r.minSeries)
		if (!bySeries && !global) || r.confirmed(ctx, id) {
			continue
		}
		for _, p := range rest {
			held[p] = true
		}
		msg := fmt.Sprintf("%s: %d of %d files vanished at once (more than %d%%); kept them on record, nothing marked removed",
			r.title(id), len(rest), t.total, r.maxPct)
		if !bySeries {
			msg = fmt.Sprintf("%s: %d files vanished, as did %d of %d across the library (more than %d%%); kept them on record, "+
				"nothing marked removed", r.title(id), len(rest), allVanished, allTotal, r.maxPct)
		}
		problems = append(problems, Problem{Kind: ProblemMass, SeriesID: id, At: r.now, Files: sample(rest),
			Message: msg + ". If you deleted them, confirm the removal on the series page."})
	}
	return held, problems, examined
}

// underUnstable reports whether p is inside a folder that disappeared during the scan.
func (r *scan) underUnstable(p string) bool {
	for _, u := range r.unstable {
		if p == u || strings.HasPrefix(p, u+"/") {
			return true
		}
	}
	return false
}

func sample(paths []string) []string {
	if len(paths) > problemFiles {
		paths = paths[:problemFiles]
	}
	return append([]string(nil), paths...)
}
