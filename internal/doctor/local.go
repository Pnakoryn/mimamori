// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// scratchPrefix names the temporary files and folders doctor creates.
const scratchPrefix = ".mimamori-doctor-"

// applyStored lays the stored settings over the configuration, as the service does, so that
// every later check reports what the service uses and not what it booted with. A stored row
// that does not decode and an integration that cannot be used are skipped, as at start, and
// reported unless quiet.
func (r *runner) applyStored(ctx context.Context, quiet bool) {
	if r.st == nil {
		return
	}
	eff, err := settings.Effective(ctx, r.st, r.cfg)
	r.cfg = eff
	var ue *settings.UndecodableError
	if errors.As(err, &ue) && !quiet {
		link := pageSettings
		if len(ue.Keys) > 0 {
			link = settingPage(ue.Keys[0])
		}
		r.rep.add(paged(Result{Name: "stored settings", Status: Warn,
			Detail: "ignoring " + strings.Join(ue.Keys, ", ") + ": " + err.Error(),
			Hint:   "save the value again " + underSettings(link)},
			link, "write the value again with `mimamori settings set <key> <value>`"))
	} else if err != nil && !errors.As(err, &ue) && !quiet {
		r.rep.add(Result{Name: "stored settings", Status: Fail, Detail: err.Error(), Hint: "check the database"})
	}
	cfg, bad := settings.WithoutInvalid(r.cfg)
	r.cfg = cfg
	if quiet {
		return
	}
	for _, k := range settings.SortedKeys(bad) {
		link := settingPage(k)
		r.rep.add(paged(Result{Name: "stored " + k, Status: Warn,
			Detail: bad[k].Error() + "; " + settings.OffNote(k),
			Hint:   "correct it " + underSettings(link)},
			link, "set it again with `mimamori settings set "+k+" <value>` or correct it in its form"))
	}
	// The cutoff refers to the stored ranking, which the config load cannot see.
	if rk, err := settings.LoadRanking(ctx, r.st, r.cfg.Preferences.Resolution); err == nil {
		if p := r.cfg.CutoffProblem(rk.Resolutions); p != "" {
			const k = "upgrades.cutoff_resolution"
			link := settingPage(k)
			r.rep.add(paged(Result{Name: "stored " + k, Status: Warn,
				Detail: p + "; upgrades never reach it",
				Hint:   "pick a resolution of the ranking " + underSettings(link)},
				link, "set it again with `mimamori settings set "+k+" <value>`"))
		}
	}
}

func (r *runner) checkConfig(ctx context.Context) {
	r.step(ctx, "config", func(context.Context) Result {
		// The config was already loaded and validated by the caller.
		res := pass("valid (library_root %s, data_dir %s)", r.cfg.LibraryRoot, r.cfg.DataDir)
		switch r.cfg.EffectiveMode() {
		case config.ModeDryRun:
			res.Detail += "; dry_run is ON, nothing is downloaded until you set mode = \"approve\" or \"auto\""
		case config.ModeApprove:
			res.Detail += "; mode is approve: picks wait in the approval queue until you approve them"
		}
		return res
	})
}

// writable proves dir accepts new files by creating and removing a scratch file.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, scratchPrefix+"*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

func (r *runner) checkDataDir(ctx context.Context) {
	res := r.step(ctx, "data dir", func(context.Context) Result {
		dir := r.cfg.DataDir
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fail("create the directory and make it writable for the service user", "%s: %v", dir, err)
		}
		if err := writable(dir); err != nil {
			return fail("make the directory writable for the user running mimamori", "%s is not writable: %v", dir, err)
		}
		return pass("%s is writable", dir)
	})
	r.dataOK = res.Status == Pass
}

func (r *runner) checkDatabase(ctx context.Context) {
	res := r.step(ctx, "database", func(ctx context.Context) Result {
		if !r.dataOK {
			return skip("data dir is not usable")
		}
		st := r.o.Store
		if st == nil {
			var err error
			if st, err = store.Open(ctx, r.cfg.DataDir); err != nil {
				if errors.Is(err, store.ErrSchemaNewer) {
					return fail("a newer version of mimamori upgraded this database: install the newer binary or restore the pre-upgrade backup", "cannot open: %v", err)
				}
				return fail("check permissions and free space in data_dir; restore the database from a backup if it is corrupt", "cannot open: %v", err)
			}
			r.ownStore = true
			// The first open imports the configuration's settings (docs/adr/0006-simple-to-run.md §4).
			eff, err := settings.Prepare(ctx, st, r.cfg.Loaded(), nil, time.Now())
			if err != nil {
				r.st = st
				return fail("fix the value in the config file or the environment; nothing was imported", "%v", err)
			}
			r.cfg = eff
		}
		r.st = st
		problems, err := st.IntegrityCheck(ctx)
		if err != nil {
			return fail("restore the database from a backup", "%v", err)
		}
		if len(problems) > 0 {
			return fail("restore the database from a backup", "integrity check reported: %s", strings.Join(problems, "; "))
		}
		return pass("opened, migrations applied, integrity check ok")
	})
	r.dbOK = res.Status == Pass
}

func (r *runner) checkLibrary(ctx context.Context) {
	root := r.cfg.LibraryRoot
	r.step(ctx, "library root", func(context.Context) Result {
		entries, err := os.ReadDir(root)
		if err != nil {
			return paged(fail("check that the folder exists, is mounted (bind mount into the LXC) and readable by the service user, or correct Library folder under Settings, Library", "%s: %v", root, err),
				pageFolders, "check that the path exists, is mounted (bind mount into the LXC) and readable by the service user")
		}
		dirs := 0
		for _, e := range entries {
			if e.IsDir() {
				dirs++
			}
		}
		tmp, err := os.MkdirTemp(root, scratchPrefix+"*")
		if err != nil {
			return fail("make the library writable for the service user; the dispatcher creates series folders there", "%s is readable but not writable: %v", root, err)
		}
		// Remove only the empty scratch directory doctor just made.
		if err := os.Remove(tmp); err != nil {
			return warn("remove "+filepath.Base(tmp)+" from the library by hand", "created a scratch folder but could not remove it: %v", err)
		}
		if dirs == 0 {
			return paged(warn("set Library folder under Settings, Library to the folder that holds one folder per series, or ignore this for a new library", "%s is readable and writable but has no sub-folders", root),
				pageFolders, "point library_root at the folder that holds one folder per series (`mimamori settings set library_root <path>`), or ignore this for a new library")
		}
		return pass("%s is readable and writable, %d top-level folders", root, dirs)
	})
	r.step(ctx, "library scan", func(ctx context.Context) Result {
		if !r.dbOK {
			return skip("database is not usable")
		}
		files, err := r.st.ListLocalFiles(ctx)
		if err != nil {
			return paged(fail("preview a run: it scans the library", "%v", err),
				pagePlan, "")
		}
		if len(files) == 0 {
			return paged(warn(`preview a run with "Sync the AniList list first" ticked: it syncs the list and scans the library`, "no scanned files yet"),
				pagePlan, "")
		}
		var present, unknown int
		for _, f := range files {
			switch f.Status {
			case store.FilePresent:
				present++
			case store.FileUnknown:
				unknown++
			default:
				// Ignored files count as neither.
			}
		}
		if state, stale, err := library.ScanStale(ctx, r.st); err == nil && stale {
			when := "was never recorded"
			if !state.At.IsZero() {
				when = "was taken before the catalog last changed (" + state.At.Format("2006-01-02 15:04") + ")"
			}
			return paged(warn("rescan needed: preview a run (the next scheduled run does it too)",
				"the stored scan %s: %d files on record, %d identified; the catalog has series the scan did not see",
				when, len(files), present),
				pagePlan, "")
		}
		if msgs, err := library.UnreadableProblems(ctx, r.st); err == nil && len(msgs) > 0 {
			return warn("give the service user read access to the paths, or check the disk", "%s", strings.Join(msgs, "; "))
		}
		if present == 0 || unknown*2 > len(files) {
			return paged(warn(`preview a run with "Sync the AniList list first" ticked so folders can be matched, then map what stays unknown under Diagnostics, Unidentified files`,
				"%d files scanned, only %d identified and %d unknown; that looks wrong", len(files), present, unknown),
				pagePlan, "")
		}
		return pass("%d files scanned, %d identified, %d unknown", len(files), present, unknown)
	})
}
