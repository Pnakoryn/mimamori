// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package diskspace

// Free is not implemented off Linux: it returns ErrUnsupported.
func Free(string) (uint64, error) {
	return 0, ErrUnsupported
}
