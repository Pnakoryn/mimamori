// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The guided "Fix the match" flow of the series page (ADR 0004 §4). One page, three
// kinds of mistake, one form route. It does what the pins, aliases and folder editors do and
// calls the same operations; the editors themselves are in the collapsed engine details of the
// series page.
const (
	fixFolder  = "folder"  // the files are mapped to another folder
	fixName    = "name"    // releases of this show use another title
	fixRelease = "release" // releases are matched to this show that belong to another
	// fixUnidentified: releases matched no show and belong to this one (the fix_match tool; the
	// UI pins them from the list of unidentified releases).
	fixUnidentified = "unidentified"
)

type fixPageData struct {
	S        *api.SeriesDetail
	Unmapped []folderRow
	Others   []seriesOption
	// Problem is the refused form (fixFolder, fixName, fixRelease), "" when none; Folder,
	// Title, Key and Other are what was typed and Errs the errors by field.
	Problem    string
	Folder     folderForm
	Title, Key string
	Other      string
	Errs       formErrs
}

func (s *Server) fixPage(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	return s.renderFix(w, r, id, nil)
}

// renderFix shows the fix page; refused is the form posted again with its errors (may be nil).
func (s *Server) renderFix(w http.ResponseWriter, r *http.Request, id int64, refused *fixPageData) error {
	d, err := s.seriesDetail(r, id)
	if err != nil {
		return err
	}
	all, _, err := s.seriesList(r.Context())
	if err != nil {
		return err
	}
	data := fixPageData{S: d}
	if refused != nil {
		data = *refused
		data.S = d
	}
	if data.Unmapped, err = s.unmappedFolders(r.Context(), all); err != nil {
		return err
	}
	for _, o := range seriesOptions(all) {
		if o.ID != id {
			data.Others = append(data.Others, o)
		}
	}
	s.render(w, r, http.StatusOK, "series_fix", "Fix the match: "+api.DisplayTitle(d.SeriesView), "series", data)
	return nil
}

// fixInput is one fix of the guided flow: the problem and the fields of its kind.
type fixInput struct {
	Problem string
	// Folder is the library-relative folder to map to; Clear removes the mapping instead.
	Folder string
	Clear  bool
	// Title is the title releases of the show use (fixName).
	Title string
	// PinKind (infohash or prefix) and Key name the releases that belong to Other (fixRelease) or to
	// the series itself (fixUnidentified).
	PinKind string
	Key     string
	Other   int64
}

// applyFix carries out one fix and says in a sentence what happened. A mistake the asker can
// correct is an *route.HTTPError. It never merges series. The form and the fix_match tool share it.
func (s *Server) applyFix(ctx context.Context, id int64, in fixInput) (string, error) {
	switch in.Problem {
	case fixFolder:
		if in.Clear {
			if err := library.MapFolder(ctx, s.o.Store, s.effective(ctx).LibraryRoot, id, ""); err != nil {
				return "", err
			}
			return "Folder mapping removed; the next scan maps the series again.", nil
		}
		dir := strings.TrimSpace(in.Folder)
		if dir == "" {
			return "", badRequest("Choose a folder or type a path relative to the library root.")
		}
		if s.effective(ctx).LibraryRoot == "" {
			return "", badRequest("No library folder is set: set it in Settings, Library.")
		}
		clean, err := cleanFolder(dir)
		if err != nil {
			return "", err
		}
		if err := library.MapFolder(ctx, s.o.Store, s.effective(ctx).LibraryRoot, id, clean); err != nil {
			return "", badRequest("%v", err)
		}
		msg := "Folder " + clean + " is locked to this series. The next scan picks it up."
		// os.Root keeps the lookup inside the library root, symlinks included.
		if root, err := os.OpenRoot(s.effective(ctx).LibraryRoot); err == nil {
			if _, err := root.Stat(filepath.FromSlash(clean)); errors.Is(err, fs.ErrNotExist) {
				msg += " The folder does not exist yet; it will be created on the first download."
			}
			_ = root.Close()
		}
		return msg, nil
	case fixName:
		if err := s.ed.AddAlias(ctx, id, strings.TrimSpace(in.Title)); err != nil {
			return "", badRequest("%v", err)
		}
		if err := s.reload(ctx); err != nil {
			return "", err
		}
		return "Releases with that title are now recognised as this series.", nil
	case fixUnidentified:
		if err := s.pinFor(ctx, id, in.PinKind, strings.TrimSpace(in.Key)); err != nil {
			return "", err
		}
		if in.PinKind == string(store.PinInfoHash) {
			return "That release is now recognised as this series.", nil
		}
		return "Releases starting with that name are now recognised as this series.", nil
	case fixRelease:
		if in.Other <= 0 || in.Other == id {
			return "", badRequest("choose the show these releases belong to")
		}
		if _, err := s.o.Store.GetSeries(ctx, in.Other); err != nil {
			return "", badRequest("choose the show these releases belong to")
		}
		kind := in.PinKind
		if kind == "" {
			kind = string(store.PinPrefix)
		}
		if err := s.pinFor(ctx, in.Other, kind, strings.TrimSpace(in.Key)); err != nil {
			return "", err
		}
		if kind == string(store.PinInfoHash) {
			return "That release now goes to the other show.", nil
		}
		return "Releases starting with that name now go to the other show.", nil
	}
	return "", badRequest("choose what is wrong")
}

// formFix is POST /series/{id}/fix (problem=folder|name|release).
func (s *Server) formFix(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d", id)
	in := fixInput{Problem: r.PostFormValue("problem"), Clear: r.PostFormValue("action") == "clear",
		Folder: r.PostFormValue("custom"), Title: r.PostFormValue("title"), Key: r.PostFormValue("key")}
	if strings.TrimSpace(in.Folder) == "" {
		in.Folder = r.PostFormValue("folder")
	}
	in.Other, _ = strconv.ParseInt(r.PostFormValue("series"), 10, 64)
	msg, err := s.applyFix(r.Context(), id, in)
	if err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			return s.renderFix(w, r, id, fixRefusal(r, in, he))
		}
		return err
	}
	redirect(w, r, back, msg, "")
	return nil
}

// fixRefusal is the fix page's refused form: the typed values and the error in the owner's
// words, at the field it belongs to.
func fixRefusal(r *http.Request, in fixInput, he *route.HTTPError) *fixPageData {
	d := &fixPageData{Problem: in.Problem, Title: in.Title, Key: in.Key, Other: r.PostFormValue("series"),
		Folder: folderForm{Custom: r.PostFormValue("custom"), Chosen: r.PostFormValue("folder")}}
	e := formErrs{}
	switch in.Problem {
	case fixFolder:
		field := "custom"
		if strings.TrimSpace(d.Folder.Custom) == "" && d.Folder.Chosen != "" {
			field = "folder"
		}
		if strings.HasPrefix(he.Msg, "folder_path") {
			e.add(field, "The folder must be inside the library folder.")
		} else {
			e.add(field, he.Msg)
		}
	case fixName:
		e.add("title", he.Msg)
	default:
		field := "key"
		if in.Other <= 0 {
			field = "series"
		}
		e.add(field, he.Msg)
	}
	d.Errs = e.finish()
	d.Folder.Errs = d.Errs
	return d
}
