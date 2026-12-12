// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// LibraryProblems lists the library problems: a missing mount, or removals held back.
func (a *API) LibraryProblems(w http.ResponseWriter, r *http.Request) error {
	ps, err := library.LoadProblems(r.Context(), a.Store)
	if err != nil {
		return err
	}
	if ps == nil {
		ps = []library.Problem{}
	}
	route.WriteJSON(w, http.StatusOK, ps)
	return nil
}

// ConfirmRemoval tells the scanner that the files it held back were deleted on purpose.
func (a *API) ConfirmRemoval(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	if err := library.ConfirmRemoval(r.Context(), a.Store, id); err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusAccepted, map[string]string{
		"status": "confirmed; the next library scan marks the vanished episodes removed"})
	return nil
}

// LibrarySummary is GET /api/library: the counts of the library as of the last scan.
type LibrarySummary struct {
	Files   int `json:"files"`
	Present int `json:"present"`
	Unknown int `json:"unknown"`
	Ignored int `json:"ignored"`
	// IdentifiedRatio is present / (present + unknown); 1 for a library without video files.
	IdentifiedRatio float64 `json:"identified_ratio"`
	UnmappedFolders int     `json:"unmapped_folders"`
	// Unmapped are the paths of those folders, relative to library_root.
	Unmapped []string `json:"unmapped"`
	// AttentionSeries counts the series that need attention (see GET /api/series).
	AttentionSeries int `json:"attention_series"`
	Problems        int `json:"problems"`
}

// GetLibrary is GET /api/library.
func (a *API) GetLibrary(w http.ResponseWriter, r *http.Request) error {
	b, err := a.library(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

func (a *API) library(ctx context.Context) (LibrarySummary, error) {
	var b LibrarySummary
	files, err := a.Store.ListLocalFiles(ctx)
	if err != nil {
		return b, err
	}
	for _, f := range files {
		b.Files++
		switch f.Status {
		case store.FilePresent:
			b.Present++
		case store.FileUnknown:
			b.Unknown++
		default:
			b.Ignored++
		}
	}
	b.IdentifiedRatio = 1
	if n := b.Present + b.Unknown; n > 0 {
		b.IdentifiedRatio = float64(b.Present) / float64(n)
	}
	all, err := a.Backend.SeriesList(ctx)
	if err != nil {
		return b, err
	}
	for _, v := range all {
		if len(v.Attention) > 0 {
			b.AttentionSeries++
		}
	}
	if b.Unmapped, err = a.Backend.UnmappedFolders(ctx, all); err != nil {
		return b, err
	}
	b.UnmappedFolders = len(b.Unmapped)
	ps, err := library.LoadProblems(ctx, a.Store)
	if err != nil {
		return b, err
	}
	b.Problems = len(ps)
	return b, nil
}
