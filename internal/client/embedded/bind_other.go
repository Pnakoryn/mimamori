// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package embedded

import (
	"errors"
	"syscall"
)

// bindControl: binding sockets to an interface (SO_BINDTODEVICE) exists on Linux only. Use
// bind_address elsewhere.
func bindControl(iface string) (func(network, address string, c syscall.RawConn) error, error) {
	if iface == "" {
		return nil, nil
	}
	return nil, errors.New("bind_interface needs Linux; use bind_address")
}
