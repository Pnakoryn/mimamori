// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"fmt"
	"syscall"
)

// bindControl returns the socket option hook that ties every socket to iface
// (SO_BINDTODEVICE), so that no connection leaves through another interface even when the
// routing table would send it there. It needs CAP_NET_RAW; without an interface it is nil.
func bindControl(iface string) (func(network, address string, c syscall.RawConn) error, error) {
	if iface == "" {
		return nil, nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface)
		}); err != nil {
			return err
		}
		if serr != nil {
			return fmt.Errorf("bind to interface %s (needs CAP_NET_RAW): %w", iface, serr)
		}
		return nil
	}, nil
}
