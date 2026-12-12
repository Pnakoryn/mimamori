// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Settings, Library: the folders, how a new series' folder is named and the free space
// to keep, how finished downloads are organised, and the media server.

// libraryData is the Library page: the Folders form, the "Folder names and free space" form,
// the organise form, and the media-server cards and add entries (connectionParts) with the
// Jellyfin form and the frozen media servers in their collapsed section.
type libraryData struct {
	Folders  foldersView
	Naming   namingForm
	Organise organiseForm
	Sections []connSection
	Add      []addGroup
	NoStore  bool
	// Jelly is the "Add Jellyfin" form, shown while no Jellyfin entry exists (JellyAdd); each
	// Jellyfin card holds the form of its own entry (connCard.Jelly).
	Jelly    *jellyfinView
	JellyAdd bool
}

// Cards are the cards of the section with the panel id, as on Overview.
func (d libraryData) Cards(id string) []connCard { return sectionCards(d.Sections, id) }

// jellyfin is the Jellyfin form of the named instance: its card's, or the "Add Jellyfin" form
// for jellyfin while none exists; nil when there is none.
func (d libraryData) jellyfin(name string) *jellyfinView {
	for _, sec := range d.Sections {
		for _, c := range sec.Cards {
			if c.Jelly != nil && c.Jelly.Name == name {
				return c.Jelly
			}
		}
	}
	if d.JellyAdd && name == jellyfinType {
		return d.Jelly
	}
	return nil
}

func (s *Server) libraryData(r *http.Request, test *doctor.GroupReport) (libraryData, error) {
	secs, add, err := s.connectionParts(r, test, libraryPath)
	if err != nil {
		return libraryData{}, err
	}
	eff := s.effective(r.Context())
	d := libraryData{Sections: secs, Add: add, NoStore: s.o.Secrets == nil,
		Naming: namingFormFrom(eff), Organise: organiseFormFrom(eff)}
	// Every Jellyfin card gets the form of its own entry; the page-level form is "Add Jellyfin".
	for i := range d.Sections {
		for j := range d.Sections[i].Cards {
			if c := &d.Sections[i].Cards[j]; c.Kind == provider.KindMediaServer {
				if v := jellyfinViewFor(r, eff, c.Instance); v.Configured {
					c.Jelly = v
				}
			}
		}
	}
	if d.JellyAdd = !hasJellyfin(eff); d.JellyAdd {
		d.Jelly = jellyfinViewFor(r, eff, jellyfinType)
	}
	// Jellyfin has its own form: it is not an entry of the "settings set" menu.
	for i := range d.Add {
		d.Add[i].Items = slices.DeleteFunc(slices.Clone(d.Add[i].Items), func(it addItem) bool { return it.Type == jellyfinType })
	}
	d.Add = slices.DeleteFunc(d.Add, func(g addGroup) bool { return len(g.Items) == 0 })
	if d.Folders, err = s.foldersCard(r); err != nil {
		return libraryData{}, err
	}
	return d, nil
}

func (s *Server) renderLibrary(w http.ResponseWriter, r *http.Request, status int, d libraryData) {
	s.render(w, r, status, "library", "Library", "library", d)
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.libraryData(r, nil)
	if err != nil {
		return err
	}
	s.renderLibrary(w, r, http.StatusOK, d)
	return nil
}

// foldersView is the Folders form (template "folderform", also setup step 4): the folders in
// force, or what was typed when a save was rejected.
type foldersView struct {
	Library, Download, Archive string
	// Preview is the library preview, shown after a successful save.
	Preview *libraryPreview
	// Action is where the form posts, SaveLabel its button; CSRF the session's token.
	Action, SaveLabel, CSRF string
	// Errs are the errors of a refused save by field name (folderErrs).
	Errs formErrs
}

// folderFields maps the prefix of a saveFolders refusal (the label or the setting key) to its input.
var folderFields = map[string]string{"Library folder": "library_root", "Download folder": "download_dir", "Archive folder": "archive_root",
	"library_root": "library_root", "download_dir": "download_dir", "archive_root": "archive_root"}

// folderErrs puts a refusal of saveFolders at the field it is about.
func folderErrs(msg string) formErrs {
	errs := formErrs{}
	if strings.HasPrefix(msg, "Enter the folder") {
		errs.add("library_root", msg)
	} else {
		errs.splitErrors(strings.Split(msg, "\n"), folderFields)
	}
	return errs.finish()
}

// foldersCard is the card's view; with preview set (after a save) it walks the library.
func (s *Server) foldersCard(r *http.Request) (foldersView, error) {
	eff := s.effective(r.Context())
	v := foldersView{Library: eff.LibraryRoot, Download: eff.DownloadDir, Archive: eff.ArchiveRoot,
		Action: "/settings/folders", SaveLabel: "Save"}
	if p := route.PrincipalOf(r); p != nil {
		v.CSRF = p.CSRF
	}
	preview, err := api.QueryBool(r, "preview")
	if err != nil {
		return v, err
	}
	if preview && setup.LibraryReadable(v.Library) {
		v.Preview = previewLibrary(v.Library, config.VideoExtensions())
	}
	return v, nil
}

// formFolders saves the Folders form: the library folder, the download folder and the
// archive folder. It validates like the setup wizard's library step (saveFolders) and
// shows the library preview after a successful save. A rejected save shows the page again
// with what was typed.
func (s *Server) formFolders(w http.ResponseWriter, r *http.Request) error {
	typed := foldersView{
		Library:  r.PostFormValue("library_root"),
		Download: r.PostFormValue("download_dir"),
		Archive:  r.PostFormValue("archive_root"),
	}
	err := s.saveFolders(r.Context(), map[string]string{
		"library_root": typed.Library, "download_dir": typed.Download, "archive_root": typed.Archive,
	})
	var he *route.HTTPError
	if errors.As(err, &he) {
		r = withFlash(r, "err", "Not saved: "+he.Msg)
		d, derr := s.libraryData(r, nil)
		if derr != nil {
			return derr
		}
		d.Folders.Library, d.Folders.Download, d.Folders.Archive, d.Folders.Preview = typed.Library, typed.Download, typed.Archive, nil
		s.renderLibrary(w, r, http.StatusBadRequest, d)
		return nil
	}
	if err != nil {
		return err
	}
	redirectAt(w, r, libraryPath+"?preview=1#folders", "Folders saved. They apply to the next run.", "")
	return nil
}

// namingForm is the "Folder names and free space" form as text; Errs as in upgradesForm.
type namingForm struct {
	FolderTemplate, MinFreeSpace string
	Errs                         formErrs
}

func namingFormFrom(c *config.Config) namingForm {
	return namingForm{FolderTemplate: c.FolderTemplate, MinFreeSpace: sizeText(c.MinFreeSpace)}
}

// sizeText writes a size in the largest binary unit that holds it exactly ("20GiB"), so
// that saving the form again keeps the value; 0 stays "0".
func sizeText(b config.ByteSize) string {
	n := int64(b)
	for _, u := range []struct {
		name string
		size int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if n != 0 && n%u.size == 0 {
			return fmt.Sprintf("%d%s", n/u.size, u.name)
		}
	}
	return strconv.FormatInt(n, 10)
}

// formLibrary saves the "Folder names and free space" form (folder_template, min_free_space)
// through saveCard. A refused save shows the page again with what was typed and the errors at
// their fields.
func (s *Server) formLibrary(w http.ResponseWriter, r *http.Request) error {
	f := namingForm{FolderTemplate: r.PostFormValue("folder_template"), MinFreeSpace: r.PostFormValue("min_free_space")}
	f.Errs = s.saveCard(r.Context(), map[string]string{
		"folder_template": f.FolderTemplate, "min_free_space": f.MinFreeSpace,
	}, map[string]string{"folder_template": "folder_template", "min_free_space": "min_free_space"},
		map[string]string{"min_free_space": "Use a size such as 20GiB, or 0 for no limit."})
	if f.Errs != nil {
		d, err := s.libraryData(r, nil)
		if err != nil {
			return err
		}
		d.Naming = f
		s.renderLibrary(w, r, http.StatusOK, d)
		return nil
	}
	redirectAt(w, r, libraryPath+"#naming", "Folder names and free space saved.", "")
	return nil
}

// formScanLibrary is POST /folders/scan: a run of kind scan, with full=1 the one of
// `scan --full`. A run in progress, a missing runner or an unfinished setup is the page's
// error message.
func (s *Server) formScanLibrary(w http.ResponseWriter, r *http.Request) error {
	opts := orchestrator.OptionsFor(orchestrator.KindScan)
	opts.FullScan = r.PostFormValue("full") == "1"
	_, err := s.startOptions(r.Context(), opts)
	var he *route.HTTPError
	if errors.As(err, &he) {
		markRefused(w, formErrs{"": he.Msg})
		redirect(w, r, "/folders", "", "Not started: "+he.Msg)
		return nil
	}
	if err != nil {
		return err
	}
	redirect(w, r, "/folders", "Scan started. This page shows the result when it has finished.", "")
	return nil
}

// formScanSeries is POST /series/{id}/scan: a run of kind scan over the series' folders
// only, with full=1 identifying every file again, waited for so the answer says what it found.
// A series without a folder, a refusal or a failed scan is the panel's error message.
func (s *Server) formScanSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	sr, err := s.o.Store.GetSeries(r.Context(), id)
	if err != nil {
		return err
	}
	target := seriesBack(id, "settings", "folder")
	if sr.FolderPath == nil || *sr.FolderPath == "" {
		redirectAt(w, r, target, "", "Not scanned: This series has no folder in the library yet.")
		return nil
	}
	opts := orchestrator.OptionsFor(orchestrator.KindScan)
	opts.SeriesIDs = []int64{id}
	opts.FullScan = r.PostFormValue("full") == "1"
	sum, err := s.runStep(r.Context(), opts, "scan")
	var he *route.HTTPError
	if errors.As(err, &he) {
		redirectAt(w, r, target, "", "Not scanned: "+he.Msg)
		return nil
	}
	if err != nil {
		return err
	}
	redirectAt(w, r, target, "Scanned: "+sum, "")
	return nil
}
