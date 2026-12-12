// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"slices"

	"github.com/Pnakoryn/mimamori/internal/animelist"
)

// ProgressRule says how the progress of several accounts that list the same series combines
// (docs/DESIGN.md §4.3.1).
type ProgressRule string

const (
	// ProgressMin takes the least progress: an episode is skipped as watched only when
	// every account that wants the series has watched it. The default.
	ProgressMin ProgressRule = "min"
	// ProgressMax takes the most progress: skipped as soon as any account has watched it.
	ProgressMax ProgressRule = "max"
)

// Valid reports whether r is a known rule; "" is the default.
func (r ProgressRule) Valid() bool { return r == "" || r == ProgressMin || r == ProgressMax }

// statusRank orders the list statuses by how much they want episodes; the series takes the
// status of the account that wants it most, so a series wanted by any account is downloaded.
var statusRank = []animelist.Status{
	animelist.StatusCurrent, animelist.StatusRepeating, animelist.StatusPlanning,
	animelist.StatusPaused, animelist.StatusCompleted, animelist.StatusDropped,
}

func rankOf(s animelist.Status) int {
	if i := slices.Index(statusRank, s); i >= 0 {
		return i
	}
	return len(statusRank) // an unknown status wants least
}

// State is what one account says about a series.
type State struct {
	Instance string
	Status   animelist.Status
	Progress int
}

// MergeStates combines the accounts' states of one series into the single status and
// progress the gates read. The status is the one that wants episodes most (CURRENT,
// REPEATING, PLANNING, PAUSED, COMPLETED, DROPPED); the progress is combined by rule over
// the accounts that have that status only, so an account that finished the show (progress
// 12, COMPLETED) does not hold back an account that plans to start it. One account is
// returned as it is.
func MergeStates(states []State, rule ProgressRule) (animelist.Status, int) {
	if len(states) == 0 {
		return "", 0
	}
	best := states[0].Status
	for _, s := range states[1:] {
		if rankOf(s.Status) < rankOf(best) {
			best = s.Status
		}
	}
	first := true
	progress := 0
	for _, s := range states {
		if s.Status != best {
			continue
		}
		switch {
		case first:
			progress = s.Progress
		case rule == ProgressMax:
			progress = max(progress, s.Progress)
		default:
			progress = min(progress, s.Progress)
		}
		first = false
	}
	return best, progress
}
