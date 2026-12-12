// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package diskspace

import "syscall"

// Free reports the space available to unprivileged users on the file system of dir.
func Free(dir string) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return s.Bavail * uint64(s.Bsize), nil //nolint:gosec // block size is never negative
}
