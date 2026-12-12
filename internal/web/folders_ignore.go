// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// ignoredFoldersSetting holds the library folders the user marked as not anime: paths
// relative to library_root. They and their sub-folders are not reported as unmapped.
const ignoredFoldersSetting = "library.ignored_folders"

// ignoredFolders returns the ignored library folders, sorted.
func (s *Server) ignoredFolders(ctx context.Context) ([]string, error) {
	var out []string
	if err := s.o.Store.GetSettingJSON(ctx, ignoredFoldersSetting, &out); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	slices.Sort(out)
	return out, nil
}

// folderIgnored reports whether p is one of the ignored folders or lies under one.
func folderIgnored(ignored []string, p string) bool {
	for _, ig := range ignored {
		if p == ig || strings.HasPrefix(p, ig+"/") {
			return true
		}
	}
	return false
}

// formIgnoreFolder is POST /folders/ignore: the folder is no anime, stop reporting it.
func (s *Server) formIgnoreFolder(w http.ResponseWriter, r *http.Request) error {
	folder := strings.TrimSpace(r.PostFormValue("folder"))
	if folder == "" {
		return badRequest("choose a folder")
	}
	fs, err := s.o.Store.ListLibraryFolders(r.Context())
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(fs, func(f store.LibraryFolder) bool { return f.Path == folder }) {
		return badRequest("%q is not a folder of the library", folder)
	}
	ignored, err := s.ignoredFolders(r.Context())
	if err != nil {
		return err
	}
	if !slices.Contains(ignored, folder) {
		if err := s.o.Store.SetSettingJSON(r.Context(), ignoredFoldersSetting, append(ignored, folder)); err != nil {
			return err
		}
	}
	redirect(w, r, "/folders", "Ignored "+folder+": it is no longer reported as unmapped.", "")
	return nil
}

// formUnignoreFolder is POST /folders/unignore: undo formIgnoreFolder.
func (s *Server) formUnignoreFolder(w http.ResponseWriter, r *http.Request) error {
	folder := strings.TrimSpace(r.PostFormValue("folder"))
	ignored, err := s.ignoredFolders(r.Context())
	if err != nil {
		return err
	}
	i := slices.Index(ignored, folder)
	if i < 0 {
		return badRequest("%q is not an ignored folder", folder)
	}
	if err := s.o.Store.SetSettingJSON(r.Context(), ignoredFoldersSetting, slices.Delete(ignored, i, i+1)); err != nil {
		return err
	}
	redirect(w, r, "/folders", folder+" is reported as unmapped again.", "")
	return nil
}
