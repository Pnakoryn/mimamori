// SPDX-License-Identifier: GPL-3.0-or-later

// Package diskspace reports the free space of a file system. Free is platform specific
// (freespace_*.go); Human formats byte counts for messages.
package diskspace

import (
	"errors"
	"fmt"
)

// ErrUnsupported is returned by Free on platforms that cannot measure free space.
var ErrUnsupported = errors.New("free space is only checked on Linux")

// Human formats n with binary units, e.g. "20 GiB".
func Human(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%d %ciB", n/div, "KMGTPE"[exp])
}
