// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/diskspace"
)

// checkMinFreeSpace reports the free space of library_root and download_dir against
// min_free_space, the threshold the free-space guard pauses downloads at.
func (r *runner) checkMinFreeSpace(ctx context.Context) {
	g := diskguard.New(r.cfg, nil, nil)
	g.Free = freeBytes
	r.step(ctx, "free space", func(context.Context) Result {
		st := g.Measure()
		if unsupported(st) {
			return skip(diskspace.ErrUnsupported.Error())
		}
		parts := make([]string, 0, len(st.Dirs))
		for _, d := range st.Dirs {
			if d.Err != nil {
				parts = append(parts, fmt.Sprintf("%s: unknown (%v)", d.Path, d.Err))
				continue
			}
			parts = append(parts, fmt.Sprintf("%s %s free", d.Path, diskspace.Human(d.Free)))
		}
		detail := strings.Join(parts, ", ")
		switch {
		case !st.Measured():
			return warn("make sure the folders are mounted and readable", "free space could not be measured: %s", detail)
		case g.Min == 0:
			return pass("min_free_space is off; %s", detail)
		case st.Unreadable() && !st.Low:
			return warn("make sure the folders are mounted and readable; the guard keeps its last state until every folder is measured",
				"a watched folder could not be measured: %s", detail)
		case st.Low:
			return warn("free up space or give the folder a larger disk; new downloads stay paused until it recovers",
				"below min_free_space (%s): %s", diskspace.Human(g.Min), detail)
		}
		return pass("above min_free_space (%s): %s", diskspace.Human(g.Min), detail)
	})
}

// unsupported reports whether this platform cannot measure free space at all, so that
// every folder failed with diskspace.ErrUnsupported.
func unsupported(st diskguard.Status) bool {
	if len(st.Dirs) == 0 {
		return false
	}
	for _, d := range st.Dirs {
		if !errors.Is(d.Err, diskspace.ErrUnsupported) {
			return false
		}
	}
	return true
}
