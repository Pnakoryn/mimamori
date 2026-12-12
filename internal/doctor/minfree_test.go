// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"errors"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/diskspace"
)

func TestMinFreeSpace(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	old := freeBytes
	t.Cleanup(func() { freeBytes = old })

	freeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	want(t, f.run(cfg), "free space", Pass, "min_free_space is off")

	cfg.MinFreeSpace = 20 << 30
	want(t, f.run(cfg), "free space", Pass, "above min_free_space (20 GiB)")

	freeBytes = func(string) (uint64, error) { return 5 << 30, nil }
	want(t, f.run(cfg), "free space", Warn, "below min_free_space (20 GiB)")

	freeBytes = func(string) (uint64, error) { return 0, errors.New("not mounted") }
	want(t, f.run(cfg), "free space", Warn, "could not be measured")

	// Off Linux nothing can be measured: that is a skip, not a warning.
	freeBytes = func(string) (uint64, error) { return 0, diskspace.ErrUnsupported }
	want(t, f.run(cfg), "free space", Skip, "only checked on Linux")
}
