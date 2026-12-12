// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// parseEpisodeInput reads "3" or "3-4" (or a decimal such as "12.5") from a form field.
func parseEpisodeInput(s string) (from, to float64, err error) {
	lo, hi, isRange := strings.Cut(strings.TrimSpace(s), "-")
	if from, err = strconv.ParseFloat(lo, 64); err != nil || !(from > 0) || math.IsInf(from, 0) {
		return 0, 0, errors.New("no valid episode")
	}
	if !isRange {
		return from, from, nil
	}
	if to, err = strconv.ParseFloat(hi, 64); err != nil || !(to >= from) || math.IsInf(to, 0) {
		return 0, 0, errors.New("no valid episode range")
	}
	return from, to, nil
}

// formFileChoices is POST /folders/files: the owner's choice for single unrecognised files
// (use the guess, keep as an extra, not anime), stored per path and applied by the next scan,
// which this starts. A row that cannot be saved is reported, the others are still saved.
func (s *Server) formFileChoices(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return badRequest("the form could not be read")
	}
	action := r.PostForm.Get("action")
	verb, idx, perRow := strings.Cut(action, ":")
	var paths []string
	switch {
	case perRow && (verb == "guess" || verb == "extra" || verb == "ignore"):
		paths = []string{r.PostForm.Get("file:" + idx)}
	case action == "guess-selected":
		verb, paths = "guess", r.PostForm["path"]
	case action == "extra-selected":
		verb, paths = "extra", r.PostForm["path"]
	default:
		return badRequest("choose an action")
	}
	if len(paths) == 0 {
		redirect(w, r, "/folders#unrecognised", "", "Nothing saved: choose at least one file.")
		return nil
	}
	// The episode input of a path: its row index is the n of the hidden file:<n>.
	epOf := map[string]string{}
	for k, v := range r.PostForm {
		if n, ok := strings.CutPrefix(k, "file:"); ok && len(v) > 0 {
			epOf[v[0]] = r.PostForm.Get("ep:" + n)
		}
	}
	all, _, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	folders, err := s.unmappedFolders(r.Context(), all)
	if err != nil {
		return err
	}
	files, err := s.unrecognisedFiles(r.Context(), folders, all)
	if err != nil {
		return err
	}
	byPath := make(map[string]fileRow, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}
	saved, skipped := 0, map[string][]string{} // reason -> the paths skipped for it
	for _, p := range paths {
		row, ok := byPath[p]
		if !ok {
			skipped["not in the list any more"] = append(skipped["not in the list any more"], p)
			continue
		}
		o := store.FileOverride{Path: p}
		switch verb {
		case "guess":
			if !row.InLibrary {
				skipped["no guess in the library"] = append(skipped["no guess in the library"], p)
				continue
			}
			from, to, err := parseEpisodeInput(epOf[p])
			if err != nil {
				skipped[err.Error()] = append(skipped[err.Error()], p)
				continue
			}
			o.Kind, o.SeriesID, o.EpFrom, o.EpTo = store.OverrideEpisode, row.Suggestion, from, to
		case "extra":
			o.Kind = store.OverrideExtra
		default:
			o.Kind = store.OverrideIgnore
		}
		if err := s.o.Store.SetFileOverride(r.Context(), o); err != nil {
			return err
		}
		saved++
	}
	msg, errMsg := s.startApplyScan(r, saved)
	if len(skipped) > 0 {
		n := 0
		var why []string
		for k, ps := range skipped {
			n += len(ps)
			shown := ps[:min(len(ps), 3)]
			names := make([]string, len(shown))
			for i, p := range shown {
				names[i] = path.Base(p)
			}
			more := ""
			if len(ps) > len(shown) {
				more = fmt.Sprintf(", and %d more", len(ps)-len(shown))
			}
			why = append(why, fmt.Sprintf("%s (%d: %s%s)", k, len(ps), strings.Join(names, ", "), more))
		}
		slices.Sort(why)
		note := fmt.Sprintf("%d skipped: %s.", n, strings.Join(why, ", "))
		if saved == 0 {
			errMsg = "Nothing saved. " + note
		} else {
			msg += " " + note
		}
	}
	redirect(w, r, "/folders#unrecognised", msg, errMsg)
	return nil
}

// startApplyScan starts a scan-only run so the saved choices apply within seconds; the flash
// says so, or that the next scan applies them when none could be started.
func (s *Server) startApplyScan(r *http.Request, saved int) (msg, errMsg string) {
	if saved == 0 {
		return "", ""
	}
	_, err := s.startOptions(r.Context(), orchestrator.OptionsFor(orchestrator.KindScan))
	var he *route.HTTPError
	switch {
	case err == nil:
		return fmt.Sprintf("Saved %d file(s); the scan applies them.", saved), ""
	case errors.As(err, &he):
		return fmt.Sprintf("Saved %d file(s); the next scan applies them (no scan started: %s).", saved, he.Msg), ""
	default:
		s.log.Warn("start scan for file choices", "err", err)
		return fmt.Sprintf("Saved %d file(s); the next scan applies them.", saved), ""
	}
}
