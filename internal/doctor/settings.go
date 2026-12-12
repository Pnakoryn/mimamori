// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"

	"github.com/Pnakoryn/mimamori/internal/settings"
)

// checkSettings warns about the settings the config file or the environment still sets:
// after the import they are read from the database, and the file's values are ignored
// (docs/adr/0006-simple-to-run.md §3.4). Never a failure.
func (r *runner) checkSettings(ctx context.Context) {
	_, ok, err := settings.Imported(ctx, r.st)
	if err != nil || !ok {
		return
	}
	if w := settings.IgnoredWarning(r.cfg.Loaded(), r.cfg); w != "" {
		r.rep.add(Result{Name: "config file", Status: Warn, Detail: w,
			Hint: "change these settings under Settings and remove them from the file", Link: pageSettings,
			CLIHint: "change these settings under Settings or with `mimamori settings set`, and remove them from the file"})
	}
}
